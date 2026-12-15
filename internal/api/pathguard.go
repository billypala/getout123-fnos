package api

import (
	"fmt"
	"strings"

	"github.com/billypala/getout123-fnos/internal/trimapi"
)

// guardFSPath 在 fpk 模式下把用户/前端送来的路径限制在飞牛存储卷（/vol<N>/...）范围内。
//
// 背景：审核驳回指出 /api/fs/list 传入 /、/etc、/tmp、../ 能返回宿主目录列表。
// 飞牛的合法用户数据只可能在 /vol<N>/ 下；桌面版没有这个概念，保持原样可浏览本地磁盘。
//
// 防范点：
//   - 根目录 / 与一切非 /vol<N>/ 开头的路径（含 /etc、/tmp、/volume-fake）
//   - ../ 穿越（ValidateVolumePath 内部 path.Clean 后重新校验卷名）
//   - %2e%2e%2f 编码绕过：URL.Query() 已解码一次，若仍残留编码穿越片段直接拒绝
//   - 符号链接逃逸（ValidateVolumePath 内部 EvalSymlinks 后二次校验）
//
// 返回空字符串表示「根视图」：调用方据此返回 HomeRoots（只列 /vol* 入口，安全）。
func (s *Server) guardFSPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if !s.opt.FPK {
		// 桌面版：本地磁盘浏览，保持既有行为。
		return p, nil
	}
	if p == "" {
		return "", nil
	}
	low := strings.ToLower(p)
	for _, enc := range []string{"%2e", "%2f", "%5c", "\x00"} {
		if strings.Contains(low, enc) {
			return "", fmt.Errorf("路径含编码或非法字符，已拒绝")
		}
	}
	clean, err := trimapi.ValidateVolumePath(p)
	if err != nil {
		return "", fmt.Errorf("只能访问存储空间内的目录（/vol<N>/...）：%v", err)
	}
	return clean, nil
}
