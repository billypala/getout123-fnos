package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/disk"
	"github.com/billypala/getout123-fnos/internal/window"
	"github.com/billypala/getout123-fnos/platform"
)

const maxBodyBytes = 1 << 20 // 1MB，这些接口的请求体都很小

// apiError 对应 CONTRACT.md 的错误体：{"error":{"code","message","hint"}}
type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg, hint string) {
	var out apiError
	out.Error.Code = code
	out.Error.Message = msg
	out.Error.Hint = hint
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
}

// writeCloudErr 把 cloud/engine 的错误翻译成契约里的 code + 人话 hint。
func writeCloudErr(w http.ResponseWriter, err error) {
	kind := cloud.KindOf(err)
	msg := err.Error()
	switch kind {
	case cloud.KindNoLogin:
		writeErr(w, http.StatusUnauthorized, "NO_LOGIN", "登录态失效", "请重新扫码登录")
	case cloud.KindTraffic5113:
		writeErr(w, http.StatusConflict, "TRAFFIC_5113", "自用下载流量不足（非闲时）", "现在不在闲时，任务已挂起等 02:00")
	case cloud.KindNotEligible:
		// 窗口内收到 5113：不是"等闲时"，而是这个文件不符合免费条件。
		writeErr(w, http.StatusConflict, "NOT_ELIGIBLE",
			"该文件不在免费范围：123 只对「本人首次上传」的文件免费，转存或他人先传过的文件即使闲时也扣自用流量",
			"可以确认后用自用流量下载，或换自己的首传文件")
	case cloud.KindRiskControl:
		writeErr(w, http.StatusConflict, "RISK_CONTROL", "触发了 123 的风控", "在浏览器里登录一次或修改密码后再试")
	case cloud.KindNotInWindow:
		writeErr(w, http.StatusConflict, "NOT_IN_WINDOW", "当前不在闲时", "闲时免费窗口是每天 02:00-09:00")
	case cloud.KindDiskFull:
		writeErr(w, http.StatusConflict, "DISK_FULL", "磁盘空间不足", "换一个空间更大的位置，或清理一些文件")
	case cloud.KindBadPath:
		writeErr(w, http.StatusBadRequest, "BAD_PATH", msg, "换一个保存位置")
	case cloud.KindNotFound:
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "文件不存在", "刷新一下列表再看")
	case cloud.KindRateLimited:
		writeErr(w, http.StatusTooManyRequests, "RISK_CONTROL", "123 限流了", "稍等一两分钟再试")
	case cloud.KindSignChanged:
		writeErr(w, http.StatusBadGateway, "SIGN_CHANGED", "123 接口已变更", "等应用更新")
	default:
		writeErr(w, http.StatusBadGateway, "UPSTREAM", msg, "稍后重试；如果一直失败请把日志发给我们")
	}
}

// decodeJSON 读请求体，超过 1MB 直接拒。
func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("请求体是空的")
	}
	return json.Unmarshal(body, dst)
}

func queryInt(r *http.Request, key string, def int64) int64 {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.In(window.Beijing).Format(time.RFC3339)
}

func diskFree(path string) (free, total int64, err error) {
	f, t, err := platform.DiskFree(path)
	return int64(f), int64(t), err
}

// setDisk 更新磁盘缓存（fs/check、settings 变更后立即刷新状态页）。
func (s *Server) setDisk(path string, free, total int64) {
	s.mu.Lock()
	s.diskPath, s.diskFree, s.diskTotal, s.diskAt = path, free, total, time.Now()
	s.mu.Unlock()
}

// checkDest 校验保存路径，不通过时给出可直接展示的 message。
func checkDest(path string) (disk.Check, bool) {
	c := disk.Validate(path)
	return c, c.OK
}
