package engine

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// 内部哨兵错误：这两个不算"下载失败"，不消耗重试次数。
var (
	errWindowAbort = errors.New("窗口即将关闭，下载中断")
	errDiskFull    = errors.New("磁盘空间不足")
)

// partMeta 断点元数据，用来判断旧断点还能不能续。
type partMeta struct {
	FileID int64  `json:"fileId"`
	Size   int64  `json:"size"`
	Etag   string `json:"etag"`
}

// finishPart 可选校验 MD5 -> 改名 -> 清元数据。
func (e *Engine) finishPart(t *store.Task, part, final string) error {
	cfg := e.st.Settings()
	if cfg.VerifyMd5 && isMD5(t.Etag) {
		e.setStatus(t, store.StatusVerifying, "", "")
		sum, err := fileMD5(part)
		if err != nil {
			return fmt.Errorf("校验失败：%w", err)
		}
		if !strings.EqualFold(sum, t.Etag) {
			_ = os.Remove(part)
			return fmt.Errorf("MD5 校验不通过（期望 %s，实际 %s），已删除断点", t.Etag, sum)
		}
	}
	if err := os.Rename(part, final); err != nil {
		return fmt.Errorf("重命名到最终文件失败：%w", err)
	}
	_ = os.Remove(final + metaSuffix)
	e.setDone(t, t.Size)
	return nil
}

func (e *Engine) setDone(t *store.Task, size int64) {
	e.mu.Lock()
	t.Status = store.StatusDone
	t.DoneBytes = size
	if size == 0 {
		t.DoneBytes = t.Size
	}
	t.Error = ""
	t.ErrorCode = ""
	t.UpdatedAt = time.Now()
	e.dirty = true
	e.mu.Unlock()
}

func (e *Engine) setStatus(t *store.Task, st store.TaskStatus, code, msg string) {
	e.mu.Lock()
	t.Status = st
	if code != "" {
		t.ErrorCode = code
	}
	if msg != "" {
		t.Error = msg
	}
	if st == store.StatusDone {
		t.Error = ""
		t.ErrorCode = ""
		t.NextRetryAt = time.Time{}
	}
	if st == store.StatusWaiting {
		t.NextRetryAt = time.Time{}
	}
	t.UpdatedAt = time.Now()
	e.dirty = true
	e.mu.Unlock()
}

// rollbackAttempt 回滚一次尝试计数（环境类判定不算任务的失败）。
func (e *Engine) rollbackAttempt(t *store.Task) {
	e.mu.Lock()
	rollbackAttemptLocked(t)
	e.dirty = true
	e.mu.Unlock()
}

// rollbackAttemptLocked 在已持锁的情况下回滚一次尝试计数，不会变成负数。
func rollbackAttemptLocked(t *store.Task) {
	if t.Attempts > 0 {
		t.Attempts--
	}
}

// parkTask 把任务挂起成 waiting_window，设置冷却到期时间，并**回滚本次尝试计数**。
//
// 为什么回滚：5113（现在不在闲时）、未登录（该去扫码）、窗口中断（硬停线到了）
// 这三种都是**环境状态，不是任务本身的错误**。把它们计成任务的失败，
// 等于用环境问题判文件的死刑——真机上 456 条任务会因为这一点全部变成 failed，
// 而用户除了逐条手动重试没有任何一键恢复的办法。
// 真正该被判死的只有传输失败与尝试次数到顶（maxAttemptsHard）。
//
// 不计数不等于自旋：自旋的根因是没有冷却，冷却挡住重派发就足够了。
// 一个任务每 5 分钟被尝试一次、一直停在 waiting_window，恰恰是正确行为。
func (e *Engine) parkTask(t *store.Task, code, msg string, cooldown time.Duration) {
	now := e.clk.Now()
	e.mu.Lock()
	t.Status = store.StatusWaitingWindow
	if code != "" {
		t.ErrorCode = code
	}
	if msg != "" {
		t.Error = msg
	}
	if cooldown > 0 {
		t.NextRetryAt = now.Add(cooldown)
	} else {
		t.NextRetryAt = time.Time{}
	}
	// 回滚 runTask 刚加的那一次；不能变成负数。
	rollbackAttemptLocked(t)
	t.UpdatedAt = now
	e.dirty = true
	e.mu.Unlock()
}

func (e *Engine) setProgress(t *store.Task, n int64) {
	e.mu.Lock()
	if n > t.DoneBytes {
		t.DoneBytes = n
		e.dirty = true
	}
	e.mu.Unlock()
}

// partMetaMatch 判断磁盘上的断点元数据是否还对应这个任务。
func partMetaMatch(metaPath string, t *store.Task) bool {
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return false
	}
	var m partMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return false
	}
	return m.FileID == t.FileID && m.Size == t.Size && strings.EqualFold(m.Etag, t.Etag)
}

func writePartMeta(metaPath string, t *store.Task) error {
	b, err := json.Marshal(partMeta{FileID: t.FileID, Size: t.Size, Etag: t.Etag})
	if err != nil {
		return err
	}
	return os.WriteFile(metaPath, b, 0o644)
}

func isMD5(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func fileMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
