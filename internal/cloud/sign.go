package cloud

import (
	"crypto/rand"
	"encoding/hex"
	"hash/crc32"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// signMap 是签名用的数字映射表，顺序不能动。
const signMap = "adefghlmyijnopkqrstubcvwsz"

// maxRateLimitRetries 是 429 的最大退避次数（1s+2s+4s+8s ≈ 15 秒）。
const maxRateLimitRetries = 4

// east8Loc 东八区固定偏移，不依赖系统 tzdata（精简镜像里常常没有）。
var east8Loc = time.FixedZone("CST", 8*3600)

func east8() *time.Location { return east8Loc }

// appendSign 给 URL 追加签名 query：?<timeSign>=<timestamp>-<random>-<dataSign>。
func appendSign(rawurl, path string, now time.Time) string {
	if path == "" {
		if u, err := url.Parse(rawurl); err == nil {
			path = u.Path
		}
	}
	key, val := makeSign(path, now)
	sep := "?"
	if strings.Contains(rawurl, "?") {
		sep = "&"
	}
	return rawurl + sep + key + "=" + val
}

// makeSign 计算签名。算法是 123 网页版那套：
//
//	t = 北京时间 "200601021504" 逐位映射 signMap[digit]
//	timeSign = crc32(t) 十进制
//	dataSign = crc32(timestamp|random|path|"web"|"3"|timeSign) 十进制
func makeSign(path string, now time.Time) (key, val string) {
	raw := now.In(east8()).Format("200601021504")
	var sb strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch >= '0' && ch <= '9' {
			sb.WriteByte(signMap[ch-'0'])
		} else {
			sb.WriteByte(ch)
		}
	}
	timeSign := strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(sb.String()))), 10)
	rnd := randomHex(8)
	ts := strconv.FormatInt(now.Unix(), 10)
	dataSign := strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(ts+"|"+rnd+"|"+path+"|web|3|"+timeSign))), 10)
	return timeSign, ts + "-" + rnd + "-" + dataSign
}

func randomHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}
	return hex.EncodeToString(b)[:n]
}
