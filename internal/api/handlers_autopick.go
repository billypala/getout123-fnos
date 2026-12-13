package api

import (
	"net/http"
	"strconv"
)

// 自动取回的请求体。
type autoPickReq struct {
	Enabled *bool  `json:"enabled"`
	Parent  string `json:"parent"`
	Repeat  *bool  `json:"repeat"`
}

// handleAutoPickGet 查「夜间自动取回」的状态：开关、目标目录、当前状态与上次结果。
func (s *Server) handleAutoPickGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.en.AutoPickStatus())
}

// handleAutoPickPut 设置「夜间自动取回」。
//
// 语义：到闲时窗口开启时自动预检目标目录，把「本人首传」（免费）的文件自动建任务下载；
// 非免费的一律不碰 —— 不建任务、不扣用户流量。
func (s *Server) handleAutoPickPut(w http.ResponseWriter, r *http.Request) {
	var req autoPickReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求体不是合法 JSON", err.Error())
		return
	}
	if req.Parent != "" {
		p, err := strconv.ParseInt(req.Parent, 10, 64)
		if err != nil || p < 0 {
			writeErr(w, http.StatusBadRequest, "BAD_PATH", "目录 ID 不合法", "parentId 必须是非负整数")
			return
		}
	}

	enabled, parent, repeat := s.en.AutoPickEnabled()
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.Parent != "" {
		parent = req.Parent
	}
	if req.Repeat != nil {
		repeat = *req.Repeat
	}
	s.en.SetAutoPick(enabled, parent, repeat)
	writeJSON(w, s.en.AutoPickStatus())
}
