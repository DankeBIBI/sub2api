package dola

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// 内嵌资源:bdms 是 dola 页面加载的安全 SDK,/chat/completion 的 a_bogus 由它生成;
// 垫片负责补浏览器环境并在 goja 里把它的 webpack chunk 跑起来。
//
//go:embed assets/bdms-sdk.js
var bdmsSDKSource string

//go:embed assets/bdms-shim.js
var bdmsShimSource string

const (
	// sdkEntryModule 是 bdms-sdk.js 里注册 window.bdms 的 webpack 模块号
	sdkEntryModule = "633286"

	// signerInitConfig 开启 SDK 的签名能力:它按 paths.include 白名单决定哪些
	// 请求要补 a_bogus。配置取自 dola 网页端 chat 页(pageId 26930)。
	signerInitConfig = `{ pageId: 26930, paths: { include: ['/alice','/samantha','/passport','/biz','/chat/completion','/chat/async/chunk_stream'], exclude: [] } }`

	// signerTimeout 单次签名超时:正常 40ms 左右,卡住说明 VM 异常,该实例作废
	signerTimeout = 5 * time.Second

	// maxSignerVMs 并发上限 —— 视频生成 QPS 很低,4 个实例足够,也避免内存膨胀
	maxSignerVMs = 4
)

var errSignerBusy = errors.New("dola signer 繁忙")

// Signer 用内嵌的 dola 安全 SDK 在进程内生成 a_bogus,完全不依赖浏览器。
// 每个 VM 独占一个 goja 运行时,签名时串行使用,用后归还池中。
type Signer struct {
	sem chan struct{}

	mu   sync.Mutex
	idle []*signerVM
}

// signerVM 一个就绪的签名运行时
type signerVM struct {
	vm   *goja.Runtime
	sign goja.Callable
}

// NewSigner 创建签名器。SDK 在首次签名时才会被解析(每个 VM 一次)。
func NewSigner() *Signer {
	return &Signer{sem: make(chan struct{}, maxSignerVMs)}
}

// Sign 返回带 a_bogus 的完整 URL。
// 入参必须与实际发送的请求完全一致(query 顺序、body 原文),否则签名不通过。
func (s *Signer) Sign(rawURL, body, method string) (string, error) {
	select {
	case s.sem <- struct{}{}:
	case <-time.After(15 * time.Second):
		return "", errSignerBusy
	}
	defer func() { <-s.sem }()

	item, err := s.take()
	if err != nil {
		return "", err
	}

	signed, err := item.signURL(rawURL, body, method)
	if err != nil {
		// 出错的运行时状态不可信,直接丢弃(下次会用新实例)
		return "", err
	}

	s.put(item)
	return signed, nil
}

// take 取一个空闲运行时,没有就新建(并发上限由 sem 保证)。
func (s *Signer) take() (*signerVM, error) {
	s.mu.Lock()
	if n := len(s.idle); n > 0 {
		item := s.idle[n-1]
		s.idle = s.idle[:n-1]
		s.mu.Unlock()
		return item, nil
	}
	s.mu.Unlock()
	return newSignerVM()
}

// put 归还运行时(池满则丢弃)。
func (s *Signer) put(item *signerVM) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.idle) >= maxSignerVMs {
		return
	}
	s.idle = append(s.idle, item)
}

// newSignerVM 建一个就绪的签名运行时:垫片 → SDK → 入口模块 → init。
func newSignerVM() (*signerVM, error) {
	vm := goja.New()
	if _, err := vm.RunString(bdmsShimSource); err != nil {
		return nil, fmt.Errorf("dola signer: 浏览器垫片初始化失败: %w", err)
	}
	if _, err := vm.RunString(bdmsSDKSource); err != nil {
		return nil, fmt.Errorf("dola signer: bdms SDK 载入失败: %w", err)
	}
	if _, err := vm.RunString("__webpack_require__(" + sdkEntryModule + ")"); err != nil {
		return nil, fmt.Errorf("dola signer: bdms SDK 入口执行失败: %w", err)
	}
	// init 会开启签名开关;配置里少字段时 SDK 内部会抛错,但签名能力已经就绪,
	// 所以这里忽略异常,只在签名结果上做校验。
	if _, err := vm.RunString("(function(){ try { window.bdms.init(" + signerInitConfig + "); } catch(e) {} })()"); err != nil {
		return nil, fmt.Errorf("dola signer: bdms SDK 初始化失败: %w", err)
	}
	callable, ok := goja.AssertFunction(vm.Get("__sign"))
	if !ok {
		return nil, errors.New("dola signer: 签名入口未就绪")
	}
	item := &signerVM{vm: vm, sign: callable}

	// 自检:签名必须产出 a_bogus,否则视为实例不可用
	probe, err := item.signURL("https://www.dola.com/chat/completion?aid=495671", "{}", "POST")
	if err != nil || !strings.Contains(probe, "a_bogus=") {
		return nil, errors.New("dola signer: 自检失败(SDK 未产出 a_bogus)")
	}
	return item, nil
}

// signURL 调 SDK 的 __sign,拿回被追加 a_bogus 的 URL。
func (v *signerVM) signURL(rawURL, body, method string) (string, error) {
	if method == "" {
		method = "POST"
	}
	// 超时兜底:用 wg 保证 Interrupt 一定先于 ClearInterrupt 落地,
	// 否则残留的中断标记会让下一次借用该运行时的请求平白失败。
	var interrupted sync.WaitGroup
	interrupted.Add(1)
	timer := time.AfterFunc(signerTimeout, func() {
		defer interrupted.Done()
		v.vm.Interrupt("dola sign timeout")
	})
	defer func() {
		if !timer.Stop() {
			// 回调已启动:等它把 Interrupt 打完,再清理
			interrupted.Wait()
		}
		v.vm.ClearInterrupt()
	}()

	result, err := v.sign(goja.Undefined(), v.vm.ToValue(rawURL), v.vm.ToValue(body), v.vm.ToValue(method))
	if err != nil {
		return "", fmt.Errorf("dola signer: 签名失败: %w", err)
	}
	signed := strings.TrimSpace(result.String())
	if signed == "NOHIT" || signed == "" || signed == "null" {
		return "", fmt.Errorf("dola signer: SDK 未对本次请求签名(path 不在白名单?): %s", clip(rawURL, 120))
	}
	if strings.HasPrefix(signed, "THROW") {
		return "", fmt.Errorf("dola signer: %s", signed)
	}
	if !strings.Contains(signed, "a_bogus=") {
		return "", errors.New("dola signer: 签名结果缺少 a_bogus")
	}
	return signed, nil
}
