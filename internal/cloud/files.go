package cloud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
)

// File 云盘条目。字段名与 CONTRACT.md /api/files 一致。
type File struct {
	FileID    int64  `json:"fileId"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Type      int    `json:"type"` // 0 文件 1 文件夹
	Etag      string `json:"etag"`
	S3KeyFlag string `json:"s3KeyFlag"`
	ParentID  int64  `json:"parentId"`
	// Category 是 123 自己的分类：0 未知 / 1 音频 / 2 视频 / 3 图片。
	// 只用来给没有扩展名的文件兜底，不进接口响应。
	Category int `json:"-"`
}

// List 拉取某个目录下的一页条目。next 为游标，空串表示第一页。
func (c *Client) List(ctx context.Context, parentID int64, page, limit int, next string) (items []File, nextOut string, total int, err error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	if page <= 0 {
		page = 1
	}
	// SearchData 必须作为空参数出现在 query 里，url.Values 会吞掉空值，所以手工拼。
	u := fmt.Sprintf("%s/b/api/file/list/new?driveId=0&limit=%d&next=%s&orderBy=file_id&orderDirection=desc"+
		"&parentFileId=%d&trashed=false&SearchData=&Page=%d&OnlyLookAbnormalFile=0&event=homeListFile&operateType=4&inDirectSpace=false",
		c.YunBase(), limit, url.QueryEscape(next), parentID, page)

	data, err := c.call(ctx, callOpts{
		method:  "GET",
		url:     u,
		path:    "/b/api/file/list/new",
		needTok: true,
		bucket:  c.listBucket,
	})
	if err != nil {
		return nil, "", 0, err
	}

	var payload struct {
		InfoList []struct {
			FileID   any `json:"FileId"`
			FileName any `json:"FileName"`
			Size     any `json:"Size"`
			Type     any `json:"Type"`
			Etag     any `json:"Etag"`
			S3Key    any `json:"S3KeyFlag"`
			ParentID any `json:"ParentFileId"`
			Category any `json:"Category"`
		} `json:"InfoList"`
		Next  any `json:"Next"`
		Total any `json:"Total"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, "", 0, &Error{Kind: KindSignChanged, Msg: "文件列表格式变了：" + snippet(data)}
	}

	out := make([]File, 0, len(payload.InfoList))
	for _, r := range payload.InfoList {
		f := File{
			FileID:    toInt64(r.FileID),
			Name:      toStr(r.FileName),
			Size:      toInt64(r.Size),
			Type:      int(toInt64(r.Type)),
			Etag:      toStr(r.Etag),
			S3KeyFlag: toStr(r.S3Key),
			ParentID:  toInt64(r.ParentID),
			Category:  int(toInt64(r.Category)),
		}
		if f.FileID == 0 || f.Name == "" {
			continue
		}
		out = append(out, f)
	}
	nextOut = toStr(payload.Next)
	if nextOut == "" {
		nextOut = "-1"
	}
	total = int(toInt64(payload.Total))
	if total <= 0 {
		total = len(out)
	}
	return out, nextOut, total, nil
}

// ListAll 把一个目录翻到最后一页（单目录最多 maxPages 页，防死循环）。
func (c *Client) ListAll(ctx context.Context, parentID int64, maxPages int) ([]File, error) {
	if maxPages <= 0 {
		maxPages = 200
	}
	var all []File
	next := ""
	for i := 0; i < maxPages; i++ {
		items, nx, _, err := c.List(ctx, parentID, i+1, 100, next)
		if err != nil {
			return all, err
		}
		all = append(all, items...)
		if nx == "" || nx == "-1" {
			return all, nil
		}
		next = nx
	}
	return all, nil
}

// WalkItem 递归扫描出来的一项。
type WalkItem struct {
	File
	// RelPath 相对下载根目录的路径（含文件名，路径分隔符用 /）。
	RelPath string
}

// WalkResult 一次扫描的汇总。
type WalkResult struct {
	Files      []WalkItem
	FileCount  int
	TotalBytes int64
	ByCategory map[string]int64
}

// ScanProgress 扫描进度，字段与 CONTRACT.md /api/files/scan-progress 一致。
type ScanProgress struct {
	Done     int64 `json:"done"`
	Total    int64 `json:"total"`
	Bytes    int64 `json:"bytes"`
	Finished bool  `json:"finished"`
}

func (c *Client) ResetScan() {
	c.scanDone.Store(0)
	c.scanBytes.Store(0)
	c.scanTotal.Store(0)
	c.scanFinished.Store(false)
}

// ScanProgress 读扫描进度，纯内存。
func (c *Client) ScanProgress() ScanProgress {
	done := c.scanDone.Load()
	total := c.scanTotal.Load()
	if total < done {
		total = done
	}
	if c.scanFinished.Load() {
		total = done
	}
	return ScanProgress{Done: done, Total: total, Bytes: c.scanBytes.Load(), Finished: c.scanFinished.Load()}
}

// listFn 是目录列举的抽象。抽出来只为一个目的：让"去重"这段逻辑能被单测覆盖，
// 不必真的连 123。生产路径就是 c.List。
type listFn func(ctx context.Context, parentID int64, page, limit int, next string) ([]File, string, int, error)

// Walk 递归展开 folder 类型的根节点，收集所有文件。
// includeFolders 为 false 时不下探目录（文件夹根条目直接被忽略）。
// 每找到文件回调一次 onFile（可为 nil）。列表请求受 3 req/s 令牌桶约束。
func (c *Client) Walk(ctx context.Context, roots []File, includeFolders bool, onFile func(WalkItem)) (WalkResult, error) {
	return c.walk(ctx, c.List, roots, includeFolders, onFile)
}

// walk 是 Walk 的实现。核心防御：**同一个 fileId 全局只收一次**。
//
// 为什么必须有：用户在根目录勾了文件夹 A，又点进 A 勾了里面的文件 X，
// 提交时 files 里会同时出现 A 和 X。如果不去重，estimate 会把 X 的体积算两遍，
// tasks 会建两条指向同一 fileId 的任务（并发抢写、体积翻倍）。
// 123 的 fileId 全局唯一，所以按 fileId 去重就够了，不必真的判断父子关系。
func (c *Client) walk(ctx context.Context, list listFn, roots []File, includeFolders bool, onFile func(WalkItem)) (WalkResult, error) {
	res := WalkResult{ByCategory: map[string]int64{}}
	c.ResetScan()

	type node struct {
		id     int64
		prefix string
	}
	var queue []node

	seenFiles := map[int64]string{} // fileId -> 已保留的相对路径
	emit := func(f File, rel string) {
		if f.FileID != 0 {
			if prev, dup := seenFiles[f.FileID]; dup {
				// 父子重复声明：留下一条可自证的日志，用户问"我明明勾了怎么少下了"时有据可查。
				c.log("去重：fileId=%d 重复声明，保留 %q，丢弃 %q", f.FileID, prev, rel)
				return
			}
			seenFiles[f.FileID] = rel
		}
		it := WalkItem{File: f, RelPath: rel}
		res.Files = append(res.Files, it)
		res.FileCount++
		res.TotalBytes += f.Size
		res.ByCategory[Classify(f.Name, f.Category)] += f.Size
		c.scanDone.Add(1)
		c.scanBytes.Add(f.Size)
		if onFile != nil {
			onFile(it)
		}
	}

	for _, r := range roots {
		if r.Type == 1 {
			if includeFolders {
				queue = append(queue, node{id: r.FileID, prefix: cleanRel("", r.Name)})
			}
			continue
		}
		emit(r, cleanRel("", r.Name))
	}

	visited := map[int64]bool{}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if visited[n.id] {
			continue
		}
		visited[n.id] = true

		next := ""
		for page := 1; page <= 500; page++ {
			items, nx, _, err := list(ctx, n.id, page, 100, next)
			if err != nil {
				c.scanFinished.Store(true)
				return res, err
			}
			for _, it := range items {
				if it.Type == 1 {
					if includeFolders {
						queue = append(queue, node{id: it.FileID, prefix: cleanRel(n.prefix, it.Name)})
					}
					continue
				}
				emit(it, cleanRel(n.prefix, it.Name))
			}
			if nx == "" || nx == "-1" {
				break
			}
			next = nx
		}
	}
	c.scanFinished.Store(true)
	return res, nil
}

// cleanRel 拼接相对路径并清掉 .. 之类的东西，路径分隔符统一用 /。
func cleanRel(prefix, name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	p := path.Join(prefix, name)
	p = strings.TrimPrefix(p, "/")
	if p == "." || p == "" {
		return ""
	}
	return p
}

// FallbackCategory 把 123 返回的 category 字段翻成契约里的分类键。
// 123 的定义：0 未知 / 1 音频 / 2 视频 / 3 图片。
// 契约的 byCategory 只有 video/image/doc/archive/other 五个键，所以音频只能落到 other。
func FallbackCategory(category int) string {
	switch category {
	case 2:
		return "video"
	case 3:
		return "image"
	default:
		return "" // 1 音频 / 0 未知：交给 other，不要凭空造第六个键
	}
}

// Classify 先按扩展名归类，扩展名认不出来再回退到 123 的 category 字段。
func Classify(name string, category int) string {
	if c := CategoryOf(name); c != "other" {
		return c
	}
	if c := FallbackCategory(category); c != "" {
		return c
	}
	return "other"
}

// CategoryOf 按扩展名归类，未知归 other。
// 覆盖团队确认过的四组：固件/压缩包、视频、图片、文档。
func CategoryOf(name string) string {
	base := strings.ReplaceAll(name, "\\", "/")
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(base), "."))
	switch ext {
	case "mp4", "mkv", "avi", "mov", "m4v", "flv", "wmv", "ts", "m2ts", "mts", "f4v",
		"rmvb", "rm", "webm", "ogv", "mpg", "mpeg", "3gp", "vob", "asf":
		return "video"
	case "jpg", "jpeg", "png", "gif", "bmp", "webp", "heic", "heif", "tif", "tiff",
		"raw", "cr2", "nef", "arw", "dng", "svg", "avif", "jxl", "psd":
		return "image"
	case "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md", "csv", "rtf",
		"odt", "ods", "odp", "epub", "mobi", "pages", "numbers", "key", "wps", "et", "dps":
		return "doc"
	case "zip", "rar", "7z", "tar", "gz", "tgz", "bz2", "xz", "lz4", "zst", "iso", "dmg", "cab",
		// 固件包/磁盘镜像：.bin/.img 这类用户眼里就是"一个包"，归 archive 比 other 有用
		"bin", "img", "wim", "vhd", "vhdx", "msi", "apk", "ipa", "deb", "rpm", "pkg", "exe":
		return "archive"
	default:
		return "other"
	}
}

// 扫描进度计数器（单次扫描，全局一份）。
type scanCounters struct {
	scanDone     atomic.Int64
	scanTotal    atomic.Int64
	scanBytes    atomic.Int64
	scanFinished atomic.Bool
}
