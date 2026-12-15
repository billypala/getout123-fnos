package api

import (
	"context"
	"net/http"
	"time"

	"github.com/billypala/getout123-fnos/internal/disk"
	"github.com/billypala/getout123-fnos/internal/store"
)

type settingsResp struct {
	DestPath          string `json:"destPath"`
	Concurrency       int    `json:"concurrency"`
	PreserveStructure bool   `json:"preserveStructure"`
	TokenMasked       string `json:"tokenMasked"`
	LoggedIn          bool   `json:"loggedIn"`
	TokenState        string `json:"tokenState"`
	AutoStart         bool   `json:"autoStart"`
	VerifyMd5         bool   `json:"verifyMd5"`
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Settings()
	tok := s.st.Token()
	state := s.st.TokenState()
	writeJSON(w, settingsResp{
		DestPath:          cfg.DestPath,
		Concurrency:       cfg.Concurrency,
		PreserveStructure: cfg.PreserveStructure,
		TokenMasked:       store.MaskToken(tok),
		// loggedIn 收紧为"token 已知有效"：有 token 但已知过期时必须是 false，
		// 否则界面会显示"已登录"而用户点什么失败什么。
		LoggedIn:   state == store.TokenStateValid,
		TokenState: state,
		AutoStart:  cfg.AutoStart,
		VerifyMd5:  cfg.VerifyMd5,
	})
}

// settingsPatch 只接受契约允许的五个字段，其余字段忽略。
type settingsPatch struct {
	DestPath          *string `json:"destPath"`
	Concurrency       *int    `json:"concurrency"`
	PreserveStructure *bool   `json:"preserveStructure"`
	AutoStart         *bool   `json:"autoStart"`
	VerifyMd5         *bool   `json:"verifyMd5"`
}

func (s *Server) handleSettingsPut(w http.ResponseWriter, r *http.Request) {
	var p settingsPatch
	if err := decodeJSON(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	if p.Concurrency != nil && (*p.Concurrency < 1 || *p.Concurrency > 4) {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "并发数只能是 1-4", "先用 2，网络稳了再往上调")
		return
	}
	if p.DestPath != nil {
		chk := disk.Validate(*p.DestPath)
		if !chk.OK {
			writeErr(w, http.StatusBadRequest, "BAD_PATH", "保存位置不可用："+chk.Message, "用 /api/fs/list 选一个可写的目录")
			return
		}
	}

	cfg, err := s.st.PatchSettings(func(c *store.Settings) {
		if p.DestPath != nil {
			c.DestPath = disk.Normalize(*p.DestPath)
		}
		if p.Concurrency != nil {
			c.Concurrency = *p.Concurrency
		}
		if p.PreserveStructure != nil {
			c.PreserveStructure = *p.PreserveStructure
		}
		if p.AutoStart != nil {
			c.AutoStart = *p.AutoStart
		}
		if p.VerifyMd5 != nil {
			c.VerifyMd5 = *p.VerifyMd5
		}
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "保存设置失败", err.Error())
		return
	}
	if p.DestPath != nil {
		s.refreshDisk()
	}
	_ = cfg
	writeJSON(w, map[string]bool{"ok": true})
}

// handleClockSync 手动校时。
func (s *Server) handleClockSync(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	off, err := s.clk.Sync(ctx)
	snap := s.clk.Snapshot()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "CLOCK_SYNC_FAILED",
			"校时失败：所有校时源都连不上", "检查网络，或确认没屏蔽 UDP 123 端口；不校时也能用本机时间")
		return
	}
	writeJSON(w, map[string]any{
		"ok":         true,
		"offsetMs":   off.Milliseconds(),
		"sources":    snap.Sources,
		"serverTime": rfc3339(s.clk.Now()),
	})
}

type pathReq struct {
	Path string `json:"path"`
}

// handleFSList 内置目录浏览器。path 为空返回「用户视角」第一层（存储空间入口）。
//
// fpk 模式下路径必须在 /vol<N>/... 内（审核要求：不能列出 /、/etc、/tmp 等宿主目录）；
// 桌面版不受此限制，仍可浏览本地磁盘。
func (s *Server) handleFSList(w http.ResponseWriter, r *http.Request) {
	path, err := s.guardFSPath(r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusForbidden, "BAD_PATH", err.Error(), "请从存储空间入口开始选择")
		return
	}
	listing, err := disk.List(path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_PATH", err.Error(), "返回上一级再选")
		return
	}
	writeJSON(w, listing)
}

// handleFSCheck 校验保存路径。ok=false 时也返回 200，让前端直接读 message 展示。
func (s *Server) handleFSCheck(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	c := disk.Validate(req.Path)
	if c.OK {
		s.setDisk(req.Path, c.FreeBytes, c.TotalBytes)
	}
	writeJSON(w, c)
}

// handleFSMkdir 新建目录。
func (s *Server) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	if err := disk.Mkdir(req.Path); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_PATH", "建目录失败："+err.Error(), "换一个位置或换一个名字")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
