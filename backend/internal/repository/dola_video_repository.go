package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/dolavideotask"
	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// errDolaTaskNotFound 复用 service 层的哨兵错误。
//
// 不能在这里 errors.New 一个同名字符串的错误：errors.Is 走的是指针相等，
// 两个内容相同但实例不同的 error 匹配不上，任务不存在会被 handler 判成 500。
// repository 已经 import service，复用它的哨兵是单一真相源。
var errDolaTaskNotFound = service.ErrDolaTaskNotFound

// DolaVideoRepository 基于 ent 实现 dola 视频任务存储。
type DolaVideoRepository struct {
	client *ent.Client
}

// NewDolaVideoRepository 构造 dola 视频任务仓储。
func NewDolaVideoRepository(client *ent.Client) *DolaVideoRepository {
	return &DolaVideoRepository{client: client}
}

// CreateTask 落库一条 queued 任务。
func (r *DolaVideoRepository) CreateTask(ctx context.Context, input service.DolaVideoTaskInput) (service.DolaVideoTaskRecord, error) {
	created, err := r.client.DolaVideoTask.Create().
		SetTaskID(input.TaskID).
		SetUserID(input.UserID).
		SetAccountID(input.AccountID).
		SetModel(input.Model).
		SetUpstreamModel(input.UpstreamModel).
		SetPrompt(input.Prompt).
		SetRatio(input.Ratio).
		SetDurationSeconds(input.DurationSeconds).
		SetStatus(service.DolaVideoStatusQueued).
		// 计费快照：完成观测发生在另一次请求，必须在提交时存下来。
		SetBillingModel(input.BillingModel).
		SetCreatedAtUtcMs(input.CreatedAtUnixMilli).
		SetBillingResolution(input.BillingResolution).
		// 提交成功前先把账号定死：后续轮询必须用同一个账号。
		Save(ctx)
	if err != nil {
		return service.DolaVideoTaskRecord{}, fmt.Errorf("dola: 写入任务失败: %w", err)
	}

	// 可空字段单独补一次：ent 的 Create builder 允许后续 Set 再 Save，
	// 这里统一在同一次 Save 前设置会更啰嗦，故用 Update 补齐。
	if input.APIKeyID != nil {
		created, err = created.Update().SetAPIKeyID(*input.APIKeyID).Save(ctx)
		if err != nil {
			return service.DolaVideoTaskRecord{}, fmt.Errorf("dola: 写入 api_key_id 失败: %w", err)
		}
	}
	if input.GroupID != nil {
		created, err = created.Update().SetGroupID(*input.GroupID).Save(ctx)
		if err != nil {
			return service.DolaVideoTaskRecord{}, fmt.Errorf("dola: 写入 group_id 失败: %w", err)
		}
	}

	return dolaTaskRecord(created), nil
}

// GetTask 按 task_id 读取任务。
func (r *DolaVideoRepository) GetTask(ctx context.Context, taskID string) (service.DolaVideoTaskRecord, error) {
	row, err := r.client.DolaVideoTask.Query().
		Where(dolavideotask.TaskIDEQ(taskID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return service.DolaVideoTaskRecord{}, errDolaTaskNotFound
		}

		return service.DolaVideoTaskRecord{}, fmt.Errorf("dola: 查询任务失败: %w", err)
	}

	return dolaTaskRecord(row), nil
}

// MarkInProgress 记录会话 id 并推进到 in_progress。
func (r *DolaVideoRepository) MarkInProgress(ctx context.Context, taskID string, conversationID string) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetStatus(service.DolaVideoStatusInProgress).SetConversationID(conversationID)
	})
}

// MarkCompleted 记录产物并置为 completed。
func (r *DolaVideoRepository) MarkCompleted(ctx context.Context, taskID string, result *dola.VideoResult, remainingQuota int) error {
	if result == nil {
		return errors.New("dola: MarkCompleted 收到空结果")
	}

	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		u = u.SetStatus(service.DolaVideoStatusCompleted).
			SetVideoURL(result.VideoURL).
			SetCompletedAt(time.Now())

		if result.VID != "" {
			u = u.SetVid(result.VID)
		}
		if result.Width > 0 {
			u = u.SetWidth(result.Width)
		}
		if result.Height > 0 {
			u = u.SetHeight(result.Height)
		}
		if result.Duration > 0 {
			u = u.SetOutputDuration(result.Duration)
		}
		if remainingQuota >= 0 {
			u = u.SetRemainingQuota(remainingQuota)
		}

		return u.SetSize(dolaVideoSize(result.Width, result.Height))
	})
}

// MarkFailed 置为 failed 并保留错误原因。
//
// 错误文本截断到 512 字符：上游错误里可能带整段 SSE 原文，
// 不截断会把行存成几十 KB，列表页直接卡死。
func (r *DolaVideoRepository) MarkFailed(ctx context.Context, taskID string, message string) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetStatus(service.DolaVideoStatusFailed).
			SetLastErrorMessage(truncateDolaMessage(message, 512)).
			SetCompletedAt(time.Now())
	})
}

// ClaimBilling 原子地领取本任务的计费权。
//
// 为什么要「领取」而不是直接置位：视频会在两个端点被观测多次
// （status 轮询到 completed、content 下载），朴素写法会重复扣费。
// 必须在数据库层做 CAS —— 先查 billed 再写会有竞态，两个并发请求
// 都能看到 billed=false 从而都去扣费。
//
// 返回 true 表示本次调用抢到了计费权，调用方应当扣费；false 表示已扣过。
func (r *DolaVideoRepository) ClaimBilling(ctx context.Context, taskID string) (bool, error) {
	affected, err := r.client.DolaVideoTask.Update().
		Where(
			dolavideotask.TaskIDEQ(taskID),
			dolavideotask.BilledEQ(false),
		).
		SetBilled(true).
		SetBilledAt(time.Now()).
		Save(ctx)
	if err != nil {
		return false, fmt.Errorf("dola: 领取计费权失败: %w", err)
	}

	// affected=0 表示已被别的请求领走或任务不存在。
	return affected > 0, nil
}

// ReleaseBilling 回滚计费权。
//
// 扣费失败时必须回滚：否则任务永远处于「已结算」状态，
// 后续重试会被误判为「已扣过」而永远不扣，等于白送。
func (r *DolaVideoRepository) ReleaseBilling(ctx context.Context, taskID string) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetBilled(false).ClearBilledAt()
	})
}

// MarkPolled 记录一次轮询尝试。
// failed=true 时累加失败计数，否则清零（连续失败才算失败）。
func (r *DolaVideoRepository) MarkPolled(ctx context.Context, taskID string, failed bool) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		u = u.SetLastPolledAt(time.Now())

		if failed {
			return u.AddPollFailures(1)
		}

		return u.SetPollFailures(0)
	})
}

// ReassignAccount 把任务改绑到另一个账号。
//
// 必须在失败转移时调用：提交时先按候选池头号落库，但真正建会话的可能是
// 另一个号。不改绑的话，轮询会用错账号的 cookie 去查会话，任务永远卡在
// in_progress。
func (r *DolaVideoRepository) ReassignAccount(ctx context.Context, taskID string, accountID int64) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetAccountID(accountID)
	})
}

// UpdateDolaCheckResult 把探测结果写回 accounts.extra。
//
// 只写 dola_* 键，不碰其它 extra 内容：extra 是共享 JSON，
// 整体覆盖会丢掉渠道配置等其它平台写入的字段。
func (r *DolaVideoRepository) UpdateDolaCheckResult(
	ctx context.Context,
	accountID int64,
	extra map[string]any,
) error {
	if len(extra) == 0 {
		return nil
	}

	row, err := r.client.Account.Get(ctx, accountID)
	if err != nil {
		return fmt.Errorf("dola: 读取账号失败: %w", err)
	}

	merged := make(map[string]any)
	if row.Extra != nil {
		// 先铺原有值，再用新值覆盖。
		for key, value := range row.Extra {
			merged[key] = value
		}
	}
	for key, value := range extra {
		merged[key] = value
	}

	if _, err := row.Update().SetExtra(merged).Save(ctx); err != nil {
		return fmt.Errorf("dola: 写回探测结果失败: %w", err)
	}

	return nil
}

// patch 统一的单行更新封装。
//
// 先 Query 再 UpdateOneID：Update().Where() 在 affected rows = 0 时不报错，
// task_id 写错会静默「成功」。任务流转必须能发现写不进去的情况。
func (r *DolaVideoRepository) patch(
	ctx context.Context,
	taskID string,
	apply func(*ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne,
) error {
	row, err := r.client.DolaVideoTask.Query().
		Where(dolavideotask.TaskIDEQ(taskID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return errDolaTaskNotFound
		}

		return fmt.Errorf("dola: 查询待更新任务失败: %w", err)
	}

	if _, err := apply(row.Update()).Save(ctx); err != nil {
		return fmt.Errorf("dola: 更新任务失败: %w", err)
	}

	return nil
}

// DolaDailyUsageCounts 统计指定账号当日按上游模型分组的提交次数。
//
// 口径：conversation_id 非空即算已消耗。只统计当天创建的任务，
// 跨天任务不回头占用新一天的额度（与上游「每日重置」一致）。
//
// 用 GroupBy + Count 而不是把行全捞回内存：一天的 dola 任务量不大，
// 但没必要把每一行的模型名都搬回进程。
func (r *DolaVideoRepository) DolaDailyUsageCounts(ctx context.Context, accountID int64, day string) (map[string]int, error) {
	start, end := dolaDayRange(day)

	var rows []struct {
		UpstreamModel string `json:"upstream_model"`
		Count         int    `json:"count"`
	}

	err := r.client.DolaVideoTask.Query().
		Where(
			dolavideotask.AccountIDEQ(accountID),
			dolavideotask.CreatedAtGTE(start),
			dolavideotask.CreatedAtLT(end),
			dolavideotask.ConversationIDNotNil(),
		).
		GroupBy(dolavideotask.FieldUpstreamModel).
		Aggregate(ent.Count()).
		Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("dola: 统计每日额度失败: %w", err)
	}

	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.UpstreamModel] = row.Count
	}

	return counts, nil
}

// RecordDolaDailyUsage 不写独立计数表，而是把已建会话的任务行作为额度凭据。
//
// 单独维护一张计数表会与任务表双写不一致（任务回滚但计数没回滚）。
// 直接从任务表统计天然一致，代价是每次筛选多一次索引扫描 ——
// dola 的任务量级（每天几十条）完全承受得起。
func (r *DolaVideoRepository) RecordDolaDailyUsage(_ context.Context, _ int64, _ string, _ string) error {
	// 任务行本身就是凭据，MarkInProgress 写入 conversation_id 时已计入。
	return nil
}

// dolaTaskRecord 把 ent 实体映射为 service 层快照。
func dolaTaskRecord(row *ent.DolaVideoTask) service.DolaVideoTaskRecord {
	record := service.DolaVideoTaskRecord{
		TaskID:             row.TaskID,
		UserID:             row.UserID,
		AccountID:          row.AccountID,
		Model:              row.Model,
		UpstreamModel:      row.UpstreamModel,
		Status:             row.Status,
		Width:              row.Width,
		Height:             row.Height,
		Size:               row.Size,
		DurationSeconds:    row.DurationSeconds,
		OutputDuration:     row.OutputDuration,
		RemainingQuota:     row.RemainingQuota,
		Billed:             row.Billed,
		BillingModel:       row.BillingModel,
		CreatedAtUnixMilli: row.CreatedAtUtcMs,
		BillingResolution:  row.BillingResolution,
		PollFailures:       row.PollFailures,
		LastPolledAt:       row.LastPolledAt,
		CreatedAt:          row.CreatedAt,
		CompletedAt:        row.CompletedAt,
	}

	if row.ConversationID != nil {
		record.ConversationID = *row.ConversationID
	}
	if row.Vid != nil {
		record.Vid = *row.Vid
	}
	if row.VideoURL != nil {
		record.VideoURL = *row.VideoURL
	}
	if row.LastErrorMessage != nil {
		record.LastErrorMessage = *row.LastErrorMessage
	}

	return record
}

// dolaVideoSize 把宽高归一成 "WxH" 标签。
// 宽或高为 0 时返回空串：宁可不展示，也不要给客户端一个假的 "0x0"。
func dolaVideoSize(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}

	return fmt.Sprintf("%dx%d", width, height)
}

// dolaDayRange 把 UTC 日期串展开成 [start, end) 区间。
func dolaDayRange(day string) (time.Time, time.Time) {
	start, err := time.ParseInLocation("2006-01-02", day, time.UTC)
	if err != nil {
		// 解析失败时回退到「不限起点」，宁可统计偏大也不能返回空。
		return time.Time{}, time.Now().Add(24 * time.Hour)
	}

	return start, start.Add(24 * time.Hour)
}

// truncateDolaMessage 截断错误文本。
func truncateDolaMessage(msg string, limit int) string {
	msg = strings.TrimSpace(msg)
	runes := []rune(msg)
	if len(runes) <= limit {
		return msg
	}

	return string(runes[:limit]) + "…"
}
