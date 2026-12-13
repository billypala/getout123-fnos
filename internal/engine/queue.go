package engine

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/disk"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/internal/window"
)

// Enqueue 把扫描结果加入队列。重复（同 fileId）计入 skipped，并留一条去重日志。
func (e *Engine) Enqueue(items []NewTask) (created, skipped int, needBytes int64) {
	cfg := e.st.Settings()
	now := time.Now()
	// 日志攒到解锁后再打，不在锁里做 IO。
	type dupLog struct {
		fileID  int64
		kept    string
		dropped string
	}
	var dups []dupLog

	e.mu.Lock()
	for _, it := range items {
		rel := it.RelPath
		if !cfg.PreserveStructure {
			rel = filepath.Base(strings.ReplaceAll(rel, "/", string(filepath.Separator)))
		}
		rel = sanitizeRel(rel)
		if rel == "" {
			rel = disk.SanitizeName(it.Name)
		}
		// Linux 文件名上限 255 字节：入队时就截断，保证任务里显示的路径 == 真实落盘路径。
		rel = shortenRelPath(rel, it.FileID)
		abs, ok := disk.SafeJoin(cfg.DestPath, rel)
		if !ok {
			skipped++
			continue
		}
		if exist := e.existingLocked(it.FileID); exist != nil {
			skipped++
			dups = append(dups, dupLog{fileID: it.FileID, kept: exist.AbsPath, dropped: abs})
			continue
		}
		e.seq++
		t := &store.Task{
			ID:        fmt.Sprintf("t_%04d", e.seq),
			FileID:    it.FileID,
			ParentID:  it.ParentID,
			Name:      it.Name,
			Size:      it.Size,
			Etag:      it.Etag,
			S3KeyFlag: it.S3KeyFlag,
			Type:      it.Type,
			AbsPath:   abs,
			Status:    store.StatusWaiting,
			CreatedAt: now,
			UpdatedAt: now,
		}
		e.tasks = append(e.tasks, t)
		e.byID[t.ID] = t
		created++
		needBytes += it.Size
	}
	e.dirty = true
	e.mu.Unlock()

	for _, d := range dups {
		e.log("去重：fileId=%d 已在队列中，保留 %q，丢弃 %q", d.fileID, d.kept, d.dropped)
	}
	if created > 0 {
		_ = e.Save()
	}
	return created, skipped, needBytes
}

// existingLocked 返回队列里已存在的同 fileId 任务（没有则 nil）。
// **按 fileId 判断，不看路径**：123 的 fileId 全局唯一，同一个 fileId 就是同一个文件。
// 如果只按 (fileId, path) 判断，父子重复声明会建出两条指向同一文件的任务
// （保留目录结构时路径不同、扁平化时路径相同），并发 worker 抢写同一个目标文件会写坏数据。
func (e *Engine) existingLocked(fileID int64) *store.Task {
	for _, t := range e.tasks {
		if t.FileID != fileID {
			continue
		}
		switch t.Status {
		case store.StatusFailed, store.StatusSkipped:
			continue // 失败/跳过的允许重新入队
		}
		return t
	}
	return nil
}

// List 按状态过滤返回任务，status 为空或 all 返回全部。
func (e *Engine) List(status string) ([]TaskView, Summary) {
	e.mu.Lock()
	defer e.mu.Unlock()
	views := make([]TaskView, 0, len(e.tasks))
	var sum Summary
	for _, t := range e.tasks {
		switch t.Status {
		case store.StatusWaiting, store.StatusWaitingWindow:
			sum.Waiting++
		case store.StatusDownloading, store.StatusVerifying:
			sum.Downloading++
		case store.StatusDone:
			sum.Done++
		case store.StatusFailed:
			sum.Failed++
		}
		if status != "" && status != "all" && string(t.Status) != status {
			continue
		}
		views = append(views, TaskView{
			ID:        t.ID,
			FileID:    t.FileID,
			Name:      t.Name,
			Size:      t.Size,
			DoneBytes: t.DoneBytes,
			Status:    t.Status,
			Attempts:  t.Attempts,
			Error:     t.Error,
			Path:      t.AbsPath,
			AllowPaid: t.AllowPaid,
			UpdatedAt: rfc3339(t.UpdatedAt),
		})
	}
	return views, sum
}

// Stat 队列统计，纯内存。
func (e *Engine) Stat() QueueStat {
	e.mu.Lock()
	defer e.mu.Unlock()
	q := QueueStat{SpeedBps: e.speed}
	for _, t := range e.tasks {
		q.TotalBytes += t.Size
		q.DoneBytes += t.DoneBytes
		switch t.Status {
		case store.StatusWaiting, store.StatusWaitingWindow:
			q.Waiting++
		case store.StatusDownloading, store.StatusVerifying:
			q.Downloading++
		case store.StatusDone:
			q.Done++
		case store.StatusFailed:
			q.Failed++
		}
	}
	return q
}

// Phase 当前阶段，取值见 CONTRACT.md。
func (e *Engine) Phase() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.scanning {
		return "scanning"
	}
	if e.running > 0 {
		return "downloading"
	}
	pending := false
	for _, t := range e.tasks {
		if t.Status == store.StatusWaiting || t.Status == store.StatusWaitingWindow {
			pending = true
			break
		}
	}
	if !pending {
		return "idle"
	}
	if window.CanStartNew(e.clk.Now()) {
		return "downloading"
	}
	return "waiting_window"
}

// ClearDone 清掉已完成/已跳过的任务，返回清理条数。
func (e *Engine) ClearDone() int {
	e.mu.Lock()
	kept := e.tasks[:0]
	removed := 0
	for _, t := range e.tasks {
		if t.Status == store.StatusDone || t.Status == store.StatusSkipped {
			delete(e.byID, t.ID)
			removed++
			continue
		}
		kept = append(kept, t)
	}
	e.tasks = kept
	if removed > 0 {
		e.dirty = true
	}
	e.mu.Unlock()
	if removed > 0 {
		_ = e.Save()
	}
	return removed
}

// Save 立即落盘。
func (e *Engine) Save() error {
	e.mu.Lock()
	cp := make([]store.Task, len(e.tasks))
	for i, t := range e.tasks {
		cp[i] = *t
	}
	seq := e.seq
	e.dirty = false
	e.lastPersist = time.Now()
	e.mu.Unlock()
	return e.st.SaveState(store.State{Seq: seq, Tasks: cp})
}

// sanitizeRel 逐段清洗相对路径。
func sanitizeRel(rel string) string {
	rel = strings.ReplaceAll(rel, "\\", "/")
	parts := strings.Split(rel, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		out = append(out, disk.SanitizeName(p))
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "/")
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.In(window.Beijing).Format(time.RFC3339)
}
