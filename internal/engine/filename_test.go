package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/billypala/getout123-fnos/internal/store"
)

// Linux 文件名上限 255 字节：超长会让落盘直接失败，任务永远下不来。
// 截断后必须：不超过上限、保留扩展名、不同文件不会撞成同一个名字。
func TestShortenName(t *testing.T) {
	// 100 个汉字 = 300 字节，再加 .bin
	long := strings.Repeat("固", 100) + ".bin"
	if len(long) <= 255 {
		t.Fatalf("测试数据不够长：%d 字节", len(long))
	}

	got := shortenName(long, 12345)
	if len(got) > maxNameBytes {
		t.Fatalf("截断后仍有 %d 字节，超过 %d", len(got), maxNameBytes)
	}
	if !strings.HasSuffix(got, ".bin") {
		t.Fatalf("扩展名被截掉了：%q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatal("截断把 UTF-8 字符切坏了")
	}
	if len(strings.TrimSuffix(got, ".bin")) == 0 {
		t.Fatal("截断后名字空了")
	}
	// 幂等：再截一次不该继续变化
	if again := shortenName(got, 12345); again != got {
		t.Fatalf("截断不幂等：%q -> %q", got, again)
	}

	// 两个不同的长文件（前缀相同）不能撞成同一个名字
	other := strings.Repeat("固", 100) + "2.bin"
	if shortenName(long, 1) == shortenName(other, 2) {
		t.Fatal("不同的长文件名被截成了同一个名字，会互相覆盖")
	}
	// 同一个 fileId 的同一个文件，多次截断结果稳定
	if shortenName(long, 1) != shortenName(long, 1) {
		t.Fatal("同一个文件两次截断结果不一致")
	}

	// 短名字原样返回
	short := "固件.bin"
	if shortenName(short, 1) != short {
		t.Fatalf("短名字不该被改：%q", shortenName(short, 1))
	}

	// 断点文件也不能超限：最终名 + .gout123.part.meta 要 <= 255
	if len(got)+len(metaSuffix) > maxNameBytes {
		t.Fatalf("加上断点后缀会超限：%d + %d", len(got), len(metaSuffix))
	}
}

// 截断只动文件名，目录结构要保留。
func TestShortenRelPath(t *testing.T) {
	long := strings.Repeat("目", 90) + "/" + strings.Repeat("固", 100) + ".bin"
	got := shortenRelPath(long, 7)
	dir, base := filepath.Split(filepath.FromSlash(got))
	if !strings.HasSuffix(dir, string(filepath.Separator)) || strings.Count(got, "/") != 1 {
		t.Fatalf("目录结构应该保留，实际 %q", got)
	}
	if len(base) > maxNameBytes {
		t.Fatalf("文件名仍超限：%d", len(base))
	}
}

// 入队时就要截断：任务里显示的路径必须等于真实落盘路径。
func TestEnqueueShortensLongName(t *testing.T) {
	en, dir := newTestEngine(t)
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })

	longName := strings.Repeat("固", 100) + ".bin"
	created, _, _ := en.Enqueue([]NewTask{
		{FileID: 424242, Name: longName, Size: 10, RelPath: longName},
	})
	if created != 1 {
		t.Fatalf("应该入队 1 条，实际 %d", created)
	}
	got := en.tasks[0].AbsPath
	base := filepath.Base(got)
	if len(base) > maxNameBytes {
		t.Fatalf("入队后的文件名仍有 %d 字节（超 255），落盘会失败", len(base))
	}
	if !strings.HasSuffix(base, ".bin") {
		t.Fatalf("扩展名丢了：%q", base)
	}
}
