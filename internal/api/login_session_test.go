package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
)

// newTestSession 用极短的间隔/超时，让轮询逻辑能在毫秒级被测到。
func newTestSession(poll qrPollFn, onToken func(string) error) *loginSession {
	s := newLoginSession(poll, onToken, nil)
	s.interval = 5 * time.Millisecond
	s.deadline = 300 * time.Millisecond
	return s
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("超时未满足条件：%s", msg)
}

// 核心场景：用户晚确认。前端早就停止轮询了，后端仍要自己查到登录成功。
func TestLoginSessionPollsUntilLogin(t *testing.T) {
	var calls atomic.Int32
	var gotToken atomic.Value
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		n := calls.Add(1)
		switch {
		case n <= 2:
			return cloud.QRPoll{Status: 0}, nil // 还没扫
		case n == 3:
			return cloud.QRPoll{Status: 1}, nil // 扫了待确认
		default:
			return cloud.QRPoll{Status: 3, LoggedIn: true, Token: "tok-abc"}, nil
		}
	}
	s := newTestSession(poll, func(tok string) error {
		gotToken.Store(tok)
		return nil
	})
	defer s.Stop()

	s.Start("uni-1")
	waitFor(t, 2*time.Second, func() bool {
		v, _ := gotToken.Load().(string)
		return v == "tok-abc"
	}, "后端应该自己查到登录成功并落盘 token")

	st, loggedIn := s.Snapshot()
	if !loggedIn || st != 3 {
		t.Fatalf("登录后快照应为 (3,true)，实际 (%d,%v)", st, loggedIn)
	}
	if calls.Load() < 4 {
		t.Fatalf("应该持续轮询到成功，实际只查了 %d 次", calls.Load())
	}
}

// 用户取消 / 码失效：结束轮询，别一直打 123。
func TestLoginSessionStopsOnExpired(t *testing.T) {
	var calls atomic.Int32
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		calls.Add(1)
		return cloud.QRPoll{Status: 4}, nil
	}
	s := newTestSession(poll, func(string) error { t.Fatal("失效不该落盘 token"); return nil })
	defer s.Stop()

	s.Start("uni-2")
	waitFor(t, time.Second, func() bool {
		st, _ := s.Snapshot()
		return st == 4
	}, "应该标记为失效")

	// 再等几个周期，确认真的停了
	before := calls.Load()
	time.Sleep(60 * time.Millisecond)
	if after := calls.Load(); after != before {
		t.Fatalf("失效后不该继续轮询，%d -> %d", before, after)
	}
}

// 超过 10 分钟（测试里压到 300ms）没登录，标失效并结束。
func TestLoginSessionDeadline(t *testing.T) {
	var calls atomic.Int32
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		calls.Add(1)
		return cloud.QRPoll{Status: 0}, nil
	}
	s := newTestSession(poll, func(string) error { return nil })
	defer s.Stop()

	s.Start("uni-3")
	waitFor(t, 2*time.Second, func() bool {
		st, loggedIn := s.Snapshot()
		return st == 4 && !loggedIn
	}, "超时后应标记失效")

	before := calls.Load()
	time.Sleep(60 * time.Millisecond)
	if after := calls.Load(); after != before {
		t.Fatalf("超时后不该继续轮询，%d -> %d", before, after)
	}
}

// 重新生成二维码：旧会话必须被终止，不能两个轮询并存互相覆盖。
func TestLoginSessionNewStartCancelsOld(t *testing.T) {
	var mu sync.Mutex
	callsByUni := map[string]int{}
	var saved []string

	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		mu.Lock()
		callsByUni[uniID]++
		mu.Unlock()
		if uniID == "uni-new" {
			return cloud.QRPoll{Status: 3, LoggedIn: true, Token: "tok-new"}, nil
		}
		return cloud.QRPoll{Status: 0}, nil
	}
	s := newTestSession(poll, func(tok string) error {
		mu.Lock()
		saved = append(saved, tok)
		mu.Unlock()
		return nil
	})
	defer s.Stop()

	s.Start("uni-old")
	time.Sleep(30 * time.Millisecond)
	s.Start("uni-new")

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(saved) == 1
	}, "新会话应该登录成功")

	mu.Lock()
	oldCalls := callsByUni["uni-old"]
	savedCopy := append([]string(nil), saved...)
	mu.Unlock()
	if len(savedCopy) != 1 || savedCopy[0] != "tok-new" {
		t.Fatalf("只该保存新会话的 token，实际 %v", savedCopy)
	}

	// 旧会话不能再产生新的轮询
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	oldCallsAfter := callsByUni["uni-old"]
	mu.Unlock()
	if oldCallsAfter != oldCalls {
		t.Fatalf("旧会话应已终止，%d -> %d", oldCalls, oldCallsAfter)
	}
}

// Stop 要能立刻收尾（进程退出/退出登录），并且之后快照是失效态。
func TestLoginSessionStopIsGraceful(t *testing.T) {
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		return cloud.QRPoll{Status: 0}, nil
	}
	s := newTestSession(poll, func(string) error { return nil })
	s.Start("uni-4")
	time.Sleep(20 * time.Millisecond)

	done := make(chan struct{})
	go func() { s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 不应该卡住")
	}
	if st, loggedIn := s.Snapshot(); st != 4 || loggedIn {
		t.Fatalf("停掉后快照应为 (4,false)，实际 (%d,%v)", st, loggedIn)
	}
	// 重复 Stop 不应 panic
	s.Stop()
}

// 没开过会话时 poll 直接告诉前端"这个码不能用"。
func TestLoginSessionNoSession(t *testing.T) {
	s := newTestSession(func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		return cloud.QRPoll{}, nil
	}, func(string) error { return nil })
	if st, loggedIn := s.Snapshot(); st != 4 || loggedIn {
		t.Fatalf("没有会话时应为 (4,false)，实际 (%d,%v)", st, loggedIn)
	}
}

// 落盘失败要如实反映，不能假装登录成功。
func TestLoginSessionTokenSaveFailure(t *testing.T) {
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		return cloud.QRPoll{Status: 3, LoggedIn: true, Token: "tok-x"}, nil
	}
	s := newTestSession(poll, func(string) error { return errors.New("磁盘满") })
	defer s.Stop()

	s.Start("uni-5")
	waitFor(t, 2*time.Second, func() bool {
		st, loggedIn := s.Snapshot()
		return st == 4 && !loggedIn
	}, "落盘失败不该标记成已登录")
}

// 网络抖动不该中断登录流程（等到超时为止）。
func TestLoginSessionToleratesTransientErrors(t *testing.T) {
	var calls atomic.Int32
	var got atomic.Value
	poll := func(ctx context.Context, uniID string) (cloud.QRPoll, error) {
		n := calls.Add(1)
		if n <= 3 {
			return cloud.QRPoll{}, errors.New("临时网络错误")
		}
		return cloud.QRPoll{Status: 3, LoggedIn: true, Token: "tok-ok"}, nil
	}
	s := newTestSession(poll, func(tok string) error { got.Store(tok); return nil })
	defer s.Stop()

	s.Start("uni-6")
	waitFor(t, 2*time.Second, func() bool {
		v, _ := got.Load().(string)
		return v == "tok-ok"
	}, "几次网络错误后仍应成功登录")
}
