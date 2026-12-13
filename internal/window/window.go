// Package window 负责 123 网盘闲时免费窗口的判定。
//
// 规则（北京时间，固定 +08:00，不依赖系统 tzdata）：
//   - 免费窗口 [02:00:00, 08:59:59]
//   - 硬停线 08:58:30：此刻起不再发起新文件、不再取新下载地址
//   - 08:59:30 在途下载强制中断，保留断点，任务转 waiting_window
//   - 窗口外一律不下载
package window

import "time"

// Beijing 固定东八区。不用 time.LoadLocation，避免精简镜像里没有 tzdata。
var Beijing = time.FixedZone("CST", 8*3600)

const (
	startSec     = 2 * 3600            // 02:00:00
	endSec       = 9*3600 - 1          // 08:59:59
	hardStopSec  = 8*3600 + 58*60 + 30 // 08:58:30
	forceStopSec = 8*3600 + 59*60 + 30 // 08:59:30
	daySec       = 24 * 3600
	windowLenSec = 9*3600 - 2*3600 // 窗口名义长度 7 小时
)

// State 是 /api/status 里 window 节点的内容。
type State struct {
	InWindow       bool   `json:"inWindow"`
	Start          string `json:"start"`
	End            string `json:"end"`
	RemainSec      int64  `json:"remainSec"`
	NextStartInSec int64  `json:"nextStartInSec"`
	Phase          string `json:"phase"`
}

// secOfDay 返回北京时间当天的秒偏移。
func secOfDay(t time.Time) int {
	bj := t.In(Beijing)
	return bj.Hour()*3600 + bj.Minute()*60 + bj.Second()
}

// InWindow 判断是否处于免费窗口内。
func InWindow(t time.Time) bool {
	s := secOfDay(t)
	return s >= startSec && s <= endSec
}

// CanStartNew 判断此刻能否发起新的文件下载 / 取新的下载地址。
// 比窗口结束早 1 分 30 秒，留出把在途文件收尾的时间。
func CanStartNew(t time.Time) bool {
	s := secOfDay(t)
	return s >= startSec && s < hardStopSec
}

// ShouldAbort 判断在途下载是否必须中断（窗口即将关闭）。
func ShouldAbort(t time.Time) bool {
	return secOfDay(t) >= forceStopSec
}

// Eval 计算窗口状态。phase 由调用方填入当前任务阶段，这里只给时间相关的部分。
//
// nextStartInSec 的语义（用户最容易看错的地方）：
//   - 窗口外（09:00 之后、02:00 之前）：到下一次 02:00 的秒数
//   - 窗口内（02:00-09:00）：0 —— 窗口已经开始了，不该显示"距下次还有 17 小时"
func Eval(t time.Time) State {
	s := secOfDay(t)
	st := State{Start: "02:00", End: "09:00", InWindow: s >= startSec && s <= endSec}
	if st.InWindow {
		st.RemainSec = int64(9*3600 - s) // 距 09:00:00 还剩多少秒
		if st.RemainSec < 0 {
			st.RemainSec = 0
		}
		st.NextStartInSec = 0
	} else {
		if s < startSec {
			st.NextStartInSec = int64(startSec - s)
		} else {
			st.NextStartInSec = int64(daySec - s + startSec)
		}
	}
	return st
}

// NextStart 返回下一次窗口开始的时间点（北京时间当天或次日 02:00）。
func NextStart(t time.Time) time.Time {
	bj := t.In(Beijing)
	base := time.Date(bj.Year(), bj.Month(), bj.Day(), 2, 0, 0, 0, Beijing)
	if !base.After(bj) {
		base = base.Add(24 * time.Hour)
	}
	return base
}

// EndOfWindow 返回当前窗口的结束时刻（09:00:00）。
func EndOfWindow(t time.Time) time.Time {
	bj := t.In(Beijing)
	return time.Date(bj.Year(), bj.Month(), bj.Day(), 9, 0, 0, 0, Beijing)
}

// NominalLenSec 窗口名义长度（秒），仅用于展示。
func NominalLenSec() int64 { return windowLenSec }
