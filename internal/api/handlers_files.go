package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
)

// fileHint 是前端从列表页原样带回来的条目。
// 契约 v2 起这是 estimate / tasks 的主字段：123 没有按 fileId 查详情的接口，
// 后端无法只凭 id 反查名字与大小，所以必须由前端把条目带回来。
type fileHint struct {
	FileID    int64  `json:"fileId"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Type      int    `json:"type"`
	Etag      string `json:"etag"`
	S3KeyFlag string `json:"s3KeyFlag"` // 契约写 s3keyFlag，Go 的大小写不敏感匹配两者都吃
	ParentID  int64  `json:"parentId"`
}

// flexID 兼容 parentId 写成 "0"（字符串）或 0（数字）两种形态。
// 契约示例里是字符串，实际前端两种都可能送，这里都收。
type flexID struct {
	set bool
	val int64
}

func (f *flexID) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		f.val, f.set = n, true
	}
	return nil // 认不出来就当没传，不因为一个兜底字段把整批请求打回
}

func (f flexID) or(def int64) int64 {
	if f.set {
		return f.val
	}
	return def
}

// selectionReq 是 estimate 与 tasks 共用的选择集描述。
type selectionReq struct {
	// Files 是契约 v2 的必带字段。
	Files []fileHint `json:"files"`
	// FileIDs 保留兼容：只给 id 时按 parentId 目录反查。
	FileIDs           []int64 `json:"fileIds"`
	IncludeFolders    *bool   `json:"includeFolders"`
	PreserveStructure *bool   `json:"preserveStructure"`
	DestPath          string  `json:"destPath"`
	ParentID          flexID  `json:"parentId"`
}

// wantedIDs 汇总请求里出现的所有 fileId（files 优先，fileIds 兜底）。
func (r selectionReq) wantedIDs() []int64 {
	seen := map[int64]bool{}
	var ids []int64
	add := func(id int64) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, f := range r.Files {
		add(f.FileID)
	}
	for _, id := range r.FileIDs {
		add(id)
	}
	return ids
}

// resolveRoots 把选中项还原成带名字、大小的条目。
// 优先用前端带回来的 files，其次到 parentId 目录里找。
func (s *Server) resolveRoots(ctx context.Context, ids []int64, hints []fileHint, parentID int64) (roots []cloud.File, missing []int64, err error) {
	byID := make(map[int64]cloud.File, len(hints))
	for _, h := range hints {
		if h.FileID == 0 || h.Name == "" {
			continue
		}
		byID[h.FileID] = cloud.File{
			FileID: h.FileID, Name: h.Name, Size: h.Size, Type: h.Type,
			Etag: h.Etag, S3KeyFlag: h.S3KeyFlag, ParentID: h.ParentID,
		}
	}

	var unresolved []int64
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if f, ok := byID[id]; ok {
			roots = append(roots, f)
			continue
		}
		unresolved = append(unresolved, id)
	}
	if len(unresolved) == 0 {
		return roots, nil, nil
	}

	// 到目录里捞一遍。
	list, err := s.cl.ListAll(ctx, parentID, 100)
	if err != nil {
		return roots, unresolved, err
	}
	found := map[int64]cloud.File{}
	for _, f := range list {
		found[f.FileID] = f
	}
	for _, id := range unresolved {
		if f, ok := found[id]; ok {
			roots = append(roots, f)
			continue
		}
		missing = append(missing, id)
	}
	return roots, missing, nil
}

// handleFileList 列目录。老前端只传 parentId/page/limit，够用。
func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	parentRaw := r.URL.Query().Get("parentId")
	if parentRaw == "" {
		parentRaw = "0"
	}
	parentID, err := strconv.ParseInt(parentRaw, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_PATH", "parentId 不是数字", "parentId 应该是文件列表里拿到的目录 id")
		return
	}
	page := int(queryInt(r, "page", 1))
	limit := int(queryInt(r, "limit", 100))
	next := r.URL.Query().Get("next")

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	items, nextOut, total, err := s.cl.List(ctx, parentID, page, limit, next)
	if err != nil {
		writeCloudErr(w, err)
		return
	}
	writeJSON(w, map[string]any{
		"parentId": parentRaw,
		"items":    items,
		"total":    total,
		"next":     nextOut,
	})
}

// handleEstimate 递归统计选中项的条数、体积与分类占比。
//
// 这里是**异步**的：递归受 123 限速（file/list 3 req/s），几百上千个文件扫完要几十秒，
// 同步做必然撞上前端的请求超时，而且用户重试还会撞上"上一次还在跑"的死锁。
// 所以这里只做快活（解析 + 定位 roots），真正的 Walk 丢给后台 goroutine，
// 前端轮询 /api/files/scan-progress 取进度与最终结果。
func (s *Server) handleEstimate(w http.ResponseWriter, r *http.Request) {
	var req selectionReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	ids := req.wantedIDs()
	if len(ids) == 0 {
		writeJSON(w, map[string]any{
			"fileCount": 0, "totalBytes": 0, "byCategory": emptyCategories(), "scanning": false,
		})
		return
	}

	parentID := req.ParentID.or(0)

	// 契约 v2 写明文件夹条目一律递归统计，所以默认 true，显式传 false 才关。
	includeFolders := true
	if req.IncludeFolders != nil {
		includeFolders = *req.IncludeFolders
	}

	// 定位 roots：有 files 提示时是纯内存操作；没有才需要查一次目录（受 3 req/s 限制）。
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	roots, missing, err := s.resolveRoots(ctx, ids, req.Files, parentID)
	cancel()
	if err != nil {
		writeCloudErr(w, err)
		return
	}
	if len(roots) == 0 {
		// 契约要求"不可识别条目计入 skipped、不中断整批"，这里也给空结果而不是报错。
		s.opt.Logf("estimate：%d 个选中项无法识别（fileId=%v）", len(missing), missing)
		writeJSON(w, map[string]any{
			"fileCount": 0, "totalBytes": 0, "byCategory": emptyCategories(), "scanning": false,
		})
		return
	}

	// 指纹：这次扫描的结果供 POST /api/tasks 判断能不能复用。
	fp := selectionFingerprint(ids, includeFolders)

	// 已经在扫了就复用那一次（前端会轮询），不返回 409。
	started := s.startScan(fp, roots, includeFolders)
	if started {
		s.opt.Logf("estimate：已启动后台体积扫描，%d 个根节点", len(roots))
	} else {
		s.opt.Logf("estimate：已有扫描在跑，复用同一次")
	}

	writeJSON(w, map[string]any{
		"fileCount": 0, "totalBytes": 0, "byCategory": emptyCategories(), "scanning": true,
	})
}

// startScan 启动后台体积扫描。已有扫描在跑时返回 false（复用那一次，不并行再扫）。
func (s *Server) startScan(fingerprint string, roots []cloud.File, includeFolders bool) bool {
	return s.scan.Start(fingerprint, func(ctx context.Context) (cloud.WalkResult, error) {
		s.en.SetScanning(true)
		defer s.en.SetScanning(false)
		return s.cl.Walk(ctx, roots, includeFolders, nil)
	}, nil)
}

// handleScanProgress 扫描进度 + 最终结果，纯内存读取，不发任何外部请求。
//
// 返回体在原有字段基础上多了 result 与 error：
//   - finished=false 时 result 为 null（还没扫完），error 为空串
//   - finished=true  且扫描成功时 result 有值、error 为空串
//   - finished=true  且扫描失败时 result 为 null、error 是能直接显示的人话
func (s *Server) handleScanProgress(w http.ResponseWriter, r *http.Request) {
	p := s.cl.ScanProgress()
	finished, result, errMsg := s.scan.Snapshot()

	out := map[string]any{
		"done":     p.Done,
		"total":    p.Total,
		"bytes":    p.Bytes,
		"finished": finished,
		"result":   nil,
		"error":    errMsg,
	}
	if result != nil {
		cats := emptyCategories()
		for k, v := range result.ByCategory {
			cats[k] += v
		}
		out["result"] = map[string]any{
			"fileCount":  result.FileCount,
			"totalBytes": result.TotalBytes,
			"byCategory": cats,
		}
	}
	writeJSON(w, out)
}

func emptyCategories() map[string]int64 {
	return map[string]int64{"video": 0, "image": 0, "doc": 0, "archive": 0, "other": 0}
}

// trimmed 去掉两端空白，小工具。
func trimmed(s string) string { return strings.TrimSpace(s) }
