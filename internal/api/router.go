// Package api 把 CONTRACT.md 里的端点逐个接上。这里只做三件事：
// 解析/校验入参 -> 调 cloud 或 engine -> 组装响应。不写业务规则，不碰 SQL/文件细节。
package api

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/internal/trimapi"
)

// Options 服务装配参数。
type Options struct {
	Version     string
	Build       string
	Platform    string
	FPK         bool     // fpk 版由应用中心管理进程，不允许自己退出
	CORSOrigins []string // 允许的来源，为空时只允许同源（不下发 CORS 头）
	Quit        func()   // 桌面版退出进程
	Logf        func(format string, args ...any)
}

// Server 把所有依赖注入 handler。
type Server struct {
	st  *store.Store
	en  *engine.Engine
	cl  *cloud.Client
	clk *clock.Clock
	opt Options

	mu        sync.RWMutex
	acct      cloud.Account
	acctAt    time.Time
	diskPath  string
	diskFree  int64
	diskTotal int64
	diskAt    time.Time

	stopCh   chan struct{}
	stopOnce sync.Once
	// scan 是后台体积扫描的管理器（异步任务，前端轮询 /api/files/scan-progress）。
	scan *scanManager
	// qr 是扫码会话，轮询责任在后端（前端只读本地状态）。
	qr *loginSession
	// trim 是飞牛开放 API 客户端（只在 fpk 环境可用，缺失时优雅降级）。
	trim *trimapi.Client
	// traffic 是流量余额缓存（60 秒）。
	traffic trafficCache
	// baseCancel 用于进程退出时取消后台扫描。
	baseCancel context.CancelFunc
}

// New 创建 API 服务。
func New(st *store.Store, en *engine.Engine, cl *cloud.Client, clk *clock.Clock, opt Options) *Server {
	if opt.Version == "" {
		opt.Version = "1.0.0"
	}
	if opt.Platform == "" {
		opt.Platform = "unknown"
	}
	if opt.Build == "" {
		opt.Build = "dev"
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	s := &Server{st: st, en: en, cl: cl, clk: clk, opt: opt, stopCh: make(chan struct{})}
	// 扫码会话：后端自己轮询 123，成功后把 token 加密落盘。
	// 任何带 token 的请求被判"未登录"时，把 tokenState 持久化成 expired。
	// 不这么做，昨天扫码的过期 token 会让界面一直显示"已登录"。
	cl.SetOnNoLogin(s.markTokenExpired)
	s.qr = newLoginSession(cl.PollQR, s.saveScannedToken, opt.Logf)
	s.trim = trimapi.NewFromEnv(opt.Logf)
	// baseCtx：进程退出时取消所有后台扫描，避免 goroutine 泄漏。
	baseCtx, baseCancel := context.WithCancel(context.Background())
	s.baseCancel = baseCancel
	s.scan = newScanManager(baseCtx)
	return s
}

// saveScannedToken 是扫码成功后的落盘动作。
func (s *Server) saveScannedToken(token string) error {
	if err := s.st.SetToken(token); err != nil {
		return err
	}
	s.cl.SetToken(token)
	s.setAccount(cloud.Account{LoggedIn: true})
	go s.refreshAccount()
	return nil
}

// Handler 组装路由与中间件。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/version", s.handleVersion)
	mux.HandleFunc("POST /api/app/quit", s.handleQuit)

	mux.HandleFunc("POST /api/login/qr/start", s.handleQRStart)
	mux.HandleFunc("GET /api/login/qr/poll", s.handleQRPoll)
	mux.HandleFunc("POST /api/login/token", s.handleTokenLogin)
	mux.HandleFunc("POST /api/logout", s.handleLogout)

	mux.HandleFunc("GET /api/files", s.handleFileList)
	mux.HandleFunc("POST /api/files/estimate", s.handleEstimate)
	mux.HandleFunc("POST /api/files/precheck", s.handlePrecheck)
	mux.HandleFunc("GET /api/traffic", s.handleTraffic)
	mux.HandleFunc("GET /api/files/scan-progress", s.handleScanProgress)

	mux.HandleFunc("POST /api/tasks", s.handleTaskCreate)
	mux.HandleFunc("GET /api/tasks", s.handleTaskList)
	mux.HandleFunc("POST /api/tasks/clear-done", s.handleClearDone)
	mux.HandleFunc("POST /api/tasks/clear-all", s.handleClearAll)
	mux.HandleFunc("GET /api/auto-pick", s.handleAutoPickGet)
	mux.HandleFunc("PUT /api/auto-pick", s.handleAutoPickPut)
	mux.HandleFunc("POST /api/tasks/{id}/pause", s.handleTaskPause)
	mux.HandleFunc("POST /api/tasks/{id}/resume", s.handleTaskResume)
	mux.HandleFunc("POST /api/tasks/{id}/retry", s.handleTaskRetry)
	mux.HandleFunc("POST /api/tasks/{id}/skip", s.handleTaskSkip)

	mux.HandleFunc("GET /api/settings", s.handleSettingsGet)
	mux.HandleFunc("PUT /api/settings", s.handleSettingsPut)
	mux.HandleFunc("POST /api/settings/clock/sync", s.handleClockSync)
	mux.HandleFunc("GET /api/fs/list", s.handleFSList)
	mux.HandleFunc("POST /api/fs/check", s.handleFSCheck)
	mux.HandleFunc("POST /api/fs/mkdir", s.handleFSMkdir)
	mux.HandleFunc("GET /api/fs/authorized", s.handleFSAuthorized)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "没有这个接口："+r.Method+" "+r.URL.Path, "")
	})

	return s.middleware(mux)
}

// StartCaches 启动后台缓存：账号信息 60s、磁盘空间 5s。
// /api/status 只读缓存，所以前端每秒轮询不会打网络也不会读盘。
func (s *Server) StartCaches() {
	// 启动后异步探一次 token 是否真的有效（只发 1 个请求，失败不影响启动）。
	go s.probeToken()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		s.refreshDisk()
		s.refreshAccount()
		acctTick := 0
		for {
			select {
			case <-s.stopCh:
				return
			case <-t.C:
				s.refreshDisk()
				acctTick++
				if acctTick%6 == 0 { // 30s 刷一次账号信息
					s.refreshAccount()
				}
			}
		}
	}()
}

// markTokenExpired 把 tokenState 置成 expired 并持久化。
// 由 cloud 客户端在"带 token 的请求被判未登录"时回调。
func (s *Server) markTokenExpired() {
	if s.st.TokenState() == store.TokenStateExpired {
		return
	}
	if err := s.st.SetTokenState(store.TokenStateExpired); err != nil {
		s.opt.Logf("标记登录过期失败：%v", err)
		return
	}
	s.setAccount(cloud.Account{LoggedIn: false})
	s.opt.Logf("123 判定登录态失效：tokenState=expired（界面会提示重新扫码）")
}

// probeToken 启动后异步验一次 token。
//
// 为什么需要：从 token.bin 里能解密出字符串，不代表 123 还认它。
// 只发 1 个请求（/user/info），拿到结果就更新 tokenState；失败不影响启动。
// 刻意**不做周期探活**——周期探活纯浪费请求，真实调用失败时回调会把状态改掉。
func (s *Server) probeToken() {
	if s.st.Token() == "" {
		_ = s.st.SetTokenState(store.TokenStateNone)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	acct, err := s.cl.UserInfo(ctx)
	if err == nil {
		s.setAccount(acct)
		if s.st.TokenState() != store.TokenStateValid {
			if err := s.st.SetTokenState(store.TokenStateValid); err != nil {
				s.opt.Logf("更新 tokenState 失败：%v", err)
			}
			s.opt.Logf("token 探活通过：tokenState=valid")
		}
		return
	}
	if cloud.KindOf(err) == cloud.KindNoLogin {
		// 回调已经把状态置成 expired，这里只补一条日志。
		s.opt.Logf("token 探活失败：登录态已过期，需要重新扫码")
		return
	}
	s.opt.Logf("token 探活未得出结论（%v），保持当前状态 %s", err, s.st.TokenState())
}

// Stop 停止后台缓存、扫码轮询与体积扫描。
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		if s.qr != nil {
			s.qr.Stop()
		}
		if s.scan != nil {
			s.scan.Stop()
		}
		if s.baseCancel != nil {
			s.baseCancel()
		}
		close(s.stopCh)
	})
}

func (s *Server) refreshDisk() {
	path := s.st.Settings().DestPath
	free, total, err := diskFree(path)
	if err != nil {
		// 目录还没建出来时往上一层层找，状态页至少要能显示所在磁盘的剩余空间。
		p := path
		for i := 0; i < 6 && err != nil; i++ {
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
			free, total, err = diskFree(p)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.diskPath = path
	if err == nil {
		s.diskFree, s.diskTotal = free, total
	}
	s.diskAt = time.Now()
}

func (s *Server) refreshAccount() {
	tok := s.st.Token()
	if tok == "" {
		s.mu.Lock()
		s.acct = cloud.Account{}
		s.acctAt = time.Now()
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	acct, err := s.cl.UserInfo(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.acct = acct
	}
	s.acctAt = time.Now()
}

// setAccount 登录/退出后立即刷新缓存，避免状态页慢一拍。
func (s *Server) setAccount(acct cloud.Account) {
	s.mu.Lock()
	s.acct = acct
	s.acctAt = time.Now()
	s.mu.Unlock()
}

func (s *Server) account() cloud.Account {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.acct
}
