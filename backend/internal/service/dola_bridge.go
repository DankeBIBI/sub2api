package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// bridgeProbeTimeout 是桥健康检查的上限。
// 桥是本机/内网的 Chrome 服务，连不上就是不可用，5s 足够。
const bridgeProbeTimeout = 5 * time.Second

// bridgeOverride 是管理员显式设置的桥地址。
//
// 与 resolveBridge（惰性读 settings）分开的原因：后台保存桥配置后必须
// **立即生效**，不能等 60s 缓存过期 —— 改桥通常正是因为「刚才那个不通了」。
var (
	bridgeOverrideMu sync.RWMutex
	bridgeOverride   string
)

// ApplyBridge 立即应用一个桥地址。
//
// 传空串表示关闭桥、回到内置本地签名。
func (s *DolaVideoService) ApplyBridge(url string) {
	bridgeOverrideMu.Lock()
	bridgeOverride = strings.TrimRight(strings.TrimSpace(url), "/")
	bridgeOverrideMu.Unlock()
}

// currentBridge 返回当前生效的桥地址。
//
// 优先级：显式设置 > settings 惰性读取。显式设置存在时不再读库，
// 保证后台保存后立刻生效且不引入额外查询。
func (s *DolaVideoService) currentBridge(ctx context.Context) string {
	bridgeOverrideMu.RLock()
	override := bridgeOverride
	bridgeOverrideMu.RUnlock()

	if override != "" {
		return override
	}

	if s.resolveBridge == nil {
		return ""
	}

	return strings.TrimRight(strings.TrimSpace(s.resolveBridge(ctx)), "/")
}

// ProbeBridge 测试桥连通性。
//
// 只发一个空探测请求，不发起真实生成 —— 测试动作不该消耗上游额度。
func (s *DolaVideoService) ProbeBridge(ctx context.Context, url string) (bool, string) {
	target := strings.TrimRight(strings.TrimSpace(url), "/")
	if target == "" {
		return true, "未配置桥，当前使用内置本地签名（推荐）。"
	}

	probeCtx, cancel := context.WithTimeout(ctx, bridgeProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target+"/health", nil)
	if err != nil {
		return false, "桥地址不合法：" + err.Error()
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, "无法连接桥：" + err.Error()
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("桥返回 HTTP %d", resp.StatusCode)
	}

	return true, "桥连通正常"
}
