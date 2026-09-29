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

// dolaErrTaskNotFound 与 service 层的 ErrDolaTaskNotFound 对齐。
// repository 不得 import service 的错误常量以外的包造成环，这里用哨兵错误
// 由 service 层通过 errors.Is 判定，避免 handler 区分「不存在」与「查库失败」。
var errDolaTaskNotFound = errors.New("dola: 视频任务不存在")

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

// TaskGroupID 返回任务提交时的分组（nil = 平台级账号池）。
func (r *DolaVideoRepository) TaskGroupID(ctx context.Context, taskID string) (*int64, error) {
	row, err := r.client.DolaVideoTask.Query().
		Where(dolavideotask.TaskIDEQ(taskID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, errDolaTaskNotFound
		}

		return nil, fmt.Errorf("dola: 查询任务分组失败: %w", err)
	}

	return row.GroupID, nil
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

// MarkBilled 标记已结算。
func (r *DolaVideoRepository) MarkBilled(ctx context.Context, taskID string) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetBilled(true).SetBilledAt(time.Now())
	})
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
func (r *DolaVideoRepository) DolaDailyUsageCounts(ctx context.Context, accountID int64, day string) (map[string]int, error) {
	start, end := dolaDayRange(day)

	rows, err := r.client.DolaVideoTask.Query().
		Where(
			dolavideotask.AccountIDEQ(accountID),
			dolavideotask.CreatedAtGTE(start),
			dolavideotask.CreatedAtLT(end),
			dolavideotask.ConversationIDNotNil(),
		).
		Select(dolavideotask.FieldUpstreamModel).
		Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("dola: 统计每日额度失败: %w", err)
	}

	counts := make(map[string]int, len(rows))
	for _, model := range rows {
		counts[model]++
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
		TaskID:          row.TaskID,
		UserID:          row.UserID,
		AccountID:       row.AccountID,
		Model:           row.Model,
		UpstreamModel:   row.UpstreamModel,
		Status:          row.Status,
		Width:           row.Width,
		Height:          row.Height,
		Size:            row.Size,
		DurationSeconds: row.DurationSeconds,
		OutputDuration:  row.OutputDuration,
		RemainingQuota:  row.RemainingQuota,
		Billed:          row.Billed,
		CreatedAt:       row.CreatedAt,
		CompletedAt:     row.CompletedAt,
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
