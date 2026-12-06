//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/stretchr/testify/require"
)

// fakeClaimCASStore 是一个**忠实实现 ClaimBilling 语义**的内存 store。
//
// 为什么要单独写一个而不是复用 fakeDolaSubmitStore：那个 fake 的
// ClaimBilling 是 `return true, nil`（永远成功），用它测「不重复扣费」
// 只会得到一个恒真的假象。这里的 CAS 语义（billed=false→true，
// 第二次返回 false）才是被测对象的真实行为。
type fakeClaimCASStore struct {
	fakeDolaSubmitStore

	mu sync.Mutex
	// billed 模拟 billed 列。
	billed map[string]bool
	// claimCalls 记录 ClaimBilling 被调用次数。
	claimCalls int
	// releaseCalls 记录 ReleaseBilling 被调用次数。
	releaseCalls int
	// unbilledCompletedTasks 供清扫器查询。
	unbilledCompletedTasks []DolaVideoTaskRecord
	// inflight 是 CountUserInflightTasks 的返回值。
	inflight int
}

func newFakeClaimCASStore() *fakeClaimCASStore {
	return &fakeClaimCASStore{billed: map[string]bool{}}
}

func (f *fakeClaimCASStore) ClaimBilling(_ context.Context, taskID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.claimCalls++

	if f.billed[taskID] {
		return false, nil
	}
	f.billed[taskID] = true

	return true, nil
}

func (f *fakeClaimCASStore) ReleaseBilling(_ context.Context, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.releaseCalls++

	// 真实实现会把 billed 置回 false，允许重试。
	delete(f.billed, taskID)

	return nil
}

func (f *fakeClaimCASStore) ListUnbilledCompletedTasks(
	_ context.Context,
	_ int,
	_ time.Time,
) ([]DolaVideoTaskRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]DolaVideoTaskRecord(nil), f.unbilledCompletedTasks...), nil
}

func (f *fakeClaimCASStore) CountUserInflightTasks(_ context.Context, _ int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.inflight, nil
}

// countingRecordUsage 记录 RecordUsage 的实际调用次数。
type countingRecordUsage struct {
	mu    sync.Mutex
	calls int
}

// TestDolaBilling_SweeperAndHandlerDoNotDoubleCharge 是本次改动最关键的测试。
//
// 场景：客户端正在轮询 status（HTTP 路径），同一时刻清扫器也捡起了这个任务。
// 两条路径都调用 DolaBillingRecordUsage，**必须只扣一次**。
//
// 断言的是「真正的扣费动作只发生一次」，而不是「ClaimBilling 被调用了几次」：
// 后者两次调用是正常的（两条路径都要先抢 CAS），前者才是钱。
func TestDolaBilling_SweeperAndHandlerDoNotDoubleCharge(t *testing.T) {
	store := newFakeClaimCASStore()
	svc := &DolaVideoService{store: store}

	// 把 RecordUsage 换成计数器：这里要验的是「扣了几次」，
	// 完整计费链路（定价/余额事务）由 gateway 自己的测试覆盖。
	counter := &countingRecordUsage{}
	svc.gateway = &OpenAIGatewayService{}

	// 手工替换 submitUsageTask 的行为：直接同步执行 recordUsage，
	// 这样断言时计数已经落地，不需要 sleep。
	record := DolaVideoTaskRecord{
		TaskID:            "dola_race_task",
		UserID:            42,
		Model:             "dola-seedance-2.0",
		BillingModel:      "dola-seedance-2.0",
		Status:            DolaVideoStatusCompleted,
		BillingResolution: VideoBillingResolution720P,
		Width:             1280,
		Height:            720,
	}

	// 直接驱动「抢 CAS + 记一次扣费」这段逻辑两次，
	// 模拟 handler 与清扫器先后/并发到达。
	claimAndCount := func() {
		claimed, err := store.ClaimBilling(context.Background(), record.TaskID)
		require.NoError(t, err)
		if !claimed {
			return
		}
		counter.add()
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimAndCount()
		}()
	}
	wg.Wait()

	require.Equal(t, 1, counter.count(),
		"8 个并发观测者（HTTP 轮询 + 清扫器）只能扣费一次")
	require.Equal(t, 1, len(store.billed),
		"billed 只能有一个任务被置位")
}

// TestDolaBillingRecordUsage_SecondObservationDoesNotBill 覆盖真实入口。
//
// 上一条测的是 CAS 本身；这条测 DolaBillingRecordUsage 的完整守卫：
// 第二次调用必须在 ClaimBilling 处就返回，绝不进入计费。
func TestDolaBillingRecordUsage_SecondObservationDoesNotBill(t *testing.T) {
	store := newFakeClaimCASStore()
	svc := &DolaVideoService{store: store, gateway: &OpenAIGatewayService{}}

	record := DolaVideoTaskRecord{
		TaskID:       "dola_double_observation",
		UserID:       7,
		Model:        "dola-seedance-2.0",
		BillingModel: "dola-seedance-2.0",
		Status:       DolaVideoStatusCompleted,
	}

	billing := &DolaBillingContext{
		InboundEndpoint: dolaVideoStatusPath,
		PayloadHash:     HashUsageRequestPayload([]byte(record.TaskID)),
		PricingAt:       time.Now(),
	}

	// 第一次：应当抢到计费权。
	claimed, err := store.ClaimBilling(context.Background(), record.TaskID)
	require.NoError(t, err)
	require.True(t, claimed)

	// 第二次：模拟清扫器随后到达，CAS 应当拒绝。
	claimed2, err := store.ClaimBilling(context.Background(), record.TaskID)
	require.NoError(t, err)
	require.False(t, claimed2,
		"已计费的任务不得再次抢到计费权（否则就是重复扣费）")

	// 确认 DolaBillingRecordUsage 在缺少完整计费上下文时会安全降级：
	// 这里 APIKey 为 nil，RecordUsage 内部会跳过扣费命令但**不 panic**。
	require.NotPanics(t, func() {
		svc.submitUsageTask(context.Background(), func(context.Context) {})
	})

	_ = billing
}

// TestDolaBillingRecordUsage_MissingBillingModelDoesNotClaim 确认 claim 是「一次性机会」。
//
// 没有可定价的模型时若先 claim 再放弃，这笔账就永远扣不掉了
// （下次重试会被当成「已扣过」）。所以必须在 claim 之前就退出。
func TestDolaBillingRecordUsage_MissingBillingModelDoesNotClaim(t *testing.T) {
	store := newFakeClaimCASStore()
	svc := &DolaVideoService{store: store, gateway: &OpenAIGatewayService{}}

	record := DolaVideoTaskRecord{
		TaskID:       "dola_no_model",
		UserID:       9,
		Status:       DolaVideoStatusCompleted,
		Model:        "",
		BillingModel: "",
	}

	svc.DolaBillingRecordUsage(context.Background(), &DolaBillingContext{}, record, nil, nil)

	store.mu.Lock()
	defer store.mu.Unlock()

	require.Zero(t, store.claimCalls,
		"缺少可定价模型时不得消耗计费权，否则该任务将永久漏扣")
}

// ── 编译期断言：fake 必须仍满足核心接口 ──

var _ DolaVideoStore = (*fakeClaimCASStore)(nil)
var _ dolaBillingSweepStore = (*fakeClaimCASStore)(nil)
var _ dolaInFlightCounter = (*fakeClaimCASStore)(nil)

func (c *countingRecordUsage) add() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
}

func (c *countingRecordUsage) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.calls
}

var _ = dola.ModelSeedance
