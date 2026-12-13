package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mkdirs 在临时目录里造出飞牛那样的目录结构。
func mkdirs(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, r := range rels {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(r)), 0o755); err != nil {
			t.Fatalf("建目录 %s 失败：%v", r, err)
		}
	}
}

// 飞牛真机结构：多个存储空间、每个卷下同一个 uid 目录、还有别人的 uid 和系统目录。
func TestHomeViewAt(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root,
		"vol1/1000/Downloads",
		"vol1/1000/照片",
		"vol1/@appshare",
		"vol1/@appcenter",
		"vol1/.@#local", // 个人回收站
		"vol2/1000",     // 这个卷没有 Downloads
		"vol2/@appshare",
		"vol4/1000",
		"vol1/1001", // 另一个用户的 uid，不该被列出来
		"cdrom0",    // 非 /vol 挂载点，不该出现
		"vol00",     // 非数字后缀，不认
	)

	view := homeViewAt(root)

	var homes, apps []Root
	for _, r := range view.Roots {
		switch r.Kind {
		case kindHome:
			homes = append(homes, r)
		case kindApp:
			apps = append(apps, r)
		}
	}

	if len(homes) != 3 {
		t.Fatalf("应该识别出 3 个存储空间（vol1/vol2/vol4），实际 %d：%+v", len(homes), homes)
	}
	// 卷号来自路径数字，且必须按卷号排序
	wantNames := []string{"我的文件 · 存储空间1", "我的文件 · 存储空间2", "我的文件 · 存储空间4"}
	for i, want := range wantNames {
		if homes[i].Name != want {
			t.Fatalf("第 %d 个入口名字应为 %q，实际 %q", i, want, homes[i].Name)
		}
	}
	// 路径必须是 <vol>/<uid>，uid 只取 1000
	for _, h := range homes {
		if filepath.Base(h.Path) != "1000" {
			t.Fatalf("uid 目录只该展示 1000，实际 %s", h.Path)
		}
	}

	// 别人的 uid 不能被列出来
	for _, r := range view.Roots {
		if strings.Contains(r.Path, "1001") {
			t.Fatalf("不该把别的用户的 uid 目录列出来：%s", r.Path)
		}
		if strings.Contains(r.Path, "cdrom0") || strings.Contains(r.Path, "vol00") {
			t.Fatalf("不该列出非 /vol 挂载点：%s", r.Path)
		}
	}

	// homeCandidates 与 homes 一一对应
	if len(view.HomeCandidates) != 3 {
		t.Fatalf("homeCandidates 应该有 3 个，实际 %d：%v", len(view.HomeCandidates), view.HomeCandidates)
	}

	// Downloads 只收真实存在的
	if len(view.Downloads) != 1 {
		t.Fatalf("只有 vol1 下有 Downloads，实际 %d：%v", len(view.Downloads), view.Downloads)
	}
	if filepath.Base(view.Downloads[0]) != "Downloads" {
		t.Fatalf("downloads 路径不对：%s", view.Downloads[0])
	}

	// 两个卷都有 @appshare → 名字带卷号区分
	if len(apps) != 2 {
		t.Fatalf("应该识别出 2 个应用文件夹，实际 %d：%+v", len(apps), apps)
	}
	if !strings.Contains(apps[0].Name, "存储空间1") {
		t.Fatalf("多卷时应用文件夹名字应带卷号，实际 %q", apps[0].Name)
	}
	// 系统目录 @appcenter 与回收站不能被当成入口
	for _, r := range view.Roots {
		if strings.Contains(r.Path, "@appcenter") || strings.Contains(r.Path, ".@#local") {
			t.Fatalf("系统目录不该作为入口：%s", r.Path)
		}
	}
}

// 只有一个卷时，应用文件夹就叫「应用文件夹」（贴合飞牛界面用词）。
func TestHomeViewSingleVolume(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "vol1/1000", "vol1/@appshare")

	view := homeViewAt(root)
	var appName string
	for _, r := range view.Roots {
		if r.Kind == kindApp {
			appName = r.Name
		}
	}
	if appName != "应用文件夹" {
		t.Fatalf("单卷时应该叫「应用文件夹」，实际 %q", appName)
	}
}

// 没有 1000 时退而取最小的 uid；一个 uid 都没有时不硬造入口。
func TestHomeViewUIDSelection(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "vol1/1005", "vol1/1003", "vol2/1003")

	view := homeViewAt(root)
	if len(view.HomeCandidates) != 2 {
		t.Fatalf("应该按最小 uid 1003 给出 2 个入口，实际 %v", view.HomeCandidates)
	}
	for _, h := range view.HomeCandidates {
		if filepath.Base(h) != "1003" {
			t.Fatalf("应该选最小 uid 1003，实际 %s", h)
		}
	}

	empty := t.TempDir()
	mkdirs(t, empty, "vol1/@appshare")
	v2 := homeViewAt(empty)
	for _, r := range v2.Roots {
		if r.Kind == kindHome {
			t.Fatalf("没有 uid 目录时不该造 home 入口：%s", r.Path)
		}
	}
}

// TRIM_DATA_ACCESSIBLE_PATHS 里的已授权目录要作为额外入口返回。
// 分隔符用 ';'（两个平台都当分隔符）；':' 只在 Linux 生效，因为 Windows 路径自带 C:。
func TestAccessiblePaths(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "授权目录")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "不存在")
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", sub+";"+missing+";"+sub)

	got := accessiblePaths()
	if len(got) != 1 {
		t.Fatalf("应该只保留真实存在且去重后的 1 个路径，实际 %v", got)
	}
	if got[0] != sub {
		t.Fatalf("路径不对：%s", got[0])
	}

	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
	if len(accessiblePaths()) != 0 {
		t.Fatal("没设置时应该返回空")
	}
}

// Windows 路径里的盘符冒号不能被当成分隔符切开（真机踩过的坑）。
func TestAccessiblePathsKeepsDriveLetter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", dir)
	got := accessiblePaths()
	if len(got) != 1 || got[0] != dir {
		t.Fatalf("含冒号的路径不该被切碎，实际 %v（原始 %s）", got, dir)
	}
}

func TestIsSystemDir(t *testing.T) {
	for _, name := range []string{"@appshare", "@team", ".@#local", ".hidden"} {
		if !IsSystemDir(name) {
			t.Fatalf("%s 应该判为系统/隐藏目录", name)
		}
	}
	for _, name := range []string{"1000", "照片", "Downloads"} {
		if IsSystemDir(name) {
			t.Fatalf("%s 不该判为系统目录", name)
		}
	}
}
