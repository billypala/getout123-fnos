package cloud

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// fakeList 用内存数据模拟 123 的目录列举，只为把"去重"这段逻辑测到。
// tree: parentID -> 该目录下的条目
func fakeList(tree map[int64][]File) listFn {
	return func(ctx context.Context, parentID int64, page, limit int, next string) ([]File, string, int, error) {
		items := tree[parentID]
		return items, "-1", len(items), nil
	}
}

// 父子重复声明：勾了文件夹 A（里面装着 X、Y），又单独勾了 A 里的 X。
// 期望 X 只算一次，体积不翻倍。
func TestWalkDedupByFileID(t *testing.T) {
	const (
		folderA = 100
		fileX   = 200
		fileY   = 201
	)
	tree := map[int64][]File{
		folderA: {
			{FileID: fileX, Name: "固件.bin", Size: 10, Type: 0},
			{FileID: fileY, Name: "说明.pdf", Size: 20, Type: 0},
		},
	}
	c := New()
	roots := []File{
		{FileID: folderA, Name: "路由器固件", Size: 30, Type: 1},
		{FileID: fileX, Name: "固件.bin", Size: 10, Type: 0}, // 父子重复
	}
	res, err := c.walk(context.Background(), fakeList(tree), roots, true, nil)
	if err != nil {
		t.Fatalf("walk 失败：%v", err)
	}
	if res.FileCount != 2 {
		t.Fatalf("X 只该算一次，fileCount 应为 2，实际 %d（文件：%v）", res.FileCount, names(res.Files))
	}
	if res.TotalBytes != 30 {
		t.Fatalf("体积应为 10+20=30，实际 %d", res.TotalBytes)
	}
	if res.ByCategory["archive"] != 10 || res.ByCategory["doc"] != 20 {
		t.Fatalf("分类统计不该重复：%v", res.ByCategory)
	}

	// 每个 fileId 在结果里只能出现一次
	seen := map[int64]int{}
	for _, f := range res.Files {
		seen[f.FileID]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("fileId %d 出现了 %d 次，去重失效", id, n)
		}
	}
}

// 父文件夹重复声明（同一 folder 出现两次）也只展开一次。
func TestWalkDedupFolder(t *testing.T) {
	const folderA, subB, fileX = 100, 101, 200
	tree := map[int64][]File{
		folderA: {{FileID: subB, Name: "sub", Size: 0, Type: 1}},
		subB:    {{FileID: fileX, Name: "a.mp4", Size: 50, Type: 0}},
	}
	c := New()
	roots := []File{
		{FileID: folderA, Name: "A", Type: 1},
		{FileID: subB, Name: "sub", Type: 1}, // 同时又勾了子目录
	}
	res, err := c.walk(context.Background(), fakeList(tree), roots, true, nil)
	if err != nil {
		t.Fatalf("walk 失败：%v", err)
	}
	if res.FileCount != 1 || res.TotalBytes != 50 {
		t.Fatalf("应该只算一次 50，实际 count=%d bytes=%d", res.FileCount, res.TotalBytes)
	}
}

// 显式 includeFolders=false：文件夹条目一个都不展开，只算直接给到的文件。
func TestWalkIncludeFoldersFalse(t *testing.T) {
	const folderA, fileX, fileZ = 100, 200, 300
	tree := map[int64][]File{
		folderA: {{FileID: fileX, Name: "a.mp4", Size: 50, Type: 0}},
	}
	c := New()
	roots := []File{
		{FileID: folderA, Name: "A", Type: 1},
		{FileID: fileZ, Name: "z.txt", Size: 7, Type: 0},
	}
	res, err := c.walk(context.Background(), fakeList(tree), roots, false, nil)
	if err != nil {
		t.Fatalf("walk 失败：%v", err)
	}
	if res.FileCount != 1 || res.TotalBytes != 7 {
		t.Fatalf("includeFolders=false 时只该统计 z.txt（7 字节），实际 count=%d bytes=%d", res.FileCount, res.TotalBytes)
	}
}

func names(files []WalkItem) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out
}

// 去重必须留下可自证的日志：被丢弃的 fileId + 已保留的路径。
// 用户问"我明明勾了怎么少下了"时，日志是唯一证据。
func TestWalkDedupLogsDiscardedPath(t *testing.T) {
	const folderA, fileX = 100, 200
	tree := map[int64][]File{
		folderA: {{FileID: fileX, Name: "固件.bin", Size: 10, Type: 0}},
	}
	var logs []string
	c := New()
	c.SetLogger(func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})

	roots := []File{
		{FileID: folderA, Name: "路由器固件", Type: 1},
		{FileID: fileX, Name: "固件.bin", Size: 10, Type: 0},
	}
	if _, err := c.walk(context.Background(), fakeList(tree), roots, true, nil); err != nil {
		t.Fatalf("walk 失败：%v", err)
	}
	if len(logs) == 0 {
		t.Fatal("父子重复声明时应该打一条去重日志，实际一条都没有")
	}
	joined := strings.Join(logs, " | ")
	for _, must := range []string{"去重", "200", "固件.bin"} {
		if !strings.Contains(joined, must) {
			t.Fatalf("去重日志里应该出现 %q，实际：%s", must, joined)
		}
	}
}
