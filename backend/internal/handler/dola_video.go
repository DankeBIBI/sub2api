package handler

import (
	"errors"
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

	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, maxOK := extractMaxBytesError(err); maxOK {
			h.writeError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "Failed to read request body")

		return
	}
	if len(body) == 0 {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if model == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	prompt := gjson.GetBytes(body, "prompt").String()
	if strings.TrimSpace(prompt) == "" {
		h.writeError(c, http.StatusBadRequest, "invalid_request_error", "prompt is required")
		return
	}

	// 时长可能以 number 或 string 两种形态出现（OpenAI SDK 用 number，
	// 部分客户端表单化后是 string），两者都要能解析。
	duration := gjson.GetBytes(body, "seconds").Int()
	if duration == 0 {
		duration = gjson.GetBytes(body, "duration").Int()
	}

	// 画幅：显式给了却解析不出来时必须报错，不能静默回落。
	// 静默回落会让用户传 size=1024x768 却拿到 16:9 的成片，且无任何提示。
	rawSize := strings.TrimSpace(gjson.GetBytes(body, "size").String())
	ratio := ""
	if rawSize != "" {
		ratio = dolaRatioFromSize(rawSize)
		if !service.IsDolaRatio(ratio) {
			h.writeError(c, http.StatusBadRequest, "invalid_request_error",
				"Unsupported size: "+rawSize+" (allowed: 16:9, 9:16, 1:1)")

			return
		}
	}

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
// 解析不了就返回空串：normalizeDolaRatio 会回落 16:9。这里若自己猜一个比例，
// 客户端传 "720x720" 之类非标准值时会被翻译成错误的画幅。
func dolaRatioFromSize(size string) string {
	value := strings.ToLower(strings.TrimSpace(size))
	if value == "" {
		return ""
	}

	parts := strings.SplitN(value, "x", 2)
	if len(parts) != 2 {
		return ""
	}

	width, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || width <= 0 || height <= 0 {
		return ""
	}

	// 用最大公约数约分，避免浮点比较在 1920:1080 这类非整倍数上抖动。
	divisor := gcdInt(width, height)
	if divisor == 0 {
		return ""
	}

	return strconv.Itoa(width/divisor) + ":" + strconv.Itoa(height/divisor)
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
	case errors.Is(err, service.ErrDolaModelNotSupported):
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
