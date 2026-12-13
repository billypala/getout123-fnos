package cloud

import (
	"errors"
	"fmt"
	"strings"
)

// ErrorKind 与 CONTRACT.md 的错误码表对齐。前端只看 code。
type ErrorKind string

const (
	KindNoLogin     ErrorKind = "NO_LOGIN"
	KindTraffic5113 ErrorKind = "TRAFFIC_5113"
	// KindNotEligible 表示文件不在免费范围（非本人首传）。这是**窗口内**收到 5113 时的语义，
	// 和"现在不在闲时"不是一回事：等到下个窗口结果一样，必须终止重试。
	KindNotEligible ErrorKind = "NOT_ELIGIBLE"
	// KindInsufficientTraffic 表示用户授权了扣流量，但余额不够付这个文件。
	KindInsufficientTraffic ErrorKind = "INSUFFICIENT_TRAFFIC"
	// KindPaidDownloadFailed 表示用户授权了扣流量、余额也够，
	// 但 123 仍拒绝（没有公开的付费参数，需要网页端那种确认流程）。
	KindPaidDownloadFailed ErrorKind = "PAID_DOWNLOAD_FAILED"
	KindRiskControl        ErrorKind = "RISK_CONTROL"
	KindNotInWindow        ErrorKind = "NOT_IN_WINDOW"
	KindDiskFull           ErrorKind = "DISK_FULL"
	KindBadPath            ErrorKind = "BAD_PATH"
	KindSignChanged        ErrorKind = "SIGN_CHANGED"
	KindNotFound           ErrorKind = "NOT_FOUND"
	KindUpstream           ErrorKind = "UPSTREAM"
	KindRateLimited        ErrorKind = "RATE_LIMITED"
	KindAborted            ErrorKind = "ABORTED"
)

// Error 是 cloud 层唯一的错误表现形式，调用方只认 Kind。
type Error struct {
	Kind       ErrorKind
	Code       int
	HTTPStatus int
	Msg        string
	signRetry  bool // 内部用：带签名重试是否有意义
}

func (e *Error) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("%s（code=%d）：%s", e.Kind, e.Code, e.Msg)
	}
	return fmt.Sprintf("%s：%s", e.Kind, e.Msg)
}

// KindOf 取错误分类，非 cloud 错误一律当上游异常。
func KindOf(err error) ErrorKind {
	if err == nil {
		return ""
	}
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Kind
	}
	return KindUpstream
}

func asError(err error, target **Error) bool {
	if err == nil {
		return false
	}
	var ce *Error
	if errors.As(err, &ce) {
		*target = ce
		return true
	}
	return false
}

// classifyCode 把 123 的业务码翻译成契约里的错误码。
func classifyCode(env envelope) *Error {
	e := &Error{Code: env.Code, Msg: env.Message}
	if e.Msg == "" {
		e.Msg = "123 返回错误"
	}
	switch env.Code {
	case 401, 403:
		e.Kind, e.signRetry = KindNoLogin, true
	case 20101:
		// 123 网页端在 token 失效时返回 20101「未登录」，而不是 401/403。
		// 这条必须单独登记，否则会被当成"接口变更"（实测踩过）。
		e.Kind, e.signRetry = KindNoLogin, true
	case 5113:
		e.Kind = KindTraffic5113
	case 5066:
		e.Kind = KindNotFound
	case 429:
		e.Kind = KindRateLimited
	default:
		// 未登记的业务码：先按"接口可能变了"处理，并允许带签名再试一次。
		// 但只要 message 明说是登录问题，一律按登录失效处理——这类码 123 会随时新增，
		// 靠枚举永远追不全，靠文案判断才稳。误报成"接口已变更"会把用户带偏。
		if isLoginMessage(e.Msg) {
			e.Kind, e.signRetry = KindNoLogin, true
		} else {
			e.Kind, e.signRetry = KindSignChanged, true
		}
	}
	return e
}

// isLoginMessage 判断 123 的报错文案是不是在说"登录态没了"。
func isLoginMessage(msg string) bool {
	m := strings.ToLower(msg)
	for _, k := range []string{
		"未登录", "请登录", "请先登录", "登录已", "登录态", "登录过期", "重新登录",
		"not login", "login expired", "unauthorized", "invalid token", "token expired",
	} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	if s == "" {
		s = "(空响应)"
	}
	return s
}
