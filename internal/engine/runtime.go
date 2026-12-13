package engine

import (
	"context"
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// Start 启动调度循环。
func (e *Engine) Start() {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.quit = make(chan struct{})
	quit := e.quit
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t := time.NewTicker(tickInterval)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				e.tick()
			}
		}
	}()
}

// Stop 停止调度并等待在途任务退出（在途任务会把断点留下）。
func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	e.started = false
	if e.quit != nil {
		close(e.quit)
	}
	e.mu.Unlock()

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
	}
	_ = e.Save()
}

// SetCanStartNow 覆盖"此刻能否发起新任务"的判定。只给测试用。
func (e *Engine) SetCanStartNow(f func(time.Time) bool) {
	e.mu.Lock()
	e.canStartNow = f
	e.mu.Unlock()
}

// SetShouldAbort 覆盖"在途下载是否必须中断"的判定。只给测试用。
func (e *Engine) SetShouldAbort(f func(time.Time) bool) {
	e.mu.Lock()
	e.shouldAbort = f
	e.mu.Unlock()
}

// SetScanning 扫描期间把 phase 标成 scanning。
func (e *Engine) SetScanning(v bool) {
	e.mu.Lock()
	e.scanning = v
	e.mu.Unlock()
}

// tick 是调度心跳：算速度、落盘、按窗口与并发拉起任务。
func (e *Engine) tick() {
	now := e.clk.Now()
	e.recalcSpeed()
	e.persistIfDirty()

	// 窗口关不关都继续：窗口外只允许"用户授权扣流量"的任务动，
	// 由 pickLocked 按 AllowPaid 过滤（全局 canStartNow 的语义不变）。
	// 清空任务进行中：不再派发任何新任务
	if e.clearing.Load() {
		return
	}
	windowOpen := e.canStartNow(now)

	// 夜间自动取回：到点自己预检、自己把「免费」的文件建任务下载，用户不用守着。
	// autoPickDue 内部已确认当前在闲时窗口内（非闲时筛不出免费，跑了也是白跑）。
	if windowOpen && e.autoPickDue(now) {
		e.startAutoPick()
	}

	conc := e.st.Settings().Concurrency
	for i := 0; i < maxWorkers; i++ {
		e.mu.Lock()
		if e.running >= conc || !e.started {
			e.mu.Unlock()
			return
		}
		t := e.pickLocked(now, windowOpen)
		if t == nil {
			e.mu.Unlock()
			return
		}
		t.Status = store.StatusDownloading
		// Attempts 不在这里 +1：派发不等于真的开始传输，
		// 被冷却挡回/窗口关掉不该计数（真机曾因此空转 5 万次）。
		t.UpdatedAt = now
		t.Error = ""
		t.ErrorCode = ""
		e.running++
		e.dirty = true
		e.mu.Unlock()

		e.wg.Add(1)
		go func(task *store.Task) {
			defer e.wg.Done()
			defer func() {
				e.mu.Lock()
				e.running--
				e.dirty = true
				e.mu.Unlock()
			}()
			e.runTask(task)
		}(t)
	}
}

// pickLocked 挑一个可以开始的任务。
//
// 这里有两道闸，缺一条就会重演"5 万次空转"：
//  1. **冷却**：waiting_window 的任务带 NextRetryAt（5113 等 5 分钟、未登录等 10 分钟、
//     被硬停线打断等 1 分钟）。冷却没到就跳过它看下一个，不能同一个 tick 立刻提升再派发——
//     否则派发→失败→挂起→提升→派发……每秒两次自旋。
//  2. **硬上限**：已经尝试满 20 次的任务直接判失败，不允许在用户不知情时无限重试。
func (e *Engine) pickLocked(now time.Time, windowOpen bool) *store.Task {
	for _, t := range e.tasks {
		if t.Paused {
			continue
		}
		// 窗口外：只有用户显式授权扣流量的任务能跑
		if !windowOpen && !t.AllowPaid {
			continue
		}
		// 冷却中：跳过
		if !t.NextRetryAt.IsZero() && now.Before(t.NextRetryAt) {
			continue
		}
		if t.Status == store.StatusWaitingWindow {
			t.Status = store.StatusWaiting
			t.UpdatedAt = now
		}
		if t.Status != store.StatusWaiting {
			continue
		}
		// 尝试次数硬上限
		if t.Attempts >= maxAttemptsHard {
			t.Status = store.StatusFailed
			t.ErrorCode = "TOO_MANY_ATTEMPTS"
			t.Error = errTooManyAttempts
			t.UpdatedAt = now
			e.dirty = true
			continue
		}
		return t
	}
	return nil
}

func (e *Engine) recalcSpeed() {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	el := now.Sub(e.sampleAt)
	if el < 400*time.Millisecond {
		return
	}
	delta := e.bytesDone - e.sampleBytes
	v := int64(float64(delta) / el.Seconds())
	if v < 0 {
		v = 0
	}
	// 指数平滑，读数不跳。
	e.speed = (e.speed*3 + v) / 4
	e.sampleAt = now
	e.sampleBytes = e.bytesDone
}

func (e *Engine) persistIfDirty() {
	e.mu.Lock()
	need := e.dirty && time.Since(e.lastPersist) > persistEvery
	e.mu.Unlock()
	if !need {
		return
	}
	if err := e.Save(); err != nil {
		e.log("保存任务状态失败：%v", err)
	}
}

// addBytes 记录已下载字节（供速度统计使用）。
func (e *Engine) addBytes(n int64) {
	if n <= 0 {
		return
	}
	e.mu.Lock()
	e.bytesDone += n
	e.mu.Unlock()
}

func (e *Engine) stopped() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.started
}

// waitQuit 返回一个在引擎停止时关闭的通道。
func (e *Engine) waitQuit() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.quit == nil {
		return make(chan struct{})
	}
	return e.quit
}

// ctxWithQuit 生成一个随引擎停止而取消的 context。
func (e *Engine) ctxWithQuit() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	quit := e.quit
	e.mu.Unlock()
	if quit != nil {
		go func() {
			select {
			case <-quit:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}
