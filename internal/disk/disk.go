// Package disk 负责下载路径的校验、目录浏览与目录创建。
// 所有方法都不做网络请求，纯本地操作。
package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/billypala/getout123-fnos/platform"
)

// Check 对应 /api/fs/check 的返回体。
type Check struct {
	OK         bool   `json:"ok"`
	Exists     bool   `json:"exists"`
	Writable   bool   `json:"writable"`
	FreeBytes  int64  `json:"freeBytes"`
	TotalBytes int64  `json:"totalBytes"`
	Message    string `json:"message"`
}

// Dir 是一个可选的子目录。
type Dir struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Listing 对应 /api/fs/list 的返回体。
type Listing struct {
	Path   string          `json:"path"`
	Parent string          `json:"parent"`
	Roots  []platform.Root `json:"roots"`
	Dirs   []Dir           `json:"dirs"`
	// HomeCandidates 是「我的文件」候选（每个存储空间一份），给前端做快捷按钮。
	HomeCandidates []string `json:"homeCandidates"`
	// Downloads 是各「我的文件」下真实存在的 Downloads 目录。
	Downloads []string `json:"downloads"`
}

// Normalize 把用户/前端送来的路径归一化成该平台的标准写法。
// 这一步必须有：前端的 JSON 转义、剪贴板、手输都可能带出 `C://Users//x` 这类
// 多余分隔符，直接落盘会让设置里显示得很难看，也会让同一个目录出现两种写法。
func Normalize(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	// Windows 上允许前端送正斜杠，统一换成分隔符后再 Clean。
	if runtime.GOOS == "windows" {
		p = strings.ReplaceAll(p, "/", `\`)
	}
	return filepath.Clean(p)
}

// Validate 检查一个保存路径是否可用，message 必须是能给普通用户看的人话。
func Validate(p string) Check {
	c := Check{}
	p = Normalize(p)
	if p == "" {
		c.Message = "请选择一个保存位置"
		return c
	}
	clean := filepath.Clean(p)
	if IsDangerous(clean) {
		c.Exists = true
		c.Message = "不能保存在系统目录或磁盘根目录，请在下面建一个子目录（例如 123取回）"
		return c
	}
	fi, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			c.Message = "这个目录不存在，请重新选择"
			return c
		}
		c.Message = "无法访问这个目录：" + err.Error()
		return c
	}
	c.Exists = true
	if !fi.IsDir() {
		c.Message = "这个位置是一个文件，不是目录"
		return c
	}
	if err := probeWrite(clean); err != nil {
		c.Message = notWritableMessage()
		return c
	}
	c.Writable = true
	if free, total, err := platform.DiskFree(clean); err == nil {
		c.FreeBytes = int64(free)
		c.TotalBytes = int64(total)
	}
	c.OK = true
	return c
}

// notWritableMessage 给出可执行的下一步，而不是只说"不可写"。
//
// 飞牛是 Windows ACL 模型，/vol<N>/<uid> 这类目录对应用用户（非 uid 1000）默认不可写。
// 正确做法是引导用户去应用中心授权，**绝不能**为了让它能写就去提权或 chmod 别人的目录。
func notWritableMessage() string {
	if runtime.GOOS == "linux" {
		return "该目录不可写。请到飞牛「应用中心 → Get Out 123 → 设置 → 目录授权」把该文件夹授权给本应用，或改用默认的应用共享目录。"
	}
	return "该目录不可写，请换一个位置"
}

// probeWrite 真的写一个临时文件，比看权限位可靠（Windows 上权限位没意义）。
func probeWrite(dir string) error {
	f, err := os.CreateTemp(dir, ".getout123-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := f.Write([]byte("ok")); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// IsDangerous 判断是否是根目录 / 系统目录这类不该往里写的地方。
func IsDangerous(p string) bool {
	clean := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		lp := strings.ToLower(clean)
		if len(lp) <= 3 { // "c:" / "c:\"
			return true
		}
		for _, bad := range []string{
			`c:\windows`, `c:\program files`, `c:\program files (x86)`,
			`c:\programdata`, `c:\system volume information`,
		} {
			if lp == bad || strings.HasPrefix(lp, bad+`\`) {
				return true
			}
		}
		return false
	}
	if clean == "/" {
		return true
	}
	for _, bad := range []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/proc", "/sys", "/dev", "/root", "/run"} {
		if clean == bad || strings.HasPrefix(clean, bad+"/") {
			return true
		}
	}
	return false
}

// List 列出 path 下的子目录。path 为空时返回「用户视角」的第一层：
// 「我的文件 · 存储空间N」「应用文件夹」「已授权目录」，而不是 /vol1 /vol2 这种底层路径。
// 无权限的子目录直接跳过，不报错。
func List(p string) (Listing, error) {
	hv := platform.HomeRoots()
	out := Listing{
		Path: p, Roots: hv.Roots, Dirs: []Dir{},
		HomeCandidates: hv.HomeCandidates, Downloads: hv.Downloads,
	}
	if out.HomeCandidates == nil {
		out.HomeCandidates = []string{}
	}
	if out.Downloads == nil {
		out.Downloads = []string{}
	}
	if strings.TrimSpace(p) == "" {
		out.Path = ""
		out.Parent = ""
		return out, nil
	}
	clean := filepath.Clean(p)
	fi, err := os.Stat(clean)
	if err != nil || !fi.IsDir() {
		return out, fmt.Errorf("目录不存在或不可访问：%s", clean)
	}
	ents, err := os.ReadDir(clean)
	if err != nil {
		// 读不到就当空目录，前端还能往上走
		return out, nil
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		// 跳过飞牛的系统目录（@appshare/@team…）、个人回收站（.@#local）和隐藏目录。
		if platform.IsSystemDir(name) || strings.HasPrefix(name, "$") {
			continue
		}
		out.Dirs = append(out.Dirs, Dir{Name: name, Path: filepath.Join(clean, name)})
	}
	sort.Slice(out.Dirs, func(i, j int) bool {
		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
	})
	out.Path = clean
	parent := filepath.Dir(clean)
	if clean == parent || IsRoot(clean) {
		out.Parent = ""
	} else {
		out.Parent = parent
	}
	return out, nil
}

// IsRoot 判断是否是磁盘根。
func IsRoot(p string) bool {
	clean := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return len(clean) <= 3
	}
	return clean == "/"
}

// Mkdir 创建目录（含父目录）。
func Mkdir(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return fmt.Errorf("请填写目录路径")
	}
	clean := filepath.Clean(p)
	if IsDangerous(clean) {
		return fmt.Errorf("不能创建在系统目录下")
	}
	return os.MkdirAll(clean, 0o755)
}

// SafeJoin 把相对路径拼到下载根目录下，越界（../ 逃逸）返回 false。
func SafeJoin(dest, rel string) (string, bool) {
	dest = filepath.Clean(dest)
	rel = filepath.FromSlash(rel)
	full := filepath.Join(dest, rel)
	r, err := filepath.Rel(dest, full)
	if err != nil {
		return "", false
	}
	if r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

var winReserved = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// SanitizeName 清掉文件名里的非法字符，空名给个兜底名。
func SanitizeName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return '_'
		}
		if r < 32 {
			return -1
		}
		return r
	}, name)
	name = strings.TrimRight(name, " .")
	if name == "" {
		name = "unnamed"
	}
	base := name
	if i := strings.IndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	if winReserved[strings.ToLower(base)] {
		name = "_" + name
	}
	return name
}

// FormatBytes 人类可读体积，用于提示文案。
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
