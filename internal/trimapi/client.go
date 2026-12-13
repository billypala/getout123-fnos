// Package trimapi 接入飞牛官方的「授权与文件」开放 API。
//
// 调用方式（官方文档规格，不要自创）：
//
//	走 Unix Socket: /var/run/trim_open_gateway_apiscope.socket
//	目标:          POST http://localhost/api/v1/trimapp
//	头:            Content-Type: application/json
//	               Authorization: Bearer $TRIM_API_TOKEN
//	体:            {"reqId":"1","req":"trim.xxx","appName":"getout123","data":{...}}
//	响应:          {"reqId":"1","code":0,"msg":"","data":{...}}，code != 0 即失败
//
// 这套 API 只在 fpk 环境存在（unix socket 与 TRIM_API_TOKEN 同时具备）。
// 桌面版没有 socket，必须优雅降级，而不是报 500。
package trimapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DefaultSocketPath 网关开放 API 的 unix socket 路径。
	DefaultSocketPath = "/var/run/trim_open_gateway_apiscope.socket"
	// DefaultEndpoint socket 上的目标地址。
	DefaultEndpoint = "http://localhost/api/v1/trimapp"
	// DefaultAppName 应用名，与 fpk 的 appname 一致。
	DefaultAppName = "getout123"

	// EnvToken 网关注入的调用令牌。
	EnvToken = "TRIM_API_TOKEN"
	// EnvSharePaths 应用自己的共享目录（永远可写）。
	EnvSharePaths = "TRIM_DATA_SHARE_PATHS"
	// EnvAccessiblePaths 网关注入的已授权目录。
	EnvAccessiblePaths = "TRIM_DATA_ACCESSIBLE_PATHS"

	// ScopeUserAccess 查询用户已授权目录的 scope。
	ScopeUserAccess = "trim.file.userAccess"
	// ScopeUserAcl 查询用户对目录读写的 scope。
	ScopeUserAcl = "trim.file.userAcl"
	// ScopePath 语义化路径（把 /vol2/1000 翻译成 存储空间2/我的文件）的 scope。
	ScopePath = "trim.file.path"
)

// 三个具体 req 名。
const (
	ReqAccessibleFolders = "trim.file.getUserAccessibleFolders"
	ReqCheckUserACL      = "trim.file.checkUserACL"
	ReqConvertPath       = "trim.file.convertPath"
)

// Client 是开放 API 客户端。
type Client struct {
	socketPath string
	endpoint   string
	appName    string
	token      string
	hc         *http.Client
	seq        atomic.Int64
	logf       func(format string, args ...any)
}

// NewFromEnv 按环境变量创建客户端。环境不满足时客户端仍然可用，
// 但 Available() 返回 false，调用方应当降级而不是报错。
func NewFromEnv(logf func(string, ...any)) *Client {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	c := &Client{
		socketPath: DefaultSocketPath,
		endpoint:   DefaultEndpoint,
		appName:    DefaultAppName,
		token:      strings.TrimSpace(os.Getenv(EnvToken)),
		logf:       logf,
	}
	if v := strings.TrimSpace(os.Getenv("TRIM_OPEN_SOCKET")); v != "" {
		c.socketPath = v
	}
	if v := strings.TrimSpace(os.Getenv("TRIM_OPEN_ENDPOINT")); v != "" {
		c.endpoint = v
	}
	if v := strings.TrimSpace(os.Getenv("TRIM_APP_NAME")); v != "" {
		c.appName = v
	}
	c.hc = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", c.socketPath)
			},
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
		},
		Timeout: 20 * time.Second,
	}
	return c
}

// Available 报告开放 API 是否可用，第二个返回值是原因（写日志用）。
func (c *Client) Available() (bool, string) {
	if c.token == "" {
		return false, "缺少 " + EnvToken + "（非 fpk 环境或网关未注入令牌）"
	}
	if _, err := os.Stat(c.socketPath); err != nil {
		return false, "网关 socket 不存在：" + c.socketPath + "（系统版本过低或非 fpk 环境）"
	}
	return true, ""
}

// ACL 是某个路径上的权限结果。
type ACL struct {
	Path      string `json:"path"`
	Readable  bool   `json:"readable"`
	Writable  bool   `json:"writable"`
	Deletable bool   `json:"deletable"`
}

// SemanticPath 是语义化路径。
type SemanticPath struct {
	Path         string `json:"path"`
	SemanticPath string `json:"semanticPath"`
}

type request struct {
	ReqID   string `json:"reqId"`
	Req     string `json:"req"`
	AppName string `json:"appName"`
	Data    any    `json:"data"`
}

type envelope struct {
	ReqID string          `json:"reqId"`
	Code  int             `json:"code"`
	Msg   string          `json:"msg"`
	Data  json.RawMessage `json:"data"`
}

// call 发一次开放 API 请求。code != 0 一律当作错误。
func (c *Client) call(ctx context.Context, req string, data any, out any) error {
	seq := c.seq.Add(1)
	body, err := json.Marshal(request{
		ReqID:   strconv.FormatInt(seq, 10),
		Req:     req,
		AppName: c.appName,
		Data:    data,
	})
	if err != nil {
		return fmt.Errorf("构造请求失败：%w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造请求失败：%w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return fmt.Errorf("调用开放 API 失败：%w", err)
	}
	defer resp.Body.Close()
	raw := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if rerr != nil {
			break
		}
		if len(raw) > 1<<20 {
			break
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("开放 API 返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("开放 API 返回不是 JSON：%s", strings.TrimSpace(string(raw)))
	}
	if env.Code != 0 {
		msg := env.Msg
		if msg == "" {
			msg = "（没有 msg）"
		}
		return fmt.Errorf("开放 API %s 返回 code=%d：%s", req, env.Code, msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("解析开放 API 数据失败：%w", err)
	}
	return nil
}

// GetUserAccessibleFolders 返回已授权给本应用的目录列表。
func (c *Client) GetUserAccessibleFolders(ctx context.Context, uid int64) ([]string, error) {
	var out struct {
		Paths []string `json:"paths"`
		Path  []string `json:"path"`
	}
	if err := c.call(ctx, ReqAccessibleFolders, map[string]any{"uid": uid}, &out); err != nil {
		return nil, err
	}
	paths := out.Paths
	if len(paths) == 0 {
		paths = out.Path
	}
	return paths, nil
}

// CheckUserACL 批量查询当前用户对若干路径的读写权限。
func (c *Client) CheckUserACL(ctx context.Context, uid int64, paths []string) ([]ACL, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var out []ACL
	if err := c.call(ctx, ReqCheckUserACL, map[string]any{"uid": uid, "path": paths}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ConvertPath 把底层路径翻译成语义化路径（存储空间2/我的文件/...）。
// language 必传，否则接口会报错。
func (c *Client) ConvertPath(ctx context.Context, paths []string) ([]SemanticPath, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var out struct {
		Status int            `json:"status"`
		Result []SemanticPath `json:"result"`
	}
	if err := c.call(ctx, ReqConvertPath, map[string]any{"path": paths, "language": "zh-CN"}, &out); err != nil {
		return nil, err
	}
	if out.Status != 0 {
		return nil, fmt.Errorf("convertPath 返回 status=%d", out.Status)
	}
	return out.Result, nil
}

// SplitPaths 把环境变量里的多路径字符串拆开。
// Linux 用 ':' 分隔（与 PATH 一致）；Windows 路径自带盘符冒号，不能用 ':'。
func SplitPaths(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r':
			return true
		case ':':
			return !isWindows()
		}
		return false
	})
	seen := map[string]bool{}
	var out []string
	for _, f := range fields {
		p := strings.TrimSpace(f)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}
