package api

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
)

const (
	// qrPollInterval 后端自己查 123 的间隔。前端不再承担轮询责任。
	qrPollInterval = 2 * time.Second
	// qrPollDeadline 比 123 二维码自身的 3 分钟长得多：
	// 用户经常是二维码"过期"之后才在手机上点确认，多等 7 分钟能救回这类登录。
	qrPollDeadline = 10 * time.Minute
)

// qrPollFn 是查扫码状态的函数，抽出来是为了单测能注入假实现。
type qrPollFn func(ctx context.Context, uniID string) (cloud.QRPoll, error)

// loginSession 由后端持有扫码会话。
//
// 为什么要搬到这里：原来前端轮询到 status=4 就停止调用，
// 而用户往往在那之后才在手机上点"确认登录"，后端从此再也不会去查，
// token 永远拿不到，只能靠用户手动刷新去撞一次。
//
// 现在：start 之后后端每 2 秒自己查，直到登录成功 / 取消 / 失效 / 超过 10 分钟。
// poll 接口只读本地内存，前端 2 秒调一次也不会打到 123。
type loginSession struct {
	poll     qrPollFn
	onToken  func(token string) error
	logf     func(format string, args ...any)
	interval time.Duration
	deadline time.Duration

	mu       sync.Mutex
	gen      int // 会话代号，旧 goroutine 不许写新会话的状态
	uniID    string
	status   int
	loggedIn bool
	lastErr  string
	active   bool
	cancel   context.CancelFunc
	done     chan struct{}
}

func newLoginSession(poll qrPollFn, onToken func(string) error, logf func(string, ...any)) *loginSession {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &loginSession{
		poll:     poll,
		onToken:  onToken,
		logf:     logf,
		interval: qrPollInterval,
		deadline: qrPollDeadline,
	}
}

// Start 开一个新会话。若已有会话在跑，先取消它，避免两个轮询并存互相覆盖。
func (s *loginSession) Start(uniID string) {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.gen++
	gen := s.gen
	s.uniID = uniID
	s.status = 0
	s.loggedIn = false
	s.lastErr = ""
	s.active = true
	ctx, cancel := context.WithTimeout(context.Background(), s.deadline)
	s.cancel = cancel
	done := make(chan struct{})
	s.done = done
	s.mu.Unlock()

	go s.loop(ctx, gen, uniID, done)
	s.logf("开始轮询扫码状态（每 %s 一次，最长 %s）：uniID=%s", s.interval, s.deadline, uniID)
}

// Stop 结束当前会话并等 goroutine 退出。进程退出、退出登录、手工贴 token 都会调它。
func (s *loginSession) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.active = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// 轮询请求带 ctx，正常会在毫秒级返回；这里只是兜底，绝不无限等。
		}
	}
}

// Snapshot 只读本地状态，不发任何外部请求。
func (s *loginSession) Snapshot() (status int, loggedIn bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active && !s.loggedIn {
		// 从来没开过、或会话已结束且没登上：告诉前端这个码已经不能用了。
		return 4, false
	}
	return s.status, s.loggedIn
}

// Loop 主循环：每 interval 查一次，直到终态。
func (s *loginSession) loop(ctx context.Context, gen int, uniID string, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(s.interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			s.finishOnCtx(gen, ctx.Err())
			return
		case <-t.C:
		}

		qp, err := s.poll(ctx, uniID)
		if err != nil {
			if ctx.Err() != nil {
				s.finishOnCtx(gen, ctx.Err())
				return
			}
			s.setErr(gen, err)
			continue // 网络抖一下不该把登录流程打断，等到 10 分钟再说
		}
		if !s.apply(gen, qp) {
			return
		}
	}
}

// apply 应用一次查询结果，返回 false 表示已经到终态。
func (s *loginSession) apply(gen int, qp cloud.QRPoll) bool {
	s.mu.Lock()
	if gen != s.gen {
		s.mu.Unlock()
		return false // 这是旧会话的迟到结果，丢掉
	}
	prev := s.status
	s.status = qp.Status
	s.lastErr = ""
	s.mu.Unlock()
	if prev != qp.Status {
		s.logf("扫码状态变化：%d -> %d", prev, qp.Status)
	}

	if qp.Status == 2 || qp.Status == 4 {
		s.logf("扫码会话结束：status=%d", qp.Status)
		return false
	}
	if !qp.LoggedIn || qp.Token == "" {
		return true
	}

	// 登录成功：加密落盘 + 更新客户端 token。
	if err := s.onToken(qp.Token); err != nil {
		s.mu.Lock()
		if gen == s.gen {
			s.lastErr = err.Error()
			s.status = 4
			s.active = false
		}
		s.mu.Unlock()
		s.logf("扫码成功但保存 token 失败：%v", err)
		return false
	}
	s.mu.Lock()
	if gen == s.gen {
		s.status = 3
		s.loggedIn = true
		s.active = false
	}
	s.mu.Unlock()
	s.logf("扫码登录成功，token 已加密落盘")
	return false
}

func (s *loginSession) setErr(gen int, err error) {
	s.mu.Lock()
	if gen == s.gen {
		s.lastErr = err.Error()
	}
	s.mu.Unlock()
	s.logf("扫码轮询出错（2 秒后重试）：%v", err)
}

// finishOnCtx ctx 结束：超时要标失效，被取消（换码/退出/关机）则安静收尾。
func (s *loginSession) finishOnCtx(gen int, ctxErr error) {
	timeout := errors.Is(ctxErr, context.DeadlineExceeded)
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.gen {
		return
	}
	s.active = false
	if timeout && !s.loggedIn {
		s.status = 4
		s.logf("扫码会话超时（%s）未完成登录，标记为失效", s.deadline)
	}
}
