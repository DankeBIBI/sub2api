package service

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dola 视频任务状态。取值与 OpenAI Videos API 完全对齐，
// 这样客户端（infinite-canvas 等）无需为 dola 单独写一套状态机。
const (
	DolaVideoStatusQueued     = "queued"
	DolaVideoStatusInProgress = "in_progress"
	DolaVideoStatusCompleted  = "completed"
	DolaVideoStatusFailed     = "failed"
)

// dola 业务错误。
var (
	// ErrDolaDailyLimit 表示所有候选账号当日额度均已用尽，可换时段重试。
	ErrDolaDailyLimit = errors.New("dola: 全部账号今日生成额度已用尽")
	// ErrDolaTaskNotFound 表示 task_id 不存在或不属于当前用户。
	ErrDolaTaskNotFound = errors.New("dola: 视频任务不存在")
	// ErrDolaAccountNotReady 表示没有账号同时满足 cookie 与设备指纹要求。
	ErrDolaAccountNotReady = errors.New("dola: 没有可用账号（cookie 或设备指纹不完整）")
	// ErrDolaModelNotSupported 表示模型不在 dola 目录内。
	ErrDolaModelNotSupported = errors.New("dola: 不支持的模型")
	// ErrDolaDurationUnsupported 表示时长不在该模型声明的档位内。
	// 必须报错而不是静默改：用户选了 7 秒拿到 5 秒成片却无提示。
	ErrDolaDurationUnsupported = errors.New("dola: 不支持的时长")
	// ErrDolaInFlightLimit 表示该用户同时在生成、且尚未计费的任务已达上限。
	//
	// 这个错误的含义是「钱可能不够，请等手上的任务出片结算完再提交」，
	// 与 ErrDolaDailyLimit（今天额度用完了，明天再来）是两回事，
	// 客户端应区别对待：前者等几分钟，后者等一天。
	ErrDolaInFlightLimit = errors.New("dola: 同时进行中的视频任务已达上限")
	// ErrDolaNotReversible 表示该任务不具备冲正条件。
	ErrDolaNotReversible = errors.New("dola: 该任务不支持冲正")
)

// dolaSubmitTimeout 是单次提交的上限。
// SSE 端点在返回 conversation_id 后即结束，900s 是给上游慢响应留的余量。
const dolaSubmitTimeout = 900 * time.Second

// DolaVideoStore 是任务持久化 + 每日额度统计的端口。
type DolaVideoStore interface {
	CreateTask(ctx context.Context, input DolaVideoTaskInput) (DolaVideoTaskRecord, error)
	GetTask(ctx context.Context, taskID string) (DolaVideoTaskRecord, error)
	MarkInProgress(ctx context.Context, taskID string, conversationID string) error
	// ReassignAccount 在失败转移后把任务改绑到真正建会话的账号。
	ReassignAccount(ctx context.Context, taskID string, accountID int64) error
	MarkCompleted(ctx context.Context, taskID string, result *dola.VideoResult, remainingQuota int) error
	// MarkFailed 置为 failed 并保留错误原因。
	MarkFailed(ctx context.Context, taskID string, message string) error
	// MarkPolled 记录一次轮询尝试（写 last_polled_at 并累加 poll_failures），
	// 供 GetTask 做节流与失败上限判定。
	MarkPolled(ctx context.Context, taskID string, failed bool) error
	// ClaimBilling 原子领取计费权；true = 本次应当扣费。
	ClaimBilling(ctx context.Context, taskID string) (bool, error)
	// ReleaseBilling 回滚计费权（扣费失败时调用）。
	ReleaseBilling(ctx context.Context, taskID string) error

	// 每日额度统计端口
	DolaDailyUsageCounts(ctx context.Context, accountID int64, day string) (map[string]int, error)
	RecordDolaDailyUsage(ctx context.Context, accountID int64, upstreamModel string, day string) error

	// UpdateDolaCheckResult 把 dola_* 状态写回账号 extra。
	// 与 DolaDailyUsageCounts 共用同一实现：仓储侧只写 dola_ 前缀的键，
	// 不影响 extra 里其它平台写入的字段。
	UpdateDolaCheckResult(ctx context.Context, accountID int64, extra map[string]any) error

	// ListTasks 供后台管理端分页查询 dola 视频任务。
	//
	// 为什么单独开一个端口而不是复用 ListUnbilledCompletedTasks：
	// 后者是常驻清扫器的内部通道，语义固定为「已完成且未计费」，没有分页、
	// 没有任意过滤条件。硬把它泛化会让清扫器多出一堆它永远不传的字段，
	// 反而更容易写错调用点。
	ListTasks(ctx context.Context, filter DolaTaskListFilter) ([]DolaVideoTaskRecord, int64, error)
}

// DolaTaskListFilter 是后台任务列表的过滤条件。
//
// 所有字段都是可选的，零值表示「不过滤」。
// StartTime/EndTime 构成左闭右开区间 [StartTime, EndTime)。
type DolaTaskListFilter struct {
	// Status 精确匹配任务状态（queued / in_progress / completed / failed）。
	Status string
	// UserID / AccountID / APIKeyID / GroupID 是归属维度过滤，0 表示不过滤。
	UserID    int64
	AccountID int64
	APIKeyID  int64
	GroupID   int64
	// Model 精确匹配对外模型名。
	Model string
	// Query 在 task_id / prompt / conversation_id / vid 上做模糊匹配。
	//
	// 刻意包含 prompt：管理员排查「是不是这条提示词触发的」时，
	// 没有它就只能先把库里所有 task 拉出来本地搜。
	Query string
	// TaskIDs 是精确 task_id 集合（IN 查询）。非空时与其它条件是 AND 关系。
	//
	// 与 Query 并存但语义不同：Query 是 LIKE 模糊，TaskIDs 是等值。
	// 两者不能互相替代 —— 用 Query 查 id 会把 "dola_abc" 前缀相同的所有任务
	// 都捞出来，用 TaskIDs 查 prompt 则完全查不到。
	TaskIDs []string
	// Billed 非 nil 时按计费状态过滤；true=已计费，false=未计费。
	// 用三态而不是两个 bool，才能表达「不按计费状态过滤」。
	Billed *bool
	// Reversed 非 nil 时按冲正状态过滤。
	Reversed *bool
	// StartTime / EndTime 是时间区间下界/上界，nil 表示不限。
	StartTime *time.Time
	EndTime   *time.Time
	// Page / PageSize 是分页参数；Page <= 0 视为 1，PageSize <= 0 走默认值。
	Page     int
	PageSize int
}

// DolaVideoAccountPool 是 dola 账号候选池端口。
type DolaVideoAccountPool interface {
	ListDolaAccountsForGroup(ctx context.Context, groupID *int64) ([]Account, error)
	// GetAccountByID 按 ID 直查账号（不做可调度性过滤）。
	//
	// 轮询阶段必须用这个而不是 ListSchedulable*：提交时账号可调度，
	// 几分钟后可能已进入临时不可调度 / 限流 / 过载窗口。用可调度列表找回
	// 会漏号，让一个正常出片中的任务被观测成 503。
	GetAccountByID(ctx context.Context, accountID int64) (Account, error)
}

// DolaVideoTaskInput 是落库所需的全部字段。
type DolaVideoTaskInput struct {
	TaskID          string
	UserID          int64
	APIKeyID        *int64
	AccountID       int64
	GroupID         *int64
	Model           string
	UpstreamModel   string
	Prompt          string
	Ratio           string
	DurationSeconds int
	// BillingModel 是计费用的模型名（通常等于 Model）。
	BillingModel string
	// CreatedAtUnixMilli 是提交时刻（毫秒），作为定价锚点。
	CreatedAtUnixMilli int64
	// BillingResolution 是提交时请求的分辨率档位。
	BillingResolution string
}

// DolaVideoTaskRecord 是从存储读回的任务快照。
type DolaVideoTaskRecord struct {
	TaskID        string
	UserID        int64
	AccountID     int64
	Model         string
	UpstreamModel string
	// Prompt 是提交时的提示词原文。
	//
	// 用户侧读取（GetTask）刻意不用它：提示词可能很长，而用户只需要
	// 知道「我提交了哪条」。后台管理端才需要，靠 AdminTasks 列表带出。
	Prompt string
	// Ratio 是归一后的画幅比例（如 16:9），提交时就已确定。
	Ratio            string
	Status           string
	ConversationID   string
	VideoURL         string
	Vid              string
	Width            int
	Height           int
	Size             string
	DurationSeconds  int
	OutputDuration   float64
	RemainingQuota   int
	LastErrorMessage string
	// BillingModel 是提交时快照的计费模型（客户端请求的模型名）。
	BillingModel string
	// CreatedAtUnixMilli 是提交时刻，作为定价时刻传入，避免跨时段变价。
	CreatedAtUnixMilli int64
	// BillingResolution 是计费分辨率档位，出片后以上游实际尺寸为准。
	BillingResolution string
	Billed            bool
	// Reversed 标记本任务的计费是否已被冲正（退款）。
	// 与 Billed 正交：Billed=true&Reversed=false 是正常已结算，
	// Billed=true&Reversed=true 是已退款。
	Reversed bool
	// APIKeyID / GroupID 是提交时的计费归属，后台补扣需要据此还原
	// 定价上下文（分组决定视频价格表与倍率）。
	APIKeyID *int64
	GroupID  *int64
	// LastPolledAt 是上次向上游发起轮询的时刻（nil = 从未轮询过）。
	LastPolledAt *time.Time
	// PollFailures 是连续轮询失败次数。
	PollFailures int
	CreatedAt    time.Time
	CompletedAt  *time.Time
}

// DolaBilledUsage 是原计费用量行中冲正所需的最小字段集。
//
// 刻意不返回完整的 UsageLog：冲正只需要「实际扣了多少」和归属信息，
// 而 usage_logs 有 60+ 列，把它整行搬进 service 层只会让调用方有机会
// 误改历史行 —— 而这张表按设计是只追加的。
type DolaBilledUsage struct {
	RequestID   string
	UserID      int64
	APIKeyID    int64
	AccountID   int64
	Model       string
	TotalCost   float64
	ActualCost  float64
	BillingType int8
	BillingMode string
	VideoCount  int
}

// DolaReversalInput 是一次冲正所需的全部输入。
type DolaReversalInput struct {
	UserID    int64
	APIKeyID  int64
	AccountID int64
	// OriginalRequestID 是原用量行的 request_id，补偿行由它派生。
	OriginalRequestID string
	Model             string
	// Amount 是实际退回的金额（来自原行 actual_cost）。
	Amount      float64
	BillingType int8
	BillingMode string
	VideoCount  int
}

// DolaReversalResult 是一次冲正的结果。
type DolaReversalResult struct {
	// RefundedAmount 是本次退回的金额。
	RefundedAmount float64
	// NewBalance 是退款后的余额；Amount=0 时不更新。
	NewBalance float64
	// CompensationLogID 是写入的负成本补偿用量行 id。
	CompensationLogID int64
}

// DolaVideoService 承载 dola 视频的提交与轮询。
type DolaVideoService struct {
	store DolaVideoStore
	pool  DolaVideoAccountPool
	// gateway 提供 RecordUsage：dola 视频走与其它平台同一套计费口径，
	// 复用而不是自己算，否则定价规则会分叉。
	gateway *OpenAIGatewayService
	// platformProxy 是平台级代理的静态快照（仅测试/无 settings 场景用），
	// 生产路径由 resolveProxy 惰性读取。
	platformProxy string
	// resolveProxy 惰性读取平台代理，由 wire 注入（依赖 settings 表）。
	resolveProxy func(ctx context.Context) string
	// resolveBridge 惰性读取浏览器签名桥地址（应急手段，常态为空）。
	resolveBridge func(ctx context.Context) string
	// newClient 抽成字段是为了按代理切换 client，同时给测试留注入点。
	newClient func() *dola.Client
	// resolveTierDurations 惰性读取**生效中**的时长档位（内置 + 管理员覆盖）。
	// 不能直读 builtinModelTiers：/v1/models 下发给前端的也是生效档位，
	// 两处口径必须一致，否则管理员把 2.5 改成 [8,16] 后会出现
	// 「前端按 [8,16] 渲染并提交 → 后端拿内置 [5,10,15,30] 判定 → 400 自己声明的档位」。
	// 未注入时（单测构造）回落内置值。
	resolveTierDurations func(ctx context.Context, model string) []int
	// sweeper 是计费补扣清扫器，补「客户端提交后不轮询就永远不扣费」的洞。
	// 由 StartBillingSweeper 惰性创建，避免在构造函数里起 goroutine
	//——构造函数在应用启动早期跑，那时数据库可能还没就绪。
	//
	// 用 atomic.Pointer 而不是普通字段：它由 sync.Once 写、由 Stop 读，
	// 两者可能并发（首个 Submit 与优雅关闭撞在一起），裸字段是数据竞争。
	sweeper     atomic.Pointer[dolaBillingSweeper]
	sweeperOnce sync.Once
}

// newDolaClient 默认无桥、无代理的 client（代理在 clientForAccount 里按账号覆盖）。
func newDolaClient() *dola.Client {
	return dola.NewClient("", "")
}

// NewDolaVideoService 构造 dola 视频服务。
//
// 平台代理走 resolveProxy 惰性读取（由 wire 注入），不在这里传值。
func NewDolaVideoService(store DolaVideoStore, pool DolaVideoAccountPool, gateway *OpenAIGatewayService) *DolaVideoService {
	return &DolaVideoService{
		store:     store,
		pool:      pool,
		gateway:   gateway,
		newClient: newDolaClient,
	}
}

// newDolaTaskID 生成对外暴露的 job id。
// 形如 dola_<26 位 base32>：带平台前缀便于日志与客户端排错，
// 随机部分保证不可枚举（否则可被遍历拉取他人任务）。
func newDolaTaskID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand 失败属于系统级异常；此时退化为时间戳拼接，
		// 保证仍然唯一（宁可不可枚举性下降，也不要让整个提交链路挂掉）。
		return "dola_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}

	return "dola_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:]))
}

// SubmitInput 是一次提交请求的入参。
type SubmitInput struct {
	UserID   int64
	APIKeyID *int64
	// GroupID 决定账号池范围。nil 表示不限分组（平台级账号池）。
	GroupID         *int64
	Model           string
	Prompt          string
	Ratio           string
	DurationSeconds int
	// Resolution 是客户端请求的原始 size（如 1280x720），仅用于计费快照。
	// 不直接存为计费档位：出片后以上游实际尺寸为准更准。
	Resolution string
}

// Submit 提交一个 dola 视频生成任务。
//
// 流程：解析模型 → 校验档位 → 选账号（剔除 cookie/设备不合格与当日额度用尽的）→
// 落库 queued → 提交上游拿 conversation_id → 记 in_progress → 占用额度。
// 任一候选账号提交失败会顺延到下一个；全部失败才把任务标 failed。
func (s *DolaVideoService) Submit(ctx context.Context, in SubmitInput) (DolaVideoTaskRecord, error) {
	// 惰性启动计费补扣清扫器：没有它，「客户端提交后不轮询」的任务永远不会被扣费。
	s.ensureBillingSweeper()

	upstreamModel, ok := resolveDolaUpstreamModel(in.Model)
	if !ok {
		return DolaVideoTaskRecord{}, fmt.Errorf("%w: %q", ErrDolaModelNotSupported, in.Model)
	}

	ratio := normalizeDolaRatio(in.Ratio)

	// 时长必须落在该模型声明的档位内，否则报错而不是静默改。
	// 静默改比报错更糟：用户选了 7 秒拿到 5 秒成片，却不会有任何提示。
	// 校验必须在归一之前：归一会把 7 压成 5，之后再校验就永远通过了。
	// 0 表示"未指定"，交给归一层落 5s；负数是明确的非法输入，不做兜底。
	if in.DurationSeconds != 0 && !s.isDolaDuration(ctx, in.DurationSeconds, in.Model) {
		return DolaVideoTaskRecord{}, fmt.Errorf("%w: 模型 %s 不支持 %d 秒，可选：%s",
			ErrDolaDurationUnsupported, in.Model, in.DurationSeconds, formatDolaSeconds(s.durationOptions(ctx, in.Model)))
	}

	duration := normalizeDolaDuration(in.DurationSeconds, in.Model)

	// -- 透支风险闸门 --
	//
	// 详见 checkDolaInFlightLimit 的注释：这里挡的是「同时在飞的任务数」，
	// 用来把余额被并发请求花光导致的透支敞口压到有界。
	if err := s.checkDolaInFlightLimit(ctx, in.UserID); err != nil {
		return DolaVideoTaskRecord{}, err
	}

	// -- 账号筛选 --
	candidates, err := s.pool.ListDolaAccountsForGroup(ctx, in.GroupID)
	if err != nil {
		return DolaVideoTaskRecord{}, fmt.Errorf("dola: 拉取账号池失败: %w", err)
	}

	ready := dolaAccountCandidates(candidates)
	available := filterDolaDailyQuota(ctx, s.store, ready, upstreamModel, time.Now())
	if len(available) == 0 {
		// 区分「全是坏号」与「都是额度用尽」：这两种要给用户完全不同的提示。
		if len(ready) == 0 {
			return DolaVideoTaskRecord{}, ErrDolaAccountNotReady
		}

		// 用尽的号打上标记：管理员在账号列表一眼能看出「今天这个号废了」，
		// 而不是下次提交被拒时才知道。
		RefreshQuotaMarkers(ctx, s.store, s.store, ready, time.Now())

		// 共享池口径的错误文案：说「点数」而不是「次数」。
		// 报「今日 2 次额度已用完」会误导 —— 池子里可能还剩 1 点，
		// 只是不够这个模型（要 2 点）再出一条。
		return DolaVideoTaskRecord{}, fmt.Errorf(
			"%w: 模型 %s 今日额度不足（共享池共 %d 点，本次需 %d 点/次），次日 UTC 00:00 重置",
			ErrDolaDailyLimit, upstreamModel, DolaDailyPoints, dolaDailyPointCostFor(upstreamModel))
	}

	// 提交前刷新一次额度标记：成功路径也要让列表显示「今天已用 N 次」。
	RefreshQuotaMarkers(ctx, s.store, s.store, ready, time.Now())

	// -- 落库 --
	taskID := newDolaTaskID()
	record, err := s.store.CreateTask(ctx, DolaVideoTaskInput{
		TaskID:          taskID,
		UserID:          in.UserID,
		APIKeyID:        in.APIKeyID,
		AccountID:       available[0].ID,
		GroupID:         in.GroupID,
		Model:           in.Model,
		UpstreamModel:   upstreamModel,
		Prompt:          in.Prompt,
		Ratio:           ratio,
		DurationSeconds: duration,
		// 计费快照：完成观测在另一次 HTTP 请求里发生，那时拿不到提交参数。
		BillingModel:       in.Model,
		CreatedAtUnixMilli: time.Now().UnixMilli(),
		BillingResolution:  dolaResolutionFromRawSize(in.Resolution),
	})
	if err != nil {
		return DolaVideoTaskRecord{}, fmt.Errorf("dola: 创建任务失败: %w", err)
	}

	convID, remaining, usedIdx, err := s.submitWithFailover(ctx, available, in, upstreamModel, duration, ratio)
	if err != nil {
		_ = s.store.MarkFailed(ctx, taskID, err.Error())

		return record, err
	}

	// 失败转移后必须改绑：真正建会话的是 available[usedIdx]，而不是落库时
	// 写死的 available[0]。不改绑的话，轮询会用错账号的 cookie 去查会话，
	// 任务永远卡在 in_progress（且额度也记错了账号）。
	usedAccountID := available[usedIdx].ID
	if usedAccountID != record.AccountID {
		if rebindErr := s.store.ReassignAccount(ctx, taskID, usedAccountID); rebindErr != nil {
			_ = s.store.MarkFailed(ctx, taskID, rebindErr.Error())

			return record, rebindErr
		}
		record.AccountID = usedAccountID
	}

	if err := s.store.MarkInProgress(ctx, taskID, convID); err != nil {
		_ = s.store.MarkFailed(ctx, taskID, err.Error())

		return record, err
	}

	// 占用额度放在 MarkInProgress 之后：只有真正建了会话才算消耗。
	// 放在前面会在提交失败时白白吃掉一次免费机会。
	if recErr := s.store.RecordDolaDailyUsage(ctx, usedAccountID, upstreamModel, dolaUsageDay(time.Now())); recErr != nil {
		slog.Warn("dola: 记录每日额度失败", "task_id", taskID, "err", recErr)
	}

	record.ConversationID = convID
	record.Status = DolaVideoStatusInProgress
	record.RemainingQuota = remaining

	return record, nil
}

// submitWithFailover 依次尝试候选账号，返回第一个成功的会话 id 与其在候选列表中的下标。
//
// 必须回传下标：真正消耗额度的是那个成功账号，后续的任务改绑与额度记账
// 都要用它，不能想当然地认为就是候选列表的第一个。
func (s *DolaVideoService) submitWithFailover(
	ctx context.Context,
	candidates []Account,
	in SubmitInput,
	upstreamModel string,
	duration int,
	ratio string,
) (string, int, int, error) {
	var lastErr error

	for i := range candidates {
		acc := &candidates[i]

		device, deviceOK := acc.DolaDevice()
		if !deviceOK {
			lastErr = fmt.Errorf("%w: account=%d 设备指纹缺失", ErrDolaAccountNotReady, acc.ID)
			continue
		}

		req := dola.VideoRequest{
			Cookie:          acc.GetDolaCookie(),
			Device:          device,
			Prompt:          in.Prompt,
			Model:           upstreamModel,
			Ratio:           ratio,
			DurationSeconds: duration,
		}

		submitCtx, cancel := context.WithTimeout(ctx, dolaSubmitTimeout)
		convID, remaining, err := s.clientForAccount(ctx, acc).SubmitVideo(submitCtx, req)
		cancel()
		if err == nil {
			return convID, remaining, i, nil
		}

		lastErr = err
		slog.Warn("dola: 账号提交失败，尝试下一个",
			"account_id", acc.ID, "has_proxy", acc.GetDolaProxyURL() != "", "err", err)
	}

	if lastErr == nil {
		lastErr = ErrDolaAccountNotReady
	}

	return "", -1, 0, lastErr
}

// clientForAccount 按账号代理配置生成 client。
//
// 每个账号必须走自己的代理：dola 是海外站点，代理缺失/错误的表现就是超时，
// 而账号 cookie 与出口 IP 是绑定的，换出口同样会触发风控。
func (s *DolaVideoService) clientForAccount(ctx context.Context, acc *Account) *dola.Client {
	proxy := acc.GetDolaProxyURL()
	if proxy == "" {
		proxy = s.resolvePlatformProxy(ctx)
	}

	bridge := s.currentBridge(ctx)

	if proxy == "" && bridge == "" {
		return s.newClient()
	}

	client := s.newClient()
	client.SetProxy(proxy)
	client.SetBridgeURL(bridge)

	return client
}

// resolvePlatformProxy 取平台级代理。
func (s *DolaVideoService) resolvePlatformProxy(ctx context.Context) string {
	if s.resolveProxy != nil {
		return strings.TrimSpace(s.resolveProxy(ctx))
	}

	return strings.TrimSpace(s.platformProxy)
}

// dolaAccountCandidates 过滤出可用的 dola 账号：状态激活 + cookie 合格 + 设备指纹完整。
//
// 这里不查额度（每账号一次查询，较贵），额度筛选由 filterDolaDailyQuota 统一做。
func dolaAccountCandidates(candidates []Account) []Account {
	ready := make([]Account, 0, len(candidates))
	for i := range candidates {
		if dolaAccountReady(&candidates[i]) {
			ready = append(ready, candidates[i])
		}
	}

	return ready
}

// dolaAccountReady 判断单个账号能否用于 dola 提交。
func dolaAccountReady(acc *Account) bool {
	if acc == nil || !acc.IsActive() {
		return false
	}

	if !acc.DolaCookieReady() {
		return false
	}

	_, deviceOK := acc.DolaDevice()

	return deviceOK
}

// normalizeDolaRatio 归一画幅，缺省回落 16:9。
//
// 与 image2api 的 videoSizeToInternal 一致：不做白名单校验，
// 任何尺寸都换算成「最接近的标准比例」透传上游。上游自己会按
// 支持情况处理，本地拦死只会让竖屏/方图用户完全用不了。
func normalizeDolaRatio(ratio string) string {
	if strings.TrimSpace(ratio) == "" {
		return DolaDefaultRatio
	}

	return ratio
}

// DolaDefaultRatio 是未指定画幅时的默认值。
const DolaDefaultRatio = "16:9"

// DolaRatios 是 dola 的画幅档位：前端下拉列这三个，
// 其它尺寸由 guessDolaRatioWH 吸附到最接近的一个再透传上游。
//
// 依据 image2api/docs/dola/06 §6 的实测记录（16:9 / 9:16 / 1:1 均能出片），
// 与 image2api 的 videoSizeToInternal + guessRatioWH 同策略：
// 声明保守、透传宽松，本地不做白名单拦截。
//
// 只读：被 builtinModelTiers 与 GetTiers 兜底直接引用，
// 任何调用方都不得修改元素。
var DolaRatios = []string{"16:9", "9:16", "1:1"}

// normalizeDolaDuration 归一时长：缺省 5s，上限按模型目录裁剪。
func normalizeDolaDuration(duration int, model string) int {
	if duration <= 0 {
		duration = 5
	}

	if max := dolaModelMaxDuration(model); duration > max {
		return max
	}

	return duration
}

// dolaTierModelName 把任意形态的模型名归一成档位表的 key。
// 必须复用 resolveDolaPublicModel 的口径（TrimSpace + ToLower），
// 否则大写变体（DOLA-SEEDANCE-2.0）和上游键（seedance_v2.0）查不到档位，
// IsDolaDuration 会返回 true 放行，非法时长直达上游。
func dolaTierModelName(model string) (string, bool) {
	if meta, ok := resolveDolaPublicModel(model); ok {
		return meta.Model, true
	}

	name := strings.ToLower(strings.TrimSpace(model))
	for _, m := range dolaModelCatalog {
		if m.UpstreamModel == name {
			return m.Model, true
		}
	}

	return "", false
}

// dolaTierDurationsOf 返回指定模型生效中的时长档位。
// 未归一到目录名（未知模型）时返回 nil，表示"不限制"。
func dolaTierDurationsOf(name string) []int {
	return builtinModelTiers[name].Durations
}

// IsDolaDuration 判断时长是否在该模型声明的档位内。
//
// 为什么要显式校验而不是靠 normalizeDolaDuration 兜底：2.0 只支持 5s，
// 用户传 7 会被静默改成 5，拿到 5 秒成片却以为自己选了 7 秒。
// 与画幅同理 —— 静默改参数比报错更糟。
//
// 这里读的是内置值。Submit 走 s.isDolaDuration，走的是生效值（管理员可覆盖）。
func IsDolaDuration(duration int, model string) bool {
	return isDolaDurationIn(dolaTierDurationsOf, duration, model)
}

// DolaDurationOptions 返回该模型可选的时长档位（升序）。
func DolaDurationOptions(model string) []int {
	return dolaDurationOptionsOf(dolaTierDurationsOf, model)
}

// isDolaDurationIn 是校验核心：resolve 用于按模型名取档位，便于注入生效值。
func isDolaDurationIn(resolve func(string) []int, duration int, model string) bool {
	name, ok := dolaTierModelName(model)
	if !ok {
		// 未登记的模型不额外限制：宁可让上游拒，也不要本地瞎猜。
		// 走到这里的请求在 Submit 里会先被 ErrDolaModelNotSupported 拦掉。
		return true
	}

	for _, allowed := range resolve(name) {
		if allowed == duration {
			return true
		}
	}

	return false
}

// dolaDurationOptionsOf 返回升序副本，不泄漏内部数组。
func dolaDurationOptionsOf(resolve func(string) []int, model string) []int {
	name, ok := dolaTierModelName(model)
	if !ok {
		return nil
	}

	durations := resolve(name)
	out := make([]int, len(durations))
	copy(out, durations)
	sort.Ints(out)

	return out
}

// isDolaDuration 判断时长是否落在生效档位内。
func (s *DolaVideoService) isDolaDuration(ctx context.Context, duration int, model string) bool {
	if s.resolveTierDurations == nil {
		return IsDolaDuration(duration, model)
	}

	return isDolaDurationIn(func(name string) []int {
		return s.resolveTierDurations(ctx, name)
	}, duration, model)
}

// durationOptions 返回生效档位，供错误文案使用。
func (s *DolaVideoService) durationOptions(ctx context.Context, model string) []int {
	if s.resolveTierDurations == nil {
		return DolaDurationOptions(model)
	}

	return dolaDurationOptionsOf(func(name string) []int {
		return s.resolveTierDurations(ctx, name)
	}, model)
}

// formatDolaSeconds 把时长档位渲染成给用户看的文案。
// 不用 %v 直接打 []int：会输出 Go 字面量风格的 "[5 10 15 30]"，
// 缺分隔符也缺单位，用户看不出该填什么。
func formatDolaSeconds(seconds []int) string {
	if len(seconds) == 0 {
		return "无"
	}

	parts := make([]string, 0, len(seconds))
	for _, s := range seconds {
		parts = append(parts, strconv.Itoa(s)+"s")
	}

	return strings.Join(parts, " / ")
}

// dolaPollMinInterval 是两次上游轮询之间的最小间隔。
// 与 provider 层的 pollInterval(6s) 对齐：再密也不会拿到新数据，纯浪费。
const dolaPollMinInterval = 6 * time.Second

// dolaMaxPollFailures 是连续轮询失败多少次后强制终结任务。
//
// 必要性：上游把「风控 cookie」也归成临时错误（710022002），这类错误
// 永不自愈。没有这个上限，任务会永远停在 in_progress，客户端永远等不到终态。
const dolaMaxPollFailures = 8

// GetTask 读取任务、校验归属，并在未完成时顺带推进一次轮询。
func (s *DolaVideoService) GetTask(ctx context.Context, taskID string, userID int64) (DolaVideoTaskRecord, error) {
	record, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return DolaVideoTaskRecord{}, err
	}

	// 归属校验在 service 层做，避免 handler 漏判导致越权读别人的任务。
	if record.UserID != userID {
		return DolaVideoTaskRecord{}, ErrDolaTaskNotFound
	}

	if record.Status != DolaVideoStatusInProgress && record.Status != DolaVideoStatusQueued {
		return record, nil
	}

	// 节流：距上次轮询不足最小间隔就直接返回库里的快照。
	// 客户端往往按秒级轮询，不节流会把上游打成几百次 /im/chain/single。
	if record.LastPolledAt != nil && time.Since(*record.LastPolledAt) < dolaPollMinInterval {
		return record, nil
	}

	updated, pollErr := s.pollTask(ctx, &record)
	if pollErr != nil {
		failures := record.PollFailures + 1
		_ = s.store.MarkPolled(ctx, taskID, true)

		// 终态错误立即终结；连续失败达上限也终结，否则风控类错误会永久挂起。
		if dola.IsTerminalPollError(pollErr) || failures >= dolaMaxPollFailures {
			message := pollErr.Error()
			if !dola.IsTerminalPollError(pollErr) {
				message = fmt.Sprintf("连续 %d 次轮询失败，最后一次：%s", failures, message)
			}
			if failErr := s.store.MarkFailed(ctx, taskID, message); failErr != nil {
				slog.Warn("dola: 标记任务失败出错", "task_id", taskID, "err", failErr)
			}

			record.Status = DolaVideoStatusFailed
			record.LastErrorMessage = message
		}

		return record, nil
	}

	if markErr := s.store.MarkPolled(ctx, taskID, false); markErr != nil {
		slog.Warn("dola: 记录轮询时刻失败", "task_id", taskID, "err", markErr)
	}

	if updated != nil {
		return *updated, nil
	}

	return record, nil
}

// pollTask 对未完成任务做一次轮询。
//
// 返回 (nil, nil) 表示还在生成中；返回 (*record, nil) 表示已出片；
// 返回 (nil, err) 表示出错，调用方用 dola.IsTerminalPollError 判定是否终结。
func (s *DolaVideoService) pollTask(ctx context.Context, record *DolaVideoTaskRecord) (*DolaVideoTaskRecord, error) {
	if record.AccountID == 0 {
		return nil, fmt.Errorf("%w: 任务未记录账号", ErrDolaTaskNotFound)
	}

	acc, err := s.findDolaAccountByID(ctx, record.AccountID)
	if err != nil {
		return nil, err
	}

	device, ok := acc.DolaDevice()
	if !ok {
		return nil, fmt.Errorf("%w: account=%d 设备指纹缺失", ErrDolaAccountNotReady, acc.ID)
	}

	result, err := s.clientForAccount(ctx, &acc).PollVideoOnce(ctx, acc.GetDolaCookie(), device, record.ConversationID)
	if err != nil {
		return nil, err
	}

	if result == nil {
		// 仍在出片，状态保持 in_progress。
		return nil, nil
	}

	remaining := record.RemainingQuota
	if result.ImageTokens >= 0 {
		remaining = result.ImageTokens
	}

	if err := s.store.MarkCompleted(ctx, record.TaskID, result, remaining); err != nil {
		return nil, err
	}

	record.Status = DolaVideoStatusCompleted
	record.VideoURL = result.VideoURL
	record.Vid = result.VID
	record.Width = result.Width
	record.Height = result.Height
	record.Size = dolaVideoSizeTag(result.Width, result.Height)
	record.RemainingQuota = remaining
	record.CompletedAt = dolaTimePtr(time.Now())

	return record, nil
}

// GetAccountByID 按 ID 取回 dola 账号。
// 主要给计费用：把用量归因到具体账号上。
func (s *DolaVideoService) GetAccountByID(ctx context.Context, accountID int64) (*Account, error) {
	acc, err := s.pool.GetAccountByID(ctx, accountID)
	if err != nil {
		return nil, err
	}

	return &acc, nil
}

// DolaAdminTaskPage 是一页后台任务列表。
type DolaAdminTaskPage struct {
	// Items 是当前页的任务记录。
	Items []DolaVideoTaskRecord
	// Total 是满足过滤条件的总条数（不是当前页条数）。
	Total int64
	// Page / PageSize 回显实际生效的分页参数。
	//
	// 之所以回显而不是让前端自己记：仓储层会对非法分页参数做归一
	// （Page<=0 → 1，PageSize<=0 → 20），前端如果拿自己请求的值当回显，
	// 翻页器算出来的总页数就会和服务端实际返回的对不上。
	Page     int
	PageSize int
}

// dolaDefaultAdminPageSize 是后台任务列表的默认每页条数。
const dolaDefaultAdminPageSize = 20

// dolaMaxAdminPageSize 是后台任务列表的每页条数上限。
//
// 设上限的理由与 ops 错误日志一致：管理端表格不分页渲染超大结果集会让浏览器卡死，
// 而管理员真要导出大批量数据时应该走专用导出链路，不该靠拉大 page_size。
const dolaMaxAdminPageSize = 100

// dolaMaxAdminPage 是后台任务列表允许的最大页码。
//
// 为什么需要它：Postgres 的 OFFSET 没有上限，?page=999999999 会生成
// `OFFSET 2e10`，数据库仍要扫描并丢弃前 N 行 —— 一次请求就能把连接池打满。
// 管理员正常翻页最多也就几百页，超出后返回最后一页即可，
// 不报错是因为「翻过头」是正常操作，不该打断。
const dolaMaxAdminPage = 10000

// ListAdminTasks 按过滤条件分页查询 dola 视频任务（后台管理端用）。
//
// 与 GetTask 的用户侧读取严格区分：这里**不做归属校验**，因为调用方是
// 管理员而不是任务发起人。要是在这里也校验 user_id，后台就永远查不到
// 别人的任务，「排查用户为什么生成失败」这个最核心的用途直接失效。
func (s *DolaVideoService) ListAdminTasks(
	ctx context.Context,
	filter DolaTaskListFilter,
) (*DolaAdminTaskPage, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: dola 视频服务不可用", ErrDolaAccountNotReady)
	}

	page := filter.Page
	if page <= 0 {
		page = 1
	}
	if page > dolaMaxAdminPage {
		page = dolaMaxAdminPage
	}

	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = dolaDefaultAdminPageSize
	}
	if pageSize > dolaMaxAdminPageSize {
		pageSize = dolaMaxAdminPageSize
	}

	normalized := filter
	normalized.Page = page
	normalized.PageSize = pageSize

	records, total, err := s.store.ListTasks(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &DolaAdminTaskPage{
		Items:    records,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// ListAdminTasksByIDs 按 task_id 集合批量取任务。
//
// 给后台「错误日志 → 关联任务」的下钻用：ops_error_logs 里只存了
// request_id / client_request_id，没存 dola 的 task_id，两张表没有外键，
// 只能靠「时间 + 用户 + Key」这类弱关联去猜，或者让管理员手工粘 task_id 查。
// 单独提供批量接口是为了让「一次错误对应多条重试任务」能一次取全，
// 避免前端为每个候选 id 发一次请求。
func (s *DolaVideoService) ListAdminTasksByIDs(
	ctx context.Context,
	taskIDs []string,
) ([]DolaVideoTaskRecord, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: dola 视频服务不可用", ErrDolaAccountNotReady)
	}

	// 清洗入参：空串、超长、重复的一律先剔掉。
	// 直接把前端传来的 slice 丢给 IN 查询会生成 `IN ('', '', ...)`，
	// 既浪费索引扫描，又让「查不到」的原因变得不可解释。
	seen := make(map[string]struct{}, len(taskIDs))
	cleaned := make([]string, 0, len(taskIDs))
	for _, raw := range taskIDs {
		taskID := strings.TrimSpace(raw)
		if taskID == "" || len(taskID) > 64 {
			continue
		}
		if _, dup := seen[taskID]; dup {
			continue
		}
		seen[taskID] = struct{}{}
		cleaned = append(cleaned, taskID)
	}

	if len(cleaned) == 0 {
		return nil, nil
	}

	// 防呆上限：单次最多查 100 个 id，避免 IN 列表过长拖慢数据库。
	if len(cleaned) > 100 {
		cleaned = cleaned[:100]
	}

	records, _, err := s.store.ListTasks(ctx, DolaTaskListFilter{
		TaskIDs:  cleaned,
		Page:     1,
		PageSize: len(cleaned),
	})
	if err != nil {
		return nil, err
	}

	// 按请求顺序返回：前端把多个 id 一次传进来时，
	// 期望看到的是自己给的顺序（便于和列表行号对账），
	// 而 SQL 的 IN 查询不保证顺序。
	byID := make(map[string]DolaVideoTaskRecord, len(records))
	for _, record := range records {
		byID[record.TaskID] = record
	}

	items := make([]DolaVideoTaskRecord, 0, len(cleaned))
	for _, taskID := range cleaned {
		if record, ok := byID[taskID]; ok {
			items = append(items, record)
		}
	}

	return items, nil
}

// findDolaAccountByID 找回提交时的那个账号。
//
// 必须拿回**同一个**账号：换号会拿不到原会话的产物。
// 用 GetAccountByID 直查而不是扫可调度池：提交时账号可调度，几分钟后可能
// 已进入临时不可调度 / 限流 / 过载窗口，扫池会漏号。
func (s *DolaVideoService) findDolaAccountByID(_ context.Context, accountID int64) (Account, error) {
	acc, err := s.pool.GetAccountByID(context.Background(), accountID)
	if err != nil {
		return Account{}, fmt.Errorf("%w: account=%d 不可用: %s", ErrDolaAccountNotReady, accountID, err)
	}

	if !acc.IsDola() {
		return Account{}, fmt.Errorf("%w: account=%d 不是 dola 账号", ErrDolaAccountNotReady, accountID)
	}

	return acc, nil
}

// OpenVideoStream 返回任务产物的可下载地址。
//
// dola 产物是带签名的上游直链（不校验 cookie），handler 直接 302 跳上游，
// 不在网关中转：视频几十 MB，中转会把带宽与连接数全占住。
func (s *DolaVideoService) OpenVideoStream(ctx context.Context, taskID string, userID int64) (string, error) {
	record, err := s.GetTask(ctx, taskID, userID)
	if err != nil {
		return "", err
	}

	if record.Status != DolaVideoStatusCompleted {
		return "", fmt.Errorf("dola: 任务尚未完成（当前 %s）", record.Status)
	}

	if record.VideoURL == "" {
		return "", fmt.Errorf("%w: 任务没有产物地址", ErrDolaTaskNotFound)
	}

	return record.VideoURL, nil
}

// dolaVideoSizeTag 把宽高归一成 "WxH" 标签。
// 宽或高为 0 时返回空串：宁可不展示，也不要给客户端一个假的 "0x0"。
func dolaVideoSizeTag(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}

	return fmt.Sprintf("%dx%d", width, height)
}

// dolaTimePtr 返回时间指针（ent 的可选时间字段是 *time.Time）。
func dolaTimePtr(t time.Time) *time.Time {
	return &t
}
