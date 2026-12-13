package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
)

// scanCacheMaxAge 是扫描结果可被复用的最长时间。
//
// 取 10 分钟的依据：用户路径是「算体积 → 看一眼数字 → 点开始取回」，
// 中间隔通常是几十秒到两三分钟，10 分钟能稳稳覆盖这段人工确认时间；
// 再长就危险——这段时间里用户可能已经在 123 网页端删了或改了文件，
// 复用旧列表会漏文件或对不上 size（size 对不上还能被下载时的真实大小纠正，
// 漏文件则不会）。超过 10 分钟就当没有缓存，重新走同步 walk。
const scanCacheMaxAge = 10 * time.Minute

// scanState 是一次体积扫描的状态。
// 体积统计是异步任务：estimate 立刻返回，前端轮询 scan-progress 取进度与最终结果。
type scanState struct {
	running   bool
	finished  bool
	done      int64
	total     int64
	bytes     int64
	fileCount int
	totalSize int64
	cats      map[string]int64
	errMsg    string
	startedAt time.Time
	endedAt   time.Time

	// files 是这次扫描展开出来的**文件级列表**，只留在后端内存里。
	// /api/files/scan-progress 不会把它吐给前端（几千条会撑爆响应），
	// 但 POST /api/tasks 要靠它秒回，避免再走一次同样量级的递归。
	files []cloud.WalkItem
	// fingerprint 是这次扫描对应的选择集指纹，用来判断能否复用。
	fingerprint string
}

// scanManager 管理后台扫描任务的生命周期。
// 同一时刻只跑一个扫描：新的 estimate 会复用正在跑的那次，而不是并行再扫一遍
// （并行会把 123 的 3 req/s 限流打爆）。
type scanManager struct {
	mu      sync.Mutex
	state   *scanState
	cancel  context.CancelFunc
	baseCtx context.Context
	stop    context.CancelFunc
}

// newScanManager 创建管理器。baseCtx 用于进程退出时取消所有扫描。
func newScanManager(baseCtx context.Context) *scanManager {
	ctx, cancel := context.WithCancel(baseCtx)
	return &scanManager{baseCtx: ctx, stop: cancel}
}

// Stop 取消正在跑的扫描并停止管理器（进程退出时调用）。
func (m *scanManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.stop()
}

// Running 报告当前是否有扫描在跑。
func (m *scanManager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state != nil && m.state.running
}

// Start 启动一次扫描；已有扫描在跑时返回 false（复用那一次）。
// fingerprint 是选择集指纹，扫描结果会被它标记，供 POST /api/tasks 判断能否复用。
func (m *scanManager) Start(fingerprint string, walk func(ctx context.Context) (cloud.WalkResult, error), onProgress func()) bool {
	m.mu.Lock()
	if m.state != nil && m.state.running {
		m.mu.Unlock()
		return false
	}
	// 上一次如果还在（理论上不会），先取消掉。
	if m.cancel != nil {
		m.cancel()
	}
	st := &scanState{running: true, startedAt: time.Now(), cats: map[string]int64{}, fingerprint: fingerprint}
	m.state = st
	ctx, cancel := context.WithCancel(m.baseCtx)
	m.cancel = cancel
	m.mu.Unlock()

	go func() {
		res, err := walk(ctx)
		cancel()

		m.mu.Lock()
		defer m.mu.Unlock()
		st.running = false
		st.finished = true
		st.endedAt = time.Now()
		if err != nil {
			st.errMsg = humanizeScanError(err)
			st.cats = map[string]int64{}
			return
		}
		st.fileCount = res.FileCount
		st.totalSize = res.TotalBytes
		st.cats = res.ByCategory
		// 文件级列表留在后端内存，供 POST /api/tasks 复用。
		st.files = res.Files
		if onProgress != nil {
			onProgress()
		}
	}()
	return true
}

// CachedSelection 返回与给定指纹一致、且未超过新鲜度上限的扫描文件列表。
// 第二个返回值表示能不能复用。
func (m *scanManager) CachedSelection(fingerprint string, maxAge time.Duration) ([]cloud.WalkItem, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.state
	if st == nil || !st.finished || st.errMsg != "" {
		return nil, false
	}
	if st.fingerprint == "" || st.fingerprint != fingerprint {
		return nil, false // 用户改了勾选，不能硬套旧结果
	}
	if len(st.files) == 0 {
		return nil, false
	}
	if maxAge > 0 && time.Since(st.endedAt) > maxAge {
		return nil, false // 超过新鲜度上限，重新走同步 walk
	}
	return st.files, true
}

// Snapshot 取当前扫描状态快照（给 /api/files/scan-progress 用）。
func (m *scanManager) Snapshot() (finished bool, result *cloud.WalkResult, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return false, nil, ""
	}
	st := m.state
	if !st.finished {
		return false, nil, ""
	}
	if st.errMsg != "" {
		return true, nil, st.errMsg
	}
	res := &cloud.WalkResult{FileCount: st.fileCount, TotalBytes: st.totalSize, ByCategory: st.cats}
	return true, res, ""
}

// humanizeScanError 把错误翻成能直接显示给人看的话。
// 扫描失败必须让前端看得到，不能只写日志。
func humanizeScanError(err error) string {
	switch cloud.KindOf(err) {
	case cloud.KindRateLimited:
		return "123 接口返回 429（限流），扫描中断，请稍后重试"
	case cloud.KindNoLogin:
		return "登录态失效，请重新扫码登录后再计算体积"
	case cloud.KindTraffic5113:
		return "自用下载流量不足（非闲时），请等闲时再计算体积"
	case cloud.KindSignChanged:
		return "123 接口已变更，扫描中断，请稍后重试"
	case cloud.KindNotFound:
		return "选中的文件已被删除或移动，扫描中断，请重新选择"
	case cloud.KindUpstream:
		return "扫描失败：123 接口暂时不可用，请稍后重试"
	}
	if errors.Is(err, context.Canceled) {
		return "扫描已取消"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "扫描超时，请减少选择范围后重试"
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "未知错误"
	}
	return "扫描失败：" + msg
}
