//go:build unit

package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 这一组锁定 service 错误 → HTTP 状态码的映射。
//
// 为什么必须测：submitWithFailover 之前的所有参数校验错误都靠
// writeServiceError 分流。映射写错的后果是**静默的**：
//   - 时长非法落到 500 → 客户端当成服务端故障，退避重试同一个
//     永远失败的请求，把账号额度耗在无效尝试上；
//   - 落到 200 → 客户端以为任务已受理，轮询一个永远不存在的任务。
// 两种都不会在编译期或 type check 里暴露。

/** 执行一次 writeServiceError 并返回状态码与响应体 */
func writeErrFor(t *testing.T, err error) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", nil)

	h := &DolaVideoHandler{}
	h.writeServiceError(c, err)

	return recorder.Code, recorder.Body.String()
}

func TestWriteServiceErrorMapsParameterErrorsTo400(t *testing.T) {
	// 模型不支持与时长不支持都是「客户端可以改请求重试」的问题。
	modelErr := fmt.Errorf("%w: %q", service.ErrDolaModelNotSupported, "dola-seedance-9.9")
	status, body := writeErrFor(t, modelErr)
	require.Equal(t, http.StatusBadRequest, status)
	// 错误体必须是 OpenAI 风格，客户端才能识别成参数问题而不是服务端崩了。
	require.Contains(t, body, `"type":"invalid_request_error"`)
	require.Contains(t, body, service.ErrDolaModelNotSupported.Error())
	require.Contains(t, body, "dola-seedance-9.9")

	// 原始文案要透传给用户，包括可选档位，否则他不知道该改成什么。
	durationErr := fmt.Errorf("%w: 模型 %s 不支持 %d 秒，可选：%s",
		service.ErrDolaDurationUnsupported, "dola-seedance-2.0", 7, "5s")
	status, body = writeErrFor(t, durationErr)
	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, body, `"type":"invalid_request_error"`)
	require.Contains(t, body, "dola-seedance-2.0")
	require.Contains(t, body, "5s")
}

func TestWriteServiceErrorMapsQuotaTo429(t *testing.T) {
	// 额度用尽是「稍后重试」，429 让客户端当天不再打同一批账号。
	// 落到 500 会让客户端立刻重试，反而更快耗尽其它账号的额度。
	status, body := writeErrFor(t, fmt.Errorf("%w: 模型 %s 今日额度已全部用完",
		service.ErrDolaDailyLimit, "seedance_v2.5"))

	require.Equal(t, http.StatusTooManyRequests, status)
	require.Contains(t, body, `"type":"rate_limit_error"`)
}

func TestWriteServiceErrorMapsNoAccountTo503(t *testing.T) {
	// 没有可用账号是暂时性的服务端资源问题，503 带 Retry-After 语义。
	status, body := writeErrFor(t, service.ErrDolaAccountNotReady)

	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Contains(t, body, `"type":"api_error"`)
}

func TestWriteServiceErrorMapsTaskNotFoundTo404(t *testing.T) {
	// 任务不存在：返回脱敏后的文案，不把内部哨兵错误暴露出去。
	status, body := writeErrFor(t, service.ErrDolaTaskNotFound)

	require.Equal(t, http.StatusNotFound, status)
	require.Contains(t, body, `"type":"not_found_error"`)
	require.Contains(t, body, "Video task not found")
	// 内部前缀 "dola: " 不该出现在对外文案里。
	require.NotContains(t, body, "dola:")
}

func TestWriteServiceErrorFallsBackTo500(t *testing.T) {
	// 未识别的错误一律 500：绝不能因为漏了一个 case 而返回 200。
	status, body := writeErrFor(t, fmt.Errorf("some unexpected upstream failure"))

	require.Equal(t, http.StatusInternalServerError, status)
	require.Contains(t, body, `"type":"api_error"`)
}

func TestWriteServiceErrorUnwrapsWrappedSentinels(t *testing.T) {
	// 真实调用链是 service 返回 fmt.Errorf("%w: ...", 哨兵)，
	// handler 靠 errors.Is 匹配。包一层再包一层仍要能匹配上。
	inner := fmt.Errorf("%w: 模型 %s 不支持 %d 秒，可选：%s",
		service.ErrDolaDurationUnsupported, "dola-seedance-2.0", 7, "5s")
	wrapped := fmt.Errorf("dola: 提交失败: %w", inner)

	status, _ := writeErrFor(t, wrapped)
	require.Equal(t, http.StatusBadRequest, status)
}
