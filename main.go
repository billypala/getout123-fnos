// Get Out 123 的后端进程入口。
//
// 只做装配：解析参数 -> 起各组件 -> 挂路由 -> 打开浏览器 -> 等退出信号。
// 业务逻辑一律不写在这里。
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/billypala/getout123-fnos/internal/api"
	"github.com/billypala/getout123-fnos/internal/clock"
	"github.com/billypala/getout123-fnos/internal/cloud"
	"github.com/billypala/getout123-fnos/internal/engine"
	"github.com/billypala/getout123-fnos/internal/store"
	"github.com/billypala/getout123-fnos/platform"
)

var (
	version = "1.0.0"
	build   = "dev"
)

func main() {
	var (
		port      = flag.Int("port", 12399, "监听端口")
		host      = flag.String("host", "", "监听地址，默认 127.0.0.1；fpk 版默认 0.0.0.0")
		noBrowser = flag.Bool("no-browser", false, "启动后不自动打开浏览器")
		dataDir   = flag.String("data-dir", "", "配置与状态存放目录，默认用系统用户数据目录")
		sock      = flag.String("socket", "", "监听 Unix socket（fpk 网关模式），设置后忽略 --host/--port")
		gwPrefix  = flag.String("gateway-prefix", "", "网关前缀，如 /app/getout123；设置后自动剥离")
	)
	flag.Parse()

	isSocket := *sock != ""

	logger := log.New(os.Stdout, "", log.LstdFlags)
	logf := func(format string, args ...any) { logger.Printf(format, args...) }

	// fpk 版由应用中心拉起，需要被局域网访问，也不该自己弹浏览器。
	isFPK := os.Getenv("GETOUT_FPK") == "1"
	bindHost := *host
	if bindHost == "" {
		if isFPK {
			bindHost = "0.0.0.0"
		} else {
			bindHost = "127.0.0.1"
		}
	}

	// 单实例：端口上已经有本应用在跑，就把浏览器指过去然后退出。
	// socket 模式（fpk）由应用中心管生命周期，跳过这一套。
	if !isSocket {
		if v, alive := platform.ProbeSelf(*port); alive {
			url := localURL(bindHost, *port)
			logf("已经有一个实例在运行（版本 %s，%s），不重复启动", v, url)
			if !*noBrowser {
				_ = platform.OpenBrowser(url)
			}
			return
		}
		if !platform.PortFree(*port) {
			p, err := platform.PickPort(*port + 1)
			if err != nil {
				logf("端口被占用且找不到可用端口：%v", err)
				os.Exit(1)
			}
			logf("端口 %d 被别的程序占用，改用 %d", *port, p)
			*port = p
		}
	}

	dir := *dataDir
	if dir == "" {
		d, err := platform.DefaultDataDir()
		if err != nil {
			logf("无法确定数据目录：%v", err)
			os.Exit(1)
		}
		dir = d
	}

	st, err := store.Open(dir)
	if err != nil {
		logf("初始化数据目录失败：%v", err)
		os.Exit(1)
	}

	clk := clock.New(nil)
	clk.Start(10 * time.Minute)
	defer clk.Stop()

	cl := cloud.New()
	cl.SetLogger(logf)
	if tok := st.Token(); tok != "" {
		cl.SetToken(tok)
	}

	en, err := engine.New(st, cl, clk, logf)
	if err != nil {
		logf("恢复任务状态失败：%v", err)
		os.Exit(1)
	}

	quitCh := make(chan struct{}, 1)
	quit := func() {
		select {
		case quitCh <- struct{}{}:
		default:
		}
	}

	srv := api.New(st, en, cl, clk, api.Options{
		Version:  version,
		Build:    build,
		Platform: runtime.GOOS,
		FPK:      isFPK,
		Quit:     quit,
		Logf:     logf,
	})
	srv.StartCaches()
	defer srv.Stop()

	en.Start()
	defer en.Stop()

	mux := http.NewServeMux()
	mux.Handle("/api/", srv.Handler())
	mux.Handle("/", staticHandler(logf))
	handler := stripGateway(*gwPrefix, mux)

	var ln net.Listener
	if isSocket {
		_ = os.Remove(*sock)
		ln, err = net.Listen("unix", *sock)
		if err != nil {
			logf("监听 socket %s 失败：%v", *sock, err)
			os.Exit(1)
		}
		_ = os.Chmod(*sock, 0o666)
		logf("已监听 unix socket %s（网关前缀 %q）", *sock, *gwPrefix)
	} else {
		addr := fmt.Sprintf("%s:%d", bindHost, *port)
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			logf("监听 %s 失败：%v", addr, err)
			os.Exit(1)
		}
	}
	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	if err := platform.WritePID(dir, os.Getpid()); err != nil {
		logf("写 pid 文件失败（不影响运行）：%v", err)
	}
	logf("Get Out 123 %s（%s/%s）已启动，数据目录 %s", version, runtime.GOOS, runtime.GOARCH, dir)

	url := localURL(bindHost, *port)
	logf("打开 %s", url)
	if !*noBrowser {
		if err := platform.OpenBrowser(url); err != nil {
			logf("自动打开浏览器失败：%v，请手动访问 %s", err, url)
		}
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errCh:
		logf("HTTP 服务异常退出：%v", err)
	case s := <-sigCh:
		logf("收到信号 %v，开始退出", s)
	case <-quitCh:
		logf("收到退出请求，开始退出")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	en.Stop()
	platform.RemovePID(dir)
	logf("已退出")
}

// stripGateway 处理飞牛统一网关的前缀。
// 网关注入的请求路径形如 /app/getout123/api/status，而内部路由是 /api/status，
// 所以这里把前缀剥掉再交给 mux；同时把不带斜杠的前缀重定向到带斜杠，
// 保证前端页面里的相对路径（'api/xxx'）能正确解析到应用前缀下。
func stripGateway(prefix string, h http.Handler) http.Handler {
	if prefix == "" {
		return h
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	prefix = strings.TrimSuffix(prefix, "/")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == prefix {
			http.Redirect(w, r, prefix+"/", http.StatusFound)
			return
		}
		if p == prefix+"/" {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			h.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(p, prefix+"/") {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(p, prefix)
			if r.URL.RawQuery != "" {
				r2.URL.RawQuery = r.URL.RawQuery
			}
			h.ServeHTTP(w, r2)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// localURL 拼出给用户点的地址。
func localURL(bindHost string, port int) string {
	h := bindHost
	if h == "0.0.0.0" || h == "" || h == "::" {
		h = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d/", h, port)
}

// staticHandler 提供前端静态资源。
// 前端是单页应用：找不到文件就回 index.html，由前端路由接管。
func staticHandler(logf func(string, ...any)) http.Handler {
	fsys := webAssets()
	fileServer := http.FileServer(http.FS(fsys))

	serveIndex := func(w http.ResponseWriter) bool {
		b, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			return false
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
		return true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"没有这个接口","hint":""}}`))
			return
		}
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}
		fi, statErr := fs.Stat(fsys, clean)
		if statErr != nil || fi.IsDir() {
			// 前端路由的路径（/overview 之类）回 index.html。
			if !serveIndex(w) {
				logf("前端资源缺失：web/index.html 不存在，请把前端产物放进 web/，或用 -tags embedweb 构建")
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("前端资源未就绪：web/index.html 不存在。\n"))
			}
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}
