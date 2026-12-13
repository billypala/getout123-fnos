package engine

import (
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// Pause 暂停一个任务。契约里 status 没有 paused，所以用内部字段标记，状态仍显示 waiting。
func (e *Engine) Pause(id string) bool {
	return e.mutate(id, func(t *store.Task) bool {
		if t.Status == store.StatusDone || t.Status == store.StatusSkipped {
			return false
		}
		t.Paused = true
		if t.Status == store.StatusWaiting || t.Status == store.StatusWaitingWindow {
			t.Status = store.StatusWaiting
		}
		return true
	})
}

// Resume 恢复一个任务。
func (e *Engine) Resume(id string) bool {
	return e.mutate(id, func(t *store.Task) bool {
		t.Paused = false
		t.NextRetryAt = time.Time{} // 用户点了恢复，冷却作废，立刻生效
		if t.Status == store.StatusFailed {
			t.Status = store.StatusWaiting
			t.Error = ""
			t.Attempts = 0
		}
		return true
	})
}

// Retry 重试失败任务（重置尝试次数）。
// Retry 手动重试。allowPaid 为 true 表示用户显式授权这个任务扣流量下载。
// 注意：allowPaid 只能由用户操作设置，任何自动路径都不许传 true。
func (e *Engine) Retry(id string, allowPaid bool) bool {
	ok := e.mutate(id, func(t *store.Task) bool {
		t.Paused = false
		t.Attempts = 0
		t.Error = ""
		t.ErrorCode = ""
		t.NextRetryAt = time.Time{} // 手动重试要立刻生效
		t.Status = store.StatusWaiting
		if allowPaid {
			t.AllowPaid = true
		}
		return true
	})
	if ok && allowPaid {
		e.log("任务 %s 已由用户授权扣流量下载（allowPaid=true），不再受闲时窗口限制", id)
	}
	return ok
}

// windowAllowsTask 判断这个任务此刻能不能继续。
// AllowPaid 的任务不受闲时窗口限制——用户已经明确授权扣流量。
// **不要**把它和全局的 canStartNow 混在一起：全局判定决定"引擎整体能不能发起任务"，
// 这里决定"这一个任务能不能动"。
func (e *Engine) windowAllowsTask(t *store.Task) bool {
	if t != nil && t.AllowPaid {
		return true
	}
	return e.canStartNow(e.clk.Now())
}

// Skip 跳过任务。
func (e *Engine) Skip(id string) bool {
	return e.mutate(id, func(t *store.Task) bool {
		t.Paused = false
		t.Status = store.StatusSkipped
		return true
	})
}

func (e *Engine) mutate(id string, fn func(*store.Task) bool) bool {
	e.mu.Lock()
	t, ok := e.byID[id]
	if !ok {
		e.mu.Unlock()
		return false
	}
	changed := fn(t)
	if changed {
		t.UpdatedAt = time.Now()
		e.dirty = true
	}
	e.mu.Unlock()
	if changed {
		_ = e.Save()
	}
	return changed
}
