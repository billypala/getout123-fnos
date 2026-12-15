// diag210 是一次性诊断工具：复现"解析下载地址返回 HTTP 210"，打印原始响应头/正文。
// 用法（在 NAS 上，以 getout123 用户、同 machine-id 运行）：
//   ./diag210 <data-dir> <fileId> <etag> <fileName> <size> <type>
// 它读 token.bin 解密，调 download_info 拿 DownloadUrl，再原样 GET（不跟随重定向），打印一切。
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/store"
)

func main() {
	if len(os.Args) < 7 {
		fmt.Println("usage: diag210 <data-dir> <fileId> <etag> <name> <size> <type>")
		os.Exit(2)
	}
	dir := os.Args[1]
	fid, _ := strconv.ParseInt(os.Args[2], 10, 64)
	etag := os.Args[3]
	name := os.Args[4]
	size, _ := strconv.ParseInt(os.Args[5], 10, 64)
	typ, _ := strconv.Atoi(os.Args[6])

	st, err := store.Open(dir)
	if err != nil {
		fmt.Println("open store:", err)
		os.Exit(1)
	}
	tok := st.Token()
	if tok == "" {
		fmt.Println("token empty")
		os.Exit(1)
	}
	fmt.Println("token len:", len(tok))

	c := cloud.New()
	c.SetToken(tok)
	c.SetLogger(func(f string, a ...any) { fmt.Printf("[cloud] "+f+"\n", a...) })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dlURL, err := c.DownloadURL(ctx, cloud.DownloadTarget{
		FileID: fid, Etag: etag, Name: name, Size: size, Type: typ,
	})
	if err != nil {
		fmt.Println("DownloadURL err:", err)
		os.Exit(1)
	}
	fmt.Println("DownloadUrl(raw):", dlURL)

	// 复刻 ResolveDirect 的 decodeParams
	cur := dlURL
	if dec, ok := decodeParams(dlURL); ok {
		cur = dec
		fmt.Println("decoded params ->", cur)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
	req.Header.Set("user-agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0")
	req.Header.Set("referer", cloud.WebOrigin+"/")
	req.Header.Set("accept", "*/*")
	noRedir := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedir.Do(req)
	if err != nil {
		fmt.Println("GET err:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	fmt.Println("=== STATUS ===", resp.StatusCode, resp.Status)
	fmt.Println("=== HEADERS ===")
	for k, vs := range resp.Header {
		fmt.Printf("%s: %s\n", k, strings.Join(vs, ", "))
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	fmt.Println("=== BODY len ===", len(body))
	fmt.Println("=== BODY (first 2048) ===")
	end := len(body)
	if end > 2048 {
		end = 2048
	}
	fmt.Println(string(body[:end]))
}

func decodeParams(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	p := u.Query().Get("params")
	if p == "" {
		return "", false
	}
	cands := []string{p, strings.ReplaceAll(p, " ", "+")}
	encs := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	for _, c := range cands {
		for _, enc := range encs {
			if b, err := enc.DecodeString(strings.TrimSpace(c)); err == nil {
				s := strings.TrimSpace(string(b))
				if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
					return s, true
				}
			}
		}
	}
	return "", false
}

var _ = json.Marshal // keep import if needed later
