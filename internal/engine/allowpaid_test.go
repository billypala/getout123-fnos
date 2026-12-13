package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
)

// AllowPaid 的任务在窗口外也能被选中；普通任务在窗口外仍然不许动。
// 这条同时守住"不能把全局 canStartNow 改松"。
func TestAllowPaidTaskSkipsWindow(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	paid := mkTask(dir, "授权扣流量.bin", 10)
	paid.ID = "t_paid"
	paid.Status = store.StatusWaiting
	paid.AllowPaid = true

	normal := mkTask(dir, "普通任务.bin", 10)
	normal.ID = "t_normal"
	normal.Status = store.StatusWaiting

	en.mu.Lock()
	en.tasks = []*store.Task{normal, paid}
	en.byID = map[string]*store.Task{normal.ID: normal, paid.ID: paid}
	en.mu.Unlock()

	// 窗口关着
	en.mu.Lock()
	got := en.pickLocked(en.clk.Now(), false)
	en.mu.Unlock()
	if got == nil || got.ID != paid.ID {
		t.Fatalf("窗口外应该只挑出 AllowPaid 任务，实际 %v", got)
	}

	// 普通任务必须仍然不被选中（把 paid 挪走再挑一次）
	en.mu.Lock()
	en.tasks = []*store.Task{normal}
	got = en.pickLocked(en.clk.Now(), false)
	en.mu.Unlock()
	if got != nil {
		t.Fatalf("窗口外的普通任务不该被选中，实际 %s——全局窗口判定被改松了", got.ID)
	}

	// 窗口开着时两个都能挑
	en.mu.Lock()
	en.tasks = []*store.Task{normal}
	got = en.pickLocked(en.clk.Now(), true)
	en.mu.Unlock()
	if got == nil || got.ID != normal.ID {
		t.Fatal("窗口内普通任务应该能被选中")
	}
}

// AllowPaid 任务遇 5113 且余额不足 → INSUFFICIENT_TRAFFIC（不是 NOT_ELIGIBLE）。
func TestAllowPaid5113MarksInsufficientTraffic(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/download_info", func(w http.ResponseWriter, r *http.Request) {
		writeMockJSON(w, map[string]any{"code": 5113, "message": "自用下载流量不足"})
	})
	// 余额 100，但要花 999 → 不足
	mux.HandleFunc("/b/api/file/download/traffic/check", func(w http.ResponseWriter, r *http.Request) {
		writeMockJSON(w, map[string]any{"code": 0, "message": "ok", "data": map[string]any{
			"isBlocked": true, "needPay": 999, "balance": 100,
			"isIdleFreeTime": false, "clientFileSize": 999,
		}})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()

	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })
	en.cl.SetToken("test-token")
	en.cl.SetYunBase(mock.URL)
	en.SetCanStartNow(func(time.Time) bool { return false }) // 窗口外
	en.SetShouldAbort(func(time.Time) bool { return false })

	task := mkTask(dir, "余额不足.bin", 10)
	task.ID = "t_paid_insufficient"
	task.Status = store.StatusWaiting
	task.AllowPaid = true
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.started = true
	en.mu.Unlock()

	en.tick()
	deadline := time.Now().Add(5 * time.Second)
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
	status, code, msg := task.Status, task.ErrorCode, task.Error
	en.mu.Unlock()

	if status != store.StatusFailed {
		t.Fatalf("余额不足应判失败，实际 %s", status)
	}
	if code != string(cloud.KindInsufficientTraffic) {
		t.Fatalf("错误码应为 INSUFFICIENT_TRAFFIC，实际 %q", code)
	}
	if msg == "" {
		t.Fatal("必须给出人话说明")
	}
	// 文案要同时说清"需要多少"和"你有多少"，并指向官网购买（不代购）
	for _, must := range []string{"需要", "余额", "123 云盘官网"} {
		if !containsStr(msg, must) {
			t.Fatalf("文案里应该包含 %q，实际 %q", must, msg)
		}
	}
}

// 非 AllowPaid 任务在窗口内遇 5113 → 仍是 NOT_ELIGIBLE（回归保护，两条路不能混）。
func TestNonPaid5113StillMarksNotEligible(t *testing.T) {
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
	en.SetCanStartNow(func(time.Time) bool { return true })
	en.SetShouldAbort(func(time.Time) bool { return false })

	task := mkTask(dir, "非首传.bin", 10)
	task.ID = "t_nonpaid"
	task.Status = store.StatusWaiting
	task.AllowPaid = false
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.started = true
	en.mu.Unlock()

	en.tick()
	deadline := time.Now().Add(5 * time.Second)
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
	status, code := task.Status, task.ErrorCode
	en.mu.Unlock()
	if status != store.StatusFailed || code != string(cloud.KindNotEligible) {
		t.Fatalf("非 AllowPaid 任务应仍判 NOT_ELIGIBLE，实际 %s/%s", status, code)
	}
}

// retry{allowPaid:true}：置 AllowPaid、清次数与冷却、回 waiting。
func TestRetryWithAllowPaidResetsState(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	task := mkTask(dir, "手动授权.bin", 10)
	task.ID = "t_retry_paid"
	task.Status = store.StatusFailed
	task.Attempts = 7
	task.NextRetryAt = en.clk.Now().Add(600 * time.Second)
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.mu.Unlock()

	if !en.Retry(task.ID, true) {
		t.Fatal("Retry 应该成功")
	}
	if !task.AllowPaid {
		t.Fatal("allowPaid:true 时应该置 AllowPaid")
	}
	if task.Attempts != 0 {
		t.Fatalf("Attempts 应归零，实际 %d", task.Attempts)
	}
	if !task.NextRetryAt.IsZero() {
		t.Fatal("冷却应清空")
	}
	if task.Status != store.StatusWaiting {
		t.Fatalf("状态应回到 waiting，实际 %s", task.Status)
	}

	// 不带 allowPaid 重试：不能把 AllowPaid 改掉，也不能被自动打开
	task.Status = store.StatusFailed
	task.AllowPaid = false
	if !en.Retry(task.ID, false) {
		t.Fatal("普通 Retry 也应该成功")
	}
	if task.AllowPaid {
		t.Fatal("普通重试不该自动打开 allowPaid——自动转付费是灾难")
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
