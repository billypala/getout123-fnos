// Package engine 是下载引擎：任务队列、并发控制、断点续传、重试、闲时启停。
// 所有对外暴露的状态都取自内存快照，/api/status 每秒调用不会碰网络和磁盘。
package engine

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/internal/window"
)

const (
	// partSuffix 断点文件后缀，下载中是它，完成后才改名成正式文件。
	partSuffix = ".gout123.part"
	// metaSuffix 断点元数据后缀，记录文件大小与 etag，用于判断断点还能不能用。
	metaSuffix = ".gout123.part.meta"
	// maxAttempts 单个任务最多尝试次数（因窗口中断而挂起不计入）。
	maxAttempts = 3
	// maxWorkers 并发由设置限制在 1-4，这里给池子预留到 4。
	maxWorkers = 4
	// tickInterval 调度心跳。
	tickInterval = 500 * time.Millisecond
	// persistEvery 状态落盘最小间隔，避免每秒写盘。
	persistEvery = 2 * time.Second
	// stallTimeout 下载流多久没有新数据就判定为僵死、打断后重试。
	stallTimeout = 3 * time.Minute

	// maxAttemptsHard 一个任务累计尝试的硬上限。到顶直接判失败，
	// 不允许在用户不知情的情况下无限重试（真机曾空转 5 万次）。
	maxAttemptsHard = 20

	// 挂起冷却时长。挂起的任务在这段时间内不会被重新派发。
	//   - 5113 自用流量不足：等下一个闲时窗口，同时避免每个 tick 都去撞 123
	//   - 未登录：等用户扫码，中间反复打接口没有意义
	//   - 被硬停线打断：窗口刚关，等一会儿再看（通常要到次日 02:00 才会真正开工）
	cooldownTraffic5113 = 300 * time.Second
	cooldownNoLogin     = 600 * time.Second
	cooldownWindowAbort = 60 * time.Second
)

// errClearing 表示任务被"清空所有任务"中断。
var errClearing = errors.New("清空任务：传输已中断")

// errTooManyAttempts 是尝试次数到顶时的错误文案（直接展示给用户）。
const errTooManyAttempts = "已连续尝试 20 次仍未成功，请检查网络或稍后手动重试"

// errNotEligible 是「文件不在免费范围」的说明。这段话要能解释清楚为什么等也没用。
const errNotEligible = "该文件不在免费范围：123 只对「本人首次上传」的文件免费，转存或他人先传过的文件即使闲时也扣自用流量"

// NewTask 创建一个任务的入参。
type NewTask struct {
	FileID    int64
	ParentID  int64
	Name      string
	Size      int64
	Etag      string
	S3KeyFlag string
	Type      int
	RelPath   string
}

// TaskView 是 /api/tasks 的条目，字段名与 CONTRACT.md 一致。
type TaskView struct {
	ID        string           `json:"id"`
	FileID    int64            `json:"fileId"`
	Name      string           `json:"name"`
	Size      int64            `json:"size"`
	DoneBytes int64            `json:"doneBytes"`
	Status    store.TaskStatus `json:"status"`
	Attempts  int              `json:"attempts"`
	Error     string           `json:"error"`
	Path      string           `json:"path"`
	// AllowPaid 表示这个任务已由用户授权扣流量下载（界面上该有明确标记）。
	AllowPaid bool   `json:"allowPaid,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

// Summary 任务汇总。
type Summary struct {
	Waiting     int `json:"waiting"`
	Downloading int `json:"downloading"`
	Done        int `json:"done"`
	Failed      int `json:"failed"`
}

// QueueStat 是 /api/status 的 queue 节点。
type QueueStat struct {
	Waiting     int   `json:"waiting"`
	Downloading int   `json:"downloading"`
	Done        int   `json:"done"`
	Failed      int   `json:"failed"`
	TotalBytes  int64 `json:"totalBytes"`
	DoneBytes   int64 `json:"doneBytes"`
	SpeedBps    int64 `json:"speedBps"`
}

// Engine 下载引擎。
type Engine struct {
	st  *store.Store
	cl  *cloud.Client
	clk *clock.Clock
	log func(format string, args ...any)

	mu          sync.Mutex
	tasks       []*store.Task
	byID        map[string]*store.Task
	seq         int
	running     int
	dirty       bool
	lastPersist time.Time
	scanning    bool

	bytesDone   int64
	sampleAt    time.Time
	sampleBytes int64
	speed       int64

	started bool
	quit    chan struct{}
	wg      sync.WaitGroup

	// autoPickRunning 保证同一时刻只有一个自动取回协程在跑。
	autoPickRunning bool

	// canStartNow 决定此刻能不能发起新任务/取新下载地址。
	// 默认就是 window.CanStartNew（硬停线 08:58:30），
	// 抽成字段是为了让测试能在非闲时驱动下载链路（产品硬约束：非闲时绝不下载）。
	canStartNow func(time.Time) bool

	// clearing 为 true 表示正在执行"清空所有任务"：在途传输立即中断、不再派发新任务。
	// 清空是用户显式操作，必须真的把 goroutine 停下来再删文件，不能只删记录。
	clearing atomic.Bool

	// shouldAbort 决定在途下载是否必须中断（硬停线 08:59:30）。
	// 同样抽成字段，方便测试驱动下载链路。
	shouldAbort func(time.Time) bool
}

// New 创建引擎并从 state.json 恢复任务表。
func New(st *store.Store, cl *cloud.Client, clk *clock.Clock, logf func(string, ...any)) (*Engine, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	e := &Engine{
		st: st, cl: cl, clk: clk, log: logf,
		byID:        map[string]*store.Task{},
		sampleAt:    time.Now(),
		lastPersist: time.Now(),
		canStartNow: window.CanStartNew,
		shouldAbort: window.ShouldAbort,
	}
	state, err := st.LoadState()
	if err != nil {
		return nil, err
	}
	e.seq = state.Seq
	for i := range state.Tasks {
		t := state.Tasks[i]
		// 上次退出时正在下载/校验的任务，重启后回到 waiting 等窗口。
		if t.Status == store.StatusDownloading || t.Status == store.StatusVerifying {
			t.Status = store.StatusWaiting
		}
		if t.DoneBytes < 0 {
			t.DoneBytes = 0
		}
		// 历史版本或手工改过的 state.json 可能留下不干净的分隔符，统一归一化。
		if t.AbsPath != "" {
			t.AbsPath = filepath.Clean(t.AbsPath)
		}
		e.tasks = append(e.tasks, &t)
		e.byID[t.ID] = &t
	}
	return e, nil
}
