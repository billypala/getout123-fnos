//go:build embedweb

package main

import (
	"embed"
	"io/fs"
	"os"
)

//go:embed all:web
var embeddedWeb embed.FS

// webAssets 把前端打进二进制，单文件发布用。
// 构建：go build -tags embedweb
func webAssets() fs.FS {
	sub, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		return os.DirFS("web")
	}
	return sub
}
