//go:build !embedweb

package main

import (
	"io/fs"
	"os"
)

// webAssets 默认从磁盘上的 web/ 目录取前端资源。
// 这样在后端开发阶段（web/ 还空着）也能编译通过。
// 发布时用 `go build -tags embedweb` 换成内嵌版本。
func webAssets() fs.FS {
	return os.DirFS("web")
}
