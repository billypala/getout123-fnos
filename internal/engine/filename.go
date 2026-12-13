package engine

import (
	"crypto/sha1"
	"encoding/hex"
	"path"
	"strings"
	"unicode/utf8"
)

// Linux 单个文件名上限是 255 字节（不是字符）。中文名一个字符 3 字节，
// 83 个汉字就到顶了。超长会让 os.OpenFile 直接失败，任务永远下不来。
const (
	// maxNameBytes 文件名的字节上限。
	maxNameBytes = 255
	// nameReserve 给断点文件后缀留出的余量：最终文件还要加上 .gout123.part.meta，
	// 所以真正能用的文件名必须比 255 更短，否则断点文件反而超限。
	nameReserve = len(partSuffix) + len(metaSuffix)
)

// shortenName 把文件名截断到不超过 maxNameBytes，并保证：
//   - 保留扩展名（不要把 .bin 截掉）
//   - 按 UTF-8 边界截断，不把中文截成半个字
//   - 截断后加短哈希后缀，避免"同名长文件被截成同一个名字"互相覆盖
//
// 名字本来就够短时原样返回（幂等）。
func shortenName(name string, fileID int64) string {
	limit := maxNameBytes - nameReserve
	if len(name) <= limit {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 32 { // 扩展名本身长得离谱，当没有扩展名处理
		ext = ""
	}
	// 短哈希：用 fileId + 原名，保证同一文件多次截断得到同一个名字，不同文件不会撞。
	sum := sha1.Sum([]byte(strings.Join([]string{name, itoa64(fileID)}, "|")))
	suffix := "-" + hex.EncodeToString(sum[:4])
	base := strings.TrimSuffix(name, ext)
	keep := limit - len(ext) - len(suffix)
	if keep < 1 {
		keep = 1
	}
	return truncateUTF8(base, keep) + suffix + ext
}

// shortenRelPath 只截断最后的文件名，保留目录结构。
func shortenRelPath(rel string, fileID int64) string {
	dir, base := path.Split(rel)
	return dir + shortenName(base, fileID)
}

// truncateUTF8 按字节上限截断，但不切断 UTF-8 字符。
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// itoa64 把 int64 转成字符串（避免为一个格式化拖进 fmt）。
func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
