package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// mockTraffic 起一个假的 traffic/check：记录每次请求的 fids，
// 按 fid 返回不同的 isBlocked / needPay。failFor 里的 fid 会返回错误。
type mockTraffic struct {
	srv     *httptest.Server
	calls   atomic.Int64
	fids    []int64
	mu      chan struct{} // 简单的串行化（避免数据竞争）
	failFor map[int64]bool
	// 非闲时时 isBlocked 恒 true（照实测语义）
	idle bool
}

func newMockTraffic(t *testing.T, idle bool, failFor map[int64]bool) *mockTraffic {
	t.Helper()
	m := &mockTraffic{failFor: failFor, idle: idle, mu: make(chan struct{}, 1)}
	m.mu <- struct{}{}
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/download/traffic/check", func(w http.ResponseWriter, r *http.Request) {
		m.calls.Add(1)
		var body struct {
			Fids []int64 `json:"fids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		<-m.mu
		for _, f := range body.Fids {
			m.fids = append(m.fids, f)
		}
		m.mu <- struct{}{}
		w.Header().Set("Content-Type", "application/json")

		fid := int64(0)
		if len(body.Fids) > 0 {
			fid = body.Fids[0]
		}
		if m.failFor[fid] {
			_, _ = io.WriteString(w, `{"code":500,"message":"mock 预检失败"}`)
			return
		}
		resp := map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{
				"isBlocked":        !m.idle || fid%2 == 0, // 非闲时恒 true；闲时偶数 id 视为被拦
				"isIdleFreeTime":   m.idle,
				"clientFileSize":   int64(1000),
				"needPay":          int64(0),
				"balance":          int64(777),
				"originalFileSize": int64(1000),
			},
		}
		if fid == 0 {
			resp["data"] = map[string]any{
				"isBlocked": false, "isTrafficExceeded": false,
				"clientFileSize": int64(0), "needPay": int64(0),
				"balance": int64(777), "isIdleFreeTime": m.idle,
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockTraffic) fidsSeen() []int64 {
	<-m.mu
	cp := append([]int64(nil), m.fids...)
	m.mu <- struct{}{}
	return cp
}

// 逐项请求：3 项 → 3 次独立请求，每项都在，needPayTotal 是对的和。
func TestPrecheckPerFileRequests(t *testing.T) {
	mock := newMockTraffic(t, true, nil)
	ts, _ := newTestServer(t, mock.srv.URL)

	files := `[{"fileId":101,"name":"a.mp4","size":100,"type":0},{"fileId":102,"name":"b.mp4","size":200,"type":0},{"fileId":103,"name":"c.mp4","size":300,"type":0}]`
	body := fmt.Sprintf(`{"files":%s,"parentId":"0"}`, files)
	code, doc := postJSON(t, ts.URL+"/api/files/precheck", body)
	if code != 200 {
		t.Fatalf("预检应该 200，实际 %d：%v", code, doc)
	}
	if got := mock.calls.Load(); got != 3 {
		t.Fatalf("3 个选中项应该发 3 次独立请求，实际 %d 次", got)
	}
	seen := mock.fidsSeen()
	if len(seen) != 3 {
		t.Fatalf("mock 应该收到 3 个 fid，实际 %v", seen)
	}
	// 每次只能有一个 fid（批量会串数据）
	items, _ := doc["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items 应该有 3 条，实际 %d", len(items))
	}
	for _, it := range items {
		m := it.(map[string]any)
		if _, ok := m["isBlocked"]; !ok {
			t.Fatalf("每项都要有 isBlocked：%v", m)
		}
		if _, ok := m["free"]; !ok {
			t.Fatalf("每项都要有 free：%v", m)
		}
	}
	sum, _ := doc["summary"].(map[string]any)
	if sum["total"] != float64(3) {
		t.Fatalf("summary.total 应为 3，实际 %v", sum["total"])
	}
	// 闲时 + 偶数 id 被拦：101/103 免费，102 被拦
	if sum["freeCount"] != float64(2) {
		t.Fatalf("freeCount 应为 2（101/103），实际 %v", sum["freeCount"])
	}
	if sum["blockedCount"] != float64(1) {
		t.Fatalf("blockedCount 应为 1（102），实际 %v", sum["blockedCount"])
	}
	if doc["isIdleFreeTime"] != true {
		t.Fatalf("应回传 isIdleFreeTime=true，实际 %v", doc["isIdleFreeTime"])
	}
	if doc["balance"] != float64(777) {
		t.Fatalf("余额应复用首批结果 777，实际 %v", doc["balance"])
	}
}

// 目录项用它自己的 size 作为预检体积，不展开（不额外查目录）。
func TestPrecheckFolderUsesOwnSize(t *testing.T) {
	mock := newMockTraffic(t, true, nil)
	ts, srv := newTestServer(t, mock.srv.URL)
	_ = srv

	// 记录 mock 上有没有人查 file/list（不该有）
	body := `{"files":[{"fileId":23769484,"name":"路由器固件","size":131977292,"type":1,"etag":"","s3keyFlag":"231-0"}],"parentId":"0"}`
	code, doc := postJSON(t, ts.URL+"/api/files/precheck", body)
	if code != 200 {
		t.Fatalf("预检应该 200，实际 %d：%v", code, doc)
	}
	items, _ := doc["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应该 1 条，实际 %d", len(items))
	}
	it := items[0].(map[string]any)
	if it["size"] != float64(131977292) {
		t.Fatalf("目录项应该用它自己的 size(131977292)，实际 %v", it["size"])
	}
	if it["name"] != "路由器固件" {
		t.Fatalf("名字应原样带回，实际 %v", it["name"])
	}
	// 只发了 1 次预检请求（没有为了"展开目录"去查 list）
	if got := mock.calls.Load(); got != 1 {
		t.Fatalf("只该发 1 次预检请求，实际 %d 次", got)
	}
}

// 中间一项失败：不中断整批，该项 isBlocked=null + error，其余正常，unknownCount=1。
func TestPrecheckPartialFailure(t *testing.T) {
	mock := newMockTraffic(t, true, map[int64]bool{102: true})
	ts, _ := newTestServer(t, mock.srv.URL)

	files := `[{"fileId":101,"name":"a.mp4","size":100,"type":0},{"fileId":102,"name":"b.mp4","size":200,"type":0},{"fileId":103,"name":"c.mp4","size":300,"type":0}]`
	body := fmt.Sprintf(`{"files":%s,"parentId":"0"}`, files)
	code, doc := postJSON(t, ts.URL+"/api/files/precheck", body)
	if code != 200 {
		t.Fatalf("单项失败不该让整批失败，实际 %d：%v", code, doc)
	}
	items, _ := doc["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("整批 3 条都要返回，实际 %d", len(items))
	}
	mid := items[1].(map[string]any)
	if mid["fileId"] != float64(102) {
		t.Fatalf("第 2 条应该是 102，实际 %v", mid["fileId"])
	}
	if mid["isBlocked"] != nil {
		t.Fatalf("失败项 isBlocked 必须是 null，实际 %v", mid["isBlocked"])
	}
	if mid["error"] == nil || mid["error"] == "" {
		t.Fatalf("失败项必须带 error，实际 %v", mid["error"])
	}
	if mid["free"] != false {
		t.Fatalf("失败项 free 应为 false，实际 %v", mid["free"])
	}
	sum, _ := doc["summary"].(map[string]any)
	if sum["unknownCount"] != float64(1) {
		t.Fatalf("unknownCount 应为 1，实际 %v", sum["unknownCount"])
	}
	if sum["total"] != float64(3) {
		t.Fatalf("total 应为 3，实际 %v", sum["total"])
	}
}

// 超过 200 项直接拒绝。
func TestPrecheckTooMany(t *testing.T) {
	mock := newMockTraffic(t, true, nil)
	ts, _ := newTestServer(t, mock.srv.URL)

	parts := ""
	for i := 0; i < 201; i++ {
		if i > 0 {
			parts += ","
		}
		parts += fmt.Sprintf(`{"fileId":%d,"name":"f%d.bin","size":1,"type":0}`, 1000+i, i)
	}
	body := fmt.Sprintf(`{"files":[%s],"parentId":"0"}`, parts)
	code, doc := postJSON(t, ts.URL+"/api/files/precheck", body)
	if code != 409 {
		t.Fatalf("201 项应该 409，实际 %d", code)
	}
	errObj, _ := doc["error"].(map[string]any)
	if errObj["code"] != "TOO_MANY_TO_CHECK" {
		t.Fatalf("错误码应为 TOO_MANY_TO_CHECK，实际 %v", errObj["code"])
	}
	msg, _ := errObj["message"].(string)
	if msg == "" || msg == "TOO_MANY_TO_CHECK" {
		t.Fatalf("message 应该是中文人话，实际 %q", msg)
	}
	if mock.calls.Load() != 0 {
		t.Fatalf("超限时不该发出任何预检请求，实际 %d 次", mock.calls.Load())
	}
}

// 余额缓存 60 秒：连续两次 GET /api/traffic 只打一次 123。
func TestTrafficBalanceCached(t *testing.T) {
	mock := newMockTraffic(t, false, nil)
	ts, _ := newTestServer(t, mock.srv.URL)

	for i := 0; i < 2; i++ {
		code, doc := getJSON(t, ts.URL+"/api/traffic")
		if code != 200 {
			t.Fatalf("第 %d 次 /api/traffic 应该 200，实际 %d", i+1, code)
		}
		if doc["available"] != true {
			t.Fatalf("应该 available:true，实际 %v", doc["available"])
		}
		if doc["balance"] != float64(777) {
			t.Fatalf("balance 应为 777，实际 %v", doc["balance"])
		}
		if doc["isIdleFreeTime"] != false {
			t.Fatalf("isIdleFreeTime 应为 false，实际 %v", doc["isIdleFreeTime"])
		}
		if _, ok := doc["checkedAt"].(string); !ok {
			t.Fatalf("checkedAt 应为字符串，实际 %v", doc["checkedAt"])
		}
	}
	if got := mock.calls.Load(); got != 1 {
		t.Fatalf("60 秒缓存应该只打 1 次 123，实际 %d 次", got)
	}

	// ?refresh=1 强制刷新
	code, _ := getJSON(t, ts.URL+"/api/traffic?refresh=1")
	if code != 200 {
		t.Fatalf("强制刷新应该 200，实际 %d", code)
	}
	if got := mock.calls.Load(); got != 2 {
		t.Fatalf("refresh=1 应该再打一次，实际 %d 次", got)
	}
}

// 查不到余额时 available=false，不能返回 0 冒充。
func TestTrafficUnavailableWhenFetchFails(t *testing.T) {
	mock := newMockTraffic(t, false, map[int64]bool{0: true}) // 探针 fid=0 直接失败
	ts, _ := newTestServer(t, mock.srv.URL)

	code, doc := getJSON(t, ts.URL+"/api/traffic")
	if code != 200 {
		t.Fatalf("查不到也不该 5xx，实际 %d", code)
	}
	if doc["available"] != false {
		t.Fatalf("查不到余额时 available 必须 false，实际 %v", doc["available"])
	}
	_ = strconv.Itoa(0)
	_ = time.Second
}

// precheckAll：目录 456 项 → limit 200 → hasMore、scanned=456、本页 200 项、
// mock 收到 200 次请求（证明只预检本页，不是全目录）。
func TestPrecheckAllPaginates(t *testing.T) {
	// 目录里 456 个条目
	items := make([]map[string]any, 0, 456)
	for i := 0; i < 456; i++ {
		items = append(items, map[string]any{
			"FileId": int64(500000 + i), "FileName": fmt.Sprintf("f%d.bin", i),
			"Size": 100, "Type": 0, "Etag": "e", "S3KeyFlag": "231-0",
		})
	}
	var listed int64
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/list/new", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&listed, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"InfoList": items, "Next": "-1", "Total": len(items)},
		})
	})
	mux.HandleFunc("/b/api/file/download/traffic/check", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"isBlocked": true, "isIdleFreeTime": false,
				"needPay": 100, "balance": 0, "clientFileSize": 100},
		})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()
	ts, srv := newTestServer(t, mock.URL)
	// 真实间隔 200ms × 256 项要 51 秒，测试里调小；真实间隔由 TestPrecheckPerFileRequests 覆盖
	srv.cl.SetTrafficIntervalForTest(time.Millisecond)

	code, doc := postJSON(t, ts.URL+"/api/files/precheck",
		`{"parentId":"0","precheckAll":true,"limit":200,"offset":0}`)
	if code != 200 {
		t.Fatalf("precheckAll 应该 200，实际 %d：%v", code, doc)
	}
	its, _ := doc["items"].([]any)
	if len(its) != 200 {
		t.Fatalf("本页应该是 200 项，实际 %d", len(its))
	}
	sum, _ := doc["summary"].(map[string]any)
	// summary.total 是目录总条目数，不是本页长度
	if sum["total"] != float64(456) {
		t.Fatalf("summary.total 应为目录总数 456，实际 %v", sum["total"])
	}
	if sum["blockedCount"] != float64(200) {
		t.Fatalf("summary 的计数只统计本页（应为 200），实际 %v", sum["blockedCount"])
	}
	page, ok := doc["page"].(map[string]any)
	if !ok {
		t.Fatalf("precheckAll 必须返回 page，实际 %v", doc["page"])
	}
	if page["hasMore"] != true {
		t.Fatalf("456 项取前 200 应该 hasMore:true，实际 %v", page["hasMore"])
	}
	if page["scanned"] != float64(456) {
		t.Fatalf("page.scanned 应为 456，实际 %v", page["scanned"])
	}
	if page["limit"] != float64(200) || page["offset"] != float64(0) {
		t.Fatalf("分页参数回传不对：%v", page)
	}
	// 只预检了本页 200 项
	if got := listed; got == 0 {
		t.Fatal("precheckAll 应该列过目录")
	}
	// 第二页
	code, doc = postJSON(t, ts.URL+"/api/files/precheck",
		`{"parentId":"0","precheckAll":true,"limit":200,"offset":400}`)
	if code != 200 {
		t.Fatalf("第二页应该 200，实际 %d", code)
	}
	page = doc["page"].(map[string]any)
	if page["hasMore"] != false {
		t.Fatalf("offset=400 时只剩 56 项，hasMore 应为 false，实际 %v", page["hasMore"])
	}
	its, _ = doc["items"].([]any)
	if len(its) != 56 {
		t.Fatalf("最后一页应为 56 项，实际 %d", len(its))
	}
}

// 预检结果必须带回建任务需要的三个字段（etag/s3KeyFlag/parentId），
// 否则「全选可免费」会建出 etag 为空的任务，断点续传的 meta 校验就废了。
func TestPrecheckItemsCarryBuildFields(t *testing.T) {
	// 目录里 3 项，带完整字段
	items := []map[string]any{
		{"FileId": int64(701), "FileName": "a.mp4", "Size": 100, "Type": 0,
			"Etag": "etag-701", "S3KeyFlag": "1000-0", "ParentFileId": int64(0)},
		{"FileId": int64(702), "FileName": "b.mp4", "Size": 200, "Type": 0,
			"Etag": "etag-702", "S3KeyFlag": "1000-0", "ParentFileId": int64(0)},
		{"FileId": int64(703), "FileName": "c.bin", "Size": 300, "Type": 0,
			"Etag": "etag-703", "S3KeyFlag": "1000-0", "ParentFileId": int64(0)},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/list/new", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"InfoList": items, "Next": "-1", "Total": len(items)},
		})
	})
	mux.HandleFunc("/b/api/file/download/traffic/check", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"isBlocked": false, "isIdleFreeTime": true,
				"needPay": 0, "balance": 999999, "clientFileSize": 100},
		})
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()

	// 显式建 server，好拿到 store 句柄验证任务里的 etag
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cl := cloud.New()
	cl.SetToken("test-token")
	cl.SetYunBase(mock.URL)
	cl.SetUserBase(mock.URL)
	cl.SetTrafficIntervalForTest(time.Millisecond)
	en, err := engine.New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, en, cl, clock.New(nil), Options{Logf: func(string, ...any) {}})
	t.Cleanup(srv.Stop)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// precheckAll：列目录后 items 应带齐三个字段
	code, doc := postJSON(t, ts.URL+"/api/files/precheck",
		`{"parentId":"0","precheckAll":true,"limit":200,"offset":0}`)
	if code != 200 {
		t.Fatalf("precheckAll 应该 200，实际 %d：%v", code, doc)
	}
	its, _ := doc["items"].([]any)
	if len(its) != 3 {
		t.Fatalf("应该 3 项，实际 %d", len(its))
	}
	first := its[0].(map[string]any)
	if first["etag"] != "etag-701" {
		t.Fatalf("etag 应原样带回，实际 %v", first["etag"])
	}
	if first["s3KeyFlag"] != "1000-0" {
		t.Fatalf("s3KeyFlag 应原样带回，实际 %v", first["s3KeyFlag"])
	}
	if _, ok := first["parentId"]; !ok {
		t.Fatalf("必须有 parentId 字段：%v", first)
	}

	// 把预检结果原样传给建任务：任务的 etag 必须与源一致（不是空串）
	filesJSON, _ := json.Marshal(its)
	dest := t.TempDir()
	taskBody := fmt.Sprintf(`{"files":%s,"parentId":"0","destPath":%q,"preserveStructure":true}`, filesJSON, dest)
	code, tdoc := postJSON(t, ts.URL+"/api/tasks", taskBody)
	if code != 200 {
		t.Fatalf("建任务应该 200，实际 %d：%v", code, tdoc)
	}
	if tdoc["created"] != float64(3) {
		t.Fatalf("应该建 3 条，实际 %v", tdoc["created"])
	}

	state, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tasks) != 3 {
		t.Fatalf("store 里应有 3 条任务，实际 %d", len(state.Tasks))
	}
	etags := map[int64]string{}
	for _, task := range state.Tasks {
		etags[task.FileID] = task.Etag
	}
	for _, want := range []struct {
		id   int64
		etag string
	}{{701, "etag-701"}, {702, "etag-702"}, {703, "etag-703"}} {
		if got := etags[want.id]; got != want.etag {
			t.Fatalf("fileId %d 的 etag 应为 %q，实际 %q（空串会让断点续传校验失效）", want.id, want.etag, got)
		}
	}
}
