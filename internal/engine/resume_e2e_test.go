package engine

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
)

// mockCDN 是一套假的 123 下载链路：
//
//	POST /b/api/file/download_info → DownloadUrl 里塞 base64 的 params
//	GET  /dl                      → 302 到 /cdn/file.bin
//	GET  /cdn/file.bin            → 支持 Range，返回 206
//
// 它把 123 的真实三步（取地址 → 解析直链 → Range 拉流）完整走一遍，
// 并且记录收到的 Range 头，用来断言"断点续传真的带上了 Range: bytes=N-"。
type mockCDN struct {
	srv      *httptest.Server
	mu       sync.Mutex
	lastRg   string
	requests []string
	content  []byte
	fileName string
}

func newMockCDN(t *testing.T, content []byte) *mockCDN {
	t.Helper()
	m := &mockCDN{content: content, fileName: "固件.bin"}
	mux := http.NewServeMux()

	mux.HandleFunc("/b/api/file/download_info", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, "download_info")
		m.mu.Unlock()
		// params 里放 base64 的真实地址 —— 客户端要能解开它
		inner := m.srv.URL + "/cdn/file.bin"
		enc := base64.StdEncoding.EncodeToString([]byte(inner))
		writeMockJSON(w, map[string]any{
			"code": 0, "message": "ok",
			"data": map[string]any{"DownloadUrl": m.srv.URL + "/dl?params=" + enc},
		})
	})
	mux.HandleFunc("/dl", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, "dl")
		m.mu.Unlock()
		http.Redirect(w, r, m.srv.URL+"/cdn/file.bin", http.StatusFound)
	})
	mux.HandleFunc("/cdn/file.bin", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.lastRg = r.Header.Get("Range")
		m.requests = append(m.requests, "cdn:"+r.Header.Get("Range"))
		m.mu.Unlock()
		body := m.content
		if rg := r.Header.Get("Range"); rg != "" {
			var start int
			if _, err := fmt.Sscanf(rg, "bytes=%d-", &start); err == nil {
				if start >= len(body) {
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				body = body[start:]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(m.content)-1, len(m.content)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(body)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})

	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func writeMockJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (m *mockCDN) rangeSeen() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastRg
}

// newResumeEngine 造一个指向 mock 的引擎。
func newResumeEngine(t *testing.T, m *mockCDN) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cl := cloud.New()
	cl.SetToken("mock-token")
	cl.SetYunBase(m.srv.URL) // 测试专用：把 123 的域名换成本地 mock
	en, err := New(st, cl, clock.New(nil), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	en.st.PatchSettings(func(c *store.Settings) { c.DestPath = dir })
	// 产品硬约束是"非闲时绝不下载"，所以测试里显式放行窗口判定，
	// 否则白天跑测试永远拿不到下载链路。
	en.SetCanStartNow(func(time.Time) bool { return true })
	en.SetShouldAbort(func(time.Time) bool { return false })
	return en, dir
}

// 断点续传：已有 N 字节的 .part 与匹配的 .meta，应该发 Range: bytes=N- 续传，
// 最终文件完整、.part 与 .meta 都被清理。
func TestResumeFromPartWithMatchingMeta(t *testing.T) {
	content := []byte(strings.Repeat("0123456789abcdef", 128)) // 2048 字节
	m := newMockCDN(t, content)
	en, dir := newResumeEngine(t, m)

	const cut = 700
	task := mkTask(dir, "固件.bin", int64(len(content)))
	part := task.AbsPath + partSuffix
	if err := os.WriteFile(part, content[:cut], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMeta(task.AbsPath+metaSuffix, task); err != nil {
		t.Fatal(err)
	}

	if err := en.transfer(task); err != nil {
		t.Fatalf("续传失败：%v", err)
	}

	if got := m.rangeSeen(); got != fmt.Sprintf("bytes=%d-", cut) {
		t.Fatalf("应该带 Range: bytes=%d-，实际 %q", cut, got)
	}
	got, err := os.ReadFile(task.AbsPath)
	if err != nil {
		t.Fatalf("最终文件不存在：%v", err)
	}
	if len(got) != len(content) {
		t.Fatalf("最终文件大小应为 %d，实际 %d", len(content), len(got))
	}
	if string(got) != string(content) {
		t.Fatal("最终文件内容与源文件不一致")
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatal(".part 应该被改名清理")
	}
	if _, err := os.Stat(task.AbsPath + metaSuffix); !os.IsNotExist(err) {
		t.Fatal(".meta 应该被清理")
	}
}

// 断点的 meta 与目标文件对不上（fileId 不同）：必须重下，不能把 A 的断点续给 B。
func TestResumeRejectsMismatchedMeta(t *testing.T) {
	content := []byte(strings.Repeat("ZZZZ", 512)) // 2048 字节
	m := newMockCDN(t, content)
	en, dir := newResumeEngine(t, m)

	const cut = 500
	task := mkTask(dir, "别的.bin", int64(len(content)))
	part := task.AbsPath + partSuffix
	// 先写一段"旧内容"（属于另一个文件）
	if err := os.WriteFile(part, []byte(strings.Repeat("X", cut)), 0o644); err != nil {
		t.Fatal(err)
	}
	// meta 里的 fileId 与任务不一致
	bad := *task
	bad.FileID = task.FileID + 1
	if err := writePartMeta(task.AbsPath+metaSuffix, &bad); err != nil {
		t.Fatal(err)
	}

	if err := en.transfer(task); err != nil {
		t.Fatalf("应重下而不是失败：%v", err)
	}
	if got := m.rangeSeen(); got != "" {
		t.Fatalf("meta 不匹配时必须从头下，不该带 Range，实际 %q", got)
	}
	got, err := os.ReadFile(task.AbsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(content) {
		t.Fatalf("最终文件大小应为 %d，实际 %d", len(content), len(got))
	}
	if strings.Contains(string(got), "XXXX") {
		t.Fatal("旧断点内容混进了最终文件")
	}
}

// 断点的 meta 缺失：同样从头下。
func TestResumeWithoutMetaStartsFromZero(t *testing.T) {
	content := []byte(strings.Repeat("abcdefgh", 256))
	m := newMockCDN(t, content)
	en, dir := newResumeEngine(t, m)

	task := mkTask(dir, "无meta.bin", int64(len(content)))
	part := task.AbsPath + partSuffix
	if err := os.WriteFile(part, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 不写 meta
	if err := en.transfer(task); err != nil {
		t.Fatalf("应重下而不是失败：%v", err)
	}
	if got := m.rangeSeen(); got != "" {
		t.Fatalf("没有 meta 时必须从头下，实际 Range=%q", got)
	}
	got, err := os.ReadFile(task.AbsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(content) {
		t.Fatalf("最终文件大小应为 %d，实际 %d", len(content), len(got))
	}
}

// 完整的干净下载：不带 Range，最终文件正确。
func TestDownloadFromScratch(t *testing.T) {
	content := []byte(strings.Repeat("fresh", 400))
	m := newMockCDN(t, content)
	en, dir := newResumeEngine(t, m)

	task := mkTask(dir, "新文件.bin", int64(len(content)))
	if err := en.transfer(task); err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	if got := m.rangeSeen(); got != "" {
		t.Fatalf("全新下载不该带 Range，实际 %q", got)
	}
	got, err := os.ReadFile(task.AbsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(content) {
		t.Fatalf("最终文件大小应为 %d，实际 %d", len(content), len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, "新文件.bin"+partSuffix)); !os.IsNotExist(err) {
		t.Fatal(".part 应该不存在")
	}
}
