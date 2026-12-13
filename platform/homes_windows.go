//go:build windows

package platform

import (
	"os"
	"path/filepath"
)

// HomeRoots 桌面版就是盘符列表，kind 标成 drive。
func HomeRoots() HomeView {
	view := HomeView{Roots: []Root{}, HomeCandidates: []string{}, Downloads: []string{}}
	for c := 'A'; c <= 'Z'; c++ {
		p := string(c) + ":\\"
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			view.Roots = append(view.Roots, Root{Name: string(c) + ":", Path: p, Kind: "drive"})
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		view.HomeCandidates = append(view.HomeCandidates, home)
		dl := filepath.Join(home, "Downloads")
		if fi, err := os.Stat(dl); err == nil && fi.IsDir() {
			view.Downloads = append(view.Downloads, dl)
		}
	}
	for _, p := range accessiblePaths() {
		view.Roots = append(view.Roots, Root{Name: "已授权目录 · " + filepath.Base(p), Path: p, Kind: kindGranted})
	}
	return view
}

// FallbackRoot 桌面版的默认下载位置。
func FallbackRoot() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "123取回")
	}
	return "123取回"
}
