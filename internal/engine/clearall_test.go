package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// clearAllSetup 造一个引擎 + 两条任务：一条已完成（最终文件真实存在于磁盘）、
// 一条等待中（带 .part 与 .meta）。
func clearAllSetup(t *testing.T) (*Engine, string, *store.Task, *store.Task) {
	t.Helper()
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	done := mkTask(dir, "已完成的.mp4", 100)
	done.ID = "t_done"
	done.Status = store.StatusDone
	done.DoneBytes = 100
	// 已完成任务的最终文件：必须真实存在
	if err := os.WriteFile(done.AbsPath, []byte("这是用户的成果，不许删"), 0o644); err != nil {
		t.Fatal(err)
	}

	waiting := mkTask(dir, "未完成的.mp4", 200)
	waiting.ID = "t_waiting"
	waiting.Status = store.StatusWaiting
	waiting.DoneBytes = 50
	// 未完成任务的断点
	if err := os.WriteFile(waiting.AbsPath+partSuffix, []byte("半截"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(waiting.AbsPath+metaSuffix, []byte(`{"fileId":123}`), 0o644); err != nil {
		t.Fatal(err)
	}

	en.mu.Lock()
	en.tasks = []*store.Task{done, waiting}
	en.byID = map[string]*store.Task{done.ID: done, waiting.ID: waiting}
	en.mu.Unlock()
	return en, dir, done, waiting
}

// 核心安全断言：清空任务**绝不能删已完成任务的最终文件**。
func TestClearAllKeepsDoneFiles(t *testing.T) {
	en, _, done, waiting := clearAllSetup(t)

	res := en.ClearAll()

	// 成果还在
	if b, err := os.ReadFile(done.AbsPath); err != nil {
		t.Fatalf("已完成任务的最终文件被删了：%v", err)
	} else if string(b) != "这是用户的成果，不许删" {
		t.Fatalf("已完成文件内容被改了：%q", b)
	}
	// 未完成的断点被删
	if _, err := os.Stat(waiting.AbsPath + partSuffix); !os.IsNotExist(err) {
		t.Fatal("未完成任务的 .part 应该被删掉")
	}
	if _, err := os.Stat(waiting.AbsPath + metaSuffix); !os.IsNotExist(err) {
		t.Fatal("未完成任务的 .meta 应该被删掉")
	}
	// 列表清空
	en.mu.Lock()
	n := len(en.tasks)
	en.mu.Unlock()
	if n != 0 {
		t.Fatalf("任务列表应该清空，实际还剩 %d 条", n)
	}
	// 返回体
	if res.Removed != 2 {
		t.Fatalf("removed 应为 2，实际 %d", res.Removed)
	}
	if res.PartsDeleted != 1 {
		t.Fatalf("partsDeleted 应为 1（只有一个未完成任务有 .part），实际 %d", res.PartsDeleted)
	}
	if res.PartsFailed != 0 {
		t.Fatalf("不该有删除失败，实际 %d", res.PartsFailed)
	}
}

// 只删任务自己的断点：同目录里别人的 .part 一个都不许碰。
func TestClearAllOnlyDeletesOwnParts(t *testing.T) {
	en, dir, _, _ := clearAllSetup(t)

	other := filepath.Join(dir, "other.bin"+partSuffix)
	if err := os.WriteFile(other, []byte("别人的断点"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 还有个同名但不同目录的
	sub := filepath.Join(dir, "子目录")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(sub, "未完成的.mp4"+partSuffix)
	if err := os.WriteFile(nested, []byte("同名的另一个文件"), 0o644); err != nil {
		t.Fatal(err)
	}

	en.ClearAll()

	if _, err := os.Stat(other); err != nil {
		t.Fatalf("不相干的 other.bin.part 被删了：%v", err)
	}
	if _, err := os.Stat(nested); err != nil {
		t.Fatalf("同目录/子目录里同名的另一个 .part 被删了：%v", err)
	}
}

// 返回的三个数字要与实际一致（含"有待传输任务但没在跑"的情形）。
func TestClearAllReturnsCounts(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	// 3 条：1 完成、1 等待（有 part）、1 失败（有 part）
	done := mkTask(dir, "done.mp4", 1)
	done.ID = "t1"
	done.Status = store.StatusDone
	_ = os.WriteFile(done.AbsPath, []byte("x"), 0o644)

	w := mkTask(dir, "wait.mp4", 1)
	w.ID = "t2"
	w.Status = store.StatusWaiting
	_ = os.WriteFile(w.AbsPath+partSuffix, []byte("x"), 0o644)

	f := mkTask(dir, "fail.mp4", 1)
	f.ID = "t3"
	f.Status = store.StatusFailed
	_ = os.WriteFile(f.AbsPath+partSuffix, []byte("x"), 0o644)

	en.mu.Lock()
	en.tasks = []*store.Task{done, w, f}
	en.byID = map[string]*store.Task{"t1": done, "t2": w, "t3": f}
	en.mu.Unlock()

	res := en.ClearAll()
	if res.Removed != 3 {
		t.Fatalf("removed 应为 3，实际 %d", res.Removed)
	}
	if res.PartsDeleted != 2 {
		t.Fatalf("partsDeleted 应为 2（waiting 与 failed 各一个），实际 %d", res.PartsDeleted)
	}
	if res.Aborted != 0 {
		t.Fatalf("没有在跑的下载，aborted 应为 0，实际 %d", res.Aborted)
	}
	// 完成任务的文件仍在
	if _, err := os.Stat(done.AbsPath); err != nil {
		t.Fatal("done 的文件不该被删")
	}
	// store 里的任务也清空了
	state, err := en.st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tasks) != 0 {
		t.Fatalf("落盘的任务也该清空，实际 %d 条", len(state.Tasks))
	}
}

// 清空时在途下载要被真的打断（不是只删记录）。
func TestClearAllAbortsInFlight(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	task := mkTask(dir, "在跑.mp4", 1<<30)
	task.ID = "t_run"
	task.Status = store.StatusDownloading
	en.mu.Lock()
	en.tasks = []*store.Task{task}
	en.byID = map[string]*store.Task{task.ID: task}
	en.running = 1 // 假装有个 worker 在跑
	en.mu.Unlock()

	// 150ms 后把 running 归零，模拟传输被 clearing 打断后退出
	go func() {
		time.Sleep(150 * time.Millisecond)
		en.mu.Lock()
		en.running = 0
		en.mu.Unlock()
	}()

	res := en.ClearAll()
	if res.Aborted != 1 {
		t.Fatalf("在途任务应计入 aborted=1，实际 %d", res.Aborted)
	}
	if en.clearing.Load() {
		t.Fatal("清空结束后必须复位 clearing，否则引擎再也不派发任务")
	}
}
