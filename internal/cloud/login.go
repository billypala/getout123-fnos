package cloud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// QRContent 生成要编进二维码的字符串。
//
// 这是整个项目的命门：env=production / source=123pan / type=login 三个参数缺任何一个，
// 123 App 都不会当成登录码，会直接当普通链接打开跳到别的页面。
func QRContent(uniID string) string {
	return "https://yun.123pan.cn/wx-app-login.html?env=production&uniID=" + url.QueryEscape(uniID) + "&source=123pan&type=login"
}

// QRStart 申请一个登录二维码。
func (c *Client) QRStart(ctx context.Context) (string, error) {
	data, err := c.call(ctx, callOpts{
		method: "GET",
		url:    c.UserBase() + "/api/user/qr-code/generate",
		path:   "/api/user/qr-code/generate",
	})
	if err != nil {
		return "", err
	}
	m := toMap(data)
	uniID, ok := pickStr(m, "uniID", "uniId", "uniid", "id", "uniqueId")
	if !ok {
		return "", &Error{Kind: KindSignChanged, Msg: "生成登录码的返回里没有 uniID：" + snippet(data)}
	}
	return uniID, nil
}

// QRPoll 轮询扫码结果。
// status：0 等待扫码 / 1 已扫码待确认 / 2 已取消 / 3 已登录 / 4 已失效
type QRPoll struct {
	Status   int
	LoggedIn bool
	Token    string
	Message  string
}

// PollQR 查询扫码状态。未扫码时 123 可能用非 0 code 表达，这里按 tolerate 处理。
func (c *Client) PollQR(ctx context.Context, uniID string) (QRPoll, error) {
	raw, err := c.call(ctx, callOpts{
		method:   "GET",
		url:      c.UserBase() + "/api/user/qr-code/result?uniID=" + url.QueryEscape(uniID),
		path:     "/api/user/qr-code/result",
		tolerate: true,
	})
	if err != nil {
		return QRPoll{}, err
	}
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(raw, &env)

	payload := toMap(env.Data)
	// 有些版本 data 直接就是字符串/空，兜底用整个信封。
	if payload == nil {
		payload = toMap(raw)
	}

	out := QRPoll{Message: env.Message}
	if st, ok := pickInt(payload, "status", "state", "scanStatus", "loginStatus", "result", "loginState"); ok {
		out.Status = int(st)
	} else if env.Code != 0 {
		// 没有 status 字段时按提示文案猜：取消 / 失效 / 其余当等待。
		msg := env.Message
		switch {
		case strings.Contains(msg, "取消") || strings.Contains(strings.ToLower(msg), "cancel"):
			out.Status = 2
		case strings.Contains(msg, "失效") || strings.Contains(msg, "过期") || strings.Contains(strings.ToLower(msg), "expire"):
			out.Status = 4
		default:
			out.Status = 0
		}
	}
	if tok, ok := pickStr(payload, "token", "accessToken", "access_token", "authorization", "jwt", "Authorization"); ok {
		out.Token = tok
		out.Status = 3
	}
	if out.Status == 3 && out.Token == "" {
		// 状态说登录了但没给 token：留个明确的错误，别让前端空转。
		return out, &Error{Kind: KindSignChanged, Msg: "扫码已确认但没有拿到 token：" + snippet(raw)}
	}
	out.LoggedIn = out.Status == 3 && out.Token != ""
	return out, nil
}

// Account 账号信息。
type Account struct {
	LoggedIn bool   `json:"loggedIn"`
	Nickname string `json:"nickname"`
	Used     int64  `json:"used"`
	Total    int64  `json:"total"`
}

// UserInfo 拉取账号信息（昵称、已用/总空间）。用于校验 token 是否有效。
func (c *Client) UserInfo(ctx context.Context) (Account, error) {
	data, err := c.call(ctx, callOpts{
		method:  "GET",
		url:     c.YunBase() + "/b/api/user/info",
		path:    "/b/api/user/info",
		needTok: true,
	})
	if err != nil {
		return Account{}, err
	}
	m := toMap(data)
	acct := Account{LoggedIn: true}
	if v, ok := pickStr(m, "nickname", "nickName", "nick", "userName", "userNme", "name", "phone", "mobile", "account", "mail"); ok {
		acct.Nickname = v
	}
	if v, ok := pickInt(m, "used", "usedSpace", "useSpace", "spaceUsed", "usedSize", "usedStorage"); ok {
		acct.Used = v
	}
	if v, ok := pickInt(m, "total", "totalSpace", "spacePermanent", "totalSize", "totalStorage", "capacity"); ok {
		acct.Total = v
	}
	return acct, nil
}

// CheckToken 用账号信息接口验证 token 是否可用。
func (c *Client) CheckToken(ctx context.Context, tok string) (Account, error) {
	old := c.Token()
	c.SetToken(tok)
	defer func() {
		// 调用方决定是否保留；这里只负责验证，不留下副作用。
		c.SetToken(old)
	}()
	acct, err := c.UserInfo(ctx)
	if err != nil {
		return Account{}, err
	}
	if acct.Nickname == "" {
		acct.Nickname = fmt.Sprintf("已登录（%s）", mask(tok))
	}
	return acct, nil
}

func mask(tok string) string {
	if len(tok) <= 8 {
		return "token"
	}
	return tok[:8] + "..."
}

// TokenHeader 给下载用的 Referer/UA 暴露一份，避免各处硬编码。
func UA() string { return userAgent }
