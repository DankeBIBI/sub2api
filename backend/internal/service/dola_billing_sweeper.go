package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// dola 补扣清扫器的运行参数。
//
// 为什么要有清扫器：dola 视频的计费只在「客户端观测到 completed」时触发
// （handler 的 status / content 端点）。客户端提交后不轮询、或者轮询一次就
// 断线，就永远没人来扣这笔钱 —— 代码里原先只有一句注释承认这个洞。dola 出片
// 要 2-3 分钟，是个已知的、必然发生的窗口，不是异常路径。
//
// 清扫器补的就是这个洞：周期性地把「已完成但还没计费」的任务捡起来，走**同一条**
// DolaBillingRecordUsage 路径扣费。它不新建任何扣费逻辑，因此与 HTTP handler
// 之间的并发安全完全由 ClaimBilling 的数据库 CAS 保证（见 dola_billing.go）。
const (
	// dolaBillingSweepInterval 是清扫周期。
	//
	// 60s 是权衡出来的：dola 出片 2-3 分钟，客户端正常轮询会在完成后几十秒内
	// 触发扣费，所以清扫器只是兜底路径，不需要快；1 分钟的兜底延迟对「钱晚到
	// 账一分钟」这个量级完全可接受，而更短的周期只是徒增数据库扫描。
	dolaBillingSweepInterval = time.Minute

	// dolaBillingSweepBatchSize 是单轮清扫处理的任务数上限。
	//
	// 必须有界：一次全表捞「未计费的 completed 任务」在积压时会退化成全表扫描，
	// 而这个循环是常驻的。50 条足够在一分钟内消化掉正常速率的积压（dola 单账号
	// 每天才 4 次），又不至于让单轮占用过久。
	dolaBillingSweepBatchSize = 50

	// dolaBillingSweepStartupDelay 是启动后的首次清扫延迟。
	//
	// 首次清扫要等一个周期再跑：进程刚起来时数据库连接与 ent client 还在预热，
	// 立刻打一轮查询只会拿到噪声错误，还可能和 migration 撞上。
	dolaBillingSweepStartupDelay = 30 * time.Second

	// dolaBillingSweepScanTimeout 是单轮清扫的整体超时。
	dolaBillingSweepScanTimeout = 30 * time.Second

	// dolaBillingSweepMinAge 是「已完成」到「可被清扫」的最小间隔。
	//
	// 留 30s 是为了让刚出片的任务优先走 HTTP 路径（那条路径能拿到 UserAgent、
	// IP、SessionID 等完整上下文，清扫器拿不到），清扫器只兜没人轮询的漏网之鱼。
	dolaBillingSweepMinAge = 30 * time.Second
)

// dolaBillingSweepStore 是清扫器需要的最小存储面。
//
// 抽成独立接口而不是复用 DolaVideoStore：这样单测可以只实现这一个方法，
// 也让「清扫器依赖什么」在类型上自解释。
type dolaBillingSweepStore interface {
	// ListUnbilledCompletedTasks 返回「状态为 completed 且尚未计费」且已出片
	// 至少 minAge 的任务，按完成时间升序，最多 limit 条。
	//
	// 必须是**有界**查询（带 status/billed 过滤 + LIMIT），不能是全表扫。
	ListUnbilledCompletedTasks(ctx context.Context, limit int, completedBefore time.Time) ([]DolaVideoTaskRecord, error)
}

// dolaBillingSweeper 周期性地把「已完成但未计费」的 dola 任务送去计费。
//
// 生命周期由 Start/Stop 显式管理，与 OpenAIQuotaAutoResetService 同构。
type dolaBillingSweeper struct {
	store dolaBillingSweepStore
	// bill 送一条任务去计费。抽成字段是为了让单测能观察调用而不必装配
	// 整个 gateway + 定价链路。
	bill func(ctx context.Context, record DolaVideoTaskRecord)

	interval time.Duration
	batch    int
	minAge   time.Duration
	now      func() time.Time

	// ctx / cancel 在构造期就建好，之后不再被写入。
	//
	// 为什么不在 Start 里建：那样 Stop 读 s.cancel 就与 Start 写 s.cancel
	// 构成数据竞争；更糟的是「先 Stop 后 Start」时 Stop 读到 nil 便什么都不做，
	// 之后 Start 起的 goroutine 将永远无人取消。构造期建好之后 cancel 是
	// 不可变的，Stop 无论何时调用都能正确取消。
	ctx    context.Context
	cancel context.CancelFunc

	start sync.Once
	stop  sync.Once
	wg    sync.WaitGroup
}

// newDolaBillingSweeper 构造清扫器（含可取消的 ctx）。
func newDolaBillingSweeper(
	store dolaBillingSweepStore,
	bill func(ctx context.Context, record DolaVideoTaskRecord),
	interval time.Duration,
	batch int,
	minAge time.Duration,
) *dolaBillingSweeper {
	ctx, cancel := context.WithCancel(context.Background())

	return &dolaBillingSweeper{
		store:    store,
		bill:     bill,
		interval: interval,
		batch:    batch,
		minAge:   minAge,
		now:      time.Now,
		ctx:      ctx,
		cancel:   cancel,
	}
}

// Start 启动清扫循环。重复调用只生效一次。
//
// 由 DolaVideoService.StartBillingSweeper 调用（见 dola_reversal.go 的说明），
// 不新增 DI 构造函数。
func (s *dolaBillingSweeper) Start() {
	if s == nil || s.store == nil || s.bill == nil || s.ctx == nil {
		return
	}

	s.start.Do(func() {
		s.wg.Add(1)
		go s.run(s.ctx)
	})
}

// Stop 停止清扫循环并等待当前这一轮结束。可重复调用，且可先于 Start 调用。
func (s *dolaBillingSweeper) Stop() {
	if s == nil {
		return
	}

	s.stop.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
	})
	s.wg.Wait()
}

func (s *dolaBillingSweeper) run(ctx context.Context) {
	defer s.wg.Done()

	timer := time.NewTimer(dolaBillingSweepStartupDelay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		s.sweepOnce(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepOnce 跑一轮清扫。
//
// 单轮内部对每条任务独立容错：一条任务计费失败不能中断整批，否则一条坏任务
// 会把后面所有待扣费任务都堵住。
func (s *dolaBillingSweeper) sweepOnce(ctx context.Context) {
	if s.store == nil || s.bill == nil {
		return
	}

	scanCtx, cancel := context.WithTimeout(ctx, dolaBillingSweepScanTimeout)
	defer cancel()

	now := s.now()
	records, err := s.store.ListUnbilledCompletedTasks(scanCtx, s.batch, now.Add(-s.minAge))
	if err != nil {
		// 上下文取消是正常退出路径，不该刷 error 日志。
		if !errors.Is(err, context.Canceled) {
			slog.Error("dola: 清扫未计费任务失败", "err", err)
		}

		return
	}

	// 没有待处理任务就是最常见的情况（正常流量下客户端自己就扣了），
	// 这里刻意不打日志，避免每分钟一条无意义的 info 噪音。
	for i := range records {
		record := records[i]
		// 二次防御：存储层已经过滤了 status/failed，这里再挡一道，
		// 保证清扫器永远不会去碰失败任务或未完成任务。
		if record.Status != DolaVideoStatusCompleted {
			continue
		}

		// bill 内部走 ClaimBilling，与 HTTP handler 抢同一个 CAS：
		// 谁先抢到谁扣，另一方拿到 claimed=false 直接返回，天然不会重复扣费。
		s.bill(scanCtx, record)
	}
}

// StartBillingSweeper 启动 dola 计费补扣清扫器。
//
// 幂等：内部有 sync.Once 保护，多次调用只生效一次。
//
// 为什么不挂在 wire 的启动流程里：本任务不允许改 wire.go / wire_gen.go，
// 而新增 DI 构造函数同样被禁止。所以这里采用**惰性启动** —— 由 dola 的真实
// 入口（Submit / GetTask）调用 ensureBillingSweeper 触发。
//
// 惰性启动不会漏掉任何需要清扫的任务：一条「已完成但未计费」的任务必然
// 先经过一次 Submit（提交时启动清扫器），之后无论客户端是否轮询，清扫器
// 都已经在跑了。反而比启动即跑更省资源：完全没人用 dola 的部署不会
// 白白每分钟查一次库。
func (s *DolaVideoService) StartBillingSweeper() {
	if s == nil || s.gateway == nil || s.store == nil {
		return
	}

	sweeperStore, ok := s.store.(dolaBillingSweepStore)
	if !ok {
		slog.Warn("dola: 存储层不支持未计费任务扫描，补扣清扫器未启动")

		return
	}

	s.sweeperOnce.Do(func() {
		sweeper := newDolaBillingSweeper(
			sweeperStore,
			s.sweepBillTask,
			dolaBillingSweepInterval,
			dolaBillingSweepBatchSize,
			dolaBillingSweepMinAge,
		)
		// 先发布再启动：这样即使启动瞬间有人调 Stop，也能拿到非 nil 指针并取消。
		s.sweeper.Store(sweeper)
		sweeper.Start()
	})
}

// ensureBillingSweeper 供 dola 入口惰性触发清扫器。
//
// 每次 dola 请求都调它，代价只是一个 sync.Once 的快速路径。
func (s *DolaVideoService) ensureBillingSweeper() {
	if s == nil {
		return
	}
	s.StartBillingSweeper()
}

// StopBillingSweeper 停止补扣清扫器。
//
// 从未启动过时是安全的 no-op。
func (s *DolaVideoService) StopBillingSweeper() {
	if s == nil {
		return
	}

	sweeper := s.sweeper.Load()
	if sweeper == nil {
		return
	}
	sweeper.Stop()
}

// sweepBillTask 是清扫器用的计费入口。
//
// 它必须复用 DolaBillingRecordUsage 而不是自己算钱：
//   - ClaimBilling 的 CAS 只有这一个入口才会调用，HTTP handler 与清扫器
//     因此天然互斥，不需要额外的分布式锁；
//   - 定价口径（模型、时长、分辨率档位）与 HTTP 路径完全一致，不会分叉。
//
// 上下文是「尽力而为」的：任务完成后上游会话可能已经查不回来了，但这不影响
// 计费 —— 计费只需要落库的计费快照（billing_model / billing_resolution /
// created_at_utc_ms），不依赖上游。account 拿不到也只是少了用量归因，不阻断扣费。
func (s *DolaVideoService) sweepBillTask(ctx context.Context, record DolaVideoTaskRecord) {
	// 清扫器没有 HTTP 请求，必须自己把计费主体查回来。
	//
	// 这一步不是可选的：gateway.RecordUsage 在 APIKey / User / Account 任一为 nil
	// 时会跳过整个扣费命令（见 buildUsageBillingCommand），只写一条用量行。
	// 那样等于「记了账但没收钱」，比完全不补扣更糟 —— 后台看着有收入，
	// 用户账上却没扣，月底对账才会炸。所以主体查不到就**放弃这条**并告警，
	// 下一轮还会再捡起来（billed 仍是 false），不会漏扣。
	if record.APIKeyID == nil || *record.APIKeyID <= 0 {
		slog.Error("dola: 补扣跳过——任务未记录 api_key_id，无法确定计费主体", "task_id", record.TaskID)

		return
	}

	loader, ok := s.store.(dolaBillingPrincipalLoader)
	if !ok {
		slog.Error("dola: 补扣跳过——存储层不支持读取计费主体", "task_id", record.TaskID)

		return
	}

	principal, subscription, err := loader.LoadBillingPrincipal(
		ctx, *record.APIKeyID, record.UserID, record.GroupID,
	)
	if err != nil {
		// 常见原因是 API Key 已被删除。此时确实无法计费（没有 key 就没有
		// key 级配额可写），但余额其实是可以扣的 —— 保守起见放弃本轮，
		// 避免在没有归属信息的情况下乱扣。
		slog.Error("dola: 补扣跳过——读取计费主体失败", "task_id", record.TaskID, "err", err)

		return
	}

	billing := &DolaBillingContext{
		APIKey:          principal,
		Subscription:    subscription,
		InboundEndpoint: dolaVideoStatusPath,
		// 定价锚点用提交时刻，与 HTTP 路径保持一致（见 handler 的同名逻辑）。
		PricingAt:   dolaPricingAnchor(record),
		PayloadHash: HashUsageRequestPayload([]byte(record.TaskID)),
	}

	// 账号只是用量归因，拿不到不影响扣费：传 nil 也能记。
	account, _ := s.GetAccountByID(ctx, record.AccountID)

	s.DolaBillingRecordUsage(ctx, billing, record, account, nil)
}

// dolaVideoStatusPath 是 dola 的客户端状态端点。
//
// 清扫器补扣的用量行要标注客户端入口，与 handler 实际观测到的路径保持一致，
// 这样后台按 inbound_endpoint 聚合时不会把补扣行算到别的端点名下。
const dolaVideoStatusPath = "/v1/videos/{request_id}"

// dolaPricingAnchor 返回本任务的定价锚点（提交时刻）。
//
// 与 handler.billCompletedTask 同源：跨时段出片时按提交时刻定价，才能让
// 「谁发起的请求」与「按哪一刻的价结算」保持绑定。
func dolaPricingAnchor(record DolaVideoTaskRecord) time.Time {
	if record.CreatedAtUnixMilli > 0 {
		return time.UnixMilli(record.CreatedAtUnixMilli)
	}

	return time.Now()
}
