package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"build-to-deploy/internal/api"
	"build-to-deploy/internal/config"
	"build-to-deploy/internal/k8s"
	"build-to-deploy/internal/pipeline"
	"build-to-deploy/internal/sshpool"
	"build-to-deploy/internal/store"
	"build-to-deploy/internal/upload"
	"build-to-deploy/web"
)

var version = "2.0-local"

func main() {
	cfgPath := flag.String("config", "", "配置文件路径 (默认依次探测 configs/config.dev.yaml、configs/config.yaml、config.yaml)")
	flag.Parse()

	// Go 标准 log 默认以 stderr 输出，IDE 终端会按"错误"给整段标红，正常的启动信息也会变红。
	// 全部日志统一写到 stdout：正常运行为普通颜色；标准库 log.Fatal 会在 os.Exit 前把错误写 stderr，
	// 运行时崩溃的输出本来就走 stderr，两者仍会以错误色显示。不过本程序用 log.Fatalf 的地方
	// 会在退出时丢弃尚未刷出的 stdout，为确保失败原因一定可见，进程没打出任何日志就退出时，
	// 把原输出补写到 stderr（见 stdoutTailOnError）。
	origLogWriter := log.Writer()
	log.SetOutput(os.Stdout)
	errOut := stdoutTailOnError(origLogWriter)
	defer errOut.flush()

	targetCfg := *cfgPath
	if targetCfg == "" {
		// 优先开发配置：直接 go run . 时无需额外参数；生产配置可用 -config 显式指定
		for _, candidate := range []string{"configs/config.dev.yaml", "configs/config.yaml", "config.yaml"} {
			if _, err := os.Stat(candidate); err == nil {
				targetCfg = candidate
				break
			}
		}
		if targetCfg == "" {
			targetCfg = "configs/config.yaml"
		}
	}

	cfg, err := config.Load(targetCfg)
	if err != nil {
		log.Fatalf("加载配置失败 [%s]: %v", targetCfg, err)
	}

	// 本服务无登录认证，能力等价于远程 root shell：仅允许监听本机回环地址，避免局域网任意主机操控发布
	if h, port, err := net.SplitHostPort(cfg.Server.Listen); err != nil || port == "" {
		log.Fatalf("安全限制：listen 必须形如 127.0.0.1:8080，当前配置为 %q", cfg.Server.Listen)
	} else if h == "" {
		// 空主机名会绑定所有网卡：无鉴权的发布能力将暴露给局域网，必须显式配置回环地址
		log.Fatalf("安全限制：listen 主机为空会监听所有网卡，仅允许本机回环地址 (如 127.0.0.1:8080)，当前配置为 %q", cfg.Server.Listen)
	} else if h != "localhost" {
		// "localhost" 可能被 hosts 解析到内网地址，必须逐个校验其解析结果。
		// 使用解析器（不走 HTTP_PROXY/SOCKS 代理）以免环境变量干扰判断，
		// 但解析失败时直接退出，保留原有的严格校验
		var addrs []net.IP
		if ip := net.ParseIP(h); ip != nil {
			addrs = []net.IP{ip}
		} else if ips, err := (&net.Resolver{PreferGo: true}).LookupIPAddr(context.Background(), h); err == nil {
			for _, a := range ips {
				addrs = append(addrs, a.IP)
			}
		}
		if len(addrs) == 0 {
			log.Fatalf("安全限制：无法确认 listen 主机 %q 为本机回环地址", h)
		}
		for _, ip := range addrs {
			if !ip.IsLoopback() {
				log.Fatalf("安全限制：listen 地址必须为本机回环地址 (如 127.0.0.1:8080)，当前配置为 %q 解析到 %s", cfg.Server.Listen, ip)
			}
		}
	}

	if abs, err := filepath.Abs(cfg.Server.DataDir); err == nil {
		cfg.Server.DataDir = abs
	}
	if err := os.MkdirAll(cfg.Server.DataDir, 0755); err != nil {
		log.Fatal(err)
	}
	sshpool.GlobalPool.SetKnownHostsPath(filepath.Join(cfg.Server.DataDir, "known_hosts"))

	st, err := store.Open(filepath.Join(cfg.Server.DataDir, "releases.json"))
	if err != nil {
		log.Fatalf("打开发布记录失败: %v", err)
	}

	// 按服务的配置备份文件名需要"服务名_版本号_时间"：版本号取该服务最近一次发布的 Tag
	cfg.LatestTagFunc = func(appID string) string {
		if rels := st.List(appID, 1); len(rels) > 0 {
			return rels[0].Tag
		}
		return ""
	}

	ups, err := upload.NewManager(filepath.Join(cfg.Server.DataDir, "uploads"), cfg.Server.MaxUploadMB<<20)
	if err != nil {
		log.Fatal(err)
	}
	ups.Cleanup(24 * time.Hour)

	// 定时清理超过 24 小时未使用完毕的上传任务与临时分片文件，防止磁盘被残留数据占满
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for range t.C {
			ups.Cleanup(24 * time.Hour)
		}
	}()

	pool := sshpool.GlobalPool
	kubeCli := k8s.NewClient(pool)

	engine := pipeline.NewEngine(cfg, st, ups, pool, kubeCli, cfg.Server.DataDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		log.Fatal(err)
	}

	server := api.NewServer(cfg, engine, kubeCli, pool, static)

	srv := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// 防止慢速请求体耗尽资源；SSE 不受影响（仅设置读超时，且远大于单个分片上传耗时）
		ReadTimeout: 30 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("🚀 DeployOne 一键上线平台启动成功 [%s]", version)
	log.Printf("📄 当前使用配置: %s", targetCfg)
	log.Printf("👉 浏览器直接访问: http://%s (无需登录密码)", displayAddr(cfg.Server.Listen))

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// stdoutTailOnError 包装标准 log 的原始输出（stderr）：日志改写到 stdout 后，log.Fatal 写入 stderr
// 的错误可能因 os.Exit 丢掉 stdout 未刷出的部分，进程退出时若还没有任何尾随输出，就把最近一行补写到
// stderr；正常情况下 deferred flush 看到 stdout 已有输出，不会再重复打印。
func stdoutTailOnError(fallback io.Writer) *tailOnError {
	return &tailOnError{fallback: fallback}
}

type tailOnError struct {
	fallback io.Writer
	mu       sync.Mutex
	tail     []byte
}

func (t *tailOnError) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	t.mu.Lock()
	// 只需保留到最后一整行，不随运行时间增长；超过上限时丢最早的半行
	t.tail = append(t.tail, p[:n]...)
	if i := bytes.LastIndexByte(t.tail, '\n'); i >= 0 {
		t.tail = append([]byte(nil), t.tail[i+1:]...)
	} else if len(t.tail) > 4096 {
		t.tail = t.tail[len(t.tail)-4096:]
	}
	t.mu.Unlock()
	return n, err
}

func (t *tailOnError) flush() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.tail) > 0 {
		_, _ = t.fallback.Write(t.tail)
	}
}

// displayAddr 把监听地址转换为用户可在浏览器打开的地址（":8080" → "localhost:8080"）
func displayAddr(listen string) string {
	if strings.HasPrefix(listen, ":") {
		return "localhost" + listen
	}
	return listen
}
