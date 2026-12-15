package api

import (
	"strings"
	"testing"
)

func TestGuardFSPathFPK(t *testing.T) {
	s := &Server{opt: Options{FPK: true}}

	// 允许：空（根视图）与 /vol<N>/... 合法路径。
	allow := []string{
		"",
		"/vol1/1000",
		"/vol2/share/项目",
		"  /vol1/1000/下载  ",
	}
	for _, p := range allow {
		got, err := s.guardFSPath(p)
		if err != nil {
			t.Errorf("guardFSPath(%q) 应允许，却报错：%v", p, err)
			continue
		}
		if strings.TrimSpace(p) != "" && got == "" {
			t.Errorf("guardFSPath(%q) 应返回规范化路径，却返回空", p)
		}
	}

	// 拒绝：审核指出的宿主目录、穿越、编码绕过、前缀伪装。
	deny := []string{
		"/",
		"/etc",
		"/etc/passwd",
		"/tmp",
		"/usr",
		"/var",
		"/volume-fake/data",
		"/vol1/../../etc",
		"/vol1/1000/../..",
		"relative/path",
		"/vol1/1000/%2e%2e%2fetc",
		"/vol1/1000/%2E%2E/etc",
	}
	for _, p := range deny {
		if got, err := s.guardFSPath(p); err == nil {
			t.Errorf("guardFSPath(%q) 应拒绝，却返回 %q", p, got)
		}
	}
}

func TestGuardFSPathDesktopUnrestricted(t *testing.T) {
	s := &Server{opt: Options{FPK: false}}
	// 桌面版本地磁盘浏览不受 /vol 限制。
	for _, p := range []string{"/", "C:\\Users\\x", "/tmp", "/vol1/1000"} {
		got, err := s.guardFSPath(p)
		if err != nil || got != p {
			t.Errorf("桌面版 guardFSPath(%q) 应原样返回，得到 %q err=%v", p, got, err)
		}
	}
}
