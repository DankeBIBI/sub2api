package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newDolaCapacityRouter 造一个带 DolaVideo handler 的网关路由。
// newGatewayRoutesTestRouter 的 Handlers 里没有 DolaVideo，测不了本组路由。
func newDolaCapacityRouter(t *testing.T, platform string) *gin.Engine {
	t.Helper()
	return newGatewayRoutesTestRouterWithConfig(
		&config.Config{
			Gateway: config.GatewayConfig{
				MaxBodySize:     1024 * 1024,
				TextMaxBodySize: 1024 * 1024,
			},
		},
		platform,
	)
}

// TestDolaCapacityRouteIsRegistered 两条注册组都要有 capacity 端点。
// /v1/videos/... 与根 /videos/... 是两套独立注册，漏一条就是「一半用户能用一半不能用」。
func TestDolaCapacityRouteIsRegistered(t *testing.T) {
	router := newDolaCapacityRouter(t, service.PlatformDola)

	want := map[string]bool{
		"/v1/videos/dola/capacity": false,
		"/videos/dola/capacity":    false,
	}
	for _, route := range router.Routes() {
		if route.Method == http.MethodGet {
			if _, ok := want[route.Path]; ok {
				want[route.Path] = true
			}
		}
	}
	for path, registered := range want {
		require.True(t, registered, "GET %s should be registered", path)
	}
}

// TestDolaCapacityRouteIsNotShadowedByRequestIDWildcard 是本组最关键的一条：
//
// 静态段 /videos/dola/capacity 与参数段 /videos/:request_id 同级共存时，
// 一旦注册顺序放反，capacity 请求会被通配吃掉、静默变成「查询一个叫 dola 的任务」。
// 症状极难发现（返回 404 而非明确报错），所以这里直接发真实请求来验证派发。
//
// 判据用响应体里的独占文案：只有本组自己的 platform gate 会输出这句话。
// 如果请求落到通配的 videoStatusHandler，走的是另一套 404 文案，断言即失败。
func TestDolaCapacityRouteIsNotShadowedByRequestIDWildcard(t *testing.T) {
	t.Run("非 dola 平台命中 capacity 路由的平台门禁", func(t *testing.T) {
		router := newDolaCapacityRouter(t, service.PlatformOpenAI)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/dola/capacity", nil))

		require.Equal(t, http.StatusNotFound, w.Code)
		require.Contains(t, w.Body.String(), "Dola capacity is not available for this platform",
			"响应来自 capacity 路由自身的门禁；若命中 /videos/:request_id 会被通配吞掉")
	})

	t.Run("根路径组同样不被通配吞掉", func(t *testing.T) {
		router := newDolaCapacityRouter(t, service.PlatformOpenAI)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/videos/dola/capacity", nil))

		require.Equal(t, http.StatusNotFound, w.Code)
		require.Contains(t, w.Body.String(), "Dola capacity is not available for this platform")
	})

	t.Run("对照组:普通任务路径仍走 status 处理器", func(t *testing.T) {
		// 反向证明上面的 404 不是「所有路径都 404」。
		router := newDolaCapacityRouter(t, service.PlatformOpenAI)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/some-task-id", nil))

		require.NotContains(t, w.Body.String(), "Dola capacity is not available for this platform",
			"/v1/videos/:request_id 应当仍由 status 处理器处理")
	})
}

// TestDolaCapacityRouteRejectsUnknownPlatform 门禁对非 dola 平台一律 404，
// 避免 openai/grok 的 Key 在这个路径上拿到语义不对的 dola 额度响应。
func TestDolaCapacityRouteRejectsUnknownPlatform(t *testing.T) {
	for _, platform := range []string{
		service.PlatformOpenAI,
		service.PlatformAnthropic,
		service.PlatformGrok,
		service.PlatformGemini,
	} {
		t.Run(platform, func(t *testing.T) {
			router := newDolaCapacityRouter(t, platform)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/dola/capacity", nil))

			require.Equal(t, http.StatusNotFound, w.Code)
			body := strings.ToLower(w.Body.String())
			require.Contains(t, body, "not_found_error")
			require.NotContains(t, body, "dola_capacity",
				"非 dola 平台不应返回任何 dola 额度字段")
		})
	}
}
