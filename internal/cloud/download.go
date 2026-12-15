package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrRangeNotSatisfiable 服务器说这个 Range 越界（断点比文件还大时会出现）。
var ErrRangeNotSatisfiable = errors.New("range not satisfiable")

// DownloadTarget 取下载地址需要的字段，全部来自列表接口。
type DownloadTarget struct {
	FileID    int64
	Etag      string
	Name      string
	S3KeyFlag string
	Size      int64
	Type      int
}

// DownloadURL 第一步：向 123 换一个带签名的下载地址。
func (c *Client) DownloadURL(ctx context.Context, t DownloadTarget) (string, error) {
	body, err := json.Marshal(map[string]any{
		"driveId":   0,
		"etag":      t.Etag,
		"fileId":    t.FileID,
		"fileName":  t.Name,
		"s3keyFlag": t.S3KeyFlag,
		"size":      t.Size,
		"type":      t.Type,
	})
	if err != nil {
		return "", err
	}
	data, err := c.call(ctx, callOpts{
		method:  "POST",
		url:     c.YunBase() + "/b/api/file/download_info",
		path:    "/b/api/file/download_info",
		body:    body,
		needTok: true,
		bucket:  c.dlBucket,
	})
	if err != nil {
		return "", err
	}
	m := toMap(data)
	u, ok := pickStr(m, "DownloadUrl", "downloadUrl", "downloadURL", "url", "Url")
	if !ok {
		return "", &Error{Kind: KindSignChanged, Msg: "取下载地址的返回里没有 DownloadUrl：" + snippet(data)}
	}
	u = strings.ReplaceAll(u, "\\u0026", "&")
	return u, nil
}

// ResolveDirect 第二步：拿到 CDN 直链。
// 先去 params（base64）里取真实地址，再用不跟随重定向的客户端读出 Location。
func (c *Client) ResolveDirect(ctx context.Context, dlURL string) (string, error) {
	cur := dlURL
	if dec, ok := decodeParams(dlURL); ok {
		cur = dec
	}

	for hop := 0; hop < 5; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		if err != nil {
			return "", &Error{Kind: KindUpstream, Msg: "下载地址不合法：" + err.Error()}
		}
		req.Header.Set("user-agent", userAgent)
		req.Header.Set("referer", WebOrigin+"/")
		req.Header.Set("accept", "*/*")
		// 有些 CDN 节点不带登录态就返回非标准的 210（既不是 3xx 也没有 Location），
		// 两种常见认法都带上：Authorization 头，以及 123 网页端用的 sso-token Cookie。
		if tok := c.Token(); tok != "" {
			req.Header.Set("authorization", "Bearer "+tok)
			req.Header.Set("cookie", "sso-token="+tok)
		}

		resp, err := c.noRedirect.Do(req)
		if err != nil {
			return "", &Error{Kind: KindUpstream, Msg: "解析下载地址失败：" + err.Error()}
		}
		loc := resp.Header.Get("Location")
		code := resp.StatusCode
		// 只保留少量正文用于诊断非预期的状态码；正常情况下丢弃，避免把整个文件拉下来。
		// 审核/工单里出现过「解析下载地址返回 HTTP 210」，而 210 不是标准码，
		// 必须记下 123 实际返回了什么，才能判断是「非标准跳转」还是「业务提示」。
		peek, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		// 带有效 Location 就跟随，不限定 3xx：部分 CDN 用 2xx/非标准码 + Location 做跳转。
		if loc != "" && (strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://") || strings.HasPrefix(loc, "/")) {
			next, err := resolveRef(cur, loc)
			if err != nil {
				return "", &Error{Kind: KindUpstream, Msg: "重定向地址不合法：" + err.Error()}
			}
			c.log("下载地址解析：HTTP %d 带 Location，跟随到 %s", code, maskURL(next))
			cur = next
			continue
		}

		switch {
		case code == http.StatusOK || code == http.StatusPartialContent:
			return cur, nil
		case code == http.StatusForbidden || code == http.StatusUnauthorized:
			return "", &Error{Kind: KindUpstream, HTTPStatus: code, Msg: "CDN 拒绝访问，可能需要重新登录"}
		default:
			// 诊断日志：记录状态码、Content-Type、正文片段（可能含 123 的业务提示）。
			c.log("下载地址解析异常：HTTP %d content-type=%s location=%q body=%q",
				code, resp.Header.Get("Content-Type"), loc, string(clip(peek, 512)))
			msg := fmt.Sprintf("解析下载地址返回 HTTP %d", code)
			// 把 123 返回的正文摘要带进错误信息：界面上直接能看到它说了什么，
			// 不用再去翻日志（比如 210 的正文里往往就是真正的原因）。
			if hint := strings.TrimSpace(string(clip(peek, 200))); hint != "" {
				msg += "：" + hint
			}
			return "", &Error{Kind: KindUpstream, HTTPStatus: code, Msg: msg}
		}
	}
	return "", &Error{Kind: KindUpstream, Msg: "下载地址重定向次数过多"}
}

// OpenRange 第三步：从 CDN 拉数据流。
// Range 请求的 Referer 必须是 CDN 自己的 scheme://host/，用 123 的域名会被 403。
func (c *Client) OpenRange(ctx context.Context, cdnURL string, offset int64) (io.ReadCloser, int64, error) {
	u, err := url.Parse(cdnURL)
	if err != nil {
		return nil, 0, &Error{Kind: KindUpstream, Msg: "CDN 地址不合法：" + err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cdnURL, nil)
	if err != nil {
		return nil, 0, &Error{Kind: KindUpstream, Msg: err.Error()}
	}
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("referer", u.Scheme+"://"+u.Host+"/")
	req.Header.Set("accept", "*/*")
	if offset > 0 {
		req.Header.Set("range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, &Error{Kind: KindUpstream, Msg: "下载请求失败：" + err.Error()}
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
		total := resp.ContentLength
		if resp.StatusCode == http.StatusPartialContent {
			if total > 0 {
				total += offset
			}
		}
		return resp.Body, total, nil
	case http.StatusRequestedRangeNotSatisfiable:
		_ = resp.Body.Close()
		return nil, 0, ErrRangeNotSatisfiable
	case http.StatusForbidden, http.StatusUnauthorized:
		_ = resp.Body.Close()
		return nil, 0, &Error{Kind: KindUpstream, HTTPStatus: resp.StatusCode, Msg: "CDN 拒绝访问，可能需要重新登录"}
	default:
		_ = resp.Body.Close()
		return nil, 0, &Error{Kind: KindUpstream, HTTPStatus: resp.StatusCode, Msg: fmt.Sprintf("CDN 返回 HTTP %d", resp.StatusCode)}
	}
}

// decodeParams 把 DownloadUrl 里 params 参数（base64）解成真实地址。
func decodeParams(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	q := u.Query()
	p := q.Get("params")
	if p == "" {
		return "", false
	}
	// query 解码会把 base64 的 '+' 变成空格，先还原再试各种编码。
	candidates := []string{p, strings.ReplaceAll(p, " ", "+")}
	encs := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, c := range candidates {
		for _, enc := range encs {
			if b, err := enc.DecodeString(strings.TrimSpace(c)); err == nil {
				s := strings.TrimSpace(string(b))
				if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
					return s, true
				}
			}
		}
	}
	return "", false
}

func resolveRef(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return b.ResolveReference(r).String(), nil
}

// clip 截断正文到 n 字节，避免把整个文件写进日志。
func clip(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return b[:n]
}

// maskURL 日志里只留 scheme+host，去掉签名的 query（里面有 token/sign，不能落日志）。
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	if u.Scheme == "" || u.Host == "" {
		return "<relative-url>"
	}
	return u.Scheme + "://" + u.Host + u.Path
}
