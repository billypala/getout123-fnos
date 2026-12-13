package engine

import (
	"os"
	"time"

	"github.com/billypala/getout123-fnos/internal/store"
)

// ClearAllResult 是"清空所有任务"的结果。
type ClearAllResult struct {
	Removed      int `json:"removed"`
	Aborted      int `json:"aborted"`
	PartsDeleted int `json:"partsDeleted"`
	PartsFailed  int `json:"partsFailed"`
}

// ClearAll 清空所有任务。
//
// 语义（严格按这个来，**绝不能删用户的成果**）：
//  1. 先停：让在途传输立刻中断，并等 goroutine 真的退出；
//  2. 删断点：只删**未完成**任务自己的 .gout123.part / .gout123.part.meta；
//  3. 保留成果：已 done 的任务，其最终文件**一律不动**，只移除任务记录；
//  4. 清列表。
//
// 安全性：删断点时只按 t.AbsPath + 后缀算绝对路径，绝不按目录扫描——
// 哪怕同一目录里有别人的 .part 也不许碰。
func (e *Engine) ClearAll() ClearAllResult {
	res := ClearAllResult{}

	// 1) 先停：标志位置上，在途传输会在下一个缓冲区就返回
	e.clearing.Store(true)
	defer e.clearing.Store(false)

	// 等 running 归零（最多 15 秒）。没等到也不阻塞用户，但要在日志里说清楚。
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		n := e.running
		aborted := 0
		for _, t := range e.tasks {
			if t.Status == store.StatusDownloading || t.Status == store.StatusVerifying {
				aborted++
			}
		}
		e.mu.Unlock()
		if n == 0 {
			res.Aborted = aborted
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 2) 快照（清空列表之前）
	e.mu.Lock()
	tasks := append([]*store.Task(nil), e.tasks...)
	e.mu.Unlock()

	// 3) 删未完成任务的断点文件
	for _, t := range tasks {
		if t.Status == store.StatusDone {
			continue // 成果：最终文件与记录都按"只移除记录"处理，绝不删文件
		}
		part := t.AbsPath + partSuffix
		meta := t.AbsPath + metaSuffix
		if err := os.Remove(part); err == nil {
			res.PartsDeleted++
		} else if !os.IsNotExist(err) {
			res.PartsFailed++
			e.log("清空任务：删除断点失败 %s：%v", part, err)
		}
		if err := os.Remove(meta); err != nil && !os.IsNotExist(err) {
			res.PartsFailed++
			e.log("清空任务：删除断点元数据失败 %s：%v", meta, err)
		}
	}

	// 4) 清列表
	e.mu.Lock()
	res.Removed = len(e.tasks)
	e.tasks = nil
	e.byID = map[string]*store.Task{}
	e.dirty = true
	e.mu.Unlock()

	if res.Removed > 0 || res.PartsDeleted > 0 {
		_ = e.Save()
	}
	e.log("清空任务：移除 %d 条，中断 %d 条，删除断点 %d 个，失败 %d 个（已完成文件的成果全部保留）",
		res.Removed, res.Aborted, res.PartsDeleted, res.PartsFailed)
	return res
}
