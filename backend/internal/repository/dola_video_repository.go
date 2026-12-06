package repository

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/apikey"
	"github.com/Wei-Shaw/sub2api/ent/dolavideotask"
	"github.com/Wei-Shaw/sub2api/ent/predicate"
	"github.com/Wei-Shaw/sub2api/ent/usagelog"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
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

// CountUserInflightTasks 统计该用户「已提交但尚未结算」的任务数。
//
// 「在飞」= 状态为 queued / in_progress，或已完成但还没计费。
// 三者都算，理由是它们都对应一笔**还没从用户账上扣走**的钱：
//   - queued / in_progress：正在生成，2-3 分钟后才会扣费
//   - completed & !billed：已出片但没人来扣（客户端没轮询、或补扣还没跑到）
//
// 只统计未删除的任务：user_deleted_at 是用户侧软删除，不影响账务。
func (r *DolaVideoRepository) CountUserInflightTasks(ctx context.Context, userID int64) (int, error) {
	if userID <= 0 {
		return 0, nil
	}

	count, err := r.client.DolaVideoTask.Query().
		Where(
			dolavideotask.UserIDEQ(userID),
			dolavideotask.UserDeletedAtIsNil(),
			dolavideotask.Or(
				dolavideotask.StatusIn(
					service.DolaVideoStatusQueued,
					service.DolaVideoStatusInProgress,
				),
				// 已完成但未计费：出片了却还没收钱，仍然是敞口。
				dolavideotask.And(
					dolavideotask.StatusEQ(service.DolaVideoStatusCompleted),
					dolavideotask.BilledEQ(false),
				),
			),
		).
		Count(ctx)
	if err != nil {
		return 0, fmt.Errorf("dola: 统计在飞任务失败: %w", err)
	}

	return count, nil
}

// ListUnbilledCompletedTasks 返回「已完成但尚未计费」且出片已超过 completedBefore 的任务。
//
// 供 dola 计费补扣清扫器使用（见 service/dola_billing_sweeper.go）。
//
// 三条过滤缺一不可：
//   - status=completed：清扫器绝不能碰失败任务或还在生成中的任务。
//     失败任务本来就不该扣费；生成中的任务扣了就是凭空收钱。
//   - billed=false：只捡漏网的。已计费的任务由 ClaimBilling 的 CAS 保护，
//     这里再过滤一次是为了让绝大多数轮次直接扫到 0 行。
//   - completed_at <= completedBefore：留出冷却期，让刚出片的任务优先走
//     HTTP 路径（那条路径带完整请求上下文，清扫器拿不到）。
//
// 必须 LIMIT：这是常驻循环，全表扫会在积压时把数据库拖垮。
func (r *DolaVideoRepository) ListUnbilledCompletedTasks(
	ctx context.Context,
	limit int,
	completedBefore time.Time,
) ([]service.DolaVideoTaskRecord, error) {
	if limit <= 0 {
		limit = 50
	}

	rows, err := r.client.DolaVideoTask.Query().
		Where(
			dolavideotask.StatusEQ(service.DolaVideoStatusCompleted),
			dolavideotask.BilledEQ(false),
			dolavideotask.CompletedAtNotNil(),
			dolavideotask.CompletedAtLTE(completedBefore),
		).
		// 最早完成的先补：积压时补费顺序与真实出片顺序一致，
		// 且 LIMIT 截断时截掉的是最新那批，而不是随机一批。
		Order(ent.Asc(dolavideotask.FieldCompletedAt)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("dola: 查询未计费任务失败: %w", err)
	}

	records := make([]service.DolaVideoTaskRecord, 0, len(rows))
	for _, row := range rows {
		records = append(records, dolaTaskRecord(row))
	}

	return records, nil
}

// ListTasks 按过滤条件分页查询 dola 视频任务。
//
// 排序：默认按 created_at DESC，与后台其它列表（「最新在前」）保持一致。
// 稳定性的补充：created_at 在同一秒内的多笔提交可能相等，追加 id DESC
// 作为次级排序键，否则翻页时同一秒的记录会在两页之间来回跳。
func (r *DolaVideoRepository) ListTasks(
	ctx context.Context,
	filter service.DolaTaskListFilter,
) ([]service.DolaVideoTaskRecord, int64, error) {
	predicates := make([]predicate.DolaVideoTask, 0, 12)

	if v := strings.TrimSpace(filter.Status); v != "" {
		predicates = append(predicates, dolavideotask.StatusEQ(v))
	}
	if filter.UserID > 0 {
		predicates = append(predicates, dolavideotask.UserIDEQ(filter.UserID))
	}
	if filter.AccountID > 0 {
		predicates = append(predicates, dolavideotask.AccountIDEQ(filter.AccountID))
	}
	if filter.APIKeyID > 0 {
		predicates = append(predicates, dolavideotask.APIKeyIDEQ(filter.APIKeyID))
	}
	if filter.GroupID > 0 {
		predicates = append(predicates, dolavideotask.GroupIDEQ(filter.GroupID))
	}
	if v := strings.TrimSpace(filter.Model); v != "" {
		predicates = append(predicates, dolavideotask.ModelEQ(v))
	}
	if filter.Billed != nil {
		predicates = append(predicates, dolavideotask.BilledEQ(*filter.Billed))
	}
	if filter.Reversed != nil {
		predicates = append(predicates, dolavideotask.ReversedEQ(*filter.Reversed))
	}
	if filter.StartTime != nil {
		predicates = append(predicates, dolavideotask.CreatedAtGTE(*filter.StartTime))
	}
	// 左闭右开：EndTime 取「次日零点」时，正好覆盖当天全部时刻。
	if filter.EndTime != nil {
		predicates = append(predicates, dolavideotask.CreatedAtLT(*filter.EndTime))
	}
	if len(filter.TaskIDs) > 0 {
		predicates = append(predicates, dolavideotask.TaskIDIn(filter.TaskIDs...))
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		// 用 ent 的 ContainsFold 而不是自己拼 LIKE，两个原因：
		//  1. 注入安全：ent 走参数化占位符，用户输入永远进不了 SQL 文本；
		//     且 % / _ / \ 会被自动加反斜杠（Postgres LIKE 默认转义符是 \），
		//     管理员搜 "100%" 不会变成「匹配任意字符串」。
		//  2. NULL 列天然被排除：conversation_id / vid 为 NULL 时
		//     `NULL ILIKE 'x'` 求值为 NULL 而非 true，那一行就不匹配 ——
		//     这正是我们要的语义（没有 vid 的任务不可能被 vid 搜出来）。
		predicates = append(predicates, dolavideotask.Or(
			dolavideotask.TaskIDContainsFold(q),
			dolavideotask.PromptContainsFold(q),
			dolavideotask.ConversationIDContainsFold(q),
			dolavideotask.VidContainsFold(q),
		))
	}

	query := r.client.DolaVideoTask.Query()
	if len(predicates) > 0 {
		query = query.Where(predicates...)
	}

	total, err := query.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("dola: 统计任务数失败: %w", err)
	}

	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}

	rows, err := query.
		Order(ent.Desc(dolavideotask.FieldCreatedAt), ent.Desc(dolavideotask.FieldID)).
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("dola: 查询任务失败: %w", err)
	}

	records := make([]service.DolaVideoTaskRecord, 0, len(rows))
	for _, row := range rows {
		records = append(records, dolaTaskRecord(row))
	}

	return records, int64(total), nil
}

// LoadBillingPrincipal 读出计费所需的主体（API Key + 订阅）。
//
// 补扣清扫器没有 HTTP 请求上下文，必须自己把 APIKey 查回来。
// 查它不是为了「知道用了哪个 key」，而是因为 gateway.RecordUsage 在
// APIKey / User / Account 任一为 nil 时会**跳过整个扣费命令**
// （见 buildUsageBillingCommand），只写一条用量行 —— 那等于
// 「记了账但没收钱」，比不记更糟。
//
// Group 必须一起加载：定价要读 group 的视频价格表与倍率。
func (r *DolaVideoRepository) LoadBillingPrincipal(
	ctx context.Context,
	apiKeyID int64,
	userID int64,
	groupID *int64,
) (*service.APIKey, *service.UserSubscription, error) {
	if apiKeyID <= 0 {
		return nil, nil, service.ErrAPIKeyNotFound
	}

	row, err := r.client.APIKey.Query().
		Where(apikey.IDEQ(apiKeyID), apikey.DeletedAtIsNil()).
		WithUser().
		WithGroup().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil, service.ErrAPIKeyNotFound
		}

		return nil, nil, fmt.Errorf("dola: 读取计费主体失败: %w", err)
	}

	principal := apiKeyEntityToService(row)
	// 归属校验：任务行里的 user_id 必须与 key 的实际归属一致。
	// 不一致说明数据被串了，宁可拒绝扣费也不要扣错人的钱。
	if userID > 0 && principal.UserID != userID {
		return nil, nil, service.ErrAPIKeyNotFound
	}

	var subscription *service.UserSubscription
	if groupID != nil && *groupID > 0 {
		// 订阅查不到不是错误：余额计费模式下本来就没有订阅，
		// 强行报错会让所有余额用户都补扣失败。
		sub, subErr := r.activeSubscription(ctx, principal.UserID, *groupID)
		if subErr != nil {
			slog.Warn("dola: 读取订阅失败，按余额计费补扣", "user_id", principal.UserID, "err", subErr)
		} else {
			subscription = sub
		}
	}

	return principal, subscription, nil
}

// activeSubscription 读取用户在指定分组下的生效订阅。
func (r *DolaVideoRepository) activeSubscription(
	ctx context.Context,
	userID int64,
	groupID int64,
) (*service.UserSubscription, error) {
	row, err := r.client.UserSubscription.Query().
		Where(
			usersubscription.UserIDEQ(userID),
			usersubscription.GroupIDEQ(groupID),
			usersubscription.StatusEQ(service.SubscriptionStatusActive),
			usersubscription.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return nil, err
	}

	return userSubscriptionEntityToServicePreserveStatus(row), nil
}

// ClaimReversal 原子地领取本任务的冲正权。
//
// 与 ClaimBilling 同构：先查后写有竞态，两个并发管理员请求都会看到
// reversed=false 从而各冲正一次（= 退两次钱）。必须在数据库层 CAS。
//
// 前置条件是 billed=true：没扣过钱的任务没有可冲正的金额。
// 返回 true 表示本次调用抢到了冲正权；false 表示已冲正过或根本没计费。
func (r *DolaVideoRepository) ClaimReversal(ctx context.Context, taskID string) (bool, error) {
	affected, err := r.client.DolaVideoTask.Update().
		Where(
			dolavideotask.TaskIDEQ(taskID),
			dolavideotask.BilledEQ(true),
			dolavideotask.ReversedEQ(false),
		).
		SetReversed(true).
		SetReversedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return false, fmt.Errorf("dola: 领取冲正权失败: %w", err)
	}

	return affected > 0, nil
}

// ReleaseReversal 回滚冲正权。
//
// 退款或补偿流水写入失败时必须回滚，否则任务会永久停在「已冲正」状态，
// 钱没退但标记已置，管理员再也重试不了 —— 比报错更难恢复。
func (r *DolaVideoRepository) ReleaseReversal(ctx context.Context, taskID string) error {
	return r.patch(ctx, taskID, func(u *ent.DolaVideoTaskUpdateOne) *ent.DolaVideoTaskUpdateOne {
		return u.SetReversed(false).ClearReversedAt()
	})
}

// FindBilledUsageLog 找出本任务已写入的原计费用量行。
//
// 冲正需要知道「当初实际扣了多少钱」。这个金额只能从原用量行读
// （actual_cost 已经含分组倍率、订阅/余额口径），不能重新算一遍定价 ——
// 重新算会与历史行产生分叉，且定价可能已经改过。
//
// request_id 由 dolaVideoBillingResult 固定为 StableGrokVideoBillingRequestID(taskID)，
// 它同时是 usage_logs 的去重键，所以这里是精确定位，不会误伤其它行。
//
// 只取冲正必需的列：usage_logs 有 60+ 列且本仓库读它走裸 SQL 扫描
// （见 scanUsageLog），这里用 ent 的字段选择直取，避免把整行搬进内存。
func (r *DolaVideoRepository) FindBilledUsageLog(
	ctx context.Context,
	taskID string,
) (*service.DolaBilledUsage, error) {
	requestID := service.StableGrokVideoBillingRequestID(taskID)
	if requestID == "" {
		return nil, service.ErrDolaTaskNotFound
	}

	row, err := r.client.UsageLog.Query().
		Where(
			usagelog.RequestIDEQ(requestID),
			usagelog.ActualCostGT(0),
		).
		Order(ent.Desc(usagelog.FieldCreatedAt)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, service.ErrDolaUsageLogNotFound
		}

		return nil, fmt.Errorf("dola: 读取原计费用量行失败: %w", err)
	}

	billed := &service.DolaBilledUsage{
		RequestID:   requestID,
		UserID:      row.UserID,
		APIKeyID:    row.APIKeyID,
		AccountID:   row.AccountID,
		Model:       row.Model,
		ActualCost:  row.ActualCost,
		TotalCost:   row.TotalCost,
		BillingType: row.BillingType,
		VideoCount:  row.VideoCount,
	}
	if row.BillingMode != nil {
		billed.BillingMode = *row.BillingMode
	}

	return billed, nil
}

// ApplyDolaReversal 落一次冲正：退余额 + 写一条负成本补偿用量行。
//
// 单事务：余额退回与补偿流水必须同生共死。只退钱不写流水 = 账实不符；
// 只写流水不退款 = 用户被白扣。两者都不允许出现。
//
// 关于「用负成本补偿行」而不是「更新或删除原行」的取舍：
//   - usage_logs 在本仓库是**只追加**的账务事实表（ent/schema/usage_log.go 明确写了
//     「不支持更新和删除」），下游统计（仪表盘、账单导出、分账对账）全都按
//     SUM(total_cost) 聚合。改原行会同时改掉历史账单，且无法与「谁在什么时候
//     改的」对账。
//   - 追加一行负成本补偿后，SUM 自动抵消，无需改动任何一处统计 SQL；
//     同时原行仍在，审计链完整：能看到「扣了多少」和「为什么退」。
//   - 补偿行带独立的 request_id（后缀 :reversal），既能借 usage_logs 的
//     (request_id, api_key_id) 唯一约束挡住重复补偿，又能让后台按 request_id
//     把两行配对。
//
// amount 是「实际退回的金额」，由调用方从原用量行的 actual_cost 取到。
// 允许为 0：那时只写补偿流水（订阅计费场景余额本就没扣），不产生余额变动。
func (r *DolaVideoRepository) ApplyDolaReversal(
	ctx context.Context,
	input service.DolaReversalInput,
) (*service.DolaReversalResult, error) {
	if input.UserID <= 0 || input.APIKeyID <= 0 || input.AccountID <= 0 {
		return nil, errors.New("dola: 冲正缺少计费主体")
	}
	if input.OriginalRequestID == "" {
		return nil, errors.New("dola: 冲正缺少原用量行 request_id")
	}
	if input.Amount < 0 {
		// 负退款 = 反向再扣一次，是把冲正当成扣费入口用了。
		return nil, errors.New("dola: 冲正金额不能为负")
	}

	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("dola: 开启冲正事务失败: %w", err)
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	result := &service.DolaReversalResult{RefundedAmount: input.Amount}

	// 1. 退余额。余额可能已被用户花掉（透支为负），所以这里必须用
	//    「加回去」而不是「设回原值」：设回原值会把用户这段时间的其它消费抹掉。
	//    ent 的 AddBalance 编译成 balance = balance + $1，是原子的。
	if input.Amount > 0 {
		user, err := tx.User.Query().
			Where(user.IDEQ(input.UserID), user.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, service.ErrUserNotFound
			}

			return nil, fmt.Errorf("dola: 读取用户失败: %w", err)
		}

		updated, err := user.Update().AddBalance(input.Amount).Save(ctx)
		if err != nil {
			return nil, fmt.Errorf("dola: 退回余额失败: %w", err)
		}
		result.NewBalance = updated.Balance
	}

	// 2. 写补偿用量行（负成本）。
	//
	// video_count 复用原行：这行确实是对一条视频计费的冲正，若置 0，
	// 后台按 video_count 汇总的「视频条数」会与真实生成量不符。
	// token 计数全部置 0：dola 视频按秒/按次计费，没有 token 概念，
	// 复制 token 数会让 token 统计凭空翻倍。
	reversalRequestID := service.StableDolaVideoReversalRequestID(input.OriginalRequestID)

	compensating, err := tx.UsageLog.Create().
		SetUserID(input.UserID).
		SetAPIKeyID(input.APIKeyID).
		SetAccountID(input.AccountID).
		SetRequestID(reversalRequestID).
		SetModel(input.Model).
		SetTotalCost(-input.Amount).
		SetActualCost(-input.Amount).
		SetRateMultiplier(1).
		SetBillingType(input.BillingType).
		SetBillingTier(service.DolaReversalBillingTier).
		SetBillingMode(input.BillingMode).
		SetModelMappingChain(service.DolaReversalUsageNote).
		SetVideoCount(input.VideoCount).
		SetCreatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("dola: 写入冲正补偿流水失败: %w", err)
	}
	result.CompensationLogID = compensating.ID

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("dola: 提交冲正事务失败: %w", err)
	}
	tx = nil

	return result, nil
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
// 返回的是**原始条数**，不是点数 —— dola 的额度是跨模型共享的点池，
// 条数 × 点数成本的换算在 service 层（dolaDailyPointsUsed）完成，
// 仓储不掺和定价/成本口径，这样换成本表不用动 SQL。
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
		Prompt:             row.Prompt,
		Ratio:              row.Ratio,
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
		Reversed:           row.Reversed,
		APIKeyID:           row.APIKeyID,
		GroupID:            row.GroupID,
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
