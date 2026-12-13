package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// HomeView 是「用户视角」的目录入口，给 /api/fs/list 的第一层用。
//
// 为什么需要它：飞牛文件管理里显示的是「我的文件 / 存储空间2」，
// 而底层路径是 /vol2/1000，用户对不上号。这里把底层路径翻译成用户看得懂的名字。
type HomeView struct {
	Roots          []Root
	HomeCandidates []string
	Downloads      []string
}

// 飞牛的约定：
//   - /vol<N> 就是「存储空间N」
//   - 「我的文件」= /vol<N>/<uid>/，每个存储空间下都有同一个用户的 uid 目录
//   - 卷号由挂载顺序自动分配，不能硬编码 vol1，必须扫描
//   - 系统目录：@appcenter @appdata @apphome @appshare @team，个人回收站 .@#local
const (
	kindHome    = "home"
	kindApp     = "app"
	kindGranted = "granted"
)

// homeViewAt 扫描 root 下的 vol* 目录并翻译成用户视角。
// root 参数化是为了能在单测里用临时目录模拟飞牛的 /。
func homeViewAt(root string) HomeView {
	view := HomeView{Roots: []Root{}, HomeCandidates: []string{}, Downloads: []string{}}

	type volume struct {
		num int
		dir string
	}
	var vols []volume

	ents, err := os.ReadDir(root)
	if err != nil {
		return view
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "vol") {
			continue // 过滤 cdrom0 这类非 /vol 挂载点
		}
		numStr := strings.TrimPrefix(name, "vol")
		if numStr == "" {
			continue
		}
		n, err := strconv.Atoi(numStr)
		if err != nil {
			continue // vol00 这种非数字后缀不认
		}
		vols = append(vols, volume{num: n, dir: filepath.Join(root, name)})
	}
	sort.Slice(vols, func(i, j int) bool { return vols[i].num < vols[j].num })

	// 第一遍：找出每个卷下的数字目录（= uid 目录），以及全局有哪些 uid。
	uidsByVol := map[string][]int{}
	allUIDs := map[int]bool{}
	for _, v := range vols {
		subs, err := os.ReadDir(v.dir)
		if err != nil {
			continue // 没权限的卷直接跳过，不报错
		}
		for _, s := range subs {
			if !s.IsDir() {
				continue
			}
			name := s.Name()
			if strings.HasPrefix(name, "@") || strings.HasPrefix(name, ".") {
				continue
			}
			uid, err := strconv.Atoi(name)
			if err != nil {
				continue
			}
			uidsByVol[v.dir] = append(uidsByVol[v.dir], uid)
			allUIDs[uid] = true
		}
	}

	// 展示用的 uid：1000 优先，否则取最小的。别人的 uid 一律不列。
	chosen := -1
	if allUIDs[1000] {
		chosen = 1000
	} else {
		for uid := range allUIDs {
			if chosen == -1 || uid < chosen {
				chosen = uid
			}
		}
	}

	if chosen >= 0 {
		for _, v := range vols {
			for _, uid := range uidsByVol[v.dir] {
				if uid != chosen {
					continue
				}
				home := filepath.Join(v.dir, strconv.Itoa(uid))
				view.Roots = append(view.Roots, Root{
					Name: "我的文件 · 存储空间" + strconv.Itoa(v.num),
					Path: home,
					Kind: kindHome,
				})
				view.HomeCandidates = append(view.HomeCandidates, home)
				dl := filepath.Join(home, "Downloads")
				if fi, err := os.Stat(dl); err == nil && fi.IsDir() {
					view.Downloads = append(view.Downloads, dl)
				}
			}
		}
	}

	// 应用共享目录（多卷时带上卷号，只有一卷就叫「应用文件夹」）。
	var apps []Root
	for _, v := range vols {
		p := filepath.Join(v.dir, "@appshare")
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			apps = append(apps, Root{
				Name: "应用文件夹 · 存储空间" + strconv.Itoa(v.num),
				Path: p,
				Kind: kindApp,
			})
		}
	}
	if len(apps) == 1 {
		apps[0].Name = "应用文件夹"
	}
	view.Roots = append(view.Roots, apps...)

	// 已授权给本应用的可写路径（由飞牛通过环境变量注入）。
	for _, p := range accessiblePaths() {
		view.Roots = append(view.Roots, Root{
			Name: "已授权目录 · " + filepath.Base(p),
			Path: p,
			Kind: kindGranted,
		})
	}

	// 兜底：/vol 结构不符合预期时，至少给一个能用的入口。
	if len(view.Roots) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			view.Roots = append(view.Roots, Root{Name: "用户目录", Path: home, Kind: kindHome})
			view.HomeCandidates = append(view.HomeCandidates, home)
		}
	}
	return view
}

// accessiblePaths 解析飞牛注入的 TRIM_DATA_ACCESSIBLE_PATHS。
// 格式没有公开文档，按逗号/分号/换行都切一刀，只保留真实存在的目录。
//
// 分隔符按平台惯例选：Linux 才把 ':' 当分隔符；Windows 路径自带 `C:`，
// 用 ':' 切会把盘符切成碎片（这是实测踩出来的，不是理论问题）。
func accessiblePaths() []string {
	raw := strings.TrimSpace(os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"))
	if raw == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r':
			return true
		case ':':
			return runtime.GOOS != "windows"
		}
		return false
	})
	seen := map[string]bool{}
	var out []string
	for _, f := range fields {
		p := strings.TrimSpace(f)
		if p == "" || seen[p] {
			continue
		}
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// IsSystemDir 判断是否是飞牛的系统目录（@ 开头）或个人回收站（. 开头）。
func IsSystemDir(name string) bool {
	return strings.HasPrefix(name, "@") || strings.HasPrefix(name, ".")
}
