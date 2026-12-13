package trimapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGateway 起一个假的开放 API 服务（走 unix socket），记录收到的请求体。
type fakeGateway struct {
	dir       string
	sock      string
	ln        net.Listener
	srv       *http.Server
	requests  []map[string]any
	reply     map[string]any // 按 req 名给不同返回
	status    int
	tokenSeen string
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "gateway.socket")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("本机不支持 unix socket，跳过：%v", err)
	}
	g := &fakeGateway{dir: dir, sock: sock, ln: ln, reply: map[string]any{}}
	g.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.tokenSeen = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.requests = append(g.requests, body)
		req, _ := body["req"].(string)
		resp, ok := g.reply[req]
		if !ok {
			resp = map[string]any{"code": 0, "msg": "", "data": map[string]any{}}
		}
		m, _ := resp.(map[string]any)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"reqId": body["reqId"], "code": m["code"], "msg": m["msg"], "data": m["data"],
		})
	})}
	go func() { _ = g.srv.Serve(ln) }()
	t.Cleanup(func() { _ = g.srv.Close(); _ = ln.Close() })
	return g
}

func (g *fakeGateway) client(t *testing.T) *Client {
	t.Helper()
	t.Setenv(EnvToken, "test-token")
	c := NewFromEnv(nil)
	c.socketPath = g.sock
	c.endpoint = DefaultEndpoint
	c.hc = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", g.sock)
			},
		},
		Timeout: 5 * time.Second,
	}
	return c
}

// 请求体必须符合官方规格：reqId / req / appName / data。
func TestRequestEnvelope(t *testing.T) {
	g := newFakeGateway(t)
	c := g.client(t)
	g.reply[ReqAccessibleFolders] = map[string]any{
		"code": 0, "msg": "", "data": map[string]any{"paths": []string{"/vol1/1000"}},
	}

	paths, err := c.GetUserAccessibleFolders(context.Background(), 1000)
	if err != nil {
		t.Fatalf("调用失败：%v", err)
	}
	if len(paths) != 1 || paths[0] != "/vol1/1000" {
		t.Fatalf("返回路径不对：%v", paths)
	}
	if len(g.requests) != 1 {
		t.Fatalf("应该只有 1 个请求，实际 %d", len(g.requests))
	}
	body := g.requests[0]
	for _, k := range []string{"reqId", "req", "appName", "data"} {
		if _, ok := body[k]; !ok {
			t.Fatalf("请求体缺少 %s：%v", k, body)
		}
	}
	if body["req"] != ReqAccessibleFolders {
		t.Fatalf("req 不对：%v", body["req"])
	}
	if body["appName"] != DefaultAppName {
		t.Fatalf("appName 不对：%v", body["appName"])
	}
	data, _ := body["data"].(map[string]any)
	if uid, ok := data["uid"].(float64); !ok || int64(uid) != 1000 {
		t.Fatalf("data.uid 不对：%v", data)
	}
	if g.tokenSeen != "Bearer test-token" {
		t.Fatalf("Authorization 头不对：%q", g.tokenSeen)
	}
}

// convertPath 必须带 language，checkUserACL 必须带 path 数组。
func TestRequestShapes(t *testing.T) {
	g := newFakeGateway(t)
	c := g.client(t)
	g.reply[ReqConvertPath] = map[string]any{
		"code": 0, "msg": "",
		"data": map[string]any{"status": 0, "result": []map[string]any{
			{"path": "/vol2/1000/项目A", "semanticPath": "存储空间2/我的文件/项目A"},
		}},
	}
	g.reply[ReqCheckUserACL] = map[string]any{
		"code": 0, "msg": "",
		"data": []map[string]any{{"path": "/vol2/1000/项目A", "readable": true, "writable": true, "deletable": false}},
	}

	sem, err := c.ConvertPath(context.Background(), []string{"/vol2/1000/项目A"})
	if err != nil {
		t.Fatalf("convertPath 失败：%v", err)
	}
	if len(sem) != 1 || sem[0].SemanticPath != "存储空间2/我的文件/项目A" {
		t.Fatalf("语义路径不对：%v", sem)
	}
	data := g.requests[0]["data"].(map[string]any)
	if data["language"] != "zh-CN" {
		t.Fatalf("language 必传且应为 zh-CN，实际 %v", data["language"])
	}
	if _, ok := data["path"].([]any); !ok {
		t.Fatalf("data.path 必须是数组，实际 %v", data["path"])
	}

	acl, err := c.CheckUserACL(context.Background(), 1000, []string{"/vol2/1000/项目A"})
	if err != nil {
		t.Fatalf("checkUserACL 失败：%v", err)
	}
	if len(acl) != 1 || !acl[0].Readable || !acl[0].Writable || acl[0].Deletable {
		t.Fatalf("ACL 结果不对：%v", acl)
	}
	data = g.requests[1]["data"].(map[string]any)
	if _, ok := data["path"].([]any); !ok {
		t.Fatalf("data.path 必须是数组，实际 %v", data["path"])
	}
	if uid, ok := data["uid"].(float64); !ok || int64(uid) != 1000 {
		t.Fatalf("data.uid 不对：%v", data)
	}
}

// code != 0 必须报错，msg 要带出来。
func TestCodeNotZeroIsError(t *testing.T) {
	g := newFakeGateway(t)
	c := g.client(t)
	g.reply[ReqAccessibleFolders] = map[string]any{
		"code": 403, "msg": "没有权限", "data": map[string]any{},
	}
	_, err := c.GetUserAccessibleFolders(context.Background(), 1000)
	if err == nil {
		t.Fatal("code != 0 应该报错")
	}
	if !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("错误信息里应带 msg，实际 %v", err)
	}
}

// 非 fpk 环境（没 socket / 没 token）必须报告不可用，而不是报错。
func TestAvailable(t *testing.T) {
	t.Setenv(EnvToken, "")
	c := NewFromEnv(nil)
	c.socketPath = filepath.Join(t.TempDir(), "missing.socket")
	if ok, reason := c.Available(); ok {
		t.Fatal("没有 token 时不该可用")
	} else if !strings.Contains(reason, EnvToken) {
		t.Fatalf("原因里应提到缺少令牌，实际 %q", reason)
	}

	t.Setenv(EnvToken, "tok")
	c2 := NewFromEnv(nil)
	c2.socketPath = filepath.Join(t.TempDir(), "missing.socket")
	if ok, reason := c2.Available(); ok {
		t.Fatal("socket 不存在时不该可用")
	} else if !strings.Contains(reason, "socket") {
		t.Fatalf("原因里应提到 socket，实际 %q", reason)
	}
}

func TestSplitPaths(t *testing.T) {
	// 分号、逗号在任何平台都是分隔符。
	got := SplitPaths("/a;/b,/c")
	if len(got) != 3 {
		t.Fatalf("应该拆成 3 段，实际 %v", got)
	}
	if len(SplitPaths("")) != 0 {
		t.Fatal("空串应该返回空")
	}
	// 去重
	got = SplitPaths("/a;/a")
	if len(got) != 1 {
		t.Fatalf("重复路径应该去重，实际 %v", got)
	}
	// 冒号：Linux 当分隔符；Windows 不能当（盘符自带 C:）
	if isWindows() {
		got = SplitPaths(`C:\a;C:\b`)
		if len(got) != 2 {
			t.Fatalf("Windows 上应该按分号拆成 2 段，实际 %v", got)
		}
		got = SplitPaths(`C:\a:C:\b`)
		if len(got) != 1 {
			t.Fatalf("Windows 上冒号不该当分隔符（会切碎盘符），实际 %v", got)
		}
	} else {
		got = SplitPaths("/a:/b:/c")
		if len(got) != 3 {
			t.Fatalf("Linux 上应该按冒号拆成 3 段，实际 %v", got)
		}
	}
}

func TestExistsAndAccessible(t *testing.T) {
	dir := t.TempDir()
	if !ExistsAndAccessible(dir) {
		t.Fatal("临时目录应该存在")
	}
	if ExistsAndAccessible(filepath.Join(dir, "nope")) {
		t.Fatal("不存在的路径不该返回 true")
	}
}

func TestNewFromEnvHonoursOverrides(t *testing.T) {
	t.Setenv("TRIM_OPEN_SOCKET", "/tmp/x.socket")
	t.Setenv("TRIM_OPEN_ENDPOINT", "http://localhost/api/v1/other")
	t.Setenv("TRIM_APP_NAME", "otherapp")
	c := NewFromEnv(nil)
	if c.socketPath != "/tmp/x.socket" || c.endpoint != "http://localhost/api/v1/other" || c.appName != "otherapp" {
		t.Fatalf("环境覆盖没生效：%s %s %s", c.socketPath, c.endpoint, c.appName)
	}
}

var _ = os.Getenv
