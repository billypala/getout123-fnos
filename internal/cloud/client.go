// Package cloud 封装 123 网盘的真实接口。
//
// 三个要点：
//  1. 固定请求头（platform/app-version/origin/referer/UA）。
//  2. 先不带签名请求，401/403 或 code 非 0 时再带签名重试一次（新旧机制兼容）。
//  3. 限流：file/list 3 req/s、download_info 5 req/s；429 指数退避 1/2/4/8s，上限 60s。
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// 接口域名。
const (
	HostUser = "https://user.123pan.cn"
	HostYun  = "https://yun.123pan.cn"

	// WebOrigin 是 123 网页版地址，签名与 Referer 都要用。
	WebOrigin = "https://www.123pan.com"

	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0"
)

// Client 是 123 接口客户端。并发安全。
type Client struct {
	hc         *http.Client
	noRedirect *http.Client

	mu     sync.RWMutex
	token  string
	signed bool // 已确认必须签名（成功过一次就锁住，避免每次多打一次请求）

	// userBase/yunBase 是实际请求的基址。默认是真实的 123 域名；
	// 环境变量 GETOUT_123_USER_BASE / GETOUT_123_YUN_BASE 只用于自动化验收时
	// 指向本地 mock（不设置时行为与生产完全一致）。
	userBase string
	yunBase  string

	listBucket *bucket
	dlBucket   *bucket
	// trafficBucket 预检专用：5 req/s，保证两次预检之间至少 200ms。
	// 和 list 的限流分开算，避免互相挤占。
	trafficBucket *bucket

	// 扫描进度（单次扫描一份，纯内存，供 /api/files/scan-progress 读取）
	scanCounters

	logf func(format string, args ...any)
	// onNoLogin 在"带着 token 请求却被判未登录"时回调一次。
	// 上层用它把 tokenState 置成 expired 并持久化——否则界面会一直显示"已登录"。
	onNoLogin func()
}

// New 创建客户端。
func New() *Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second,
	}
	c := &Client{
		hc:            &http.Client{Transport: tr}, // 长下载不能设总超时
		noRedirect:    &http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		listBucket:    newBucket(3),
		dlBucket:      newBucket(5),
		trafficBucket: newBucketBurst(5, 1), // 严格 200ms 间隔，不连发
		userBase:      HostUser,
		yunBase:       HostYun,
	}
	if v := strings.TrimSpace(os.Getenv("GETOUT_123_USER_BASE")); v != "" {
		c.userBase = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("GETOUT_123_YUN_BASE")); v != "" {
		c.yunBase = strings.TrimRight(v, "/")
	}
	return c
}

// SetYunBase 把云盘基址换掉。只给测试用（把 123 域名指向本地 mock）。
func (c *Client) SetYunBase(base string) {
	c.mu.Lock()
	c.yunBase = strings.TrimRight(base, "/")
	c.mu.Unlock()
}

// SetUserBase 把用户中心基址换掉。只给测试用。
func (c *Client) SetUserBase(base string) {
	c.mu.Lock()
	c.userBase = strings.TrimRight(base, "/")
	c.mu.Unlock()
}

// UserBase 当前使用的用户中心基址。
func (c *Client) UserBase() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.userBase
}

// YunBase 当前使用的云盘基址。
func (c *Client) YunBase() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.yunBase
}

// SetLogger 注入日志函数（可为 nil）。
func (c *Client) SetLogger(f func(format string, args ...any)) {
	c.mu.Lock()
	c.logf = f
	c.mu.Unlock()
}

func (c *Client) log(format string, args ...any) {
	c.mu.RLock()
	f := c.logf
	c.mu.RUnlock()
	if f != nil {
		f(format, args...)
	}
}

// SetTrafficIntervalForTest 调整预检的最小间隔。**只给测试用**：
// 生产固定 200ms（123 的预检接口很敏感），测试里调小是为了让 200 项的分页用例跑得快。
// 真实间隔由 TestPrecheckPerFileRequests 的耗时兜底验证。
func (c *Client) SetTrafficIntervalForTest(d time.Duration) {
	if d <= 0 {
		d = 200 * time.Millisecond
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trafficBucket = newBucketBurst(1.0/d.Seconds(), 1)
}

// SetOnNoLogin 注册"token 被判失效"的回调（只在带 token 的请求上触发）。
func (c *Client) SetOnNoLogin(f func()) {
	c.mu.Lock()
	c.onNoLogin = f
	c.mu.Unlock()
}

// SetToken 设置登录 token（空串表示未登录）。
func (c *Client) SetToken(tok string) {
	c.mu.Lock()
	c.token = tok
	c.mu.Unlock()
}

// Token 当前 token。
func (c *Client) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

func (c *Client) signRequired() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.signed
}

func (c *Client) latchSign() {
	c.mu.Lock()
	c.signed = true
	c.mu.Unlock()
}

// callOpts 描述一次请求。
type callOpts struct {
	method  string
	url     string
	path    string // 参与签名的路径（不含 query）
	body    []byte
	needTok bool
	bucket  *bucket
	header  map[string]string
	// tolerate 为 true 时 code 非 0 也不报错，原样返回整个信封。
	// 扫码轮询用得上：未扫码时 123 会用非 0 code 表示"还没好"。
	tolerate bool
	// noSignRetry 为 true 时不因为 code 非 0 再带签名重试一次。
	// 预检这类只读查询用得上：失败就如实报错，别让一次失败变成两次请求。
	noSignRetry bool
}

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// call 发请求并处理签名重试与 429 退避。
func (c *Client) call(ctx context.Context, o callOpts) (json.RawMessage, error) {
	// 未登录就别去排队占限流配额了：这个请求根本不会发出去。
	// （真机场景：456 条任务在没有登录态时各自等 200ms 才报未登录，纯属浪费。）
	if o.needTok && c.Token() == "" {
		return nil, &Error{Kind: KindNoLogin, Msg: "未登录"}
	}
	if o.bucket != nil {
		if err := o.bucket.Wait(ctx); err != nil {
			return nil, err
		}
	}
	signed := c.signRequired()
	backoffStep := 0
	for attempt := 0; attempt < 6; attempt++ {
		data, err := c.once(ctx, o, signed)
		if err == nil {
			if signed {
				c.latchSign()
			}
			return data, nil
		}
		var ce *Error
		if !asError(err, &ce) {
			return nil, err
		}
		switch ce.Kind {
		case KindRateLimited:
			// 429 退避：1s -> 2s -> 4s -> 8s，累计约 15 秒后放弃。
			// 上限刻意压得比"封顶 60s"小：调用方多半在等结果（体积扫描是后台任务，
			// 但用户界面在等进度），干等一分钟体验很差；放弃后由上层重试或报错。
			if backoffStep >= maxRateLimitRetries {
				return nil, ce
			}
			d := time.Duration(1<<backoffStep) * time.Second
			backoffStep++
			c.log("123 限流，%s 后重试（第 %d 次）", d, attempt+1)
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
			continue
		}
		if !signed && ce.signRetry && !o.noSignRetry {
			signed = true
			continue
		}
		c.noteNoLogin(ce)
		return nil, err
	}
	return nil, &Error{Kind: KindRateLimited, Msg: "123 持续限流，稍后再试"}
}

// noteNoLogin 带 token 的请求被判未登录时，通知上层 token 已失效。
func (c *Client) noteNoLogin(err *Error) {
	if err == nil || err.Kind != KindNoLogin {
		return
	}
	if c.Token() == "" {
		return // 本来就没 token，不算"过期"
	}
	c.mu.RLock()
	f := c.onNoLogin
	c.mu.RUnlock()
	if f != nil {
		f()
	}
}

// once 发一次请求。不重试，只负责解析和分类错误。
func (c *Client) once(ctx context.Context, o callOpts, signed bool) (json.RawMessage, error) {
	rawurl := o.url
	if signed {
		rawurl = appendSign(rawurl, o.path, time.Now())
	}
	var bodyReader io.Reader
	if len(o.body) > 0 {
		bodyReader = bytes.NewReader(o.body)
	}
	req, err := http.NewRequestWithContext(ctx, o.method, rawurl, bodyReader)
	if err != nil {
		return nil, &Error{Kind: KindBadPath, Msg: err.Error()}
	}
	req.Header.Set("platform", "web")
	req.Header.Set("app-version", "3")
	req.Header.Set("origin", WebOrigin)
	req.Header.Set("referer", WebOrigin+"/")
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("accept", "application/json, text/plain, */*")
	for k, v := range o.header {
		req.Header.Set(k, v)
	}
	if len(o.body) > 0 {
		req.Header.Set("content-type", "application/json")
	}
	if o.needTok {
		tok := c.Token()
		if tok == "" {
			return nil, &Error{Kind: KindNoLogin, Msg: "未登录"}
		}
		req.Header.Set("authorization", "Bearer "+tok)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Kind: KindUpstream, Msg: "请求 123 失败：" + err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, &Error{Kind: KindRateLimited, HTTPStatus: resp.StatusCode, Msg: "HTTP 429"}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &Error{Kind: KindNoLogin, HTTPStatus: resp.StatusCode, Msg: "登录态失效，请重新扫码", signRetry: true}
	}
	if resp.StatusCode >= 400 {
		return nil, &Error{Kind: KindUpstream, HTTPStatus: resp.StatusCode, Msg: snippet(raw)}
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &Error{Kind: KindSignChanged, Msg: "返回不是 JSON：" + snippet(raw), signRetry: true}
	}
	if env.Code != 0 {
		if o.tolerate {
			return raw, nil
		}
		return nil, classifyCode(env)
	}
	return env.Data, nil
}
