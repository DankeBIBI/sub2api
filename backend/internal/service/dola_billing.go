package service

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// DolaBillingContext 是 dola 视频计费所需的请求侧上下文。
//
// 纯数据、不依赖 gin：采集动作在 handler 层完成（middleware 包 import 了
// service，反向引用会形成导入循环）。
type DolaBillingContext struct {
	APIKey       *APIKey
	Subscription *UserSubscription
	// InboundEndpoint 是客户端实际请求的路径。
	InboundEndpoint string
	// UserAgent / IPAddress 用于用量行展示与风控。
	UserAgent string
	IPAddress string
	// SessionID 关联同一会话的多次调用。
	SessionID string
	// PricingAt 是提交时刻，作为定价锚点。
	PricingAt time.Time
	// PayloadHash 用于去重键，绑定请求语义。
	PayloadHash string
	// QuotaPlatform 是 user×platform 配额计量平台。
	QuotaPlatform string
}

// dolaVideoBillingResult 从任务记录构造计费用的 ForwardResult。
//
// VideoCount=1 / ImageCount=0：纯视频，避免落到图片计价分支。
// BillingModel 取创建时的快照：上游返回的模型名可能是内部命名，拿它定价
// 找不到渠道价格。
func dolaVideoBillingResult(record DolaVideoTaskRecord) *OpenAIForwardResult {
	billingModel := record.BillingModel
	if billingModel == "" {
		billingModel = record.Model
	}

	model := record.Model
	if model == "" {
		model = billingModel
	}

	resolution := record.BillingResolution
	// 完成观测拿到的实际尺寸比创建时的请求更可信，优先用它。
	if record.Width > 0 && record.Height > 0 {
		if actual := dolaResolutionFromSize(record.Width, record.Height); actual != "" {
			resolution = actual
		}
	}

	duration := record.DurationSeconds
	if record.OutputDuration > 0 {
		duration = int(record.OutputDuration)
	}

	return &OpenAIForwardResult{
		RequestID:            StableGrokVideoBillingRequestID(record.TaskID),
		ResponseID:           record.TaskID,
		Model:                model,
		BillingModel:         billingModel,
		UpstreamModel:        record.UpstreamModel,
		UpstreamEndpoint:     dolaUpstreamEndpoint,
		VideoCount:           1,
		ImageCount:           0,
		VideoResolution:      NormalizeVideoBillingResolutionOrDefault(resolution),
		VideoDurationSeconds: NormalizeVideoBillingDurationSecondsOrDefault(duration),
		Duration:             time.Since(record.CreatedAt),
	}
}

// dolaUpstreamEndpoint 是 dola 的上游端点标识。
// 写进用量行，便于后台按上游端点聚合统计。
const dolaUpstreamEndpoint = "dola/chat/completion"

// dolaResolutionFromSize 把像素尺寸映射到计费分辨率标签。
//
// 只认 720p 这类标准档：dola 出片尺寸固定，映射不出来时返回空串，
// 由 NormalizeVideoBillingResolutionOrDefault 兜底，绝不臆造一个档位。
func dolaResolutionFromSize(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}

	// 取短边作为档位判断依据（横竖屏同一档）。
	short := width
	if height < short {
		short = height
	}

	switch {
	case short >= 1000:
		return VideoBillingResolution1080P
	case short >= 700:
		return VideoBillingResolution720P
	case short >= 460:
		return VideoBillingResolution480P
	default:
		return ""
	}
}

// dolaResolutionFromRawSize 把原始 size 字符串（如 "1280x720"）解析为计费档位。
//
// 解析失败返回空串（后续走默认值），不报错：客户传了个非标准 size
// 不应该让整个计费流程失败，那只会造成「出了片但没计费」。
func dolaResolutionFromRawSize(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return ""
	}

	parts := strings.SplitN(value, "x", 2)
	if len(parts) != 2 {
		return ""
	}

	width, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil {
		return ""
	}

	return dolaResolutionFromSize(width, height)
}

// DolaBillingRecordUsage 在「完成观测」时对本任务做一次性计费。
//
// 调用时机：status 首次观测到 completed，或 content 下载命中已完成任务。
// 幂等由数据库层的 ClaimBilling 保证（CAS），因此重复调用安全。
//
// 失败不回传给调用方：计费是旁路，写入失败不应该让客户端拿不到视频。
// 但会打 Error 日志，便于告警。
func (s *DolaVideoService) DolaBillingRecordUsage(
	ctx context.Context,
	billing *DolaBillingContext,
	record DolaVideoTaskRecord,
	account *Account,
	apiKeyService *APIKeyService,
) {
	if s == nil || s.gateway == nil || billing == nil || record.TaskID == "" {
		return
	}

	// 没有可定价的模型就不领取：claim 是唯一一次扣费机会，
	// 烧在无法定价的请求上等于永久漏扣。
	billingModel := record.BillingModel
	if billingModel == "" {
		billingModel = record.Model
	}
	if billingModel == "" {
		slog.Error("dola: 视频计费跳过——缺少可定价模型", "task_id", record.TaskID)

		return
	}

	claimed, err := s.store.ClaimBilling(ctx, record.TaskID)
	if err != nil {
		slog.Error("dola: 领取视频计费权失败", "task_id", record.TaskID, "err", err)

		return
	}

	if !claimed {
		// 已扣过（可能是上一次 status 观测扣的，或并发请求抢到了）。
		return
	}

	result := dolaVideoBillingResult(record)

	recordUsage := func(runCtx context.Context) {
		err := s.gateway.RecordUsage(runCtx, &OpenAIRecordUsageInput{
			Result:             result,
			APIKey:             billing.APIKey,
			User:               billing.APIKey.User,
			Account:            account,
			Subscription:       billing.Subscription,
			InboundEndpoint:    billing.InboundEndpoint,
			UpstreamEndpoint:   dolaUpstreamEndpoint,
			UserAgent:          billing.UserAgent,
			IPAddress:          billing.IPAddress,
			SessionID:          billing.SessionID,
			RequestPayloadHash: billing.PayloadHash,
			APIKeyService:      apiKeyService,
			QuotaPlatform:      billing.QuotaPlatform,
			PricingAt:          billing.PricingAt,
		})
		if err != nil {
			// 回滚 claim：不回滚的话任务永远停在「已结算」，
			// 后续重试会被当成「已扣过」而永远不扣，等于白送。
			if releaseErr := s.store.ReleaseBilling(runCtx, record.TaskID); releaseErr != nil {
				slog.Error("dola: 回滚视频计费权失败",
					"task_id", record.TaskID, "err", releaseErr)
			}
			slog.Error("dola: 视频计费写入失败", "task_id", record.TaskID, "err", err)

			return
		}

		slog.Info("dola: 视频计费完成",
			"task_id", record.TaskID,
			"model", result.BillingModel,
			"resolution", result.VideoResolution,
			"duration", result.VideoDurationSeconds)
	}

	// 复用 gateway 的异步用量任务池：计费不应该拖住视频响应。
	// 与 OpenAI 视频路径的 submitOpenAIUsageRecordTask 保持同样的行为。
	s.submitUsageTask(ctx, recordUsage)
}

// submitUsageTask 把计费动作放进后台任务执行。
//
// 用 goroutine 而不是同步执行有两个原因：
//  1. 客户端等的是视频，不是账单；同步执行会让 status 响应变慢数百毫秒
//  2. 扣费内部可能有重试/加锁，同步会把这些延迟暴露给客户端
//
// 传 detached context：原请求 ctx 在 handler 返回后即被取消，
// 拿它跑后台扣费会中途失败。
func (s *DolaVideoService) submitUsageTask(ctx context.Context, task func(context.Context)) {
	base := context.WithoutCancel(ctx)

	go func() {
		defer func() {
			// 兜住 panic：后台 goroutine 里的 panic 会直接打挂整个进程。
			if r := recover(); r != nil {
				slog.Error("dola: 视频计费后台任务 panic", "panic", r)
			}
		}()

		task(base)
	}()
}
