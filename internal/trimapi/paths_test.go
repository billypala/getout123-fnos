package trimapi

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// 路径前缀伪装：/volume-fake 不能被当成 /vol 下的路径。
func TestVolumeOfRejectsFakePrefix(t *testing.T) {
	bad := []string{
		"/volume-fake/1000",
		"/volume/1000",
		"/volfoo/1000",
		"/vol/1000",
		"/vol1x/1000",
		"/vol-1/1000",
		"/home/user",
		"/etc/passwd",
		"vol1/1000", // 相对路径
		"",          // 空
		"/",         // 根
		"/vol1",     // 只有卷本身，没有下一级
	}
	for _, p := range bad {
		if got := VolumeOf(p); got >= 0 {
			t.Fatalf("%q 不该被认成合法卷路径（VolumeOf=%d）", p, got)
		}
		if _, err := ValidateVolumePath(p); err == nil {
			t.Fatalf("%q 应该被 ValidateVolumePath 拒绝", p)
		}
	}
	good := []string{"/vol1/1000", "/vol2/1000/项目A", "/vol00/1000", "/vol12/1000/子目录"}
	for _, p := range good {
		if got := VolumeOf(p); got < 0 {
			t.Fatalf("%q 应该被认成合法卷路径", p)
		}
	}
}

// 路径穿越与编码绕过。
func TestValidateRejectsTraversal(t *testing.T) {
	bad := []string{
		"/vol1/../etc",
		"/vol1/1000/../../etc/passwd",
		"/vol1/1000/../../../",
		"/vol1/%2e%2e/%2e%2e/etc",
		"/vol1/1000/%2e%2e%2f%2e%2e%2fetc",
	}
	for _, p := range bad {
		if _, err := ValidateVolumePath(p); err == nil {
			t.Fatalf("%q 应该被拒绝", p)
		}
	}
}

// 目录前缀伪装：/vol1/share-other 不是 /vol1/share 的子目录。
func TestWithinDirNoPrefixSpoof(t *testing.T) {
	if !WithinDir("/vol1/share", "/vol1/share/项目") {
		t.Fatal("真正的子目录应该匹配")
	}
	if !WithinDir("/vol1/share", "/vol1/share") {
		t.Fatal("目录自身应该匹配")
	}
	if WithinDir("/vol1/share", "/vol1/share-other") {
		t.Fatal("/vol1/share-other 不该被当成 /vol1/share 的子目录")
	}
	if WithinDir("/vol1/share", "/vol1/shareX/y") {
		t.Fatal("/vol1/shareX/y 不该被当成子目录")
	}
	if WithinDir("/vol1/share", "/vol2/share") {
		t.Fatal("不同卷不该匹配")
	}
	if WithinDir("/vol1/share", "/vol1/share/../other") {
		t.Fatal("穿越后不该匹配")
	}
}

// 符号链接逃逸（只在能建 symlink 的平台上验证）。
func TestValidateRejectsSymlinkEscape(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只有 linux 上有 /vol 结构与 symlink 语义")
	}
	base := t.TempDir()
	vol := filepath.Join(base, "vol1")
	if err := os.MkdirAll(filepath.Join(vol, "1000"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(vol, "escape")
	if err := os.Symlink("/etc", link); err != nil {
		t.Skipf("建不了 symlink：%v", err)
	}
	if _, err := ValidateVolumePath(link); err == nil {
		t.Fatal("指向卷外的符号链接应该被拒绝")
	}
}
