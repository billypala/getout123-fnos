// Package platform 收拢所有与操作系统相关的能力：端口探测、打开浏览器、
// 单实例判定、数据目录、磁盘卷列表。
// 本文件只放跨平台可编译的部分，真正的系统调用在 disk_windows.go / disk_linux.go。
package platform

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// Root 是一个磁盘入口（Windows 盘符 / Linux 挂载点）。
type Root struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Kind 说明这个入口是什么：home（我的文件）/ app（应用文件夹）/
	// granted（飞牛已授权目录）/ drive（Windows 盘符）。
	Kind string `json:"kind"`
}

// PortFree 报告 127.0.0.1:port 是否可以监听。
func PortFree(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// ProbeSelf 探测该端口上是否已经有本应用在提供服务。
// 只认 /api/version 返回 {"version":"..."} 的响应，避免把别人的服务当成自己。
func ProbeSelf(port int) (string, bool) {
	hc := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := hc.Get(fmt.Sprintf("http://127.0.0.1:%d/api/version", port))
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.Version == "" {
		return "", false
	}
	return v.Version, true
}

// PickPort 从 preferred 开始向后找一个可监听的端口。
func PickPort(preferred int) (int, error) {
	if preferred <= 0 {
		preferred = 12399
	}
	for p := preferred; p < preferred+64 && p <= 65535; p++ {
		if PortFree(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("端口 %d-%d 全部被占用", preferred, preferred+63)
}

// OpenBrowser 用系统默认浏览器打开 url。失败不致命，调用方决定是否忽略。
func OpenBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		// rundll32 不经过 cmd，url 里的 & 不会被解释成命令分隔符。
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return fmt.Errorf("找不到 xdg-open，无法自动打开浏览器")
		}
		return exec.Command("xdg-open", url).Start()
	}
}

// DefaultDataDir 返回配置与状态的存放目录。
func DefaultDataDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "GetOut123"), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".getout123"), nil
	default:
		if base := os.Getenv("XDG_DATA_HOME"); base != "" {
			return filepath.Join(base, "getout123"), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".local", "share", "getout123"), nil
	}
}

// DefaultDestPath 返回默认下载目录（用户目录下的 123取回）。
func DefaultDestPath() string {
	// fpk 版由 cmd/main 注入 GETOUT_DEFAULT_DEST（指向 fnOS 分配的 data-share 下的 downloads），
	// 因为应用专用用户的家目录在文件管理器里不可见，用户找不到下好的文件。
	if v := os.Getenv("GETOUT_DEFAULT_DEST"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "123取回"
	}
	return filepath.Join(home, "123取回")
}

// 单实例：pid 文件只用于诊断，真正的互斥由端口监听 + ProbeSelf 保证。
func pidPath(dir string) string { return filepath.Join(dir, "getout123.pid") }

// WritePID 记录当前进程号，方便用户在任务管理器里定位。
func WritePID(dir string, pid int) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(pidPath(dir), []byte(strconv.Itoa(pid)), 0o600)
}

// ReadPID 读取上次记录的进程号，读不到返回 0。
func ReadPID(dir string) int {
	b, err := os.ReadFile(pidPath(dir))
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(string(b))
	if err != nil {
		return 0
	}
	return n
}

// RemovePID 退出时清理 pid 文件。
func RemovePID(dir string) { _ = os.Remove(pidPath(dir)) }
