package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/disk"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
)

// handleTaskCreate 把选中的文件/目录展开成任务入队。
func (s *Server) handleTaskCreate(w http.ResponseWriter, r *http.Request) {
	var req selectionReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	ids := req.wantedIDs()
	if len(ids) == 0 {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "没有选中任何文件",
			"把列表页拿到的条目放进 files 数组一起提交（123 没有按 id 查详情的接口）")
		return
	}

	cfg := s.st.Settings()

	// 保存位置：请求里带了就以请求为准，并立即落盘（下次创建任务沿用）。
	dest := disk.Normalize(trimmed(req.DestPath))
	if dest == "" {
		dest = cfg.DestPath
	}
	chk := disk.Validate(dest)
	if !chk.OK {
		writeErr(w, http.StatusBadRequest, "BAD_PATH", "保存位置不可用："+chk.Message, "用 /api/fs/list 选一个可写的目录")
		return
	}
	if dest != cfg.DestPath {
		if _, err := s.st.PatchSettings(func(c *store.Settings) { c.DestPath = dest }); err != nil {
			writeErr(w, http.StatusInternalServerError, "INTERNAL", "保存设置失败", err.Error())
			return
		}
		s.setDisk(dest, chk.FreeBytes, chk.TotalBytes)
	}
	if req.PreserveStructure != nil && *req.PreserveStructure != cfg.PreserveStructure {
		if _, err := s.st.PatchSettings(func(c *store.Settings) {
			c.PreserveStructure = *req.PreserveStructure
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "INTERNAL", "保存设置失败", err.Error())
			return
		}
	}

	if s.scan.Running() {
		// 后台正在扫体积：两个 Walk 并行会把 123 的 3 req/s 限流打爆。
		writeErr(w, http.StatusConflict, "BUSY", "正在统计所选文件的体积", "等体积算完再创建任务")
		return
	}

	// includeFolders：不传默认 true（勾了文件夹就该递归），
	// 但显式传 false 必须当真 —— 此时文件夹条目计入 skipped，不能偷偷递归。
	includeFolders := true
	if req.IncludeFolders != nil {
		includeFolders = *req.IncludeFolders
	}

	// 扫描结果复用：指纹一致且没过新鲜度上限，就直接用缓存的文件列表建任务（秒回），
	// 不再走一遍同样量级的递归 —— 否则"算完体积点开始取回"照样会超时。
	//
	// 指纹里的 includeFolders 必须和下面同步 walk 用的是**同一个值**：
	// estimate 时不展开文件夹，扫出来的列表里就没有文件夹内容，
	// 那种结果不能拿来喂"要展开"的建任务（反之亦然）。
	taskFP := selectionFingerprint(ids, includeFolders)
	if cached, ok := s.scan.CachedSelection(taskFP, scanCacheMaxAge); ok {
		res := cloud.WalkResult{Files: cached, FileCount: len(cached), ByCategory: map[string]int64{}}
		for _, f := range cached {
			res.TotalBytes += f.Size
			res.ByCategory[cloud.Classify(f.Name, f.Category)] += f.Size
		}
		s.opt.Logf("建任务复用扫描结果：%d 个文件（指纹 %s）", len(cached), taskFP)
		s.enqueueFromWalk(res, 0, w)
		return
	}

	parentID := req.ParentID.or(0)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()

	s.en.SetScanning(true)
	defer s.en.SetScanning(false)

	roots, missing, err := s.resolveRoots(ctx, ids, req.Files, parentID)
	if err != nil {
		writeCloudErr(w, err)
		return
	}
	if len(roots) == 0 {
		// 契约要求"不可识别条目计入 skipped、不中断整批"，全都不识别时也给 200。
		cfgNow := s.st.Settings()
		free, total, _ := diskFree(cfgNow.DestPath)
		s.setDisk(cfgNow.DestPath, free, total)
		writeJSON(w, map[string]any{
			"created":   0,
			"skipped":   len(missing),
			"needBytes": 0,
			"freeBytes": free,
		})
		return
	}

	// 显式 false 时，文件夹根条目本身要计入 skipped（用户明确说了不展开）。
	folderSkipped := 0
	if !includeFolders {
		for _, r := range roots {
			if r.Type == 1 {
				folderSkipped++
			}
		}
	}

	res, err := s.cl.Walk(ctx, roots, includeFolders, nil)
	if err != nil {
		writeCloudErr(w, err)
		return
	}
	s.enqueueFromWalk(res, len(missing)+folderSkipped, w)
}

// enqueueFromWalk 把扫描结果入队并返回契约要求的四个数字。
func (s *Server) enqueueFromWalk(res cloud.WalkResult, extraSkipped int, w http.ResponseWriter) {
	items := make([]engine.NewTask, 0, len(res.Files))
	for _, f := range res.Files {
		items = append(items, engine.NewTask{
			FileID:    f.FileID,
			ParentID:  f.ParentID,
			Name:      f.Name,
			Size:      f.Size,
			Etag:      f.Etag,
			S3KeyFlag: f.S3KeyFlag,
			Type:      f.Type,
			RelPath:   f.RelPath,
		})
	}
	created, skipped, needBytes := s.en.Enqueue(items)
	skipped += extraSkipped

	cfg := s.st.Settings()
	free, total, _ := diskFree(cfg.DestPath)
	s.setDisk(cfg.DestPath, free, total)

	if created > 0 && needBytes > free {
		writeErr(w, http.StatusConflict, "DISK_FULL",
			fmt.Sprintf("空间不够：需要 %s，可用 %s", disk.FormatBytes(needBytes), disk.FormatBytes(free)),
			"换一个空间更大的保存位置，或先清理一些文件")
		return
	}
	writeJSON(w, map[string]any{
		"created":   created,
		"skipped":   skipped,
		"needBytes": needBytes,
		"freeBytes": free,
	})
}

// handleTaskList 任务列表 + 汇总。
func (s *Server) handleTaskList(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	views, sum := s.en.List(status)
	writeJSON(w, map[string]any{
		"items": views,
		"summary": map[string]int{
			"waiting":     sum.Waiting,
			"downloading": sum.Downloading,
			"done":        sum.Done,
			"failed":      sum.Failed,
		},
	})
}

func (s *Server) taskAction(w http.ResponseWriter, r *http.Request, fn func(string) bool, action string) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "缺少任务 id", "")
		return
	}
	if !fn(id) {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "没有这个任务，或者它当前状态下不能"+action, "刷新列表再看")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleTaskPause(w http.ResponseWriter, r *http.Request) {
	s.taskAction(w, r, s.en.Pause, "暂停")
}

func (s *Server) handleTaskResume(w http.ResponseWriter, r *http.Request) {
	s.taskAction(w, r, s.en.Resume, "恢复")
}

// handleTaskRetry 重试一个任务。可选 body：{"allowPaid": true}
//
// allowPaid 是**用户对这一个任务的显式授权**：允许扣 123 自用下载流量，
// 即使不在闲时也下。没有 body（或 allowPaid 不为 true）时保持原行为。
// handleClearAll 清空所有任务。
//
// 语义：先停在途传输 → 删未完成任务的断点 → **已完成任务的最终文件一律保留** → 清列表。
// 用户点的是"清空任务列表"，不是"删我的文件"。
func (s *Server) handleClearAll(w http.ResponseWriter, r *http.Request) {
	res := s.en.ClearAll()
	writeJSON(w, res)
}

func (s *Server) handleTaskRetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "缺少任务 id", "")
		return
	}
	allowPaid := false
	// body 是可选的：空 body 不算错误
	var req struct {
		AllowPaid *bool `json:"allowPaid"`
	}
	if err := decodeJSON(r, &req); err == nil {
		if req.AllowPaid != nil {
			allowPaid = *req.AllowPaid
		}
	}
	if !s.en.Retry(id, allowPaid) {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "没有这个任务，或者它当前状态下不能重试", "刷新列表再看")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleTaskSkip(w http.ResponseWriter, r *http.Request) {
	s.taskAction(w, r, s.en.Skip, "跳过")
}

func (s *Server) handleClearDone(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]int{"removed": s.en.ClearDone()})
}
