package cloud

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 二维码内容格式是整个项目的命门：少一个参数 123 App 就不认这个码。
func TestQRContentExact(t *testing.T) {
	got := QRContent("abc-123")
	want := "https://yun.123pan.cn/wx-app-login.html?env=production&uniID=abc-123&source=123pan&type=login"
	if got != want {
		t.Fatalf("二维码内容不对\n got=%s\nwant=%s", got, want)
	}
	for _, must := range []string{"env=production", "source=123pan", "type=login", "uniID=abc-123"} {
		if !strings.Contains(got, must) {
			t.Fatalf("二维码内容缺少 %q：%s", must, got)
		}
	}
}

// 签名结构：<timeSign>=<timestamp>-<8位随机>-<dataSign>，同一分钟 timeSign 稳定。
func TestMakeSignShape(t *testing.T) {
	now := time.Date(2026, 12, 12, 2, 30, 0, 0, east8())
	key, val := makeSign("/b/api/file/list/new", now)

	if key == "" {
		t.Fatal("timeSign 为空")
	}
	parts := strings.Split(val, "-")
	if len(parts) != 3 {
		t.Fatalf("签名值应该是三段，实际 %q", val)
	}
	if parts[0] != strconv.FormatInt(now.Unix(), 10) {
		t.Fatalf("timestamp 不对：%s", parts[0])
	}
	if len(parts[1]) != 8 {
		t.Fatalf("随机串应该是 8 位，实际 %q", parts[1])
	}

	key2, _ := makeSign("/b/api/file/list/new", now.Add(20*time.Second))
	if key != key2 {
		t.Fatalf("同一分钟 timeSign 应该一致：%s != %s", key, key2)
	}

	_, valOther := makeSign("/b/api/user/info", now)
	if strings.Split(valOther, "-")[2] == parts[2] {
		t.Fatal("不同路径的 dataSign 不应该相同")
	}
}

func TestAppendSignKeepsQuery(t *testing.T) {
	now := time.Date(2026, 12, 12, 2, 30, 0, 0, east8())
	got := appendSign("https://x/y?parentFileId=0", "/y", now)
	if !strings.Contains(got, "parentFileId=0&") {
		t.Fatalf("已有 query 时应该用 & 追加：%s", got)
	}
	if strings.Count(got, "?") != 1 {
		t.Fatalf("不应该出现两个问号：%s", got)
	}
}

func TestClassifyCode(t *testing.T) {
	cases := map[int]ErrorKind{
		5113: KindTraffic5113,
		5066: KindNotFound,
		401:  KindNoLogin,
		429:  KindRateLimited,
		9999: KindSignChanged,
	}
	for code, want := range cases {
		if got := classifyCode(envelope{Code: code, Message: "x"}).Kind; got != want {
			t.Fatalf("code %d 应该是 %s，实际 %s", code, want, got)
		}
	}
}

func TestCategoryOf(t *testing.T) {
	cases := map[string]string{
		"毕业典礼.MP4":  "video",
		"a/b/c.jpg": "image",
		"报表.xlsx":   "doc",
		"备份.tar.gz": "archive",
		"没有扩展名":     "other",
		"奇怪.zzz":    "other",
		// 团队实测案例：路由器固件包是 .bin，不能落进 other
		"VIKINGYFY-main-qualcommax-ipq60xx-jdcloud_re-ss-01-squashfs-sysupgrade-26.02.26-13.13.16.bin": "archive",
		"固件.img": "archive",
		"固件.BIN": "archive",
		"a.7z":   "archive",
		"a.xz":   "archive",
		"a.heic": "image",
		"a.epub": "doc",
	}
	for name, want := range cases {
		if got := CategoryOf(name); got != want {
			t.Fatalf("%s 应该归 %s，实际 %s", name, want, got)
		}
	}
}

// 扩展名认不出来时回退到 123 的 category 字段（0 未知 / 1 音频 / 2 视频 / 3 图片）。
func TestClassifyFallback(t *testing.T) {
	cases := []struct {
		name     string
		category int
		want     string
	}{
		{"无扩展名视频", 2, "video"},
		{"无扩展名图片", 3, "image"},
		{"无扩展名音频", 1, "other"}, // 契约 byCategory 没有 audio 键，只能落 other
		{"无扩展名未知", 0, "other"},
		// 扩展名优先：category 说图片，但名字是 .mp4，以扩展名为准
		{"a.mp4", 3, "video"},
		// 扩展名不认识 + category 认识，用 category
		{"a.zzz", 2, "video"},
	}
	for _, c := range cases {
		if got := Classify(c.name, c.category); got != c.want {
			t.Fatalf("Classify(%q, %d) 应该是 %s，实际 %s", c.name, c.category, c.want, got)
		}
	}
}

func TestDecodeParams(t *testing.T) {
	// params 里放的是 base64 的真实地址
	inner := "https://cdn.example.com/a/b.mp4?x=1"
	enc := base64.StdEncoding.EncodeToString([]byte(inner))
	raw := "https://yun.123pan.cn/download?params=" + enc
	got, ok := decodeParams(raw)
	if !ok || got != inner {
		t.Fatalf("params 解码失败：ok=%v got=%s", ok, got)
	}
	if _, ok := decodeParams("https://yun.123pan.cn/download?x=1"); ok {
		t.Fatal("没有 params 时不应该返回成功")
	}
}
