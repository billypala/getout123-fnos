//go:build linux

package platform

import (
	"os"
	"path/filepath"
)

// HomeRoots 返回用户视角的目录入口。飞牛把存储挂在 /vol1 /vol2 ...，
// 这里扫描而不是硬编码，因为卷号由挂载顺序自动分配。
func HomeRoots() HomeView {
	return homeViewAt("/")
}

// FallbackRoot 在没有 /vol 结构时给一个能写的位置（通常是用户家目录）。
func FallbackRoot() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "123取回")
	}
	return "/tmp/123取回"
}
