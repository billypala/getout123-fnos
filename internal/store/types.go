package store

import (
	"time"

	"github.com/billypala/getout123-fnos/internal/disk"
)

// TaskStatus 任务状态，取值与 CONTRACT.md 一致（前端按字符串判断）。
type TaskStatus string

const (
	StatusWaiting       TaskStatus = "waiting"
	StatusWaitingWindow TaskStatus = "waiting_window"
	StatusDownloading   TaskStatus = "downloading"
	StatusVerifying     TaskStatus = "verifying"
	StatusDone          TaskStatus = "done"
	StatusFailed        TaskStatus = "failed"
	StatusSkipped       TaskStatus = "skipped"
)

// Task 一个下载任务的完整记录，整体落盘到 state.json。
type Task struct {
	ID        string     `json:"id"`
	FileID    int64      `json:"fileId"`
	ParentID  int64      `json:"parentId"`
	Name      string     `json:"name"`
	Size      int64      `json:"size"`
	Etag      string     `json:"etag"`
	S3KeyFlag string     `json:"s3KeyFlag"`
	Type      int        `json:"type"`
	AbsPath   string     `json:"absPath"`
	DoneBytes int64      `json:"doneBytes"`
	Status    TaskStatus `json:"status"`
	// AllowPaid 是用户对**这一个任务**的显式授权：允许扣 123 自用下载流量，
	// 即使不在闲时也下。只能由用户在 retry 时传 allowPaid:true 设置，
	// **没有任何自动设置路径**（自动转付费是灾难）。
	AllowPaid bool `json:"allowPaid,omitempty"`
	// NextRetryAt 是冷却到期时间。waiting_window 的任务在这之前不会被重新派发。
	// 没有它就会出现"派发→失败→挂起→立刻提升→再派发"的自旋（真机踩过，5 万次）。
	NextRetryAt time.Time `json:"nextRetryAt,omitempty"`
	// Paused 用户手动暂停。为了不污染契约里的 status 取值，单列一个内部字段。
	Paused    bool      `json:"paused"`
	Attempts  int       `json:"attempts"`
	Error     string    `json:"error"`
	ErrorCode string    `json:"errorCode"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Settings 用户设置，对应 /api/settings（tokenMasked/loggedIn 不落这里）。
type Settings struct {
	DestPath          string `json:"destPath"`
	Concurrency       int    `json:"concurrency"`
	PreserveStructure bool   `json:"preserveStructure"`
	AutoStart         bool   `json:"autoStart"`
	VerifyMd5         bool   `json:"verifyMd5"`
	// TokenState 记录 token 的**已知有效性**：valid / expired / none。
	// 持久化在 config.json 里：否则重启后又变回 valid，界面继续骗用户"已登录"。
	TokenState string `json:"tokenState,omitempty"`

	// AutoPick 是「夜间自动取回」：闲时窗口开启时，自动预检 AutoPickParent 目录，
	// 把「本人首传」（免费）的文件自动建任务下载；非免费的一律不碰。
	// AutoPickParent 是目录的 parentId，"0" 表示云盘根目录。
	AutoPick       bool   `json:"autoPick,omitempty"`
	AutoPickParent string `json:"autoPickParent,omitempty"`
	AutoPickRepeat bool   `json:"autoPickRepeat,omitempty"`
	AutoPickState  string `json:"autoPickState,omitempty"`
	AutoPickResult string `json:"autoPickResult,omitempty"`
	AutoPickLast   string `json:"autoPickLast,omitempty"`
}

// tokenState 的取值。
const (
	TokenStateValid   = "valid"
	TokenStateExpired = "expired"
	TokenStateNone    = "none"
)

// State 是 state.json 的结构。
type State struct {
	Version int    `json:"version"`
	Seq     int    `json:"seq"`
	Tasks   []Task `json:"tasks"`
}

// Normalize 把越界或缺失的配置项拉回合法范围。
func (s *Settings) Normalize() {
	if s.Concurrency < 1 {
		s.Concurrency = 1
	}
	if s.Concurrency > 4 {
		s.Concurrency = 4
	}
	if s.DestPath == "" {
		s.DestPath = DefaultDestPath()
	}
	// 路径统一成平台标准写法，避免 C://Users//x 这种脏值被落盘、被展示。
	s.DestPath = disk.Normalize(s.DestPath)
}
