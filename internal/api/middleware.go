package api

import (
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
)

// middleware 组装顺序：recover 最外层 -> 日志 -> CORS -> 业务。
func (s *Server) middleware(next http.Handler) http.Handler {
	return s.recoverMW(s.logMW(s.corsMW(next)))
}

// corsMW 前后端分离时要用。同源、localhost、显式配置的来源才放行；
// 不允许 "*"，因为这里可能带 Cookie。
func (s *Server) corsMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && s.originAllowed(origin, r.Host) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			h.Set("Access-Control-Max-Age", "86400")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) originAllowed(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Host == host {
		return true
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	for _, o := range s.opt.CORSOrigins {
		if strings.EqualFold(o, origin) {
			return true
		}
	}
	return false
}

// logMW 只记写操作和慢请求。/api/status 每秒一次，不做逐条日志。
func (s *Server) logMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		dur := time.Since(start)
		quiet := r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/assets/")
		if rw.status >= 400 || r.Method != http.MethodGet || dur > time.Second {
			if !quiet {
				s.opt.Logf("%s %s -> %d (%s)", r.Method, r.URL.Path, rw.status, dur.Round(time.Millisecond))
			}
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status  int
	written bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.written {
		w.status = code
		w.written = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.written {
		w.written = true
	}
	return w.ResponseWriter.Write(b)
}

// recoverMW 任何 panic 都变成 500，不让进程挂掉（下载引擎还在跑）。
func (s *Server) recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.opt.Logf("panic at %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
				writeErr(w, http.StatusInternalServerError, "INTERNAL", "服务器内部错误", "请把日志发给我们")
			}
		}()
		next.ServeHTTP(w, r)
	})
}
