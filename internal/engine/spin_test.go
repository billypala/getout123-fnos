package engine

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
)

// 真机事故的回归：任务因 5113/未登录挂起后，调度器每个 tick 都把它提升回 waiting
// 并立刻派发，派发又立刻失败——每秒两次空转，一条任务刷到 5 万次。
// 冷却 + pickLocked 的检查就是堵这个洞。
func TestWaitingWindowRespectsCooldown(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	// 造两条任务：一条在冷却中，一条已就绪
	parked := mkTask(dir, "冷却中.bin", 10)
	parked.ID = "t_parked"
	parked.Status = store.StatusWaitingWindow
	parked.NextRetryAt = en.clk.Now().Add(300 * time.Second)
	parked.Attempts = 3

	ready := mkTask(dir, "可下载.bin", 10)
	ready.ID = "t_ready"
	ready.Status = store.StatusWaiting

	en.mu.Lock()
	en.tasks = []*store.Task{parked, ready}
	en.byID = map[string]*store.Task{parked.ID: parked, ready.ID: ready}
	en.mu.Unlock()

	// 连续 100 次 tick：冷却中的任务一次都不能被选中
	for i := 0; i < 100; i++ {
		en.mu.Lock()
		got := en.pickLocked(en.clk.Now(), true)
		en.mu.Unlock()
		if got != nil && got.ID == parked.ID {
			t.Fatalf("第 %d 次 tick 选中了冷却中的任务（NextRetryAt 还没到）", i+1)
		}
	}

	// 冷却中的任务：状态与尝试次数都不能变
	if parked.Status != store.StatusWaitingWindow {
		t.Fatalf("冷却中的任务状态应保持 waiting_window，实际 %s", parked.Status)
	}
	if parked.Attempts != 3 {
		t.Fatalf("冷却中的任务 Attempts 不该增长，实际 %d", parked.Attempts)
	}

	// 冷却到期后应该能被选中
	en.mu.Lock()
	parked.NextRetryAt = en.clk.Now().Add(-time.Second)
	got := en.pickLocked(en.clk.Now(), true)
	en.mu.Unlock()
	if got == nil || got.ID != parked.ID {
		t.Fatal("冷却到期后应该被选中")
	}
}

// 尝试次数到硬上限就判失败，不再派发，也不允许无限重试。
func TestAttemptsCapMarksFailed(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	over := mkTask(dir, "到顶.bin", 10)
	over.ID = "t_over"
	over.Status = store.StatusWaiting
	over.Attempts = maxAttemptsHard // 20

	en.mu.Lock()
	en.tasks = []*store.Task{over}
	en.byID = map[string]*store.Task{over.ID: over}
	en.mu.Unlock()

	en.mu.Lock()
	got := en.pickLocked(en.clk.Now(), true)
	en.mu.Unlock()

	if got != nil {
		t.Fatalf("尝试到顶的任务不该再被派发，实际返回了 %s", got.ID)
	}
	if over.Status != store.StatusFailed {
		t.Fatalf("尝试到顶应标记 failed，实际 %s", over.Status)
	}
	if over.ErrorCode != "TOO_MANY_ATTEMPTS" {
		t.Fatalf("错误码不对：%s", over.ErrorCode)
	}
	if over.Error == "" || over.Error != errTooManyAttempts {
		t.Fatalf("错误文案不对：%q", over.Error)
	}

	// 再 tick 一次也不该复活它
	en.mu.Lock()
	got = en.pickLocked(en.clk.Now(), true)
	en.mu.Unlock()
	if got != nil {
		t.Fatal("判失败后不该再被派发")
	}
}

// 派发 ≠ 传输：被窗口判定挡住时（还没走到 transfer）Attempts 不能增长。
func TestAttemptsOnlyOnRealTransfer(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	// 不让它真正开始（模拟窗口关闭），runTask 应该在 transfer 之前就挂起
	en.SetCanStartNow(func(time.Time) bool { return false })

	task := mkTask(dir, "不该计数.bin", 10)
	task.ID = "t_nowindow"
	task.Status = store.StatusWaiting
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.started = true
	en.mu.Unlock()

	en.runTask(task)

	if task.Attempts != 0 {
		t.Fatalf("没真正传输就不该计 Attempts，实际 %d", task.Attempts)
	}
	if task.Status != store.StatusWaitingWindow {
		t.Fatalf("窗口外应挂起成 waiting_window，实际 %s", task.Status)
	}
	if task.NextRetryAt.IsZero() {
		t.Fatal("挂起时必须设冷却，否则会立刻被重新派发（自旋）")
	}
}

// 5113 / 未登录 挂起时也必须带冷却，否则同一 tick 就会被提升回去。
func TestParkSetsCooldownPerReason(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	cases := []struct {
		name     string
		code     string
		cooldown time.Duration
		minSec   float64
	}{
		{"流量不足", string(cloud.KindTraffic5113), cooldownTraffic5113, 299},
		{"未登录", string(cloud.KindNoLogin), cooldownNoLogin, 599},
		{"窗口中断", "", cooldownWindowAbort, 59},
	}
	for _, c := range cases {
		task := mkTask(dir, "冷却.bin", 10)
		task.ID = "t_" + c.code
		task.Status = store.StatusWaiting
		before := time.Now()
		en.parkTask(task, c.code, "x", c.cooldown)
		if task.Status != store.StatusWaitingWindow {
			t.Fatalf("%s：状态应为 waiting_window，实际 %s", c.name, task.Status)
		}
		if task.NextRetryAt.IsZero() {
			t.Fatalf("%s：必须设冷却", c.name)
		}
		got := task.NextRetryAt.Sub(before).Seconds()
		if got < c.minSec {
			t.Fatalf("%s：冷却应约 %v 秒，实际 %.0f 秒", c.name, c.cooldown, got)
		}
	}
}

// 用户手动重试/恢复时冷却要作废，否则点了没反应。
func TestRetryClearsCooldown(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	task := mkTask(dir, "手动重试.bin", 10)
	task.ID = "t_manual"
	task.Status = store.StatusWaitingWindow
	task.NextRetryAt = en.clk.Now().Add(600 * time.Second)
	task.Attempts = 5
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.mu.Unlock()

	if !en.Retry(task.ID, false) {
		t.Fatal("Retry 应该成功")
	}
	if !task.NextRetryAt.IsZero() {
		t.Fatal("手动重试后冷却应清空")
	}
	if task.Attempts != 0 {
		t.Fatalf("手动重试后尝试次数应归零，实际 %d", task.Attempts)
	}
	if task.Status != store.StatusWaiting {
		t.Fatalf("手动重试后应回到 waiting，实际 %s", task.Status)
	}
}

// 在免费时段**内**收到 5113：不是"等闲时"，而是这个文件不在免费范围。
// 必须立刻判失败并终止重试——等到下个 02:00 结果完全一样，只会无限循环。
// 这正对应真机"挂机一夜 456 个任务 0 完成"的真相。
func TestTraffic5113InsideWindowMarksNotEligible(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/download_info", func(w http.ResponseWriter, r *http.Request) {
		writeMockJSON(w, map[string]any{"code": 5113, "message": "自用下载流量不足"})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()

	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })
	en.cl.SetToken("test-token")
	en.cl.SetYunBase(mock.URL)
	// 窗口内：canStartNow 恒为 true
	en.SetCanStartNow(func(time.Time) bool { return true })
	en.SetShouldAbort(func(time.Time) bool { return false })

	task := mkTask(dir, "非首传.bin", 16)
	task.ID = "t_noteligible"
	task.Status = store.StatusWaiting
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.started = true
	en.mu.Unlock()

	en.tick()
	// 等这次派发结束
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		en.mu.Lock()
		running := en.running
		en.mu.Unlock()
		if running == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	en.mu.Lock()
	status, code, msg, attempts := task.Status, task.ErrorCode, task.Error, task.Attempts
	en.mu.Unlock()

	if status != store.StatusFailed {
		t.Fatalf("窗口内的 5113 必须直接判失败（不能挂起等窗口），实际 %s", status)
	}
	if code != string(cloud.KindNotEligible) {
		t.Fatalf("错误码应为 NOT_ELIGIBLE，实际 %q", code)
	}
	if msg != errNotEligible {
		t.Fatalf("错误文案应解释「为什么等也没用」，实际 %q", msg)
	}
	if attempts != 0 {
		t.Fatalf("环境判定不该消耗 Attempts，实际 %d", attempts)
	}
	// 核心断言：之后再怎么 tick 都不会被重新选中（不会去等下一个窗口）
	dispatched := 0
	for i := 0; i < 100; i++ {
		en.mu.Lock()
		if got := en.pickLocked(en.clk.Now(), true); got != nil && got.ID == task.ID {
			dispatched++
		}
		en.mu.Unlock()
	}
	if dispatched != 0 {
		t.Fatalf("判失败后 100 次 tick 都不该再选中它，实际选中 %d 次——说明还在等窗口", dispatched)
	}
}

// 免费时段**外**收到 5113：仍是"等闲时"，挂起 + 300 秒冷却（原行为不能改坏）。
func TestTraffic5113OutsideWindowStillWaits(t *testing.T) {
	var open atomic.Bool
	open.Store(true) // 请求发起时窗口还开着
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/download_info", func(w http.ResponseWriter, r *http.Request) {
		// 模拟真实竞态：请求在 08:59:5x 发出，处理时已过 09:00
		open.Store(false)
		writeMockJSON(w, map[string]any{"code": 5113, "message": "自用下载流量不足"})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()

	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })
	en.cl.SetToken("test-token")
	en.cl.SetYunBase(mock.URL)
	en.SetCanStartNow(func(time.Time) bool { return open.Load() })
	en.SetShouldAbort(func(time.Time) bool { return false })

	task := mkTask(dir, "窗口外.bin", 16)
	task.ID = "t_outside"
	task.Status = store.StatusWaiting
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.started = true
	en.mu.Unlock()

	en.tick()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		en.mu.Lock()
		running := en.running
		en.mu.Unlock()
		if running == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	en.mu.Lock()
	status, code, next, attempts := task.Status, task.ErrorCode, task.NextRetryAt, task.Attempts
	en.mu.Unlock()

	if status != store.StatusWaitingWindow {
		t.Fatalf("窗口外的 5113 应该挂起等闲时，实际 %s", status)
	}
	if code != string(cloud.KindTraffic5113) {
		t.Fatalf("窗口外应保留 TRAFFIC_5113，实际 %q", code)
	}
	if attempts != 0 {
		t.Fatalf("环境判定不该消耗 Attempts，实际 %d", attempts)
	}
	if next.IsZero() || time.Until(next) < 250*time.Second {
		t.Fatalf("应带约 300 秒冷却，实际 %v", next)
	}
}

// 冷却必须挡住重派发：4 个 tick 内只真正发起 1 次请求（不靠"次数涨得慢"）。
func TestTraffic5113DoesNotSpin(t *testing.T) {
	var calls int64
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/download_info", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		writeMockJSON(w, map[string]any{"code": 5113, "message": "自用下载流量不足"})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()

	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })
	en.cl.SetToken("test-token")
	en.cl.SetYunBase(mock.URL)
	en.SetCanStartNow(func(time.Time) bool { return true })
	en.SetShouldAbort(func(time.Time) bool { return false })

	task := mkTask(dir, "不空转.bin", 16)
	task.ID = "t_nospin"
	task.Status = store.StatusWaiting
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.mu.Unlock()

	en.Start()
	defer en.Stop()
	time.Sleep(2 * time.Second) // 调度心跳 500ms，够 tick 4 次

	if got := atomic.LoadInt64(&calls); got != 1 {
		t.Fatalf("只该发起 1 次请求（判失败后不再派发），实际 %d 次——这就是自旋", got)
	}
	en.mu.Lock()
	status, attempts := task.Status, task.Attempts
	en.mu.Unlock()
	if status != store.StatusFailed {
		t.Fatalf("窗口内的 5113 应判失败，实际 %s", status)
	}
	if attempts != 0 {
		t.Fatalf("环境判定不该消耗 Attempts，实际 %d", attempts)
	}
}
