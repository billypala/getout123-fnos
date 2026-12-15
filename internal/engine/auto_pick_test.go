package engine

// 「夜间自动取回」的回归测试。
//
// 核心要证明三件事：
//  1. 只把「本人首传」（免费）的文件建成任务，收费的一个都不碰；
//  2. 单项预检失败不影响其余条目（部分失败仍能出结果）；
//  3. 非闲时不执行（窗口外筛不出免费，跑了也是白跑）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
)

// autoPickMock 起一个假的 123：列目录返回 3 个文件，预检时偶数 fileId 视为免费。
type autoPickMock struct {
	srv       *httptest.Server
	listCalls int
	tcCalls   int
	failFor   map[int64]bool
}

func newAutoPickMock(t *testing.T, failFor map[int64]bool) *autoPickMock {
	t.Helper()
	m := &autoPickMock{failFor: failFor}
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/list/new", func(w http.ResponseWriter, r *http.Request) {
		m.listCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"InfoList":[
			{"FileId":101,"FileName":"免费甲.txt","Size":100,"Type":0,"Etag":"e101","S3KeyFlag":"1000-0","ParentFileId":0},
			{"FileId":102,"FileName":"收费乙.bin","Size":200,"Type":0,"Etag":"e102","S3KeyFlag":"1000-0","ParentFileId":0},
			{"FileId":103,"FileName":"免费丙.txt","Size":300,"Type":0,"Etag":"e103","S3KeyFlag":"1000-0","ParentFileId":0}
		],"Next":"-1","Total":3}}`))
	})
	mux.HandleFunc("/b/api/file/download/traffic/check", func(w http.ResponseWriter, r *http.Request) {
		m.tcCalls++
		var body struct {
			Fids []int64 `json:"fids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		fid := int64(0)
		if len(body.Fids) > 0 {
			fid = body.Fids[0]
		}
		w.Header().Set("Content-Type", "application/json")
		if m.failFor[fid] {
			_, _ = w.Write([]byte(`{"code":500,"message":"mock 预检失败"}`))
			return
		}
		free := fid%2 == 1 // 101、103 免费；102 收费
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{
			"isBlocked":` + boolStr(!free) + `,
			"isIdleFreeTime":true,
			"clientFileSize":100,"originalFileSize":100,
			"needPay":` + int64Str(100) + `,"balance":777}}`))
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func int64Str(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// newAutoPickEngine 组一个指向 mock 的引擎（窗口内）。
func newAutoPickEngine(t *testing.T, m *autoPickMock, inWindow bool) (*Engine, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	cl := cloud.New()
	cl.SetToken("mock-token")
	cl.SetYunBase(m.srv.URL)
	cl.SetUserBase(m.srv.URL)
	en, err := New(st, cl, nil, func(string, ...any) {})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	en.canStartNow = func(time.Time) bool { return inWindow }
	return en, st
}

func TestAutoPickCreatesOnlyFreeTasks(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, _ := newAutoPickEngine(t, m, true)

	en.SetAutoPick(true, "0", false)
	sum := en.RunAutoPick(context.Background())

	if sum.Total != 3 {
		t.Errorf("总数 = %d，期望 3", sum.Total)
	}
	if sum.FreeCount != 2 {
		t.Errorf("免费数 = %d，期望 2（101、103）", sum.FreeCount)
	}
	if sum.BlockedCount != 1 {
		t.Errorf("需扣流量数 = %d，期望 1（102）", sum.BlockedCount)
	}
	if sum.TasksCreated != 2 {
		t.Errorf("建任务数 = %d，期望 2", sum.TasksCreated)
	}
	if sum.Bytes != 200 {
		t.Errorf("字节 = %d，期望 200", sum.Bytes)
	}

	// 队列里只能有免费的两个，收费的 102 绝不能进来
	view, _ := en.List("all")
	if len(view) != 2 {
		t.Fatalf("队列任务数 = %d，期望 2", len(view))
	}
	for _, v := range view {
		if v.FileID == 102 {
			t.Fatal("收费文件 102 被错误地建了任务 —— 这会直接扣用户流量")
		}
	}
	if m.tcCalls != 3 {
		t.Errorf("预检请求数 = %d，期望 3（每个 fid 一次）", m.tcCalls)
	}
}

func TestAutoPickPartialFailureKeepsOthers(t *testing.T) {
	m := newAutoPickMock(t, map[int64]bool{102: true})
	en, _ := newAutoPickEngine(t, m, true)

	en.SetAutoPick(true, "0", false)
	sum := en.RunAutoPick(context.Background())

	if sum.UnknownCount != 1 {
		t.Errorf("未知数 = %d，期望 1（102 预检失败）", sum.UnknownCount)
	}
	if sum.FreeCount != 2 {
		t.Errorf("免费数 = %d，期望 2（失败的那项不该影响其余）", sum.FreeCount)
	}
	if sum.TasksCreated != 2 {
		t.Errorf("建任务数 = %d，期望 2", sum.TasksCreated)
	}
}

func TestAutoPickNotDueOutsideWindow(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, _ := newAutoPickEngine(t, m, false) // 窗口外

	en.SetAutoPick(true, "0", false)
	if en.autoPickDue(time.Now()) {
		t.Fatal("窗口外不该判定为该执行 —— 那时 isBlocked 恒为 true，筛不出免费")
	}
	if m.tcCalls != 0 || m.listCalls != 0 {
		t.Errorf("窗口外不该发任何请求，实际 list=%d traffic=%d", m.listCalls, m.tcCalls)
	}
}

func TestAutoPickDisabledNeverRuns(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, _ := newAutoPickEngine(t, m, true)

	en.SetAutoPick(false, "0", false)
	if en.autoPickDue(time.Now()) {
		t.Fatal("没开启时不该执行")
	}
}

func TestAutoPickRepeatRunsOncePerDay(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, _ := newAutoPickEngine(t, m, true)

	en.SetAutoPick(true, "0", true) // 每天重复
	now := time.Now()
	if !en.autoPickDue(now) {
		t.Fatal("刚开启且今天没跑过，应该该执行")
	}
	// 模拟今天已经跑过
	_, _ = en.st.PatchSettings(func(s *store.Settings) {
		s.AutoPickLast = now.Format(time.RFC3339)
	})
	if en.autoPickDue(now) {
		t.Fatal("今天已经跑过，不该再执行（否则每秒都会重跑）")
	}
	// 明天就该再跑
	if !en.autoPickDue(now.Add(24 * time.Hour)) {
		t.Fatal("隔天应该重新执行")
	}
}

func TestAutoPickStatusExposesResult(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, _ := newAutoPickEngine(t, m, true)

	en.SetAutoPick(true, "0", false)
	en.RunAutoPick(context.Background())

	st := en.AutoPickStatus()
	if st["enabled"] != true {
		t.Error("状态里 enabled 应为 true")
	}
	if st["state"] != AutoPickStateDone {
		t.Errorf("状态 = %v，期望 done", st["state"])
	}
	res, ok := st["result"].(AutoPickSummary)
	if !ok {
		t.Fatalf("状态里没有 result：%v", st["result"])
	}
	if res.FreeCount != 2 || res.TasksCreated != 2 {
		t.Errorf("结果不对：%+v", res)
	}
}

// 落盘目录必须真实存在，否则 Enqueue 会因为 SafeJoin 失败而一个都建不出来。
func TestAutoPickNeedsWritableDest(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, st := newAutoPickEngine(t, m, true)
	dest := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _ = st.PatchSettings(func(s *store.Settings) { s.DestPath = dest })

	en.SetAutoPick(true, "0", false)
	sum := en.RunAutoPick(context.Background())
	if sum.TasksCreated != 2 {
		t.Errorf("建任务数 = %d，期望 2（落盘目录可写时）", sum.TasksCreated)
	}
}

// 队列里已经有这个 fileId 的任务（哪怕已经失败）时，自动取回不能重复建。
// 真机反馈：同一个文件生成了两条取回任务 —— 就是每天重复执行时把失败的又建了一遍。
func TestAutoPickSkipsExistingTasks(t *testing.T) {
	m := newAutoPickMock(t, nil)
	en, st := newAutoPickEngine(t, m, true)
	dest := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _ = st.PatchSettings(func(s *store.Settings) { s.DestPath = dest })

	en.SetAutoPick(true, "0", false)
	sum1 := en.RunAutoPick(context.Background())
	if sum1.TasksCreated != 2 {
		t.Fatalf("第一次应建 2 条，实际 %d", sum1.TasksCreated)
	}

	// 模拟上一轮全失败（真机就是失败后留在队列里）
	en.mu.Lock()
	for _, tk := range en.tasks {
		tk.Status = store.StatusFailed
	}
	en.mu.Unlock()

	sum2 := en.RunAutoPick(context.Background())
	if sum2.TasksCreated != 0 {
		t.Fatalf("第二次不该再建任务，实际建了 %d 条", sum2.TasksCreated)
	}
	if sum2.SkippedExisting != 2 {
		t.Fatalf("应记 skippedExisting=2，实际 %d", sum2.SkippedExisting)
	}
	view, _ := en.List("all")
	if len(view) != 2 {
		t.Fatalf("队列里应该仍是 2 条，实际 %d 条", len(view))
	}
}
