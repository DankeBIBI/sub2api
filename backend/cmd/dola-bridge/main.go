// Command dola-bridge 是 Dola 渠道的浏览器签名/执行桥(应急通道)。
//
// 背景:dola.com 的 /chat/completion 等接口由字节安全 SDK(bdms)在页面里给 URL 追加
// 密钥参数 msToken + a_bogus,缺了签名会被风控拒(710022002 服务访问频繁)。
//
// 常态下后端不需要本进程:backend/internal/provider/dola/signer.go 已经用 goja 在进程内
// 跑内嵌 SDK 完成签名(无浏览器),这是默认路径。只有当内嵌签名失效(上游换 SDK)时,运维才把
// 设置项 dola.bridge_url 指向本进程作为逃生通道。
//
// 接口(与后端 client.go / dola_bridge.go 的契约严格对齐):
//
//	GET  /health   → {"ok":true,"chrome":true,"sessions":N,"headless":bool}
//	POST /execute  {cookie, path, body, method} → {status, text, msToken, agwLogin, error}
//	POST /release  {cookie} → 关闭该账号的浏览器上下文(运维手动用,后端不调用)
//
// 与参考实现的差异(以本仓库客户端为准,不做无意义对齐):
//   - 健康检查路径是 /health 而非 /healthz(/healthz 仅作为兼容别名保留)。
//   - 请求体没有 headers 字段(后端 client.go 的 bridgeRequest 未定义),故不提供附加头注入。
//   - 关闭流程沿用 cmd/server/main.go 的 signal + Shutdown(5s) 约定。
package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	// 上游入口(与浏览器一致)
	dolaOrigin = "https://www.dola.com"
	chatPath   = "/chat/"

	// 页面就绪最多等这么久(轮询 SDK 就绪,不是盲等)
	signerWait = 25 * time.Second

	// evaluate 结果上限(SSE 全量文本,视频生成约 40KB)
	maxResultBytes = 2 << 20

	// 单次 /execute 在页面内的 fetch 超时。
	// 后端 client 侧给 5 分钟,这里留出余量后仍需在页面超时前拿到响应文本。
	executeTimeout = 150 * time.Second

	// 关停宽限期,与 cmd/server/main.go 一致
	shutdownGrace = 5 * time.Second
)

type executeReq struct {
	// Cookie 账号 cookie 串(浏览器复制格式)
	Cookie string `json:"cookie"`
	// Path 请求路径(含 query),如 /chat/completion?aid=...
	Path string `json:"path"`
	// Body 请求体(JSON 字符串)
	Body string `json:"body"`
	// Method 默认 POST
	Method string `json:"method"`
}

// executeResp 字段与后端 bridgeResponse 保持一致。
// 后端实际只读 Text 与 Error;Status/MSToken/AgwLogin 仍按契约返回,便于排障时人肉查看。
type executeResp struct {
	Status   int    `json:"status"`
	Text     string `json:"text"`
	MSToken  string `json:"msToken"`
	AgwLogin string `json:"agwLogin"`
	Error    string `json:"error,omitempty"`
}

// session 是一个账号对应的独立 Chrome 进程(独立临时 profile,天然隔离 cookie),
// 内部串行执行。
type session struct {
	// cancel 关掉这个 Chrome 进程(会话回收/重建用)。
	cancel context.CancelFunc
	// ctx 是浏览器上下文(绑定到首个标签页)
	ctx context.Context
	mu  sync.Mutex
	// lastNano 最近一次使用时间(原子读写:回收协程与请求处理并发访问)
	lastNano atomic.Int64
}

type bridge struct {
	chromePath string
	proxy      string
	headless   bool
	profileDir string

	mu       sync.Mutex
	sessions map[string]*session // key: cookie hash
	// creating 标记正在创建中的会话,避免同一 cookie 并发触发两次 Chrome 启动。
	creating map[string]chan struct{}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:9922", "监听地址")
	chrome := flag.String("chrome", "", "Chrome/Chromium 可执行文件路径(默认自动探测或 DOLA_CHROME_PATH)")
	proxy := flag.String("proxy", "", "Chrome 出站代理,如 http://127.0.0.1:7890(必需,生成接口只对海外 IP 开放)")
	headless := flag.Bool("headless", true, "无头模式(false = 需要桌面环境)")
	idle := flag.Duration("idle-timeout", 30*time.Minute, "账号会话空闲多久后关闭")
	profileDir := flag.String("user-data-dir", "", "指定 Chrome 用户目录(默认每个会话用独立临时目录)")
	flag.Parse()

	chromePath := resolveChrome(*chrome)
	if chromePath == "" {
		log.Fatal("找不到 Chrome,请用 -chrome 指定或设置 DOLA_CHROME_PATH")
	}
	proxyURL := strings.TrimSpace(*proxy)
	if proxyURL == "" {
		proxyURL = strings.TrimSpace(os.Getenv("DOLA_PROXY"))
	}

	b := &bridge{
		chromePath: chromePath,
		proxy:      proxyURL,
		headless:   *headless,
		profileDir: strings.TrimSpace(*profileDir),
		sessions:   map[string]*session{},
		creating:   map[string]chan struct{}{},
	}

	// 空闲回收
	go b.reapLoop(*idle)

	srv := &http.Server{Addr: *addr, Handler: newServeMux(b)}

	log.Printf("[dola-bridge] chrome=%s headless=%v proxy=%q 监听 %s", chromePath, *headless, proxyURL, *addr)
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[dola-bridge] 监听失败: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("[dola-bridge] Shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("[dola-bridge] 强制关停: %v", err)
	}
	// 回收所有 Chrome 会话,避免遗留孤儿进程。
	b.closeAll()
	log.Println("[dola-bridge] Server exited")
}

// newServeMux 注册桥的 HTTP 路由。
//
// 抽成独立函数是为了让「路由契约」可被单测覆盖 —— 后端探活打的是 /health,
// 这条路径一旦被改错,管理端「测试桥」会直接失败,而它在集成环境里才暴露。
func newServeMux(b *bridge) *http.ServeMux {
	mux := http.NewServeMux()
	// 后端 dola_bridge.go 的探活打的是 /health —— 这条是契约,不能改。
	mux.HandleFunc("/health", b.handleHealth)
	// 兼容别名:早期文档里出现过 /healthz,留着无害。
	mux.HandleFunc("/healthz", b.handleHealth)
	mux.HandleFunc("/execute", b.handleExecute)
	mux.HandleFunc("/release", b.handleRelease)
	return mux
}

// resolveChrome 找 Chrome 可执行文件:参数 → 环境变量 → 常见路径 → PATH。
func resolveChrome(flagPath string) string {
	for _, p := range []string{flagPath, os.Getenv("DOLA_CHROME_PATH")} {
		if strings.TrimSpace(p) != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			os.Getenv("LOCALAPPDATA") + `\Google\Chrome\Application\chrome.exe`,
		}
	case "darwin":
		candidates = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	default:
		candidates = []string{"/usr/bin/google-chrome-stable", "/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser"}
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, name := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func cookieKey(cookie string) string {
	sum := sha1.Sum([]byte(cookie))
	return hex.EncodeToString(sum[:8])
}

func (b *bridge) reapLoop(idle time.Duration) {
	if idle <= 0 {
		return
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		b.mu.Lock()
		for key, s := range b.sessions {
			last := time.Unix(0, s.lastNano.Load())
			if time.Since(last) > idle {
				s.cancel()
				delete(b.sessions, key)
				log.Printf("[dola-bridge] 回收空闲会话 %s", key)
			}
		}
		b.mu.Unlock()
	}
}

// closeAll 关停并清空全部会话(进程退出时调用)。
func (b *bridge) closeAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, s := range b.sessions {
		s.cancel()
		delete(b.sessions, key)
	}
}

// session 取(或建)该 cookie 对应的浏览器会话;创建时拉起专属 Chrome(独立临时
// profile)、注入 cookie 并预热页面,等页面的安全 SDK 装好签名钩子。
func (b *bridge) session(cookie string) (*session, error) {
	key := cookieKey(cookie)
	for {
		b.mu.Lock()
		if s, ok := b.sessions[key]; ok {
			s.lastNano.Store(time.Now().UnixNano())
			b.mu.Unlock()
			return s, nil
		}
		if ch, ok := b.creating[key]; ok {
			// 别的请求正在建同一个账号的会话:等它建完再取。
			b.mu.Unlock()
			<-ch
			continue
		}
		ch := make(chan struct{})
		b.creating[key] = ch
		b.mu.Unlock()

		s, err := b.createSession(key, cookie)

		b.mu.Lock()
		delete(b.creating, key)
		close(ch)
		if err == nil {
			b.sessions[key] = s
		}
		b.mu.Unlock()
		return s, err
	}
}

// createSession 拉起 Chrome、注入 cookie、打开聊天页并等待签名 SDK 就绪。
func (b *bridge) createSession(key, cookie string) (*session, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(b.chromePath),
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)
	if b.headless {
		opts = append(opts, chromedp.Flag("headless", "new"), chromedp.Flag("disable-gpu", true))
	}
	if b.proxy != "" {
		opts = append(opts, chromedp.ProxyServer(b.proxy))
	}
	if b.profileDir != "" {
		opts = append(opts, chromedp.UserDataDir(b.profileDir))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	bctx, cancelBrowser := chromedp.NewContext(allocCtx)

	// 注入 cookie(.dola.com 域)→ 打开聊天页
	actions := make([]chromedp.Action, 0, 32)
	for _, kv := range strings.Split(cookie, ";") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		name, value, ok := strings.Cut(kv, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" {
			continue
		}
		actions = append(actions, network.SetCookie(name, value).
			WithDomain(".dola.com").
			WithPath("/").
			WithSecure(true))
	}
	actions = append(actions, chromedp.Navigate(dolaOrigin+chatPath))
	// 注意:必须在 bctx 本身上 Run —— 用会被 cancel 的子上下文触发分配,取消时会关掉 Chrome。
	if err := chromedp.Run(bctx, actions...); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, fmt.Errorf("初始化浏览器会话失败: %w", err)
	}
	// 等页面签名 SDK 就绪(不是盲等固定时长,SDK 没装好就发的请求没有签名)。
	if err := waitSignerReady(bctx, signerWait); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, err
	}

	s := &session{ctx: bctx, cancel: func() { cancelBrowser(); cancelAlloc() }}
	s.lastNano.Store(time.Now().UnixNano())
	var pageInfo string
	_ = chromedp.Run(bctx, chromedp.Evaluate(`document.location.href + " | " + document.title`, &pageInfo))
	log.Printf("[dola-bridge] 新建会话 %s(cookie %d 字节)页面: %s", key, len(cookie), pageInfo)
	return s, nil
}

// waitSignerReady 轮询页面,等安全 SDK(bdms)挂上 fetch 签名钩子。
func waitSignerReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var ready bool
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := chromedp.Run(checkCtx, chromedp.Evaluate(`!!(window.bdms) && String(window.fetch).indexOf("K(") >= 0`, &ready))
		cancel()
		if err == nil && ready {
			return nil
		}
		if time.Now().After(deadline) {
			// 不强杀:部分情况下页面结构不同,发一次请求仍可能成功(风控会兜底)。
			log.Printf("[dola-bridge] 等待签名 SDK 超时,继续使用(后续以实际请求结果为准)")
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (b *bridge) handleHealth(w http.ResponseWriter, _ *http.Request) {
	b.mu.Lock()
	n := len(b.sessions)
	b.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true, "chrome": true, "sessions": n, "headless": b.headless})
}

// handleRelease 是运维手动使用的接口:后端从不调用它,保留是为了账号被判死时
// 能立刻丢掉对应的 Chrome 上下文,而不必等空闲回收。
func (b *bridge) handleRelease(w http.ResponseWriter, r *http.Request) {
	var req executeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "bad json"})
		return
	}
	b.dropSession(req.Cookie)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleExecute 在页面上下文执行 fetch(由页面 SDK 自动签名),回传响应文本。
func (b *bridge) handleExecute(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			writeJSON(w, 500, map[string]any{"error": fmt.Sprintf("panic: %v", rec)})
		}
	}()
	var req executeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "bad json"})
		return
	}
	if strings.TrimSpace(req.Cookie) == "" || strings.TrimSpace(req.Path) == "" {
		writeJSON(w, 400, map[string]any{"error": "cookie/path required"})
		return
	}
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	url := req.Path
	if !strings.HasPrefix(url, "http") {
		url = dolaOrigin + url
	}

	s, err := b.session(req.Cookie)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastNano.Store(time.Now().UnixNano())

	// 后端 bridgeRequest 没有 headers 字段,所以这里固定用后端 nativeExecute
	// 走的同一组头(见 provider/dola/client.go)。
	headers := map[string]string{
		"content-type": "application/json",
		"agw-js-conv":  "str, str",
	}

	expr := buildFetchExpr(url, req.Method, headers, req.Body)
	var raw string
	runCtx, cancel := context.WithTimeout(s.ctx, executeTimeout)
	defer cancel()
	// awaitPromise:页面里的 fetch 是异步的,不等待只会拿到 Promise 壳。
	evalOpt := func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
		return p.WithAwaitPromise(true)
	}
	if err := chromedp.Run(runCtx, chromedp.Evaluate(expr, &raw, evalOpt)); err != nil {
		// 会话可能已崩溃:丢弃,下次重建
		b.dropSession(req.Cookie)
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	var res executeResp
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		writeJSON(w, 502, map[string]any{"error": "桥内返回无法解析: " + clipString(raw, 200)})
		return
	}
	if res.Error != "" {
		writeJSON(w, 502, map[string]any{"error": res.Error})
		return
	}
	writeJSON(w, 200, res)
}

func clipString(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (b *bridge) dropSession(cookie string) {
	key := cookieKey(cookie)
	b.mu.Lock()
	if s, ok := b.sessions[key]; ok {
		s.cancel()
		delete(b.sessions, key)
	}
	b.mu.Unlock()
}

// buildFetchExpr 生成在页面里执行 fetch 的 JS 表达式(结果由 SDK 自动签名)。
func buildFetchExpr(url, method string, headers map[string]string, body string) string {
	urlJSON, _ := json.Marshal(url)
	methodJSON, _ := json.Marshal(method)
	headersJSON, _ := json.Marshal(headers)
	bodyJSON, _ := json.Marshal(body)
	return fmt.Sprintf(`(async () => {
  try {
    const resp = await fetch(%s, {method: %s, headers: %s, body: %s, credentials: "include"});
    const text = await resp.text();
    return JSON.stringify({status: resp.status, text: text.slice(0, %d), msToken: resp.headers.get("x-ms-token") || "", agwLogin: resp.headers.get("x-tt-agw-login") || ""});
  } catch (e) { return JSON.stringify({status: 0, text: "", error: String((e && e.message) || e)}); }
})()`, urlJSON, methodJSON, headersJSON, bodyJSON, maxResultBytes)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
