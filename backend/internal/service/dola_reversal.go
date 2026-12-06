package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// dolaReversalStore 是计费冲正所需的最小存储面。
//
// 刻意**不**并进 DolaVideoStore：并进去会让所有实现方（包括与冲正毫无
// 关系的单测 fake）都被迫实现退款方法，而冲正只是众多可选能力之一。
// 这里沿用本仓库既有的 dolaDailyQuotaCounter 约定：窄接口 + 运行时断言，
// 存储层不支持时该能力整体降级为「不可用」，而不是让整个 dola 挂掉。
type dolaReversalStore interface {
	// ClaimReversal 原子领取冲正权；true = 本次应当退款。
	// 仅当任务已计费且未冲正时才会返回 true。
	ClaimReversal(ctx context.Context, taskID string) (bool, error)
	// ReleaseReversal 回滚冲正权（退款失败时调用）。
	ReleaseReversal(ctx context.Context, taskID string) error
	// FindBilledUsageLog 读出原计费用量行，用于确定冲正金额。
	FindBilledUsageLog(ctx context.Context, taskID string) (*DolaBilledUsage, error)
	// ApplyDolaReversal 落一次冲正（退余额 + 写负成本补偿行），单事务。
	ApplyDolaReversal(ctx context.Context, input DolaReversalInput) (*DolaReversalResult, error)
}

// dolaInFlightCounter 是「在飞任务数」统计的最小存储面。
//
// 单独成接口的理由同 dolaReversalStore：它服务于透支闸门，
// 与任务读写主链路无关，不该污染核心接口。
type dolaInFlightCounter interface {
	// CountUserInflightTasks 统计该用户「已提交但尚未结算」的任务数。
	// 状态为 queued / in_progress，或已完成但未计费。
	CountUserInflightTasks(ctx context.Context, userID int64) (int, error)
}

// dolaBillingPrincipalLoader 是补扣所需的计费主体读取能力。
type dolaBillingPrincipalLoader interface {
	// LoadBillingPrincipal 读出 APIKey（含 User/Group）与生效订阅。
	LoadBillingPrincipal(ctx context.Context, apiKeyID int64, userID int64, groupID *int64) (*APIKey, *UserSubscription, error)
}

// dolaMaxInflightTasksPerUser 是单用户「已提交但尚未结算」的任务数上限。
//
// 为什么用并发闸门而不是冻结余额（frozen_balance hold/capture/release）：
// 本仓库在批量图片计费上已经有完整的冻结余额机制
// （internal/repository/usage_billing_repo.go 的 Reserve/Capture/Release），
// 照搬它是最「正统」的做法，但在这里是错的：
//
//  1. 资金语义变更过大。冻结余额要同时改 users 表的冻结字段、扣费入口的
//     资格判定、以及「任务失败时释放冻结」这条新的回滚路径。dola 是异步任务，
//     出片要 2-3 分钟且可能永远不出片（上游挂起），冻结额会在用户账上
//     长时间挂着一笔「可能要花但还没花」的钱，用户会看到余额莫名变少。
//     这类资金语义的改动不该塞进一个「让钱别丢」的修复里。
//  2. 冻结额度取多少本身无解。按秒计费 + 模型 + 时长组合起来价格差异很大，
//     估高了拦掉本该放行的请求，估低了照样会透支。真正的预留系统需要
//     「先算价再冻结」，而 dola 的价格在完成任务前是拿不到最终值的。
//  3. 闸门能以极小的改动把敞口**变成有界的**：overdraft 之所以危险，
//     是因为「同时在飞的任务数」无上限 —— 一个余额 10 美元的用户可以同时
//     提交 50 个任务，2-3 分钟后全部完成，扣费时余额早已被别的请求花光，
//     于是 50 次透支。限成 3 个，敞口就最多是 3 个任务的钱。
//
// 残留风险（明确记录，不要误以为已经根治）：
//   - 闸门按 user_id 而非按 api_key_id。两个用户共用一个 Key 提交时，
//     各自都有独立额度，总量仍可能超出单 Key 的承受能力。
//   - 查询与提交之间存在竞态窗口：并发提交可能都读到旧计数而一起通过。
//     这只会让实际在飞数短暂超过上限，不会突破「有界」这个性质。
//   - 闸门只降低概率，不消除透支：即使用户只有 1 个在飞任务，若他的余额
//     在那 2-3 分钟内被其它平台的请求花光，仍然会透支一次。
//     真正的根治需要冻结余额或预扣，那超出本次范围。
const dolaMaxInflightTasksPerUser = 3

// checkDolaInFlightLimit 在提交前检查该用户是否已有过多在飞任务。
//
// 统计失败按「不限流」放行：闸门是风险缓解措施，不是计费前提。
// 为了挡一次透支而把整个 dola 平台判死，代价远大于收益 ——
// 上游本身也会拒（账号日额度只有 2-4 次），不会真的无限生成。
func (s *DolaVideoService) checkDolaInFlightLimit(ctx context.Context, userID int64) error {
	if s == nil || s.store == nil || userID <= 0 || dolaMaxInflightTasksPerUser <= 0 {
		return nil
	}

	counter, ok := s.store.(dolaInFlightCounter)
	if !ok {
		// 存储层不支持统计：闸门整体失效，放行。
		// 退化方向是「不拦截」而不是「拦截一切」，理由见上。
		return nil
	}

	countCtx, cancel := context.WithTimeout(ctx, dolaInFlightQueryTimeout)
	defer cancel()

	inflight, err := counter.CountUserInflightTasks(countCtx, userID)
	if err != nil {
		slog.Warn("dola: 统计在飞任务失败，本次提交不做并发限制", "user_id", userID, "err", err)

		return nil
	}

	if inflight < dolaMaxInflightTasksPerUser {
		return nil
	}

	return fmt.Errorf("%w：当前有 %d 个视频正在生成中，最多同时 %d 个；"+
		"请等它们出片并结算后再提交（视频生成约需 2-3 分钟）",
		ErrDolaInFlightLimit, inflight, dolaMaxInflightTasksPerUser)
}

// dolaInFlightQueryTimeout 是在飞任务统计的查询上限。
const dolaInFlightQueryTimeout = 2 * time.Second

// ── 每日额度对终端用户的可见性 ──

// DolaModelCapacity 是单个模型当日的剩余额度（对终端用户可见的口径）。
type DolaModelCapacity struct {
	// Model 是对外模型名（dola-seedance-2.0），不是内部/上游模型名。
	Model string `json:"model"`
	// PointCost 是该模型单次生成消耗的点数（2.0=1，2.5=2）。
	//
	// 单独下发是因为额度是**共享池**：用户看到「还剩 1 点」时，
	// 能不能用 2.5 生成取决于这个字段，而不是 limit/remaining 的比值。
	PointCost int `json:"point_cost"`
	// Limit 是共享池总点数（= DolaDailyPoints × 可用账号数）。
	// 所有模型的 limit 相同 —— 它们花的是同一个池子。
	Limit int `json:"limit"`
	// Used 是当日已消耗的点数（跨所有模型求和）。
	Used int `json:"used"`
	// Remaining 是池子里的剩余点数。
	Remaining int `json:"remaining"`
	// Available 表示剩余点数是否还够这个模型再生成一次。
	Available bool `json:"available"`
}

// DolaCapacity 是调用方可见的 dola 生成能力。
//
// 口径：把**调用方有权限使用的全部 dola 账号**的剩余额度相加。
// 这不是「某个账号」的额度（那是管理员视角），而是「我还能生成几次」——
// 终端用户真正关心的问题。
type DolaCapacity struct {
	// Day 是统计的 UTC 日期（YYYY-MM-DD），额度在 UTC 00:00 重置。
	Day string `json:"day"`
	// ResetsAt 是下次重置时刻。
	ResetsAt string `json:"resets_at"`
	// Models 是各对外模型名的剩余额度。
	Models []DolaModelCapacity `json:"models"`
	// InFlight 是该用户当前已提交但尚未结算的任务数。
	//
	// 单列出来是因为它决定了「什么时候能再提交」：额度还剩 3 次，
	// 但手上还有 3 个在飞，实际也提交不了。
	InFlight int `json:"in_flight"`
	// MaxInflight 是同时在飞的上限。
	MaxInflight int `json:"max_inflight"`
	// SubmitBlocked 为 true 时，本次提交大概率会被闸门或额度拒绝。
	SubmitBlocked bool `json:"submit_blocked"`
	// SubmitBlockedReason 是人类可读的阻塞原因（中文，直接可展示）。
	SubmitBlockedReason string `json:"submit_blocked_reason,omitempty"`
}

// DolaCapacity 返回调用方可见的 dola 当日剩余生成能力。
//
// 为什么不返回账号级明细：账号 id / cookie / 真实剩余额度是**平台运营信息**。
// 把它按账号粒度暴露给终端用户等于泄漏账号池结构（用户能据此推断出
// 平台有几个 dola 号、每个号还剩几次），也会暴露内部 account id。
// 这里只给聚合后的「我还能生成几次」，与用户提交时实际被拒的原因一致。
func (s *DolaVideoService) DolaCapacity(ctx context.Context, groupID *int64) (*DolaCapacity, error) {
	if s == nil || s.pool == nil || s.store == nil {
		return nil, errors.New("dola: 服务未就绪")
	}

	now := time.Now()
	capacity := &DolaCapacity{
		Day:         dolaUsageDay(now),
		ResetsAt:    dolaNextUTCDayStart(now).Format(time.RFC3339),
		MaxInflight: dolaMaxInflightTasksPerUser,
		Models:      make([]DolaModelCapacity, 0, len(dolaModelCatalog)),
	}

	accounts, err := s.pool.ListDolaAccountsForGroup(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("dola: 读取账号池失败: %w", err)
	}

	// 只统计「当前真的能用」的账号：额度挂在不可用的号上对用户没有意义
	//（号都登录态过期了，剩下的额度他也用不了）。
	ready := dolaAccountCandidates(accounts)

	// 共享池口径：所有模型花的是同一批点数，所以只统计一次总额，
	// 再按各模型的点数成本判断「够不够再出一条」。
	//
	// 顺带把查询量从「模型数 × 账号数」降到「账号数」：旧写法在每个模型
	// 循环里把所有账号重查一遍，而共享池下这份数据与模型无关。
	used := 0
	for i := range ready {
		queryCtx, cancel := context.WithTimeout(ctx, dolaInFlightQueryTimeout)
		counts, countErr := s.store.DolaDailyUsageCounts(queryCtx, ready[i].ID, capacity.Day)
		cancel()
		if countErr != nil {
			// 单个账号统计失败就整池按 0 计（偏乐观）。
			// 宁可让用户以为还有额度，也不要让他撞上上游拒才发现界面在骗他 ——
			// 真正的闸门在提交路径上，照常生效。
			slog.Warn("dola: 统计账号当日额度失败", "account_id", ready[i].ID, "err", countErr)

			continue
		}

		used += dolaDailyPointsUsed(counts)
	}

	totalPoints := DolaDailyPoints * len(ready)
	remaining := totalPoints - used
	if remaining < 0 {
		remaining = 0
	}

	for _, meta := range dolaModelCatalog {
		if meta.PointCost <= 0 {
			// 未登记点数成本的模型不暴露条目：报一个假的数字比不报更糟。
			continue
		}

		capacity.Models = append(capacity.Models, DolaModelCapacity{
			Model:     meta.Model,
			PointCost: meta.PointCost,
			Limit:     totalPoints,
			Used:      used,
			Remaining: remaining,
			// 共享池下「剩余 1 点」对 2.0 是可提交、对 2.5 不可提交，
			// 所以判据是 remaining >= PointCost 而不是 remaining > 0。
			Available: remaining >= meta.PointCost,
		})
	}

	if len(ready) == 0 {
		capacity.SubmitBlocked = true
		capacity.SubmitBlockedReason = "当前分组没有可用的 dola 账号，请联系管理员"
	}

	return capacity, nil
}

// DolaUserInflight 返回该用户当前在飞任务数与上限（供 handler 组装响应）。
func (s *DolaVideoService) DolaUserInflight(ctx context.Context, userID int64) int {
	if s == nil || s.store == nil || userID <= 0 {
		return 0
	}

	counter, ok := s.store.(dolaInFlightCounter)
	if !ok {
		return 0
	}

	countCtx, cancel := context.WithTimeout(ctx, dolaInFlightQueryTimeout)
	defer cancel()

	inflight, err := counter.CountUserInflightTasks(countCtx, userID)
	if err != nil {
		return 0
	}

	return inflight
}

// dolaNextUTCDayStart 返回下一个 UTC 日零点。
func dolaNextUTCDayStart(now time.Time) time.Time {
	day := now.UTC()
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)

	return start.Add(24 * time.Hour)
}

// ── 管理员视角的账号级额度概览 ──

// DolaAdminAccountCapacity 是单个 dola 账号的当日额度（管理员视角）。
//
// 与用户侧的 DolaModelCapacity 刻意不同：这里给到**账号粒度**，
// 因为管理员需要知道「是哪个号快用完了」才能安排换号；
// 而用户侧只给聚合口径（见 DolaCapacity 的注释：账号粒度会泄漏账号池结构）。
type DolaAdminAccountCapacity struct {
	AccountID int64 `json:"account_id"`
	// AccountName 是账号显示名，便于在后台列表里对号入座。
	AccountName string `json:"account_name"`
	// Ready 标记该账号当前是否可用于生成（状态激活 + cookie 合格 + 设备指纹完整）。
	//
	// 注意：本字段恒为 true —— 明细只遍历 dolaAccountCandidates 的结果，
	// 不可用账号已经被过滤掉了。保留它是为了让前端不必自己推断
	// 「列表里的每一行都是可用的」这个不变量；真正需要区分的是
	// StatsFailed（统计取不到）与不可用账号的总数（见 NotReadyAccountIDs）。
	Ready bool `json:"ready"`
	// StatsFailed 为 true 表示该账号当日用量统计失败，下面的
	// used/limit/remaining 都不可信。
	//
	// 为什么必须有它：用户侧统计失败按 0 计是刻意的偏乐观（让用户多试一次，
	// 代价只是撞一次上游拒）；但管理员侧按 0 计会让人得出**错误结论**——
	// 看到「用了 0 点、剩 4 点」就判定「额度充足，不是限流问题」，
	// 而真相是这条统计查询本身失败了。排障侧必须能一眼看出数据有缺口。
	StatsFailed bool `json:"stats_failed"`
	// Used 是当日已消耗的共享池点数。
	Used int `json:"used"`
	// Limit 是该账号当日的共享池总点数（DolaDailyPoints）。
	Limit int `json:"limit"`
	// Remaining 是剩余点数；不会为负。
	Remaining int `json:"remaining"`
	// Exhausted 为 true 时该账号今天已用尽，提交路径会跳过它。
	Exhausted bool `json:"exhausted"`
	// ByModel 是各上游模型当日已生成条数（键为上游模型键，如 seedance_v2.5）。
	//
	// 保留原始上游键而不是对外模型名：管理员排障时要对上上游会话与日志，
	// 对外名反而多一次映射、容易对错。
	ByModel map[string]int `json:"by_model"`
}

// DolaAdminCapacityOverview 是管理员视角的 dola 额度概览。
type DolaAdminCapacityOverview struct {
	// Day 是统计的 UTC 日期（YYYY-MM-DD）。
	Day string `json:"day"`
	// ResetsAt 是下次重置时刻（ISO 8601）。
	ResetsAt string `json:"resets_at"`
	// TotalAccounts 是平台级池里的 dola 账号总数（含不可用的）。
	TotalAccounts int `json:"total_accounts"`
	// ReadyAccounts 是其中当前真正能用的数量。
	//
	// 单独列出而不是只给 Total：管理员最需要立刻知道的异常信号就是
	// 「一个能用的都没有了」，这在只有总数时会被当成「额度用完了」。
	ReadyAccounts int `json:"ready_accounts"`
	// NotReadyAccountIDs 是当前不可用（cookie 过期 / 状态停用 / 设备指纹缺失）
	// 的账号 id 列表。
	//
	// 为什么要单独给 id：明细表只列可用账号（不可用的没额度可言），
	// 但管理员需要知道「到底哪几个号坏了」才能去重新导入 cookie。
	// 账号名仍不进响应 —— 名字只是显示别名，而 id 足够定位到账号管理页。
	NotReadyAccountIDs []int64 `json:"not_ready_account_ids"`
	// TotalPoints / UsedPoints / RemainingPoints 是全池聚合。
	TotalPoints     int `json:"total_points"`
	UsedPoints      int `json:"used_points"`
	RemainingPoints int `json:"remaining_points"`
	// StatsFailedAccounts 是统计失败的账号数。
	// 大于 0 时上面的 UsedPoints/RemainingPoints 是**下界**而非确切值。
	StatsFailedAccounts int `json:"stats_failed_accounts"`
	// Accounts 是逐账号明细（仅 Ready=true 的账号有额度数字）。
	Accounts []DolaAdminAccountCapacity `json:"accounts"`
}

// DolaAdminOverview 汇总管理员视角的 dola 当日额度。
//
// 与 DolaCapacity 的关键差别：它**不过滤不可用账号**到「池子消失」，
// 而是如实报告「总共几个号、几个能用」。这正是管理员排障要的第一手信息 ——
// 用户侧看到的是「今天不能生成」，管理员要看到的是「因为 3 个号的 cookie
// 过期了」或「因为额度真的用完了」，这两者必须能被区分开。
func (s *DolaVideoService) DolaAdminOverview(ctx context.Context, groupID *int64) (*DolaAdminCapacityOverview, error) {
	if s == nil || s.pool == nil || s.store == nil {
		return nil, errors.New("dola: 服务未就绪")
	}

	now := time.Now()
	day := dolaUsageDay(now)

	overview := &DolaAdminCapacityOverview{
		Day:                day,
		ResetsAt:           dolaNextUTCDayStart(now).Format(time.RFC3339),
		Accounts:           make([]DolaAdminAccountCapacity, 0),
		NotReadyAccountIDs: make([]int64, 0),
	}

	accounts, err := s.pool.ListDolaAccountsForGroup(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("dola: 读取账号池失败: %w", err)
	}

	overview.TotalAccounts = len(accounts)

	// 明细只列可用账号；不可用的单独收进 NotReadyAccountIDs。
	// 分开而不是全列出来，是因为不可用账号的额度数字没有意义
	//（它的额度挂了也没人能用），列出来只会让表格多出几行全 0 噪声。
	ready := make([]Account, 0, len(accounts))
	for i := range accounts {
		if dolaAccountReady(&accounts[i]) {
			ready = append(ready, accounts[i])
			continue
		}

		overview.NotReadyAccountIDs = append(overview.NotReadyAccountIDs, accounts[i].ID)
	}

	overview.ReadyAccounts = len(ready)

	for i := range ready {
		item := DolaAdminAccountCapacity{
			AccountID:   ready[i].ID,
			AccountName: ready[i].Name,
			Ready:       true,
			Limit:       DolaDailyPoints,
			ByModel:     map[string]int{},
		}

		queryCtx, cancel := context.WithTimeout(ctx, dolaInFlightQueryTimeout)
		counts, countErr := s.store.DolaDailyUsageCounts(queryCtx, ready[i].ID, day)
		cancel()
		if countErr != nil {
			// 按 0 计保证不阻塞其余账号的统计，但必须显式标记失败：
			// 管理员看到一排整齐的 0 会以为额度很充裕，��成错误结论。
			// 逐账号继续而不是直接返回，是为了让「1 个号统计失败」不至于
			// 让整张概览都拿不到。
			slog.Warn("dola: 概览统计账号额度失败", "account_id", ready[i].ID, "err", countErr)
			item.StatsFailed = true
		} else {
			for model, count := range counts {
				if count > 0 {
					item.ByModel[model] = count
				}
			}
			item.Used = dolaDailyPointsUsed(counts)
		}

		item.Remaining = item.Limit - item.Used
		if item.Remaining < 0 {
			item.Remaining = 0
		}
		item.Exhausted = item.Remaining <= 0

		overview.TotalPoints += item.Limit
		overview.UsedPoints += item.Used
		overview.RemainingPoints += item.Remaining
		if item.StatsFailed {
			overview.StatsFailedAccounts++
		}
		overview.Accounts = append(overview.Accounts, item)
	}

	return overview, nil
}

// ── 冲正（退款）──

// DolaReversalBillingTier 是冲正补偿行在用量行上的计费层级标签。
//
// 单独打标而不是留空：后台按 billing_tier 过滤「视频计费」时，
// 补偿行必须落在同一个 tier 里才能被一起 SUM 抵消。留空会让它掉出
// 视频口径的统计，账面上就变成「视频收入凭空少了一截且找不到对应行」。
//
// 导出是因为仓储层写补偿行时要用它，值本身是跨层共享的约定而非内部实现细节。
const DolaReversalBillingTier = "dola_reversal"

// DolaReversalUsageNote 是补偿行的备注，写在 model_mapping_chain 列。
//
// 复用该列是因为 usage_logs 没有自由文本备注列，而 model_mapping_chain
// 在本仓库的语义就是「这一行发生了什么的人工说明」，且不在任何聚合口径里。
const DolaReversalUsageNote = "dola 视频计费冲正（管理员退款）"

// StableDolaVideoReversalRequestID 由原用量行 request_id 派生补偿行 id。
//
// 独立 request_id 有两个作用：
//  1. 绕开 (request_id, api_key_id) 唯一约束，否则补偿行会被静默丢弃；
//  2. 后台按 request_id 就能把「原扣费行」与「冲正行」配成一对，便于对账。
//
// 不允许对补偿行再调用本函数（不会二次加后缀），保证同一原行最多一条补偿。
func StableDolaVideoReversalRequestID(originalRequestID string) string {
	originalRequestID = strings.TrimSpace(originalRequestID)
	if originalRequestID == "" {
		return ""
	}
	if strings.HasSuffix(originalRequestID, dolaReversalRequestIDSuffix) {
		return originalRequestID
	}

	return originalRequestID + dolaReversalRequestIDSuffix
}

// dolaReversalRequestIDSuffix 是补偿行 request_id 的固定后缀。
const dolaReversalRequestIDSuffix = ":reversal"

// DolaReverseTask 对一个已计费的 dola 视频任务做全额冲正（退款）。
//
// 语义与边界：
//   - **只支持全额冲正**，不支持部分退款。部分退款需要金额参数，而
//     「退多少」在视频场景没有客观依据（按秒？按分辨率？），让管理员
//     手填金额等于把账目准确性外包给了人。宁可不做，也不做半吊子。
//   - 只能对 completed 且已计费的任务冲正。失败任务从未扣费（不退款，
//     否则凭空给钱），未计费任务同样没有可退的金额。
//   - 幂等：并发或重复调用由 ClaimReversal 的数据库 CAS 挡住，只有
//     第一次会真正退款。之后再调用返回 AlreadyReversed=true 且不再动钱。
//   - 找不到原用量行时拒绝冲正。不能「按当前定价重算一遍」当退款额：
//     定价可能已经改过，重算出来的金额与当初实扣的对不上，会把账做平
//     但数字是假的。
func (s *DolaVideoService) DolaReverseTask(ctx context.Context, taskID string) (*DolaReversalOutcome, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("dola: 服务未就绪")
	}

	store, ok := s.store.(dolaReversalStore)
	if !ok {
		return nil, errors.New("dola: 存储层不支持计费冲正")
	}

	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errDolaTaskIDRequired
	}

	record, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}

	// 前置校验放在 CAS 之前：这些是「本来就不可冲正」的情况，
	// 与并发无关，应该给出明确原因而不是笼统的「已被冲正」。
	if record.Status != DolaVideoStatusCompleted {
		return nil, fmt.Errorf("%w：任务状态为 %s，只有已完成的视频可以冲正",
			ErrDolaNotReversible, record.Status)
	}
	if !record.Billed {
		return nil, fmt.Errorf("%w：任务尚未计费，没有可退金额", ErrDolaNotReversible)
	}
	if record.Reversed {
		// 幂等路径：已冲正过，直接返回成功语义，不再动钱。
		return &DolaReversalOutcome{TaskID: taskID, AlreadyReversed: true}, nil
	}

	claimed, err := store.ClaimReversal(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		// 并发调用输给了别人：对方已经（或正在）冲正，本次不再动钱。
		return &DolaReversalOutcome{TaskID: taskID, AlreadyReversed: true}, nil
	}

	// 拿到冲正权之后任何一步失败，都必须把冲正权还回去：
	// 否则任务会永久停在「已冲正」而钱没退，管理员再也重试不了。
	releaseOnFailure := func(cause error) (*DolaReversalOutcome, error) {
		if relErr := store.ReleaseReversal(ctx, taskID); relErr != nil {
			slog.Error("dola: 回滚冲正权失败，任务将无法重试冲正",
				"task_id", taskID, "err", relErr)
		}

		return nil, cause
	}

	billed, err := store.FindBilledUsageLog(ctx, taskID)
	if err != nil {
		return releaseOnFailure(fmt.Errorf("%w：找不到原计费记录，无法确定退款金额: %w",
			ErrDolaNotReversible, err))
	}

	// 用 actual_cost 而不是 total_cost：actual_cost 才是真正从用户账上
	// 扣掉的数额（已含分组倍率）。退 total_cost 会多退。
	amount := billed.ActualCost
	if amount <= 0 {
		return releaseOnFailure(fmt.Errorf("%w：原计费金额为 %.10f，无可退金额",
			ErrDolaNotReversible, amount))
	}

	result, err := store.ApplyDolaReversal(ctx, DolaReversalInput{
		UserID:            billed.UserID,
		APIKeyID:          billed.APIKeyID,
		AccountID:         billed.AccountID,
		OriginalRequestID: billed.RequestID,
		Model:             billed.Model,
		Amount:            amount,
		BillingType:       billed.BillingType,
		BillingMode:       billed.BillingMode,
		VideoCount:        billed.VideoCount,
	})
	if err != nil {
		return releaseOnFailure(err)
	}

	slog.Info("dola: 视频计费冲正完成",
		"task_id", taskID,
		"user_id", billed.UserID,
		"refunded", strconv.FormatFloat(amount, 'f', -1, 64),
		"compensation_log_id", result.CompensationLogID)

	return &DolaReversalOutcome{
		TaskID:            taskID,
		UserID:            billed.UserID,
		RefundedAmount:    result.RefundedAmount,
		NewBalance:        result.NewBalance,
		CompensationLogID: result.CompensationLogID,
		AlreadyReversed:   false,
	}, nil
}

// DolaReversalOutcome 是一次冲正的结果。
type DolaReversalOutcome struct {
	TaskID string `json:"task_id"`
	UserID int64  `json:"user_id"`
	// RefundedAmount 是本次实际退回的金额；AlreadyReversed 时为 0。
	RefundedAmount float64 `json:"refunded_amount"`
	// NewBalance 是退款后余额；未发生余额变动时为 0。
	NewBalance float64 `json:"new_balance"`
	// CompensationLogID 是负成本补偿用量行的 id，管理员可据此在后台核对。
	CompensationLogID int64 `json:"compensation_log_id"`
	// AlreadyReversed 为 true 表示本次调用没有动钱（此前已冲正过）。
	AlreadyReversed bool `json:"already_reversed"`
}

// errDolaTaskIDRequired 是 task_id 为空。
var errDolaTaskIDRequired = errors.New("dola: task_id 不能为空")

// ErrDolaUsageLogNotFound 表示找不到该任务的原计费用量行。
var ErrDolaUsageLogNotFound = errors.New("dola: 找不到原计费记录")
