package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
	qrcode "github.com/skip2/go-qrcode"
)

const qrExpireSec = 300

// handleQRStart 申请登录二维码。
// 二维码内容是 https://yun.123pan.cn/wx-app-login.html?...，参数由 cloud.QRContent 统一拼。
func (s *Server) handleQRStart(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	uniID, err := s.cl.QRStart(ctx)
	if err != nil {
		s.opt.Logf("生成登录码失败：%v", err)
		writeCloudErr(w, err)
		return
	}
	png, err := qrcode.Encode(cloud.QRContent(uniID), qrcode.Medium, 320)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "生成二维码图片失败", err.Error())
		return
	}
	// 轮询责任交给后端：前端只负责展示，不再决定"要不要继续查"。
	// 旧会话会被这里取消，避免两个轮询并存互相覆盖。
	s.qr.Start(uniID)

	writeJSON(w, map[string]any{
		"uniID":     uniID,
		"qrPng":     "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		"expireSec": qrExpireSec,
	})
}

// handleQRPoll 只读后端内存里的会话状态，**不发任何外部请求**。
// 前端 2 秒调一次，真正的 123 轮询在后端 goroutine 里。
func (s *Server) handleQRPoll(w http.ResponseWriter, r *http.Request) {
	status, loggedIn := s.qr.Snapshot()
	writeJSON(w, map[string]any{"status": status, "loggedIn": loggedIn})
}

type tokenReq struct {
	Token string `json:"token"`
}

// handleTokenLogin 手工粘贴 token 兜底。先验证再落盘，避免存一个坏 token。
func (s *Server) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	var req tokenReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	tok := strings.TrimSpace(req.Token)
	tok = strings.TrimPrefix(tok, "Bearer ")
	tok = strings.TrimSpace(tok)
	if tok == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "token 是空的", "从浏览器里复制完整的 token")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	acct, err := s.cl.CheckToken(ctx, tok)
	if err != nil {
		if cloud.KindOf(err) == cloud.KindNoLogin {
			writeErr(w, http.StatusBadRequest, "NO_LOGIN", "这个 token 不能用", "可能是复制少了，或者已经过期，重新扫码更快")
			return
		}
		writeCloudErr(w, err)
		return
	}
	if err := s.st.SetToken(tok); err != nil {
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "保存 token 失败", err.Error())
		return
	}
	// 手工贴了 token，就不用再轮询二维码了。
	s.qr.Stop()
	s.cl.SetToken(tok)
	s.setAccount(acct)
	nickname := acct.Nickname
	if nickname == "" {
		nickname = store.MaskToken(tok)
	}
	writeJSON(w, map[string]any{"ok": true, "nickname": nickname})
}

// handleLogout 退出登录：删掉加密 token 文件，清掉账号缓存，停掉在跑的扫码会话。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.qr.Stop()
	if err := s.st.ClearToken(); err != nil {
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "退出登录失败", err.Error())
		return
	}
	s.cl.SetToken("")
	s.setAccount(cloud.Account{})
	writeJSON(w, map[string]bool{"ok": true})
}
