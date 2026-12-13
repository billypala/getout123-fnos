package trimapi

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// 路径安全：只接受真实存在的 /vol<N>/... 绝对路径。
//
// 这里不能图省事用 strings.HasPrefix(p, "/vol") —— "/volume-fake/..." 能通过，
// 那就是越权读别人的目录。必须是 "/vol" + 数字 的完整一级目录名。

// isWindows 判断是否 Windows（用于路径分隔符选择）。
func isWindows() bool { return runtime.GOOS == "windows" }

// VolumeOf 提取 /vol<N> 里的 N。格式不对返回 -1。
// 只看第一段目录名，且要求 "vol" 后面紧跟数字。
func VolumeOf(p string) int {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") {
		return -1
	}
	segs := strings.Split(strings.TrimPrefix(path.Clean(p), "/"), "/")
	if len(segs) < 2 {
		return -1
	}
	vol := segs[0]
	if !strings.HasPrefix(vol, "vol") {
		return -1
	}
	rest := vol[3:]
	if rest == "" {
		return -1
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return -1
	}
	// 防止 "vol1x" 这种混进数字解析的（这里 rest 是 "1x"，Atoi 会失败，已被挡住）
	return n
}

// ValidateVolumePath 校验路径是否是合法的 /vol<N>/... 绝对路径。
// 返回规范化后的路径；不合法返回错误。
//
// 防住这些：
//   - 非绝对路径、相对路径
//   - /volume-fake/...（前缀伪装）
//   - /vol1/../etc（穿越，Clean 后不再是 /volN 开头）
//   - %2e%2e%2f（编码绕过，先解码再校验）
//   - 符号链接逃逸（Linux 上解析真实路径再校验一次）
func ValidateVolumePath(p string) (string, error) {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return "", fmt.Errorf("路径为空")
	}
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("路径含非法字符")
	}
	// 先做一次百分号解码，挡住 %2e%2e%2f 这类编码绕过。
	// 解不出来（有裸 % 之类）就按原样继续，后面 Clean+卷名校验会挡住。
	if dec, err := url.PathUnescape(raw); err == nil {
		raw = dec
	}
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("必须是绝对路径")
	}
	clean := path.Clean(raw)
	if strings.Contains(clean, "..") {
		return "", fmt.Errorf("路径含上级目录")
	}
	if VolumeOf(clean) < 0 {
		return "", fmt.Errorf("路径必须位于 /vol<N> 目录下")
	}
	// 解析符号链接后再校验一次，防止链接指向卷外。
	if runtime.GOOS == "linux" {
		if real, err := filepath.EvalSymlinks(clean); err == nil {
			if VolumeOf(real) < 0 {
				return "", fmt.Errorf("符号链接指向卷外，拒绝")
			}
			clean = real
		}
	}
	return clean, nil
}

// ExistsAndAccessible 判断路径真实存在且是目录。
func ExistsAndAccessible(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// WithinDir 判断 p 是否位于 dir 之内（按路径分段比较，不是字符串前缀）。
// 这条专门防「目录前缀伪装」：/vol1/share-other 不该被当成 /vol1/share 里面。
func WithinDir(dir, p string) bool {
	dir = path.Clean(strings.TrimSpace(dir))
	p = path.Clean(strings.TrimSpace(p))
	if dir == "/" {
		return strings.HasPrefix(p, "/")
	}
	if !strings.HasPrefix(p, dir) {
		return false
	}
	rest := strings.TrimPrefix(p, dir)
	return rest == "" || strings.HasPrefix(rest, "/")
}
