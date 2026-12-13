package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
)

// bigTree 造一棵含几百个文件、跨越多个目录的树，返回 (mock, 期望总字节, 期望文件数, 列表请求计数)。
//
// 目录结构：
//
//	/            → 20 个文件 + 8 个文件夹
//	/folder_i/   → 60 个文件
func bigTree(t *testing.T) (*httptest.Server, int64, int, *int64) {
	t.Helper()
	const folders = 8
	const perFolder = 60
	const rootFileCount = 20

	var folderBytes int64
	folderFiles := 0
	var rootBytes int64
	rootFiles := 0

	root := make([]map[string]any, 0, folders+rootFiles)
	children := map[string][]map[string]any{}

	for i := 0; i < folders; i++ {
		fid := int64(1000 + i)
		root = append(root, map[string]any{
			"FileId": fid, "FileName": fmt.Sprintf("文件夹%d", i), "Size": 0, "Type": 1,
			"Etag": "", "S3KeyFlag": "231-0",
		})
		var items []map[string]any
		for j := 0; j < perFolder; j++ {
			size := int64(1024 * (1 + (i*perFolder+j)%17))
			folderBytes += size
			folderFiles++
			// 扩展名放最后，分类才认得出来（真实文件名也是这样）
			name := "mp4"
			if j%3 == 1 {
				name = "jpg"
			} else if j%3 == 2 {
				name = "pdf"
			}
			items = append(items, map[string]any{
				"FileId": fid*1000 + int64(j), "FileName": fmt.Sprintf("文件-%d.%s", j, name),
				"Size": size, "Type": 0, "Etag": "etag", "S3KeyFlag": "231-0",
			})
		}
		children[strconv.FormatInt(fid, 10)] = items
	}
	for j := 0; j < rootFileCount; j++ {
		size := int64(2048 + j)
		rootBytes += size
		rootFiles++
		root = append(root, map[string]any{
			"FileId": int64(9000 + j), "FileName": fmt.Sprintf("根文件%d.bin", j),
			"Size": size, "Type": 0, "Etag": "etag", "S3KeyFlag": "231-0",
		})
	}

	var listCalls int64
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/list/new", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&listCalls, 1)
		parent := r.URL.Query().Get("parentFileId")
		items := root
		if parent != "0" {
			items = children[parent]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"InfoList": items, "Next": "-1", "Total": len(items)},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, folderBytes, folderFiles, &listCalls
}

// newTestServer 组一个完整的服务实例（mock 123 + 真实引擎）。
func newTestServer(t *testing.T, mockBase string) (*httptest.Server, *Server) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cl := cloud.New()
	cl.SetToken("test-token")
	cl.SetYunBase(mockBase)
	cl.SetUserBase(mockBase)
	en, err := engine.New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, en, cl, clock.New(nil), Options{Logf: func(string, ...any) {}})
	t.Cleanup(srv.Stop)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

func postJSON(t *testing.T, urlStr string, body string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(urlStr, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	return resp.StatusCode, doc
}

func getJSON(t *testing.T, urlStr string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(urlStr)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	return resp.StatusCode, doc
}

// 核心回归：estimate 必须立刻返回（不阻塞），结果从 scan-progress 轮询取。
func TestEstimateIsAsyncAndPollable(t *testing.T) {
	mock, expectedBytes, expectedFiles, _ := bigTree(t)
	ts, _ := newTestServer(t, mock.URL)

	// 选 8 个文件夹（type=1）——前端就是这么传的
	files := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		files = append(files, fmt.Sprintf(`{"fileId":%d,"name":"文件夹%d","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}`, 1000+i, i))
	}
	body := fmt.Sprintf(`{"files":[%s],"parentId":"0","includeFolders":true}`, strings.Join(files, ","))

	start := time.Now()
	code, doc := postJSON(t, ts.URL+"/api/files/estimate", body)
	elapsed := time.Since(start)

	if code != 200 {
		t.Fatalf("estimate 应该 200，实际 %d：%v", code, doc)
	}
	if elapsed > time.Second {
		t.Fatalf("estimate 必须 1 秒内返回，实际用了 %s", elapsed)
	}
	if doc["scanning"] != true {
		t.Fatalf("estimate 应该返回 scanning:true，实际 %v", doc)
	}
	if doc["fileCount"] != float64(0) || doc["totalBytes"] != float64(0) {
		t.Fatalf("扫描中应该先返回 0，实际 fileCount=%v totalBytes=%v", doc["fileCount"], doc["totalBytes"])
	}

	// 扫描过程中重复调用 estimate：必须 200，不是 409
	code2, doc2 := postJSON(t, ts.URL+"/api/files/estimate", body)
	if code2 != 200 {
		t.Fatalf("扫描中重复调用 estimate 应该 200，实际 %d：%v", code2, doc2)
	}
	if doc2["scanning"] != true {
		t.Fatalf("扫描中重复调用也应该返回 scanning:true，实际 %v", doc2)
	}

	// 轮询直到完成
	deadline := time.Now().Add(60 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		code, last = getJSON(t, ts.URL+"/api/files/scan-progress")
		if code != 200 {
			t.Fatalf("scan-progress 应该 200，实际 %d", code)
		}
		if last["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last["finished"] != true {
		t.Fatalf("扫描没在 60 秒内完成：%v", last)
	}
	if last["error"] != "" {
		t.Fatalf("扫描不该有错误，实际 %q", last["error"])
	}
	result, ok := last["result"].(map[string]any)
	if !ok {
		t.Fatalf("finished 时 result 必须可用，实际 %v", last["result"])
	}
	if got := int64(result["totalBytes"].(float64)); got != expectedBytes {
		t.Fatalf("体积不对：期望 %d，实际 %d", expectedBytes, got)
	}
	if got := int(result["fileCount"].(float64)); got != expectedFiles {
		t.Fatalf("文件数不对：期望 %d，实际 %d", expectedFiles, got)
	}
	cats := result["byCategory"].(map[string]any)
	for _, k := range []string{"video", "image", "doc", "archive", "other"} {
		if _, ok := cats[k]; !ok {
			t.Fatalf("byCategory 缺少 %s：%v", k, cats)
		}
	}
	if cats["video"].(float64) <= 0 || cats["image"].(float64) <= 0 || cats["doc"].(float64) <= 0 {
		t.Fatalf("分类统计不对：%v", cats)
	}
}

// 扫描失败必须落到 error 字段（前端要能显示），不能只写日志。
func TestEstimateFailureSurfacesInError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/b/api/file/list/new", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 123 限流
		_, _ = w.Write([]byte(`{"code":429,"message":"too many requests"}`))
	})
	mock := httptest.NewServer(mux)
	defer mock.Close()
	ts, _ := newTestServer(t, mock.URL)

	// 用文件夹：只有文件夹才会触发 file/list 请求，才吃得到 mock 的 429
	body := `{"files":[{"fileId":1,"name":"文件夹","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}],"parentId":"0","includeFolders":true}`
	code, doc := postJSON(t, ts.URL+"/api/files/estimate", body)
	if code != 200 || doc["scanning"] != true {
		t.Fatalf("estimate 应该 200 + scanning:true，实际 %d %v", code, doc)
	}

	deadline := time.Now().Add(30 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		_, last = getJSON(t, ts.URL+"/api/files/scan-progress")
		if last["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last["finished"] != true {
		t.Fatalf("失败的扫描也应该把 finished 置 true：%v", last)
	}
	errMsg, _ := last["error"].(string)
	if errMsg == "" {
		t.Fatalf("扫描失败必须写进 error 字段：%v", last)
	}
	if last["result"] != nil {
		t.Fatalf("失败时 result 应该是 null，实际 %v", last["result"])
	}
	if !strings.Contains(errMsg, "429") && !strings.Contains(errMsg, "限流") {
		t.Fatalf("错误提示应该说明限流，实际 %q", errMsg)
	}
}

// 扫描完成后再次 estimate：结果要被新的扫描覆盖，不返回旧的。
func TestScanResultRefreshedOnNewScan(t *testing.T) {
	mock, _, _, _ := bigTree(t)
	ts, _ := newTestServer(t, mock.URL)

	body := `{"files":[{"fileId":1000,"name":"文件夹0","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}],"parentId":"0","includeFolders":true}`
	postJSON(t, ts.URL+"/api/files/estimate", body)

	// 等第一次扫完
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, doc := getJSON(t, ts.URL+"/api/files/scan-progress")
		if doc["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 再发起一次（内容不同：只选根目录里的一个文件）
	body2 := `{"files":[{"fileId":9000,"name":"根文件0.bin","size":2048,"type":0,"etag":"e","s3keyFlag":"231-0"}],"parentId":"0","includeFolders":true}`
	postJSON(t, ts.URL+"/api/files/estimate", body2)

	deadline = time.Now().Add(30 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		_, last = getJSON(t, ts.URL+"/api/files/scan-progress")
		if last["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	result, ok := last["result"].(map[string]any)
	if !ok {
		t.Fatalf("第二次扫描也该有 result：%v", last)
	}
	if got := int(result["fileCount"].(float64)); got != 1 {
		t.Fatalf("第二次扫描只选了一个文件，fileCount 应该是 1，实际 %d（说明拿到的是上一次的旧结果）", got)
	}
}

func TestHumanizeScanError(t *testing.T) {
	cases := map[string]bool{
		humanizeScanError(&cloud.Error{Kind: cloud.KindRateLimited}): true,
		humanizeScanError(&cloud.Error{Kind: cloud.KindNoLogin}):     true,
		humanizeScanError(&cloud.Error{Kind: cloud.KindUpstream}):    true,
	}
	for msg, ok := range cases {
		if !ok || msg == "" {
			t.Fatalf("错误信息不该为空")
		}
	}
}

var _ = url.Values{}

// folderSelectionFiles 生成"选中 N 个文件夹"的条目数组（estimate 与 tasks 用同一批）。
func folderSelectionFiles(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprintf(`{"fileId":%d,"name":"文件夹%d","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}`, id, id-1000))
	}
	return strings.Join(parts, ",")
}

// folderSelectionBody 构造 estimate 请求体。
func folderSelectionBody(ids []int64) string {
	return fmt.Sprintf(`{"files":[%s],"parentId":"0","includeFolders":true}`, folderSelectionFiles(ids))
}

// folderTasksBody 构造 tasks 请求体（同一批选择 + 落盘位置）。
func folderTasksBody(ids []int64, dest string) string {
	return fmt.Sprintf(`{"files":[%s],"parentId":"0","destPath":%q,"preserveStructure":true}`,
		folderSelectionFiles(ids), dest)
}

// 核心：建任务必须复用扫描结果，秒回，不再走一遍同样量级的递归。
// 断言方式不是"看起来快"，而是数 mock 收到的 file/list 请求次数：
// 复用时请求次数**一个都不该增加**。
func TestTasksReusesScanResult(t *testing.T) {
	mock, expectedBytes, expectedFiles, listCalls := bigTree(t)
	ts, srv := newTestServer(t, mock.URL)
	_ = srv
	dest := t.TempDir()

	ids := make([]int64, 0, 8)
	for i := 0; i < 8; i++ {
		ids = append(ids, int64(1000+i))
	}
	sel := folderSelectionBody(ids)

	// 1) estimate（异步）
	code, doc := postJSON(t, ts.URL+"/api/files/estimate", sel)
	if code != 200 || doc["scanning"] != true {
		t.Fatalf("estimate 应该 200 + scanning:true，实际 %d %v", code, doc)
	}
	// 等扫描完成
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, p := getJSON(t, ts.URL+"/api/files/scan-progress")
		if p["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	callsAfterScan := atomic.LoadInt64(listCalls)
	if callsAfterScan == 0 {
		t.Fatal("扫描应该真的查过目录")
	}

	// 2) 同一选择集建任务：应秒回，且不再查目录
	tasksBody := folderTasksBody(ids, dest)

	start := time.Now()
	code, doc = postJSON(t, ts.URL+"/api/tasks", tasksBody)
	elapsed := time.Since(start)

	if code != 200 {
		t.Fatalf("建任务应该 200，实际 %d：%v", code, doc)
	}
	if elapsed > time.Second {
		t.Fatalf("复用扫描结果后建任务应该 ≤1 秒，实际 %s", elapsed)
	}
	if got := int(doc["created"].(float64)); got != expectedFiles {
		t.Fatalf("建出来的任务数应该等于扫描出的文件数 %d，实际 %d", expectedFiles, got)
	}
	if got := int64(doc["needBytes"].(float64)); got != expectedBytes {
		t.Fatalf("needBytes 应该等于扫描出的总字节 %d，实际 %d", expectedBytes, got)
	}
	if calls := atomic.LoadInt64(listCalls); calls != callsAfterScan {
		t.Fatalf("复用时不该再查目录：list 请求从 %d 变成 %d", callsAfterScan, calls)
	}

	// 3) 任务表里应该有 expectedFiles 条，且相对路径保留了云端目录结构
	_, list := getJSON(t, ts.URL+"/api/tasks?status=all")
	items := list["items"].([]any)
	if len(items) != expectedFiles {
		t.Fatalf("任务数应为 %d，实际 %d", expectedFiles, len(items))
	}
	sawSub := false
	for _, it := range items {
		m := it.(map[string]any)
		if p, ok := m["path"].(string); ok && strings.Contains(p, "文件夹") {
			sawSub = true
		}
	}
	if !sawSub {
		t.Fatal("任务路径应该保留云端目录结构（形如 目录/文件名）")
	}
}

// 改了勾选 → 指纹不同 → 不能硬套旧结果，必须走同步 walk 且结果正确。
func TestTasksFallsBackWhenSelectionChanged(t *testing.T) {
	mock, _, _, listCalls := bigTree(t)
	ts, _ := newTestServer(t, mock.URL)
	dest := t.TempDir()

	ids := []int64{1000, 1001}
	sel := folderSelectionBody(ids)
	postJSON(t, ts.URL+"/api/files/estimate", sel)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, p := getJSON(t, ts.URL+"/api/files/scan-progress")
		if p["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	callsAfterScan := atomic.LoadInt64(listCalls)

	// 换一个选择集：另一个文件夹（1005 不在原来的 {1000,1001} 里）。
	// 用文件夹而不是单个文件，是为了让同步 walk 必须查目录，list 计数才会涨。
	body := folderTasksBody([]int64{1005}, dest)
	code, doc := postJSON(t, ts.URL+"/api/tasks", body)
	if code != 200 {
		t.Fatalf("建任务应该 200，实际 %d：%v", code, doc)
	}
	if got := int(doc["created"].(float64)); got != 60 {
		t.Fatalf("换了勾选应该只建该文件夹下的 60 个任务（不能硬套旧的 120 个），实际 %d", got)
	}
	if calls := atomic.LoadInt64(listCalls); calls <= callsAfterScan {
		t.Fatalf("指纹不一致时应该重新走同步 walk（list 请求 %d → %d）", callsAfterScan, calls)
	}
}

// includeFolders 不一致时不能复用：estimate 展开过的列表不能喂给"不展开"的建任务。
// 这条是踩过的坑——指纹里必须带上 includeFolders，否则用户勾了文件夹、
// estimate 用默认展开、而建任务传了 false，就会拿展开过的旧列表建出一堆任务。
func TestTasksDoesNotReuseAcrossIncludeFolders(t *testing.T) {
	mock, _, _, listCalls := bigTree(t)
	ts, _ := newTestServer(t, mock.URL)
	dest := t.TempDir()

	// estimate：includeFolders=true（默认），会把文件夹展开
	est := `{"files":[{"fileId":1000,"name":"文件夹0","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}],"parentId":"0","includeFolders":true}`
	postJSON(t, ts.URL+"/api/files/estimate", est)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, p := getJSON(t, ts.URL+"/api/files/scan-progress")
		if p["finished"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	callsAfterScan := atomic.LoadInt64(listCalls)

	// 建任务：includeFolders=false → 文件夹必须被计入 skipped，不能展开
	tasks := fmt.Sprintf(`{"files":[{"fileId":1000,"name":"文件夹0","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}],"parentId":"0","destPath":%q,"preserveStructure":true,"includeFolders":false}`, dest)
	code, doc := postJSON(t, ts.URL+"/api/tasks", tasks)
	if code != 200 {
		t.Fatalf("建任务应该 200，实际 %d：%v", code, doc)
	}
	if got := int(doc["created"].(float64)); got != 0 {
		t.Fatalf("includeFolders=false 时不该建出任务（不能复用展开过的列表），实际 created=%d", got)
	}
	if got := int(doc["skipped"].(float64)); got != 1 {
		t.Fatalf("includeFolders=false 时文件夹应计入 skipped，实际 skipped=%d", got)
	}
	// 说明：这里不查目录是**正确**的（不展开文件夹就不用列目录），
	// 所以 list 请求数不变。"没有硬套旧结果"由上面的 created=0 / skipped=1 证明。
	_ = callsAfterScan
}

// 扫描进行中创建任务：409 + 人话文案（不能是英文码）。
func TestTasksDuringScanReturns409(t *testing.T) {
	mock, _, _, _ := bigTree(t)
	ts, _ := newTestServer(t, mock.URL)
	dest := t.TempDir()

	// 选满 8 个文件夹：受 3 req/s 限速，扫描要跑一两秒，随后的 tasks 请求必然撞上
	ids := []int64{1000, 1001, 1002, 1003, 1004, 1005, 1006, 1007}
	sel := folderSelectionBody(ids)
	postJSON(t, ts.URL+"/api/files/estimate", sel)

	// 扫描还在跑
	body := folderTasksBody(ids, dest)
	code, doc := postJSON(t, ts.URL+"/api/tasks", body)
	if code != 409 {
		t.Fatalf("扫描进行中建任务应该 409，实际 %d：%v", code, doc)
	}
	errObj, _ := doc["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	if msg == "" || !regexp.MustCompile(`[\p{Han}]`).MatchString(msg) {
		t.Fatalf("409 的 message 应该是中文人话，实际 %q", msg)
	}
	if msg == "BUSY" {
		t.Fatal("message 不能直接是英文码")
	}
}
