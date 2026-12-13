package api

import (
	"net/http"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/internal/window"
)

type accountView struct {
	LoggedIn bool `json:"loggedIn"`
	// TokenState 取值 valid / expired / none。前端据此区分
	// "从没登录过" 和 "登录过期了，请重新扫码"。
	TokenState string `json:"tokenState"`
	Nickname   string `json:"nickname"`
	Used       int64  `json:"used"`
	Total      int64  `json:"total"`
}

type diskView struct {
	Path  string `json:"path"`
	Free  int64  `json:"free"`
	Total int64  `json:"total"`
}

type statusResp struct {
	ServerTime string           `json:"serverTime"`
	Clock      clock.Snapshot   `json:"clock"`
	Window     window.State     `json:"window"`
	Account    accountView      `json:"account"`
	Disk       diskView         `json:"disk"`
	Queue      engine.QueueStat `json:"queue"`
	// AutoPick 是「夜间自动取回」的状态。放在 status 里，界面轮询 status 就能看到
	// 执行进度与上次结果，不用再单独发请求。
	AutoPick map[string]any `json:"autoPick"`
}

// handleStatus 总览页每秒轮询。全部取自内存快照：不发网络请求、不读盘。
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	now := s.clk.Now()

	ws := window.Eval(now)
	ws.Phase = s.en.Phase()

	acct := s.account()

	s.mu.RLock()
	dv := diskView{Path: s.diskPath, Free: s.diskFree, Total: s.diskTotal}
	s.mu.RUnlock()
	if dv.Path == "" {
		dv.Path = s.st.Settings().DestPath
	}

	writeJSON(w, statusResp{
		ServerTime: rfc3339(now),
		Clock:      s.clk.Snapshot(),
		Window:     ws,
		Account: accountView{
			LoggedIn:   s.st.TokenState() == store.TokenStateValid,
			TokenState: s.st.TokenState(),
			Nickname:   acct.Nickname,
			Used:       acct.Used,
			Total:      acct.Total,
		},
		Disk:     dv,
		Queue:    s.en.Stat(),
		AutoPick: s.en.AutoPickStatus(),
	})
}

// handleVersion 也给单实例探测用，返回体必须带 version。
func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{
		"version":  s.opt.Version,
		"platform": s.opt.Platform,
		"build":    s.opt.Build,
	})
}

// handleQuit 桌面版退出进程；fpk 版由应用中心管理，返回 403。
func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	if s.opt.FPK {
		writeErr(w, http.StatusForbidden, "FPK_MANAGED", "应用中心托管的版本不支持自行退出", "请在应用中心里停止应用")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	quit := s.opt.Quit
	if quit == nil {
		return
	}
	go func() {
		time.Sleep(250 * time.Millisecond) // 留出把响应写回去的时间
		quit()
	}()
}
