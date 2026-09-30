package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// DolaVideoHandler 处理 dola 平台视频的三个端点。
//
// 与 OpenAIGatewayHandler 分离而不是复用：dola 的账号模型（cookie + 设备指纹）、
// 调度逻辑（不参与并发/亲和性调度）、状态来源（本地任务表）三处都与现有平台不同，
// 硬塞进 OpenAIGatewayHandler 会让它变成一个按平台分支的大函数。
type DolaVideoHandler struct {
	service *service.DolaVideoService
	// billingCacheService 用于提交前的计费资格检查（余额/配额是否够）。
	billingCacheService *service.BillingCacheService
	// apiKeyService 用于扣费后回写 Key 级配额。
	apiKeyService *service.APIKeyService
}

// NewDolaVideoHandler 构造 dola 视频 handler。
func NewDolaVideoHandler(
	svc *service.DolaVideoService,
	billingCacheService *service.BillingCacheService,
	apiKeyService *service.APIKeyService,
) *DolaVideoHandler {
	return &DolaVideoHandler{
		service:             svc,
		billingCacheService: billingCacheService,
		apiKeyService:       apiKeyService,
	}
}

// dolaVideoSubmitParams 是 POST /v1/videos 归一化后的提交参数。
//
// 为什么要归一化：OpenAI SDK 发 JSON，浏览器 FormData 发 multipart，
// 两者字段名一致但载体不同。归一到这里后，下游只面对一种结构。
type dolaVideoSubmitParams struct {
	Model           string
	Prompt          string
	DurationSeconds int
	Size            string
}

// dolaVideoSubmitError 是提交体解析失败。
type dolaVideoSubmitError struct {
	status  int
	message string
}

// dolaMultipartMemoryLimit 是 multipart 表单的内存上限。
//
// 与 image2api 的 /v1/videos 一致取 256MB：dola 不收参考资产，
// 留出余量是为了兼容带参考图的客户端，不要因上限拒绝合法请求。
const dolaMultipartMemoryLimit = 256 << 20

// readVideoSubmitParams 解析提交体，兼容 JSON 与 multipart/form-data。
func (h *DolaVideoHandler) readVideoSubmitParams(c *gin.Context) (dolaVideoSubmitParams, *dolaVideoSubmitError) {
	contentType := c.GetHeader("Content-Type")
	if strings.HasPrefix(strings.ToLower(contentType), "multipart/form-data") {
		return readVideoSubmitParamsFromForm(c)
	}

	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, maxOK := extractMaxBytesError(err); maxOK {
			return dolaVideoSubmitParams{}, &dolaVideoSubmitError{
				status:  http.StatusRequestEntityTooLarge,
				message: buildBodyTooLargeMessage(maxErr.Limit),
			}
		}

		return dolaVideoSubmitParams{}, &dolaVideoSubmitError{
			status:  http.StatusBadRequest,
			message: "Failed to read request body",
		}
	}
	if len(body) == 0 {
		return dolaVideoSubmitParams{}, &dolaVideoSubmitError{
			status:  http.StatusBadRequest,
			message: "Request body is empty",
		}
	}

	// 时长可能以 number 或 string 两种形态出现（OpenAI SDK 用 number，
	// 表单化后必然是 string），两者都要能解析。
	duration := gjson.GetBytes(body, "seconds").Int()
	if duration == 0 {
		duration = gjson.GetBytes(body, "duration").Int()
	}

	return dolaVideoSubmitParams{
		Model:           strings.TrimSpace(gjson.GetBytes(body, "model").String()),
		Prompt:          gjson.GetBytes(body, "prompt").String(),
		DurationSeconds: int(duration),
		Size:            strings.TrimSpace(gjson.GetBytes(body, "size").String()),
	}, nil
}

// readVideoSubmitParamsFromForm 解析 multipart 表单提交。
//
// 文件字段（image[] / video[] / audio[] 等）刻意不读：dola 上游不收参考
// 资产，读进来只会白占内存。字段解析失败要报错而不是静默忽略 ——
// 静默忽略会让「参数写错」表现为「model is required」，无从排查。
func readVideoSubmitParamsFromForm(c *gin.Context) (dolaVideoSubmitParams, *dolaVideoSubmitError) {
	if err := c.Request.ParseMultipartForm(dolaMultipartMemoryLimit); err != nil {
		return dolaVideoSubmitParams{}, &dolaVideoSubmitError{
			status:  http.StatusBadRequest,
			message: "invalid multipart form",
		}
	}

	duration, convErr := strconv.Atoi(strings.TrimSpace(firstNonEmpty(
		c.PostForm("seconds"),
		c.PostForm("duration"),
	)))
	if convErr != nil || duration <= 0 {
		// 解析不出来按未提供处理：Submit 侧会按模型默认值归一，
		// 报「duration 非法」反而会拦住本来能正常出片的请求。
		duration = 0
	}

	return dolaVideoSubmitParams{
		Model:           strings.TrimSpace(c.PostForm("model")),
		Prompt:          c.PostForm("prompt"),
		DurationSeconds: duration,
		Size:            strings.TrimSpace(c.PostForm("size")),
	}, nil
}

// firstNonEmpty 已在 auth_linuxdo_oauth.go 定义，此处直接复用。

// DolaVideoGeneration 处理 POST /v1/videos。
//
// 语义与 OpenAI Videos API 一致：立即返回 queued/in_progress 的任务对象，
// 客户端轮询 GET /v1/videos/{id} 推进状态。dola 上游出片要 1-3 分钟，
// 在一个 HTTP 请求里等完既超出网关超时，也会把连接长期占住。
func (h *DolaVideoHandler) DolaVideoGeneration(c *gin.Context) {
	defer h.recoverPanic(c)

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.writeError(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.writeError(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	// 提交体有两种形态，都要支持（与 image2api 的 /v1/videos 对齐）：
	//   - application/json：OpenAI SDK / curl -d
	//   - multipart/form-data：浏览器 FormData（infinite-canvas 等画布前端）
	// 直接按 JSON 解析会让表单提交全部落到「model is required」，
	// 而这个错误信息完全指不到真实原因。
	params, parseErr := h.readVideoSubmitParams(c)
	if parseErr != nil {
		h.writeError(c, parseErr.status, "invalid_request_error", parseErr.message)

		return
	}

	model := params.Model
	if model == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	prompt := params.Prompt
	if strings.TrimSpace(prompt) == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "prompt is required")
		return
	}

	duration := params.DurationSeconds

	// 画幅：与 image2api 的 videoSizeToInternal + guessRatioWH 一致，
	// 把任意 WxH 换算成「最接近的标准比例」透传上游，不做白名单拦截。
	// 之前硬校验只放行 16:9，会让 size=720x1280（竖屏）直接 400，
	// 而实测上游是支持 9:16 / 1:1 的（image2api/docs/dola/06 §6）。
	// 解析不出来的尺寸回落空串，由 service 归一成 16:9。
	rawSize := params.Size
	ratio := dolaRatioFromSize(rawSize)

	// 提交前先卡计费资格：dola 走异步任务，等到出片才扣费会导致
	// 「白生成一通才发现余额不够」，用户和上游都白耗资源。
	if h.billingCacheService != nil {
		subscription, _ := middleware2.GetSubscriptionFromContext(c)
		if err := h.billingCacheService.CheckBillingEligibility(
			c.Request.Context(),
			apiKey.User,
			apiKey,
			apiKey.Group,
			subscription,
			service.QuotaPlatform(c.Request.Context(), apiKey),
		); err != nil {
			h.writeServiceError(c, err)

			return
		}
	}

	var groupID *int64
	if apiKey.GroupID != nil && *apiKey.GroupID > 0 {
		groupID = apiKey.GroupID
	}

	record, err := h.service.Submit(c.Request.Context(), service.SubmitInput{
		UserID:          subject.UserID,
		APIKeyID:        &apiKey.ID,
		GroupID:         groupID,
		Model:           model,
		Prompt:          prompt,
		Ratio:           ratio,
		DurationSeconds: int(duration),
		Resolution:      rawSize,
	})
	if err != nil {
		h.writeServiceError(c, err)
		return
	}

	c.JSON(http.StatusOK, dolaVideoObject(record))
}

// DolaVideoStatus 处理 GET /v1/videos/{request_id}。
//
// 每次查询顺带推进一次上游轮询：没有后台 worker 的话，客户端的轮询
// 就是唯一的推进时机。
func (h *DolaVideoHandler) DolaVideoStatus(c *gin.Context) {
	defer h.recoverPanic(c)

	taskID := strings.TrimSpace(c.Param("request_id"))
	if taskID == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}

	apiKey, _ := middleware2.GetAPIKeyFromContext(c)
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.writeError(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	record, err := h.service.GetTask(c.Request.Context(), taskID, subject.UserID)
	if err != nil {
		h.writeServiceError(c, err)
		return
	}

	// 完成即计费（幂等，由数据库 CAS 保证只扣一次）。
	if record.Status == service.DolaVideoStatusCompleted {
		h.billCompletedTask(c, apiKey, record)
	}

	c.JSON(http.StatusOK, dolaVideoObject(record))
}

// billCompletedTask 在任务完成时触发一次性计费。
//
// 幂等由 service 层的 ClaimBilling（数据库 CAS）保证：客户端会多次轮询
// status、也会下载 content，这里被调多少次都只扣一次。
func (h *DolaVideoHandler) billCompletedTask(
	c *gin.Context,
	apiKey *service.APIKey,
	record service.DolaVideoTaskRecord,
) {
	if apiKey == nil {
		return
	}

	// 采集放在 handler 层：middleware 包 import 了 service，
	// service 反向引用 middleware 会形成导入循环。
	subscription, _ := middleware2.GetSubscriptionFromContext(c)

	// 定价锚点用任务提交时刻：跨时段出片时，按记录时刻定价会让
	// 「谁发起的请求」与「按哪一刻的价结算」脱钩。
	pricingAt := time.Now()
	if record.CreatedAtUnixMilli > 0 {
		pricingAt = time.UnixMilli(record.CreatedAtUnixMilli)
	}

	billing := &service.DolaBillingContext{
		APIKey:          apiKey,
		Subscription:    subscription,
		InboundEndpoint: c.FullPath(),
		UserAgent:       c.GetHeader("User-Agent"),
		IPAddress:       c.ClientIP(),
		SessionID:       c.GetHeader("X-Session-Id"),
		PricingAt:       pricingAt,
		PayloadHash:     service.HashUsageRequestPayload([]byte(record.TaskID)),
		QuotaPlatform:   service.QuotaPlatform(c.Request.Context(), apiKey),
	}

	// 账号只是用量归因，拿不到不影响扣费：传 nil 也能记。
	account, _ := h.service.GetAccountByID(c.Request.Context(), record.AccountID)

	h.service.DolaBillingRecordUsage(c.Request.Context(), billing, record, account, h.apiKeyService)
}

// DolaVideoContent 处理 GET /v1/videos/{request_id}/content。
//
// dola 产物是上游带签名的 CDN 直链（不校验 cookie），直接 302 跳上游。
// 不在网关中转：视频几十 MB，中转会把带宽和连接数全占住；
// 而签名直链本来就是给持有者直接下载的。
func (h *DolaVideoHandler) DolaVideoContent(c *gin.Context) {
	defer h.recoverPanic(c)

	taskID := strings.TrimSpace(c.Param("request_id"))
	if taskID == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.writeError(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	// content 也是一次「完成观测」：即使客户端没轮询 status、直接下载，
	// 也要在这里扣费，否则会漏计。
	record, err := h.service.GetTask(c.Request.Context(), taskID, subject.UserID)
	if err != nil {
		h.writeServiceError(c, err)
		return
	}
	if record.Status == service.DolaVideoStatusCompleted {
		apiKey, _ := middleware2.GetAPIKeyFromContext(c)
		h.billCompletedTask(c, apiKey, record)
	}

	videoURL, err := h.service.OpenVideoStream(c.Request.Context(), taskID, subject.UserID)
	if err != nil {
		h.writeServiceError(c, err)
		return
	}

	c.Redirect(http.StatusFound, videoURL)
}

// dolaVideoObject 把任务快照转成 OpenAI Videos API 的任务对象。
//
// 字段名刻意与 OpenAI 保持一致：客户端只要认识 OpenAI 的形状，
// 换到 dola 平台就零改动。
func dolaVideoObject(record service.DolaVideoTaskRecord) gin.H {
	obj := gin.H{
		"id":      record.TaskID,
		"object":  "video",
		"model":   record.Model,
		"status":  record.Status,
		"created": record.CreatedAt.Unix(),
	}

	if record.Size != "" {
		obj["size"] = record.Size
	}
	if record.DurationSeconds > 0 {
		obj["seconds"] = record.DurationSeconds
	}
	if record.OutputDuration > 0 {
		obj["duration_seconds"] = record.OutputDuration
	}
	if record.Status == service.DolaVideoStatusCompleted && record.VideoURL != "" {
		obj["url"] = record.VideoURL
	}
	if record.Status == service.DolaVideoStatusFailed && record.LastErrorMessage != "" {
		obj["error"] = gin.H{
			"type":    "server_error",
			"message": record.LastErrorMessage,
		}
	}

	return obj
}

// dolaRatioFromSize 把 OpenAI 的 "1280x720" 形态翻译成 dola 的画幅比例。
//
// 与 image2api 的 videoSizeToInternal + guessRatioWH 逐行对齐：
// 取最接近的标准比例，而不是校验白名单。1280x720 → 16:9、
// 720x1280 → 9:16、1024x1024 → 1:1。
//
// 解析不了（空串 / 非 WxH / 零或负数）就返回空串，
// service 层的 normalizeDolaRatio 会回落到 16:9。
func dolaRatioFromSize(size string) string {
	value := strings.ToLower(strings.TrimSpace(size))
	if value == "" {
		return ""
	}

	var width, height int
	if _, err := fmt.Sscanf(value, "%dx%d", &width, &height); err != nil {
		return ""
	}

	// 比 image2api 多判负数：那边只判 == 0，
	// "-1280x720" 能被 Sscanf 解析成负宽高，算出负比例后被当成合法值透传。
	// 这里直接当不可解析，回落 16:9。
	if width <= 0 || height <= 0 {
		return ""
	}

	return guessDolaRatioWH(width, height)
}

// guessDolaRatioWH 把任意宽高比吸附到最接近的标准比例。
func guessDolaRatioWH(width, height int) string {
	if width == height {
		return "1:1"
	}

	ratio := float64(width) / float64(height)
	candidates := []struct {
		name  string
		value float64
	}{
		{"16:9", 16.0 / 9},
		{"9:16", 9.0 / 16},
		{"4:3", 4.0 / 3},
		{"3:4", 3.0 / 4},
		{"1:1", 1},
	}

	best, bestDiff := service.DolaDefaultRatio, 1e9
	for _, candidate := range candidates {
		diff := ratio - candidate.value
		if diff < 0 {
			diff = -diff
		}

		if diff < bestDiff {
			best, bestDiff = candidate.name, diff
		}
	}

	return best
}

// gcdInt 求最大公约数。
func gcdInt(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}

	return a
}

// writeServiceError 把 service 层错误翻译成 HTTP 响应。
//
// 错误分类不能拍脑袋：额度用尽必须是 429（客户端会退避重试），
// 账号不可用是 503（可重试但要告警），模型不存在是 400（重试无意义）。
func (h *DolaVideoHandler) writeServiceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrDolaModelNotSupported),
		errors.Is(err, service.ErrDolaDurationUnsupported):
		// 参数问题归 400：客户端可以据此改请求重试。
		// 落到 default 会变成 500，客户端会当成服务端故障去退避重试。
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	case errors.Is(err, service.ErrDolaDailyLimit):
		h.writeError(c, http.StatusTooManyRequests, "rate_limit_error", err.Error())
	case errors.Is(err, service.ErrDolaAccountNotReady):
		h.writeError(c, http.StatusServiceUnavailable, "api_error", err.Error())
	case errors.Is(err, service.ErrDolaTaskNotFound):
		h.writeError(c, http.StatusNotFound, "not_found_error", "Video task not found")
	default:
		h.writeError(c, http.StatusInternalServerError, "api_error", err.Error())
	}
}

// writeError 输出 OpenAI 风格错误体。
func (h *DolaVideoHandler) writeError(c *gin.Context, status int, errType string, message string) {
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

// startLog 创建请求日志。
func (h *DolaVideoHandler) startLog(c *gin.Context, operation string, requestID string) *zap.Logger {
	return requestLogger(
		c,
		"handler.dola_video."+operation,
		zap.String("request_id", requestID),
		zap.Time("started_at", time.Now()),
	)
}

// recoverPanic 兜住 handler 内的 panic，避免单次请求打挂整个网关进程。
func (h *DolaVideoHandler) recoverPanic(c *gin.Context) {
	if r := recover(); r != nil {
		h.writeError(c, http.StatusInternalServerError, "api_error", "Internal server error")
	}
}
