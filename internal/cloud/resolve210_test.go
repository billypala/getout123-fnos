package cloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 210 不是标准码；123 CDN 若用 210 + Location 做跳转，必须跟随而不是报错。
func TestResolveDirectFollows210WithLocation(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer final.Close()

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", final.URL+"/file")
		w.WriteHeader(210)
	}))
	defer first.Close()

	c := New()
	got, err := c.ResolveDirect(context.Background(), first.URL+"/start")
	if err != nil {
		t.Fatalf("210 + Location 应跟随，却失败：%v", err)
	}
	if !strings.HasPrefix(got, final.URL) {
		t.Fatalf("应跟随到最终地址 %q，得到 %q", final.URL, got)
	}
}

// 210 没有 Location 时仍报错，但要把 123 返回的正文记进日志，便于定位业务提示。
func TestResolveDirect210LogsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(210)
		_, _ = w.Write([]byte(`{"code":5113,"message":"自用下载流量不足"}`))
	}))
	defer srv.Close()

	var logs []string
	c := New()
	c.SetLogger(func(f string, a ...any) { logs = append(logs, f) })

	_, err := c.ResolveDirect(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("210 无 Location 应报错")
	}
	if len(logs) == 0 || !strings.Contains(strings.Join(logs, " "), "下载") {
		t.Fatalf("应记录诊断日志，实际 logs=%v", logs)
	}
}

// 解析直链时要带上登录态：有些 CDN 节点不带 token 就回非标准 210。
func TestResolveDirectSendsToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New()
	c.SetToken("tok-abc")
	if _, err := c.ResolveDirect(context.Background(), srv.URL); err != nil {
		t.Fatalf("ResolveDirect 失败：%v", err)
	}
	if gotAuth != "Bearer tok-abc" {
		t.Fatalf("请求没带登录态，Authorization=%q", gotAuth)
	}
}

// 210 的错误信息要把 123 返回的正文带上，界面上才能看到真正原因。
func TestResolveDirect210ErrorIncludesBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(210)
		_, _ = w.Write([]byte(`{"code":5113,"message":"自用下载流量不足"}`))
	}))
	defer srv.Close()

	c := New()
	_, err := c.ResolveDirect(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("210 无 Location 应报错")
	}
	if !strings.Contains(err.Error(), "5113") {
		t.Fatalf("错误信息里应带上 123 返回的正文，实际：%v", err)
	}
}
