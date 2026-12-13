package store

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// token 必须加密落盘：文件里不能出现明文，权限 0600，重开还能读回来。
func TestTokenEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("打开失败：%v", err)
	}
	const tok = "eyJhbGciOiJIUzI1NiJ9.plain-secret-token-value"
	if err := st.SetToken(tok); err != nil {
		t.Fatalf("保存 token 失败：%v", err)
	}
	if st.Token() != tok {
		t.Fatal("内存里应该是明文")
	}

	blob, err := os.ReadFile(st.tokenPath())
	if err != nil {
		t.Fatalf("token 文件应该存在：%v", err)
	}
	if strings.Contains(string(blob), "plain-secret") {
		t.Fatal("token 文件里出现了明文，加密没生效")
	}
	// Windows 只有只读位，Chmod 到不了 0600（文件仍受用户目录 ACL 保护），
	// 所以在 POSIX 上才断言权限位。
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(st.tokenPath())
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("token 文件权限应该是 0600，实际 %v", fi.Mode().Perm())
		}
	}

	// 重新打开（模拟重启）能解出同一个 token
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开失败：%v", err)
	}
	if st2.Token() != tok {
		t.Fatalf("解密后应该拿到原 token，实际 %q", st2.Token())
	}

	if err := st2.ClearToken(); err != nil {
		t.Fatalf("退出登录失败：%v", err)
	}
	if _, err := os.Stat(st.tokenPath()); !os.IsNotExist(err) {
		t.Fatal("退出登录后 token 文件应该被删掉")
	}
}

func TestMaskToken(t *testing.T) {
	if MaskToken("") != "" {
		t.Fatal("空 token 应该返回空串")
	}
	got := MaskToken("eyJhbGciOiJIUzI1NiJ9")
	if !strings.HasPrefix(got, "eyJhbGci") || !strings.HasSuffix(got, "****") {
		t.Fatalf("掩码格式不对：%s", got)
	}
	if MaskToken("abc") != "abc...****" {
		t.Fatalf("短 token 掩码不对：%s", MaskToken("abc"))
	}
}

// 配置文件与状态文件都必须能原子写、能读回，损坏时要能自愈。
func TestConfigAndStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PatchSettings(func(c *Settings) {
		c.Concurrency = 3
		c.VerifyMd5 = true
		c.PreserveStructure = false
	}); err != nil {
		t.Fatalf("改设置失败：%v", err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st2.Settings()
	if cfg.Concurrency != 3 || !cfg.VerifyMd5 || cfg.PreserveStructure {
		t.Fatalf("设置没有持久化：%+v", cfg)
	}

	now := time.Now()
	want := State{Seq: 7, Tasks: []Task{{
		ID: "t_0007", FileID: 1, Name: "a.mp4", Size: 100,
		AbsPath: `D:\x\a.mp4`, Status: StatusWaiting, CreatedAt: now, UpdatedAt: now,
	}}}
	if err := st2.SaveState(want); err != nil {
		t.Fatalf("保存状态失败：%v", err)
	}
	got, err := st2.LoadState()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if got.Seq != 7 || len(got.Tasks) != 1 || got.Tasks[0].ID != "t_0007" {
		t.Fatalf("状态没有正确读回：%+v", got)
	}

	// 配置损坏时不能崩，应该退回默认值并留下 .broken
	if err := os.WriteFile(st2.configPath(), []byte("{坏的"), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(dir)
	if err != nil {
		t.Fatalf("配置损坏不该导致启动失败：%v", err)
	}
	if st3.Settings().Concurrency != 2 {
		t.Fatalf("损坏的配置应该退回默认并发 2，实际 %d", st3.Settings().Concurrency)
	}
	if _, err := os.Stat(st2.configPath() + ".broken"); err != nil {
		t.Fatal("损坏的配置应该被备份成 .broken")
	}
}

func TestConcurrencyClamped(t *testing.T) {
	s := Settings{Concurrency: 99}
	s.Normalize()
	if s.Concurrency != 4 {
		t.Fatalf("并发应该被夹到 4，实际 %d", s.Concurrency)
	}
	s = Settings{Concurrency: 0}
	s.Normalize()
	if s.Concurrency != 1 {
		t.Fatalf("并发应该被抬到 1，实际 %d", s.Concurrency)
	}
	if s.DestPath == "" {
		t.Fatal("空保存路径应该被补上默认值")
	}
}
