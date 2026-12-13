package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
)

// trafficCacheTTL 余额缓存时长。前端可能轮询，别把 123 打爆；?refresh=1 可强制刷新。
const trafficCacheTTL = 60 * time.Second

// maxPrecheckItems 一次最多预检多少项。每项之间要隔 200ms，200 项约 40 秒，再多用户等不了。
const maxPrecheckItems = 200

// buyURL 是 123 官方的流量购买入口。
// 我们只做"指路"：不代购、不跳中间页、不从中获利。
const buyURL = "https://www.123pan.com/"

// trafficView 是 GET /api/traffic 的返回体。
type trafficView struct {
	Available      bool  `json:"available"`
	Balance        int64 `json:"balance"`
	IsIdleFreeTime bool  `json:"isIdleFreeTime"`
	// BuyURL 指向 123 官方购买入口（不是我们的页面）。只指路，不代购。
	BuyURL    string `json:"buyUrl"`
	CheckedAt string `json:"checkedAt"`
}

// precheckItem 是批量预检里的一项。
type precheckItem struct {
	FileID int64  `json:"fileId"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	// 这三个是建任务必需的：前端"全选可免费"时手上只有预检结果，
	// 列表分页之外的条目没有 etag/s3KeyFlag/parentId。缺了它们建出来的任务
	// etag 为空，断点续传的 meta 校验（fileId+size+etag）就失效了。
	Etag      string `json:"etag"`
	S3KeyFlag string `json:"s3KeyFlag"`
	ParentID  int64  `json:"parentId"`
	// IsBlocked 为 null 表示这一项没查出来（超时/限流），看 error。
	IsBlocked *bool  `json:"isBlocked"`
	NeedPay   int64  `json:"needPay"`
	Free      bool   `json:"free"`
	Error     string `json:"error,omitempty"`
}

// precheckSummary 是批量预检的汇总。
type precheckSummary struct {
	Total        int   `json:"total"`
	FreeCount    int   `json:"freeCount"`
	BlockedCount int   `json:"blockedCount"`
	UnknownCount int   `json:"unknownCount"`
	NeedPayTotal int64 `json:"needPayTotal"`
}

// precheckResp 是 POST /api/files/precheck 的返回体。
type precheckResp struct {
	Available      bool            `json:"available"`
	IsIdleFreeTime bool            `json:"isIdleFreeTime"`
	Balance        int64           `json:"balance"`
	Items          []precheckItem  `json:"items"`
	Summary        precheckSummary `json:"summary"`
	// Page 只在 precheckAll 模式出现
	Page *precheckPage `json:"page,omitempty"`
}

// ---- 余额缓存 ----

type trafficCache struct {
	mu  sync.Mutex
	at  time.Time
	val cloud.TrafficCheck
	ok  bool
}

// get 返回余额。refresh 为 true 时强制刷新；并发调用只会有一个真的去打 123。
func (c *trafficCache) get(ctx context.Context, refresh bool, fetch func(context.Context) (cloud.TrafficCheck, error)) (cloud.TrafficCheck, bool) {
	// 先看一眼缓存（快路径，不阻塞）
	if !refresh {
		c.mu.Lock()
		if c.ok && time.Since(c.at) < trafficCacheTTL {
			val := c.val
			c.mu.Unlock()
			return val, true
		}
		c.mu.Unlock()
	}

	// 慢路径串行化，避免前端并发请求时把 123 打出一串
	c.mu.Lock()
	defer c.mu.Unlock()
	if !refresh && c.ok && time.Since(c.at) < trafficCacheTTL {
		return c.val, true
	}
	val, err := fetch(ctx)
	if err != nil {
		// 查不到就如实说查不到，不要拿 0 冒充余额
		return cloud.TrafficCheck{}, false
	}
	c.val, c.at, c.ok = val, time.Now(), true
	return val, true
}

// handleTraffic 查余额：内部用 fids:[0] 打一次 traffic/check。
func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1"
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	val, ok := s.traffic.get(ctx, refresh, func(ctx context.Context) (cloud.TrafficCheck, error) {
		return s.cl.CheckTraffic(ctx, []int64{0})
	})
	if !ok {
		s.opt.Logf("查询流量余额失败")
		// 查不到也给 buyUrl：用户可能就是想看"去哪儿买"。
		writeJSON(w, trafficView{Available: false, BuyURL: buyURL, CheckedAt: rfc3339(time.Now())})
		return
	}
	writeJSON(w, trafficView{
		Available:      true,
		Balance:        val.Balance,
		IsIdleFreeTime: val.IsIdleFreeTime,
		BuyURL:         buyURL,
		CheckedAt:      rfc3339(time.Now()),
	})
}

// precheckReq 是预检请求体。默认走 files 数组（现有用法，不破坏）；
// precheckAll:true 时按 parentId 列出整个目录并分页预检。
type precheckReq struct {
	selectionReq
	PrecheckAll bool `json:"precheckAll"`
	Limit       int  `json:"limit"`
	Offset      int  `json:"offset"`
}

// precheckTarget 是一项待预检的条目。
type precheckTarget struct {
	FileID    int64
	Name      string
	Size      int64
	Etag      string
	S3KeyFlag string
	ParentID  int64
}

// precheckPage 是分页信息（只在 precheckAll 时返回）。
type precheckPage struct {
	Offset  int  `json:"offset"`
	Limit   int  `json:"limit"`
	HasMore bool `json:"hasMore"`
	// Scanned 是该目录的总条目数，前端要按它算进度、不要把它和本页长度搞混。
	Scanned int `json:"scanned"`
}

// needBackfill 判断是否有条目缺少建任务需要的字段。
func needBackfill(targets []precheckTarget) bool {
	for _, t := range targets {
		if t.Etag == "" || t.S3KeyFlag == "" {
			return true
		}
	}
	return false
}

// backfillTarget 用列目录拿到的条目补齐缺失字段（已有的不覆盖）。
func backfillTarget(t *precheckTarget, f cloud.File, parentID int64) {
	if t.Etag == "" {
		t.Etag = f.Etag
	}
	if t.S3KeyFlag == "" {
		t.S3KeyFlag = f.S3KeyFlag
	}
	if t.Name == "" {
		t.Name = f.Name
	}
	if t.Size == 0 {
		t.Size = f.Size
	}
	if t.ParentID == 0 {
		if f.ParentID != 0 {
			t.ParentID = f.ParentID
		} else {
			t.ParentID = parentID
		}
	}
}

// handlePrecheck 批量预检：逐个 fileId 调 traffic/check（**绝不批量**，批量会串数据）。
//
// 单独一项失败不中断整批：该项 isBlocked 为 null 并带上 error，汇总里计入 unknownCount。
//
// 两种模式：
//   - files 数组（现有用法）：把选中的条目逐项预检，上限 200。
//   - precheckAll:true：按 parentId 列出整个目录（文件+文件夹），只预检 [offset, offset+limit) 这一段。
//     返回 page.scanned = 目录总条目数，summary 的计数**只统计本页**，前端自己累加。
func (s *Server) handlePrecheck(w http.ResponseWriter, r *http.Request) {
	var req precheckReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	var targets []precheckTarget
	var page *precheckPage
	total := 0

	if req.PrecheckAll {
		parentID := req.ParentID.or(0)
		all, err := s.cl.ListAll(ctx, parentID, 100)
		if err != nil {
			writeCloudErr(w, err)
			return
		}
		total = len(all)
		limit := req.Limit
		if limit <= 0 {
			limit = maxPrecheckItems
		}
		if limit > maxPrecheckItems {
			limit = maxPrecheckItems
		}
		offset := req.Offset
		if offset < 0 {
			offset = 0
		}
		if offset > total {
			offset = total
		}
		end := offset + limit
		if end > total {
			end = total
		}
		for _, f := range all[offset:end] {
			pid := f.ParentID
			if pid == 0 {
				pid = parentID
			}
			targets = append(targets, precheckTarget{
				FileID: f.FileID, Name: f.Name, Size: f.Size,
				Etag: f.Etag, S3KeyFlag: f.S3KeyFlag, ParentID: pid,
			})
		}
		page = &precheckPage{Offset: offset, Limit: limit, HasMore: end < total, Scanned: total}
	} else {
		parentID := req.ParentID.or(0)
		ids := req.wantedIDs()
		if len(ids) == 0 {
			writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "没有选中任何文件", "先勾选要预检的文件或文件夹")
			return
		}
		if len(ids) > maxPrecheckItems {
			writeErr(w, http.StatusConflict, "TOO_MANY_TO_CHECK",
				"一次最多预检 200 项，请分批", "预检每项之间要隔 200ms，选太多会等很久")
			return
		}
		nameByID := map[int64]string{}
		sizeByID := map[int64]int64{}
		for _, f := range req.Files {
			if f.FileID != 0 {
				nameByID[f.FileID] = f.Name
				sizeByID[f.FileID] = f.Size
			}
		}
		for _, id := range ids {
			targets = append(targets, precheckTarget{
				FileID: id, Name: nameByID[id], Size: sizeByID[id], ParentID: parentID,
			})
		}
		// 前端带回来的条目可能没有 etag/s3KeyFlag（列表是分页加载的）。
		// 缺就按 parentId 列**一次**目录补齐——不能每个 fileId 都列一遍。
		if needBackfill(targets) {
			if all, err := s.cl.ListAll(ctx, parentID, 100); err == nil {
				byID := make(map[int64]cloud.File, len(all))
				for _, f := range all {
					byID[f.FileID] = f
				}
				for i := range targets {
					f, ok := byID[targets[i].FileID]
					if !ok {
						continue
					}
					backfillTarget(&targets[i], f, parentID)
				}
			} else {
				s.opt.Logf("预检补齐 etag 时列目录失败（不影响预检本身）：%v", err)
			}
		}
		total = len(targets)
	}

	out := precheckResp{Available: true, Items: make([]precheckItem, 0, len(targets)), Page: page}
	var firstOK *cloud.TrafficCheck
	anyOK := false

	for _, tg := range targets {
		item := precheckItem{
			FileID: tg.FileID, Name: tg.Name, Size: tg.Size,
			Etag: tg.Etag, S3KeyFlag: tg.S3KeyFlag, ParentID: tg.ParentID,
		}
		chk, err := s.cl.CheckTraffic(ctx, []int64{tg.FileID})
		if err != nil {
			item.Error = humanizeScanError(err)
			item.IsBlocked = nil
			out.Summary.UnknownCount++
			out.Items = append(out.Items, item)
			continue
		}
		anyOK = true
		if firstOK == nil {
			v := chk
			firstOK = &v
		}
		blocked := chk.IsBlocked
		item.IsBlocked = &blocked
		item.NeedPay = chk.NeedPay
		// 只有"在闲时 + 没被拦"才算免费；非闲时时 free 一律 false。
		item.Free = chk.IsIdleFreeTime && !chk.IsBlocked
		if item.Size <= 0 && chk.ClientFileSize > 0 {
			item.Size = chk.ClientFileSize
		}
		out.Summary.NeedPayTotal += chk.NeedPay
		if item.Free {
			out.Summary.FreeCount++
		}
		if chk.IsBlocked {
			out.Summary.BlockedCount++
		}
		out.Items = append(out.Items, item)
	}
	// summary.total 是"该目录/该选择集的总条目数"，不是本页长度。
	out.Summary.Total = total

	if !anyOK && len(targets) > 0 {
		// 一个都没查出来：当作查不到，不要冒充"全都被拦"
		out.Available = false
		writeJSON(w, out)
		return
	}
	if firstOK != nil {
		// 余额复用本批第一次成功的那次结果，不再单独打一次探针
		out.IsIdleFreeTime = firstOK.IsIdleFreeTime
		out.Balance = firstOK.Balance
	}
	writeJSON(w, out)
}
