package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
)

// mockAuth 造一个只关心 token 有效性的假 123：
// 带对 token → 200；其它 → 20101 未登录（真实 123 就是这个码）。
func mockAuth(t *testing.T, good string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+good {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":20101,"message":"未登录"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"message":"ok","data":{"nickname":"测试账号","used":1,"total":2}}`)
	}
	mux.HandleFunc("/b/api/user/info", handler)
	mux.HandleFunc("/b/api/file/list/new", handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func settingsOf(t *testing.T, base string) map[string]any {
	t.Helper()
	code, doc := getJSON(t, base+"/api/settings")
	if code != 200 {
		t.Fatalf("GET /api/settings 应该 200，实际 %d", code)
	}
	return doc
}

// 核心：token 过期要被记住，并且重启后仍然是 expired。
// 之前只看"能不能解密出字符串"，于是昨天扫码的过期 token 让界面一直显示"已登录"。
func TestTokenStatePersistsExpired(t *testing.T) {
	mock := mockAuth(t, "fresh-token")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 存一个 123 不认的旧 token
	if err := st.SetToken("stale-token"); err != nil {
		t.Fatal(err)
	}
	if got := st.TokenState(); got != store.TokenStateValid {
		t.Fatalf("刚写入时应该是 valid，实际 %s", got)
	}

	cl := cloud.New()
	cl.SetToken("stale-token")
	cl.SetYunBase(mock.URL)
	cl.SetUserBase(mock.URL)
	en, err := engine.New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, en, cl, clock.New(nil), Options{Logf: func(string, ...any) {}})
	t.Cleanup(srv.Stop)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 一次真实调用：123 返回 20101 → 必须把 tokenState 置 expired
	code, _ := getJSON(t, ts.URL+"/api/files?parentId=0&page=1&limit=10")
	if code != 401 {
		t.Fatalf("过期 token 调 /api/files 应该 401，实际 %d", code)
	}

	doc := settingsOf(t, ts.URL)
	if doc["tokenState"] != store.TokenStateExpired {
		t.Fatalf("tokenState 应为 expired，实际 %v", doc["tokenState"])
	}
	if doc["loggedIn"] != false {
		t.Fatalf("有 token 但已过期时 loggedIn 必须是 false，实际 %v", doc["loggedIn"])
	}
	// token 本身还在（用户不用重新输入，只是需要重新扫码/贴新 token）
	if doc["tokenMasked"] == "" {
		t.Fatal("tokenMasked 不该为空（token 还在，只是失效了）")
	}

	// 关键：重新打开 store（等价于重启进程）→ 仍然是 expired，不能又变回 valid
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.TokenState(); got != store.TokenStateExpired {
		t.Fatalf("重启后 tokenState 仍应为 expired，实际 %s——否则界面又会骗用户已登录", got)
	}
	if st2.Token() != "stale-token" {
		t.Fatalf("token 本身应保留，实际 %q", st2.Token())
	}
}

// 登录成功后 tokenState 必须是 valid、loggedIn 为 true。
func TestTokenStateValidAfterLogin(t *testing.T) {
	mock := mockAuth(t, "fresh-token")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cl := cloud.New()
	cl.SetYunBase(mock.URL)
	cl.SetUserBase(mock.URL)
	en, err := engine.New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, en, cl, clock.New(nil), Options{Logf: func(string, ...any) {}})
	t.Cleanup(srv.Stop)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 未登录时
	doc := settingsOf(t, ts.URL)
	if doc["tokenState"] != store.TokenStateNone || doc["loggedIn"] != false {
		t.Fatalf("没有 token 时应为 none/false，实际 %v/%v", doc["tokenState"], doc["loggedIn"])
	}

	// 贴一个有效 token
	code, body := postJSON(t, ts.URL+"/api/login/token", `{"token":"fresh-token"}`)
	if code != 200 {
		t.Fatalf("登录应该 200，实际 %d：%v", code, body)
	}
	doc = settingsOf(t, ts.URL)
	if doc["tokenState"] != store.TokenStateValid {
		t.Fatalf("登录成功后 tokenState 应为 valid，实际 %v", doc["tokenState"])
	}
	if doc["loggedIn"] != true {
		t.Fatalf("登录成功后 loggedIn 应为 true，实际 %v", doc["loggedIn"])
	}

	// /api/status 的 account 也要带上 tokenState
	code, stDoc := getJSON(t, ts.URL+"/api/status")
	if code != 200 {
		t.Fatalf("status 应该 200，实际 %d", code)
	}
	acct, ok := stDoc["account"].(map[string]any)
	if !ok {
		t.Fatalf("account 不是对象：%v", stDoc["account"])
	}
	if acct["tokenState"] != store.TokenStateValid {
		t.Fatalf("status.account.tokenState 应为 valid，实际 %v", acct["tokenState"])
	}
	if acct["loggedIn"] != true {
		t.Fatalf("status.account.loggedIn 应为 true，实际 %v", acct["loggedIn"])
	}

	// 退出登录 → none
	code, _ = postJSON(t, ts.URL+"/api/logout", "")
	if code != 200 {
		t.Fatalf("退出登录应该 200，实际 %d", code)
	}
	doc = settingsOf(t, ts.URL)
	if doc["tokenState"] != store.TokenStateNone || doc["loggedIn"] != false {
		t.Fatalf("退出后应为 none/false，实际 %v/%v", doc["tokenState"], doc["loggedIn"])
	}
	raw, _ := json.Marshal(doc)
	_ = raw
}

// 启动探活：带一个有效 token 启动 → 探活通过后 tokenState 变 valid。
func TestProbeTokenMarksValid(t *testing.T) {
	mock := mockAuth(t, "fresh-token")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetToken("fresh-token"); err != nil {
		t.Fatal(err)
	}
	// 模拟"老版本升级上来"：状态未知
	if err := st.SetTokenState(""); err != nil {
		t.Fatal(err)
	}

	cl := cloud.New()
	cl.SetToken("fresh-token")
	cl.SetYunBase(mock.URL)
	cl.SetUserBase(mock.URL)
	en, err := engine.New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, en, cl, clock.New(nil), Options{Logf: func(string, ...any) {}})
	t.Cleanup(srv.Stop)

	// 探活是异步的，直接调用等它完成
	srv.probeToken()

	if got := st.TokenState(); got != store.TokenStateValid {
		t.Fatalf("探活通过后应为 valid，实际 %s", got)
	}
	// 探活失败（token 不认）不该保持 valid
	if err := st.SetToken("bad-token"); err != nil {
		t.Fatal(err)
	}
	cl.SetToken("bad-token")
	srv.probeToken()
	if got := st.TokenState(); got != store.TokenStateExpired {
		t.Fatalf("探活失败后应为 expired，实际 %s", got)
	}
}
