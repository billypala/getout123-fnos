package window

import (
	"testing"
	"time"
)

func bj(h, m, s int) time.Time {
	return time.Date(2026, 12, 12, h, m, s, 0, Beijing)
}

func TestInWindowBoundaries(t *testing.T) {
	cases := []struct {
		at   time.Time
		want bool
	}{
		{bj(1, 59, 59), false},
		{bj(2, 0, 0), true},
		{bj(5, 0, 0), true},
		{bj(8, 59, 59), true},
		{bj(9, 0, 0), false},
		{bj(23, 59, 59), false},
	}
	for _, c := range cases {
		if got := InWindow(c.at); got != c.want {
			t.Fatalf("%s InWindow 应该 %v，实际 %v", c.at.Format("15:04:05"), c.want, got)
		}
	}
}

// 硬停线 08:58:30：此刻起不再发起新文件。
func TestCanStartNewHardStop(t *testing.T) {
	if !CanStartNew(bj(8, 58, 29)) {
		t.Fatal("08:58:29 应该还能发起新任务")
	}
	if CanStartNew(bj(8, 58, 30)) {
		t.Fatal("08:58:30 起不应该再发起新任务")
	}
	if CanStartNew(bj(1, 0, 0)) {
		t.Fatal("窗口外不应该发起新任务")
	}
}

// 08:59:30 在途下载强制中断。
func TestShouldAbort(t *testing.T) {
	if ShouldAbort(bj(8, 59, 29)) {
		t.Fatal("08:59:29 还不该中断")
	}
	if !ShouldAbort(bj(8, 59, 30)) {
		t.Fatal("08:59:30 必须中断")
	}
}

func TestEvalRemainAndNext(t *testing.T) {
	st := Eval(bj(8, 0, 0))
	if !st.InWindow {
		t.Fatal("08:00 应该在窗口内")
	}
	if st.RemainSec != 3600 {
		t.Fatalf("08:00 距离 09:00 应该还剩 3600 秒，实际 %d", st.RemainSec)
	}

	st = Eval(bj(12, 0, 0))
	if st.InWindow {
		t.Fatal("12:00 不该在窗口内")
	}
	if st.RemainSec != 0 {
		t.Fatalf("窗口外 remainSec 应该是 0，实际 %d", st.RemainSec)
	}
	if st.NextStartInSec != int64(14*3600) {
		t.Fatalf("12:00 到次日 02:00 应该是 50400 秒，实际 %d", st.NextStartInSec)
	}

	st = Eval(bj(1, 0, 0))
	if st.NextStartInSec != 3600 {
		t.Fatalf("01:00 到 02:00 应该是 3600 秒，实际 %d", st.NextStartInSec)
	}
}

func TestNextStart(t *testing.T) {
	got := NextStart(bj(12, 0, 0))
	want := time.Date(2026, 12, 13, 2, 0, 0, 0, Beijing)
	if !got.Equal(want) {
		t.Fatalf("NextStart 应该是 %s，实际 %s", want, got)
	}
	got = NextStart(bj(1, 0, 0))
	want = time.Date(2026, 12, 12, 2, 0, 0, 0, Beijing)
	if !got.Equal(want) {
		t.Fatalf("凌晨时 NextStart 应该是当天 02:00，实际 %s", got)
	}
}

// nextStartInSec 是最容易被用户看错的数：
// 已经在窗口里就必须是 0，不能显示"距下次闲时还有 17 小时"。
func TestNextStartInSecSemantics(t *testing.T) {
	cases := []struct {
		at        time.Time
		inWindow  bool
		remainSec int64
		nextStart int64
		desc      string
	}{
		{bj(1, 30, 0), false, 0, 1800, "01:30 窗口前，距 02:00 还有 30 分钟"},
		{bj(5, 0, 0), true, 4 * 3600, 0, "05:00 已在窗口内，距下次开始必须是 0"},
		{bj(10, 0, 0), false, 0, 16 * 3600, "10:00 窗口后，距次日 02:00 还有 16 小时"},
		{bj(2, 0, 0), true, 7 * 3600, 0, "02:00 整刚进窗口，距下次开始必须是 0"},
		{bj(9, 0, 0), false, 0, 17 * 3600, "09:00 整已出窗口"},
	}
	for _, c := range cases {
		st := Eval(c.at)
		if st.InWindow != c.inWindow {
			t.Fatalf("%s：inWindow 应该是 %v，实际 %v", c.desc, c.inWindow, st.InWindow)
		}
		if st.RemainSec != c.remainSec {
			t.Fatalf("%s：remainSec 应该是 %d，实际 %d", c.desc, c.remainSec, st.RemainSec)
		}
		if st.NextStartInSec != c.nextStart {
			t.Fatalf("%s：nextStartInSec 应该是 %d，实际 %d", c.desc, c.nextStart, st.NextStartInSec)
		}
	}
}
