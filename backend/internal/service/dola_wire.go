package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// dolaPlatformProxyKey 是 dola 平台级代理在 settings 表里的键。
//
// 为什么放 settings 而不是配置文件：dola 必须走海外出口，代理是
// **部署环境相关**的运营参数。放配置文件意味着改一次代理就要重启服务，
// 而代理失效恰好是最需要紧急处理的情况之一。
const dolaPlatformProxyKey = "dola.platform_proxy"

// DolaBridgeSettingsKey 是 dola 浏览器签名桥的地址在 settings 表里的键。
//
// 桥是**应急手段**：内置的 goja 签名理论上不需要浏览器。只有在
// goja 签不出合法 a_bogus 时才需要拉起一个带登录态的 Chrome 页面
// 借它的 SDK 发请求。常态下这个值应该为空。
const DolaBridgeSettingsKey = "dola.bridge_url"

// dolaProxyCacheTTL 是平台代理的本地缓存时长。
// 60s 足以让日常请求不反复打库，又能让改配置在 1 分钟内生效。
const dolaProxyCacheTTL = 60 * time.Second

// ProvideDolaVideoService 构造 dola 视频服务。
//
// 平台代理与应急桥都做成惰性读取（依赖 settings 表），而不是构造时读：
// 构造函数在应用启动早期跑，那时数据库可能还没就绪，直接读会 panic。
// 读失败只会退化成直连 / 本地签名，并在日志里告警。
func ProvideDolaVideoService(
	store DolaVideoStore,
	pool DolaVideoAccountPool,
	gateway *OpenAIGatewayService,
	settings SettingRepository,
) *DolaVideoService {
	svc := NewDolaVideoService(store, pool, gateway)

	var (
		mu       sync.Mutex
		cached   string
		cachedAt time.Time
		bridge   string
		bridgeAt time.Time
	)

	svc.resolveProxy = func(ctx context.Context) string {
		mu.Lock()
		defer mu.Unlock()

		if time.Since(cachedAt) < dolaProxyCacheTTL {
			return cached
		}

		if settings == nil {
			return cached
		}

		raw, err := settings.GetValue(ctx, dolaPlatformProxyKey)
		if err != nil {
			slog.Warn("dola: 读取平台代理失败，继续使用上次结果", "err", err)
			return cached
		}

		cached = strings.TrimSpace(raw)
		cachedAt = time.Now()

		return cached
	}

	svc.resolveBridge = func(ctx context.Context) string {
		mu.Lock()
		defer mu.Unlock()

		if time.Since(bridgeAt) < dolaProxyCacheTTL {
			return bridge
		}

		if settings == nil {
			return bridge
		}

		raw, err := settings.GetValue(ctx, DolaBridgeSettingsKey)
		if err != nil {
			slog.Warn("dola: 读取签名桥配置失败，继续使用上次结果", "err", err)
			return bridge
		}

		bridge = strings.TrimSpace(raw)
		bridgeAt = time.Now()

		return bridge
	}

	// 时长档位走 ModelTiersService 的生效值（内置 + 管理员覆盖），
	// 与 /v1/models 下发给前端的 model_capabilities 同源。
	// ModelTiersService 自带 1 分钟 TTL 缓存，这里不重复缓存，
	// 单例必须复用：每次 new 会让 TTL 缓存失效，档位查询每次都打库。
	tiers := NewModelTiersService(settings)
	svc.resolveTierDurations = func(ctx context.Context, model string) []int {
		if settings == nil {
			return dolaTierDurationsOf(model)
		}

		return tiers.GetTiers(ctx, model).Durations
	}

	return svc
}
