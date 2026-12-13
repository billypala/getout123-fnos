package disk

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 目录穿越必须被挡住，否则云端文件名里的 ../ 能写到下载目录外面。
func TestSafeJoinRejectsTraversal(t *testing.T) {
	dest := filepath.Clean("/safe/dest")
	if runtime.GOOS == "windows" {
		dest = `C:\safe\dest`
	}
	if _, ok := SafeJoin(dest, "../evil.txt"); ok {
		t.Fatal("../ 应该被拒绝")
	}
	if _, ok := SafeJoin(dest, "a/../../evil.txt"); ok {
		t.Fatal("多级 ../ 应该被拒绝")
	}
	got, ok := SafeJoin(dest, "a/b/c.mp4")
	if !ok {
		t.Fatal("正常相对路径不该被拒")
	}
	want := filepath.Join(dest, "a", "b", "c.mp4")
	if got != want {
		t.Fatalf("拼接结果不对：got=%s want=%s", got, want)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"a?b*c.txt":      "a_b_c.txt",
		`q"u:o|t<e>.txt`: "q_u_o_t_e_.txt",
		"正常名字.mp4":       "正常名字.mp4",
		"":               "unnamed",
		"con.txt":        "_con.txt",
		"tail.  ":        "tail",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Fatalf("SanitizeName(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestIsDangerous(t *testing.T) {
	if runtime.GOOS == "windows" {
		for _, p := range []string{`C:\`, `d:\`, `C:\Windows`, `C:\Windows\System32`} {
			if !IsDangerous(p) {
				t.Fatalf("%s 应该判为危险路径", p)
			}
		}
		if IsDangerous(`D:\123取回`) {
			t.Fatal(`D:\123取回 不该判为危险路径`)
		}
		return
	}
	for _, p := range []string{"/", "/etc", "/usr/bin", "/proc"} {
		if !IsDangerous(p) {
			t.Fatalf("%s 应该判为危险路径", p)
		}
	}
	if IsDangerous("/vol1/123取回") {
		t.Fatal("/vol1/123取回 不该判为危险路径")
	}
}

func TestValidateMessages(t *testing.T) {
	if c := Validate("  "); c.OK || c.Message == "" {
		t.Fatal("空路径应该不通过并给出人话提示")
	}
	// 不存在的路径：ok=false 且 message 非空
	c := Validate(filepath.Join(t.TempDir(), "no-such-dir-xyz"))
	if c.OK || c.Message == "" {
		t.Fatal("不存在的路径应该不通过并给出人话提示")
	}
	// 临时目录本身应该可写
	c = Validate(t.TempDir())
	if !c.OK || !c.Writable {
		t.Fatalf("临时目录应该可写，message=%s", c.Message)
	}
}

// 前端/剪贴板送来的脏路径必须归一化，不能原样落盘或展示。
func TestNormalize(t *testing.T) {
	if got := Normalize("  "); got != "" {
		t.Fatalf("空串应该归一化成空串，实际 %q", got)
	}
	got := Normalize("C://Users//Billy//123取回")
	if runtime.GOOS == "windows" {
		if got != `C:\Users\Billy\123取回` {
			t.Fatalf("Windows 上应该归一化成反斜杠写法，实际 %q", got)
		}
	} else if strings.Contains(got, "//") {
		t.Fatalf("不该留下重复分隔符：%q", got)
	}
	if got := Normalize("/vol1//media/./x"); strings.Contains(got, "//") || strings.Contains(got, "/./") {
		t.Fatalf("POSIX 路径也没归一化：%q", got)
	}
}
