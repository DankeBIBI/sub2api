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

// dolaProxyCacheTTL 是平台代理的本地缓存时长。
// 60s 足以让日常请求不反复打库，又能让改配置在 1 分钟内生效。
const dolaProxyCacheTTL = 60 * time.Second

// ProvideDolaVideoService 构造 dola 视频服务。
//
// 平台代理做成惰性读取 + 短缓存：构造函数里读一次会让「启动时数据库还没就绪」
// 直接 panic，而这里读失败只会退化成直连（并在日志里告警）。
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

	return svc
}
