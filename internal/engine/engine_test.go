package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/internal/window"
)

func newTestEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("打开 store 失败：%v", err)
	}
	en, err := New(st, cloud.New(), clock.New(nil), nil)
	if err != nil {
		t.Fatalf("创建引擎失败：%v", err)
	}
	return en, dir
}

func mkTask(dir, name string, size int64) *store.Task {
	return &store.Task{
		ID: "t_0001", FileID: 123, Name: name, Size: size,
		Etag: "0123456789abcdef0123456789abcdef", Type: 0,
		AbsPath:   filepath.Join(dir, name),
		Status:    store.StatusDownloading,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
}

// 断点元数据必须严格对应 fileId + size + etag，任何一项变了就不能续。
func TestPartMetaMatch(t *testing.T) {
	dir := t.TempDir()
	task := mkTask(dir, "a.mp4", 100)
	metaPath := task.AbsPath + metaSuffix

	if partMetaMatch(metaPath, task) {
		t.Fatal("没有元数据时不该判定为可续")
	}
	if err := writePartMeta(metaPath, task); err != nil {
		t.Fatalf("写元数据失败：%v", err)
	}
	if !partMetaMatch(metaPath, task) {
		t.Fatal("刚写的元数据应该匹配")
	}

	other := *task
	other.Size = 200
	if partMetaMatch(metaPath, &other) {
		t.Fatal("大小变了不该判定为可续")
	}
	other = *task
	other.Etag = "ffffffffffffffffffffffffffffffff"
	if partMetaMatch(metaPath, &other) {
		t.Fatal("etag 变了不该判定为可续")
	}
	other = *task
	other.FileID = 999
	if partMetaMatch(metaPath, &other) {
		t.Fatal("换文件了不该判定为可续")
	}

	if err := os.WriteFile(metaPath, []byte("{坏掉的 json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if partMetaMatch(metaPath, task) {
		t.Fatal("元数据损坏时不该判定为可续")
	}
}

// 下载完成后 .part 改名成正式文件，元数据删掉，状态置 done。
func TestFinishPart(t *testing.T) {
	en, dir := newTestEngine(t)
	task := mkTask(dir, "b.bin", 5)
	part := task.AbsPath + partSuffix
	final := task.AbsPath

	if err := os.WriteFile(part, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMeta(final+metaSuffix, task); err != nil {
		t.Fatal(err)
	}

	if err := en.finishPart(task, part, final); err != nil {
		t.Fatalf("完成落盘失败：%v", err)
	}
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("正式文件应该存在：%v", err)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatal("断点文件应该已经改名")
	}
	if _, err := os.Stat(final + metaSuffix); !os.IsNotExist(err) {
		t.Fatal("元数据应该被清掉")
	}
	if task.Status != store.StatusDone {
		t.Fatalf("任务状态应该是 done，实际 %s", task.Status)
	}
	if task.DoneBytes != 5 {
		t.Fatalf("doneBytes 应该是 5，实际 %d", task.DoneBytes)
	}
}

// 目标文件已存在且大小一致时不该再发任何请求。
func TestTransferShortCircuitsOnExistingFile(t *testing.T) {
	en, dir := newTestEngine(t)
	task := mkTask(dir, "c.bin", 4)
	if err := os.WriteFile(task.AbsPath, []byte("done"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := en.transfer(task); err != nil {
		t.Fatalf("已完成的文件不该报错：%v", err)
	}
	if task.Status != store.StatusDone {
		t.Fatalf("状态应该是 done，实际 %s", task.Status)
	}
}

// 窗口外不允许发起新任务。
func TestRunTaskOutsideWindowParks(t *testing.T) {
	en, dir := newTestEngine(t)
	task := mkTask(dir, "d.bin", 10)
	en.started = true

	if window.CanStartNew(time.Now()) {
		t.Skip("当前正好在闲时窗口内，跳过这条用例")
	}
	en.runTask(task)
	if task.Status != store.StatusWaitingWindow {
		t.Fatalf("窗口外应该挂起成 waiting_window，实际 %s", task.Status)
	}
}

// 队列去重：同 fileId + 同路径不重复入队。
func TestEnqueueDedup(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	item := NewTask{FileID: 1, Name: "x.mp4", Size: 10, RelPath: "x.mp4"}
	created, skipped, need := en.Enqueue([]NewTask{item})
	if created != 1 || skipped != 0 || need != 10 {
		t.Fatalf("首次入队应该是 1/0/10，实际 %d/%d/%d", created, skipped, need)
	}
	created, skipped, _ = en.Enqueue([]NewTask{item})
	if created != 0 || skipped != 1 {
		t.Fatalf("重复入队应该被跳过，实际 created=%d skipped=%d", created, skipped)
	}
}

// 父子重复声明：同一 fileId 但相对路径不同（A/X 与 X），
// 也不能建出两条任务 —— 否则两个 worker 会抢写，写出损坏文件。
func TestEnqueueDedupByFileIDAcrossPaths(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	const sameFile = 888
	created, skipped, need := en.Enqueue([]NewTask{
		{FileID: sameFile, Name: "固件.bin", Size: 100, RelPath: "路由器固件/固件.bin"},
		{FileID: sameFile, Name: "固件.bin", Size: 100, RelPath: "固件.bin"},
	})
	if created != 1 || skipped != 1 {
		t.Fatalf("同一 fileId 只该建一条任务，实际 created=%d skipped=%d", created, skipped)
	}
	if need != 100 {
		t.Fatalf("体积不该翻倍，实际 needBytes=%d", need)
	}
	if got := len(en.tasks); got != 1 {
		t.Fatalf("队列里应该只有 1 条任务，实际 %d", got)
	}
}

// 失败/跳过的任务允许重新入队（人工重试的场景不能被去重挡住）。
func TestEnqueueAllowsReAddAfterFailure(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	item := NewTask{FileID: 9, Name: "y.mp4", Size: 5, RelPath: "y.mp4"}
	if created, _, _ := en.Enqueue([]NewTask{item}); created != 1 {
		t.Fatal("首次入队应该成功")
	}
	id := en.tasks[0].ID
	en.Skip(id)
	created, skipped, _ := en.Enqueue([]NewTask{item})
	if created != 1 || skipped != 0 {
		t.Fatalf("跳过的任务应该允许重新入队，实际 created=%d skipped=%d", created, skipped)
	}
}

// 入队去重也要留日志：被丢弃的 fileId + 队列里已保留的路径。
func TestEnqueueDedupLogs(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	en, err := New(st, cloud.New(), clock.New(nil), func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatal(err)
	}
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	const sameFile = 888
	en.Enqueue([]NewTask{
		{FileID: sameFile, Name: "固件.bin", Size: 100, RelPath: "路由器固件/固件.bin"},
		{FileID: sameFile, Name: "固件.bin", Size: 100, RelPath: "固件.bin"},
	})
	joined := strings.Join(logs, " | ")
	if !strings.Contains(joined, "去重") || !strings.Contains(joined, "888") {
		t.Fatalf("入队去重应该打日志（含 fileId 888），实际：%s", joined)
	}
	if !strings.Contains(joined, "保留") || !strings.Contains(joined, "丢弃") {
		t.Fatalf("日志里应该写清保留/丢弃的路径，实际：%s", joined)
	}
}

// 相对路径里的 ../ 必须被消掉：文件仍然下载，但绝不能跑到下载目录外面。
func TestEnqueueNeutralizesTraversal(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	created, skipped, _ := en.Enqueue([]NewTask{{FileID: 2, Name: "evil", Size: 1, RelPath: "../../evil.sh"}})
	if created != 1 || skipped != 0 {
		t.Fatalf("文件应该照常入队，实际 created=%d skipped=%d", created, skipped)
	}
	got := en.tasks[0].AbsPath
	rel, err := filepath.Rel(dir, got)
	if err != nil {
		t.Fatalf("算相对路径失败：%v", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("路径逃出了下载目录：%s", got)
	}
	if rel != "evil.sh" {
		t.Fatalf("应该把 ../ 消掉后落到 evil.sh，实际 %s", rel)
	}
}
