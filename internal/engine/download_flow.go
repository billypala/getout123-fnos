package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/disk"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/platform"
)

// runTask 执行一个任务，内部处理重试与状态流转。
func (e *Engine) runTask(t *store.Task) {
	var lastErr error
	lastCode := ""

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if e.stopped() {
			e.setStatus(t, store.StatusWaiting, "", "")
			return
		}
		if !e.windowAllowsTask(t) {
			e.parkTask(t, "", "", cooldownWindowAbort)
			return
		}

		// Attempts 只在这里 +1：走到这一步才真的要发起一次传输。
		// 派发即计数的写法会让"派发→被挡住→挂起"的循环把次数刷上天。
		e.mu.Lock()
		if t.Attempts >= maxAttemptsHard {
			t.Status = store.StatusFailed
			t.ErrorCode = "TOO_MANY_ATTEMPTS"
			t.Error = errTooManyAttempts
			t.UpdatedAt = time.Now()
			e.dirty = true
			e.mu.Unlock()
			return
		}
		t.Attempts++
		t.NextRetryAt = time.Time{}
		e.dirty = true
		e.mu.Unlock()

		err := e.transfer(t)
		if err == nil {
			e.setStatus(t, store.StatusDone, "", "")
			return
		}
		lastErr = err

		// 引擎退出 / context 取消：任务回到等待，断点保留。
		if e.stopped() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			e.setStatus(t, store.StatusWaiting, "", "")
			return
		}
		if errors.Is(err, errWindowAbort) {
			e.parkTask(t, "", "", cooldownWindowAbort)
			return
		}
		if errors.Is(err, errDiskFull) {
			need := t.Size - t.DoneBytes
			e.setStatus(t, store.StatusFailed, string(cloud.KindDiskFull),
				fmt.Sprintf("磁盘空间不足，还差 %s", disk.FormatBytes(need)))
			return
		}

		switch cloud.KindOf(err) {
		case cloud.KindTraffic5113:
			// 同一句「自用下载流量不足」，三种情况含义不同：
			//   1) 用户已授权扣流量（AllowPaid）→ 走付费路径：先看余额够不够
			//   2) 窗口内、未授权 → 文件不在免费范围，等到下个 02:00 也一样，终止
			//   3) 窗口外、未授权 → 正常，等免费时段
			if t.AllowPaid {
				if !e.handlePaid5113(t, attempt) {
					return // 终态（余额不足 / 123 不接受付费下载）
				}
				// 余额够：落到下面统一的重试延迟，再试一轮
			}
			if e.canStartNow(e.clk.Now()) {
				e.rollbackAttempt(t)
				e.setStatus(t, store.StatusFailed, string(cloud.KindNotEligible), errNotEligible)
				return
			}
			e.parkTask(t, string(cloud.KindTraffic5113), "现在不在闲时，任务已挂起等 02:00", cooldownTraffic5113)
			return
		case cloud.KindNoLogin:
			e.parkTask(t, string(cloud.KindNoLogin), "登录态失效，请重新扫码登录", cooldownNoLogin)
			return
		case cloud.KindNotFound:
			e.setStatus(t, store.StatusFailed, string(cloud.KindNotFound), "云盘里已经没有这个文件了")
			return
		}

		lastCode = string(cloud.KindOf(err))
		if attempt < maxAttempts-1 {
			delay := time.Duration(attempt+1) * 3 * time.Second
			e.log("任务 %s 第 %d 次失败（%v），%s 后重试", t.ID, attempt+1, err, delay)
			select {
			case <-time.After(delay):
			case <-e.waitQuit():
				e.setStatus(t, store.StatusWaiting, "", "")
				return
			}
		}
	}

	msg := "下载失败"
	if lastErr != nil {
		msg = lastErr.Error()
	}
	e.setStatus(t, store.StatusFailed, lastCode, msg)
}

// transfer 做一次完整的取地址 + 续传下载。
// 断点信息：<文件名>.gout123.part 存数据，<文件名>.gout123.part.meta 存 fileId/size/etag。
func (e *Engine) transfer(t *store.Task) error {
	if e.clearing.Load() {
		return errClearing
	}
	// 兜底：老版本 state.json 里可能存着超长文件名，落盘前再截一次（幂等）。
	final := filepath.Join(filepath.Dir(t.AbsPath), shortenName(filepath.Base(t.AbsPath), t.FileID))
	part := final + partSuffix
	metaPath := final + metaSuffix

	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return fmt.Errorf("创建目录失败：%w", err)
	}

	// 已经是完整文件（上次下完但状态没落盘）：直接收工。
	if fi, err := os.Stat(final); err == nil && fi.Size() == t.Size {
		e.setDone(t, fi.Size())
		return nil
	}

	offset := int64(0)
	if !partMetaMatch(metaPath, t) {
		// 元数据对不上（换了文件或换了版本），断点作废。
		_ = os.Remove(part)
		_ = os.Remove(metaPath)
	} else if fi, err := os.Stat(part); err == nil {
		offset = fi.Size()
		if offset > t.Size {
			_ = os.Remove(part)
			offset = 0
		}
	}

	if t.Size > 0 && offset == t.Size {
		return e.finishPart(t, part, final)
	}

	// 空间检查放在取地址之前，省一次无效请求。
	if free, _, err := platform.DiskFree(filepath.Dir(final)); err == nil {
		if int64(free) < t.Size-offset {
			return errDiskFull
		}
	}

	ctx, cancel := e.ctxWithQuit()
	defer cancel()

	if !e.windowAllowsTask(t) {
		return errWindowAbort
	}

	// 换地址、解析直链这类元数据请求必须有超时，否则一条卡死的连接会占住一个并发位。
	metaCtx, metaCancel := context.WithTimeout(ctx, 40*time.Second)
	dlURL, err := e.cl.DownloadURL(metaCtx, cloud.DownloadTarget{
		FileID:    t.FileID,
		Etag:      t.Etag,
		Name:      t.Name,
		S3KeyFlag: t.S3KeyFlag,
		Size:      t.Size,
		Type:      t.Type,
	})
	metaCancel()
	if err != nil {
		return err
	}
	// 硬停线 08:58:30 之后不再取新下载地址。
	if !e.windowAllowsTask(t) {
		return errWindowAbort
	}

	cdnCtx, cdnCancel := context.WithTimeout(ctx, 40*time.Second)
	cdn, err := e.cl.ResolveDirect(cdnCtx, dlURL)
	cdnCancel()
	if err != nil {
		return err
	}

	body, total, err := e.cl.OpenRange(ctx, cdn, offset)
	if errors.Is(err, cloud.ErrRangeNotSatisfiable) {
		// 断点比文件还大，重来。
		_ = os.Remove(part)
		offset = 0
		body, total, err = e.cl.OpenRange(ctx, cdn, 0)
	}
	if err != nil {
		return err
	}
	defer body.Close()

	if total > 0 && t.Size > 0 && total != t.Size {
		e.log("任务 %s 远端大小 %d 与记录 %d 不一致，以远端为准", t.ID, total, t.Size)
		e.mu.Lock()
		t.Size = total
		e.dirty = true
		e.mu.Unlock()
	}

	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("打开断点文件失败：%w", err)
	}
	if err := writePartMeta(metaPath, t); err != nil {
		e.log("写断点元数据失败（不影响下载）：%v", err)
	}

	written := offset
	e.setProgress(t, written)

	// 停滞看门狗：CDN 连接不报错但一直不来数据时，靠它把请求打断后重试，
	// 否则一个 worker 会被一条僵连接永久占住。每收到数据就续期。
	var stalled atomic.Bool
	watchdog := time.AfterFunc(stallTimeout, func() {
		stalled.Store(true)
		cancel()
	})
	defer watchdog.Stop()

	buf := make([]byte, 256<<10)
	for {
		// 用户在清空任务：立刻中断，不写完这个文件。
		if e.clearing.Load() {
			_ = f.Sync()
			_ = f.Close()
			return errClearing
		}
		// 08:59:30 起强制中断，保留断点。
		if !t.AllowPaid && e.shouldAbort(e.clk.Now()) {
			_ = f.Sync()
			_ = f.Close()
			return errWindowAbort
		}
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return fmt.Errorf("写入文件失败（磁盘可能满了）：%w", werr)
			}
			written += int64(n)
			e.addBytes(int64(n))
			e.setProgress(t, written)
			watchdog.Reset(stallTimeout)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Sync()
			_ = f.Close()
			if stalled.Load() {
				return fmt.Errorf("下载停滞超过 %s，重试中", stallTimeout)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("读取下载流失败：%w", rerr)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("刷盘失败：%w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭文件失败：%w", err)
	}

	if t.Size > 0 && written != t.Size {
		return fmt.Errorf("大小不符：期望 %d 字节，实际 %d 字节（断点已保留）", t.Size, written)
	}
	return e.finishPart(t, part, final)
}

// handlePaid5113 处理"用户已授权扣流量"任务收到的 5113。
//
// 分两条：
//   - 余额不足（needPay > balance）→ INSUFFICIENT_TRAFFIC，终止。这是用户能自己解决的状态
//     （去官网买流量），必须把「需要多少 / 你还有多少」都说清楚。
//   - 余额够 → 再试一次。**当前实现有一个已知边界**：123 没有公开"扣流量下载"的参数，
//     我们无法在请求里显式表达"我愿意付费"；如果余额够它仍返回 5113，
//     说明需要网页端那种付费确认流程，这时如实报 PAID_DOWNLOAD_FAILED，
//     而不是无限重试或假装成功。
//
// 返回 true 表示"还能再试一轮"，false 表示已经判了终态。
func (e *Engine) handlePaid5113(t *store.Task, attempt int) bool {
	ctx, cancel := e.ctxWithQuit()
	chk, err := e.cl.CheckTraffic(ctx, []int64{t.FileID})
	cancel()

	if err != nil {
		// 查不到余额：不能乱判，按可重试处理（后面还有 maxAttempts 兜着）
		e.log("任务 %s 已授权扣流量，但查余额失败（%v）", t.ID, err)
		return true
	}
	e.log("任务 %s 已由用户授权扣流量下载（needPay=%d balance=%d）",
		t.ID, chk.NeedPay, chk.Balance)

	if chk.NeedPay > chk.Balance {
		e.rollbackAttempt(t)
		e.setStatus(t, store.StatusFailed, string(cloud.KindInsufficientTraffic),
			fmt.Sprintf("下载流量不足：这个文件需要 %s，你当前余额 %s。请前往 123 云盘官网「商品中心」购买流量后再试",
				disk.FormatBytes(chk.NeedPay), disk.FormatBytes(chk.Balance)))
		return false
	}

	// 余额够：再试一次（123 可能会在余额充足时直接扣费放行）。
	if attempt == maxAttempts-1 {
		e.rollbackAttempt(t)
		e.setStatus(t, store.StatusFailed, string(cloud.KindPaidDownloadFailed),
			"123 未接受扣流量下载（余额充足但接口仍返回 5113）。你可以在 123 官网网页端试一次，或把日志反馈给我们")
		return false
	}
	return true
}
