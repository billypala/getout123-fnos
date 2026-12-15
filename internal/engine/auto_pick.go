package engine

// 「夜间自动取回」：闲时窗口开启时自动预检指定目录，把「本人首传」（免费）的文件
// 自动建任务下载；非免费的一律不碰 —— 不建任务、不扣用户流量。
//
// 为什么必须放在闲时窗口内做：123 的 traffic/check 在**非闲时**时 isBlocked 恒为 true，
// 它只回答"现在能不能免费下"。只有窗口内才能筛出真正的"本人首传"文件。

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// 自动取回的状态机取值。
const (
	AutoPickStateIdle    = "idle"
	AutoPickStateRunning = "running"
	AutoPickStateDone    = "done"
)

// hasTask 判断队列里是否已经有这个 fileId 的任务（**任何状态都算**）。
// 与 existingLocked 的区别：那个是"同文件还在跑就不要重复入队"，
// 这个是"队列里有过就不再建"——自动取回每天跑，不能给同一个文件反复建任务。
func (e *Engine) hasTask(fileID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.tasks {
		if t.FileID == fileID {
			return true
		}
	}
	return false
}

// autoPickMaxPages 列目录时最多翻多少页（防止超大目录把内存吃满）。
const autoPickMaxPages = 20

// AutoPickSummary 是一次自动取回的结果。
type AutoPickSummary struct {
	Total           int    `json:"total"`
	FreeCount       int    `json:"freeCount"`
	BlockedCount    int    `json:"blockedCount"`
	UnknownCount    int    `json:"unknownCount"`
	TasksCreated    int    `json:"tasksCreated"`
	SkippedExisting int    `json:"skippedExisting"` // 队列里已有同 fileId 的任务，未重复建
	Bytes           int64  `json:"bytes"`
	StartedAt       string `json:"startedAt"`
	FinishedAt      string `json:"finishedAt"`
	Error           string `json:"error"`
}

// AutoPickEnabled 返回（开关, 目标目录 parentId, 是否每天重复）。
func (e *Engine) AutoPickEnabled() (bool, string, bool) {
	cfg := e.st.Settings()
	return cfg.AutoPick, cfg.AutoPickParent, cfg.AutoPickRepeat
}

// SetAutoPick 设置自动取回。关闭时清掉状态，下次开启会重新走一轮。
func (e *Engine) SetAutoPick(enabled bool, parent string, repeat bool) {
	if parent == "" {
		parent = "0"
	}
	_, _ = e.st.PatchSettings(func(s *store.Settings) {
		s.AutoPick = enabled
		s.AutoPickParent = parent
		s.AutoPickRepeat = repeat
		if !enabled {
			s.AutoPickState = AutoPickStateIdle
			s.AutoPickResult = ""
			s.AutoPickLast = ""
		}
	})
}

// autoPickDue 判断此刻是否该执行一次自动取回。
func (e *Engine) autoPickDue(now time.Time) bool {
	cfg := e.st.Settings()
	if !cfg.AutoPick {
		return false
	}
	if cfg.AutoPickState == AutoPickStateRunning {
		return false
	}
	// 必须在闲时窗口内：窗口外筛不出"免费"，跑了也是白跑。
	if !e.canStartNow(now) {
		return false
	}
	if cfg.AutoPickRepeat {
		// 每天一次：今天已经跑过就等明天。
		if last := cfg.AutoPickLast; last != "" {
			if t, err := time.Parse(time.RFC3339, last); err == nil {
				y1, m1, d1 := now.Date()
				y2, m2, d2 := t.Date()
				if y1 == y2 && m1 == m2 && d1 == d2 {
					return false
				}
			}
		}
		return true
	}
	return cfg.AutoPickState != AutoPickStateDone
}

// startAutoPick 起一个后台协程执行自动取回，同一时刻只允许一个。
func (e *Engine) startAutoPick() {
	e.mu.Lock()
	if e.autoPickRunning {
		e.mu.Unlock()
		return
	}
	e.autoPickRunning = true
	e.mu.Unlock()

	_, _ = e.st.PatchSettings(func(s *store.Settings) { s.AutoPickState = AutoPickStateRunning })

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			e.autoPickRunning = false
			e.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		e.RunAutoPick(ctx)
	}()
}

// RunAutoPick 执行一次自动取回：预检目录里的全部条目，把「本人首传」（免费）的
// 自动建任务下载。单项预检失败不影响其余条目。
func (e *Engine) RunAutoPick(ctx context.Context) AutoPickSummary {
	sum := AutoPickSummary{StartedAt: time.Now().Format(time.RFC3339)}

	cfg := e.st.Settings()
	parent := int64(0)
	if v, err := strconv.ParseInt(cfg.AutoPickParent, 10, 64); err == nil && v > 0 {
		parent = v
	}

	files, err := e.cl.ListAll(ctx, parent, autoPickMaxPages)
	if err != nil {
		sum.Error = "读取云盘目录失败：" + err.Error()
		sum.FinishedAt = time.Now().Format(time.RFC3339)
		e.saveAutoPickResult(sum)
		return sum
	}
	sum.Total = len(files)

	var tasks []NewTask
	for _, f := range files {
		tc, terr := e.cl.CheckTraffic(ctx, []int64{f.FileID})
		if terr != nil {
			sum.UnknownCount++
			continue
		}
		if tc.IsIdleFreeTime && !tc.IsBlocked {
			sum.FreeCount++
			sum.Bytes += tc.ClientFileSize
			// 队列里已经有这个 fileId（任何状态，含 failed/skipped）就不再重复建。
			// 自动取回每天跑一次，上一轮失败的任务还在队列里，再建一条就会变成
			// 「同一个文件两条任务」——用户看得见但没有任何意义，还占着并发。
			// 想重下失败的，去任务页点那条任务的「重试」。
			if e.hasTask(f.FileID) {
				sum.SkippedExisting++
				continue
			}
			tasks = append(tasks, NewTask{
				FileID: f.FileID, ParentID: f.ParentID, Name: f.Name, Size: f.Size,
				Etag: f.Etag, S3KeyFlag: f.S3KeyFlag, Type: f.Type, RelPath: f.Name,
			})
		} else {
			sum.BlockedCount++
		}
	}

	if len(tasks) > 0 {
		created, _, _ := e.Enqueue(tasks)
		sum.TasksCreated = created
	}

	sum.FinishedAt = time.Now().Format(time.RFC3339)
	e.saveAutoPickResult(sum)
	e.log("自动取回：目录 %d 共 %d 项，免费 %d 项，需扣流量 %d 项，未知 %d 项，已建任务 %d 个（%d 字节）",
		parent, sum.Total, sum.FreeCount, sum.BlockedCount, sum.UnknownCount, sum.TasksCreated, sum.Bytes)
	return sum
}

func (e *Engine) saveAutoPickResult(sum AutoPickSummary) {
	b, _ := json.Marshal(sum)
	_, _ = e.st.PatchSettings(func(s *store.Settings) {
		s.AutoPickState = AutoPickStateDone
		s.AutoPickResult = string(b)
		s.AutoPickLast = time.Now().Format(time.RFC3339)
	})
}

// AutoPickStatus 给界面看：开关、目标目录、当前状态与上次结果。
func (e *Engine) AutoPickStatus() map[string]any {
	cfg := e.st.Settings()
	out := map[string]any{
		"enabled": cfg.AutoPick,
		"parent":  cfg.AutoPickParent,
		"repeat":  cfg.AutoPickRepeat,
		"state":   cfg.AutoPickState,
		"last":    cfg.AutoPickLast,
	}
	if cfg.AutoPickResult != "" {
		var sum AutoPickSummary
		if json.Unmarshal([]byte(cfg.AutoPickResult), &sum) == nil {
			out["result"] = sum
		}
	}
	return out
}
