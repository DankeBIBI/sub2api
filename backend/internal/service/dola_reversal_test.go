//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeReversalStore 是 dolaReversalStore + dolaInFlightCounter 的内存实现。
//
// ClaimReversal 忠实实现 CAS 语义（reversed=false→true，第二次返回 false），
// 因为「冲正幂等」这个属性完全依赖它 —— 用一个恒真的 fake 测幂等毫无意义。
type fakeReversalStore struct {
	fakeDolaSubmitStore

	mu sync.Mutex

	record DolaVideoTaskRecord
	// getErr 让 GetTask 报错。
	getErr error
	// billed 是原计费行；nil 表示「找不到原计费记录」。
	billed *DolaBilledUsage
	// findErr 让 FindBilledUsageLog 报错。
	findErr error
	// applyErr 让 ApplyDolaReversal 报错。
	applyErr error

	// claimCalls / applyCalls / releaseCalls 记录调用次数。
	claimCalls   int
	applyCalls   int
	releaseCalls int
	// reversed 是 CAS 状态。
	reversed bool
	// applied 累积退回金额。
	applied float64
	// inflight 是 CountUserInflightTasks 返回值。
	inflight int
}

func newFakeReversalStore(record DolaVideoTaskRecord, amount float64) *fakeReversalStore {
	return &fakeReversalStore{
		record: record,
		billed: &DolaBilledUsage{
			RequestID:   StableGrokVideoBillingRequestID(record.TaskID),
			UserID:      record.UserID,
			APIKeyID:    1,
			AccountID:   record.AccountID,
			Model:       "dola-seedance-2.0",
			TotalCost:   amount,
			ActualCost:  amount,
			VideoCount:  1,
			BillingMode: "video",
		},
	}
}

func (f *fakeReversalStore) GetTask(_ context.Context, _ string) (DolaVideoTaskRecord, error) {
	if f.getErr != nil {
		return DolaVideoTaskRecord{}, f.getErr
	}

	return f.record, nil
}

func (f *fakeReversalStore) ClaimReversal(_ context.Context, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.claimCalls++

	// 真实实现的 WHERE 含 billed=true AND reversed=false。
	if !f.record.Billed || f.reversed {
		return false, nil
	}
	f.reversed = true

	return true, nil
}

func (f *fakeReversalStore) ReleaseReversal(_ context.Context, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.releaseCalls++
	f.reversed = false

	return nil
}

func (f *fakeReversalStore) FindBilledUsageLog(_ context.Context, _ string) (*DolaBilledUsage, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	if f.billed == nil {
		return nil, ErrDolaUsageLogNotFound
	}

	return f.billed, nil
}

func (f *fakeReversalStore) ApplyDolaReversal(
	_ context.Context,
	input DolaReversalInput,
) (*DolaReversalResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.applyCalls++

	if f.applyErr != nil {
		return nil, f.applyErr
	}

	f.applied += input.Amount

	return &DolaReversalResult{
		RefundedAmount:    input.Amount,
		NewBalance:        100 - f.applied,
		CompensationLogID: int64(9000 + f.applyCalls),
	}, nil
}

func (f *fakeReversalStore) CountUserInflightTasks(_ context.Context, _ int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.inflight, nil
}

func newReversalTestService(store DolaVideoStore) *DolaVideoService {
	return &DolaVideoService{store: store}
}

func billedTask(taskID string) DolaVideoTaskRecord {
	return DolaVideoTaskRecord{
		TaskID:    taskID,
		UserID:    42,
		AccountID: 7,
		Status:    DolaVideoStatusCompleted,
		Billed:    true,
		Model:     "dola-seedance-2.0",
	}
}

// TestDolaReverseTask_RefundsFullAmount 确认全额退款。
func TestDolaReverseTask_RefundsFullAmount(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_ok"), 1.25)
	svc := newReversalTestService(store)

	outcome, err := svc.DolaReverseTask(context.Background(), "dola_rev_ok")
	require.NoError(t, err)
	require.NotNil(t, outcome)
	require.False(t, outcome.AlreadyReversed)
	require.InDelta(t, 1.25, outcome.RefundedAmount, 1e-9,
		"必须按 actual_cost 全额退回")
	require.Equal(t, 1, store.applyCalls)
	require.InDelta(t, 1.25, store.applied, 1e-9)
}

// TestDolaReverseTask_IsIdempotent 是本次改动第二关键的测试。
//
// 管理员重复点击、脚本重试、两个管理员同时操作 —— 任何一种都只能退一次钱。
// 退两次 = 直接给用户送钱，是最严重的资损。
func TestDolaReverseTask_IsIdempotent(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_idem"), 2.0)
	svc := newReversalTestService(store)

	first, err := svc.DolaReverseTask(context.Background(), "dola_rev_idem")
	require.NoError(t, err)
	require.False(t, first.AlreadyReversed)
	require.InDelta(t, 2.0, first.RefundedAmount, 1e-9)

	// 第二次：已冲正，不应再动钱。
	second, err := svc.DolaReverseTask(context.Background(), "dola_rev_idem")
	require.NoError(t, err)
	require.True(t, second.AlreadyReversed, "重复冲正必须报告 already_reversed")
	require.Zero(t, second.RefundedAmount, "重复冲正不得再退钱")

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Equal(t, 1, store.applyCalls, "补偿流水只能写一次")
	require.InDelta(t, 2.0, store.applied, 1e-9, "累计退款额必须恰好一次")
}

// TestDolaReverseTask_ConcurrentCallsRefundOnce 覆盖并发场景。
//
// 幂等的真正考验是并发：两个管理员在同一毫秒点下按钮。
func TestDolaReverseTask_ConcurrentCallsRefundOnce(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_concurrent"), 3.0)
	svc := newReversalTestService(store)

	const callers = 10

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		refunded float64
	)

	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			outcome, err := svc.DolaReverseTask(context.Background(), "dola_rev_concurrent")
			if err != nil {
				return
			}

			mu.Lock()
			defer mu.Unlock()
			refunded += outcome.RefundedAmount
		}()
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()

	require.InDelta(t, 3.0, refunded, 1e-9,
		"%d 个并发冲正请求，退款总额必须恰好等于原始扣费额", callers)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Equal(t, 1, store.applyCalls, "补偿流水只能写一次")
}

// TestDolaReverseTask_RejectsUnbilledTask 确认未计费任务不可冲正。
//
// 未计费 = 没扣过钱，退款就是凭空给钱。
func TestDolaReverseTask_RejectsUnbilledTask(t *testing.T) {
	record := billedTask("dola_rev_unbilled")
	record.Billed = false
	store := newFakeReversalStore(record, 1.0)
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_unbilled")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrDolaNotReversible)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Zero(t, store.applyCalls, "未计费任务不得退款")
}

// TestDolaReverseTask_RejectsFailedTask 确认失败任务不可冲正。
func TestDolaReverseTask_RejectsFailedTask(t *testing.T) {
	record := billedTask("dola_rev_failed")
	record.Status = DolaVideoStatusFailed
	store := newFakeReversalStore(record, 1.0)
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_failed")
	require.ErrorIs(t, err, ErrDolaNotReversible)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Zero(t, store.applyCalls)
}

// TestDolaReverseTask_RejectsInProgressTask 确认生成中的任务不可冲正。
func TestDolaReverseTask_RejectsInProgressTask(t *testing.T) {
	record := billedTask("dola_rev_inprogress")
	record.Status = DolaVideoStatusInProgress
	store := newFakeReversalStore(record, 1.0)
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_inprogress")
	require.ErrorIs(t, err, ErrDolaNotReversible)
}

// TestDolaReverseTask_MissingUsageLogReleasesClaim 确认找不到原计费行时释放冲正权。
//
// 不释放的话任务会永久停在「已冲正」而钱没退，管理员再也重试不了 ——
// 比直接报错更难恢复。
func TestDolaReverseTask_MissingUsageLogReleasesClaim(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_nolog"), 1.0)
	store.billed = nil
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_nolog")
	require.ErrorIs(t, err, ErrDolaNotReversible)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Equal(t, 1, store.releaseCalls, "失败后必须回滚冲正权")
	require.False(t, store.reversed, "冲正权必须已归还，任务才能重试")
	require.Zero(t, store.applyCalls)
}

// TestDolaReverseTask_ApplyFailureReleasesClaim 确认退款失败时也能重试。
func TestDolaReverseTask_ApplyFailureReleasesClaim(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_applyfail"), 1.0)
	store.applyErr = errors.New("db down")
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_applyfail")
	require.Error(t, err)

	store.mu.Lock()
	require.Equal(t, 1, store.releaseCalls)
	require.False(t, store.reversed)
	store.mu.Unlock()

	// 故障恢复后重试应当成功（证明冲正权确实还回来了）。
	store.mu.Lock()
	store.applyErr = nil
	store.mu.Unlock()

	outcome, err := svc.DolaReverseTask(context.Background(), "dola_rev_applyfail")
	require.NoError(t, err)
	require.False(t, outcome.AlreadyReversed)
	require.InDelta(t, 1.0, outcome.RefundedAmount, 1e-9)
}

// TestDolaReverseTask_ZeroAmountRejected 确认零金额不退款。
func TestDolaReverseTask_ZeroAmountRejected(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_zero"), 0)
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "dola_rev_zero")
	require.ErrorIs(t, err, ErrDolaNotReversible)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Zero(t, store.applyCalls)
}

// TestDolaReverseTask_EmptyTaskIDRejected 确认空 task_id 被拒。
func TestDolaReverseTask_EmptyTaskIDRejected(t *testing.T) {
	store := newFakeReversalStore(billedTask("dola_rev_empty"), 1.0)
	svc := newReversalTestService(store)

	_, err := svc.DolaReverseTask(context.Background(), "   ")
	require.Error(t, err)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Zero(t, store.claimCalls)
}

// TestDolaReverseTask_StoreWithoutReversalSupportDegrades 确认存储层不支持时优雅报错。
func TestDolaReverseTask_StoreWithoutReversalSupportDegrades(t *testing.T) {
	// fakeDolaSubmitStore 不实现冲正方法。
	svc := newReversalTestService(&fakeDolaSubmitStore{})

	_, err := svc.DolaReverseTask(context.Background(), "dola_x")
	require.Error(t, err)
	require.Contains(t, err.Error(), "不支持计费冲正")
}

// TestStableDolaVideoReversalRequestID 确认补偿行 id 派生规则。
//
// 关键：不能对补偿行二次加后缀，否则同一原行可能被写出多条补偿。
func TestStableDolaVideoReversalRequestID(t *testing.T) {
	original := StableGrokVideoBillingRequestID("dola_abc")

	derived := StableDolaVideoReversalRequestID(original)
	require.NotEqual(t, original, derived,
		"补偿行必须用独立 request_id，否则会被唯一约束静默丢弃")
	require.Contains(t, derived, original, "补偿行 id 必须包含原 id 以便对账")

	// 幂等：再派生一次不得继续加后缀。
	require.Equal(t, derived, StableDolaVideoReversalRequestID(derived),
		"对补偿行再次派生必须原样返回")

	require.Empty(t, StableDolaVideoReversalRequestID(""))
}

// ── 透支闸门 ──

func inflightStore(n int) *fakeReversalStore {
	store := newFakeReversalStore(billedTask("dola_inflight"), 1.0)
	store.inflight = n

	return store
}

// TestDolaInFlightLimit_BlocksAtCap 确认达到上限时被拦。
func TestDolaInFlightLimit_BlocksAtCap(t *testing.T) {
	store := inflightStore(dolaMaxInflightTasksPerUser)
	svc := newReversalTestService(store)

	err := svc.checkDolaInFlightLimit(context.Background(), 42)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrDolaInFlightLimit)
	require.Contains(t, err.Error(), "2-3 分钟",
		"错误文案要告诉用户等多久，而不是只说被限流")
}

// TestDolaInFlightLimit_AllowsBelowCap 确认未达上限时放行。
func TestDolaInFlightLimit_AllowsBelowCap(t *testing.T) {
	store := inflightStore(dolaMaxInflightTasksPerUser - 1)
	svc := newReversalTestService(store)

	require.NoError(t, svc.checkDolaInFlightLimit(context.Background(), 42))
}

// TestDolaInFlightLimit_ZeroInflightAllowed 确认空闲用户不受影响。
func TestDolaInFlightLimit_ZeroInflightAllowed(t *testing.T) {
	svc := newReversalTestService(inflightStore(0))

	require.NoError(t, svc.checkDolaInFlightLimit(context.Background(), 42))
}

// TestDolaInFlightLimit_UnsupportedStoreFailsOpen 确认存储层不支持时放行。
//
// 闸门是风险缓解，不是计费前提。为挡透支而把整个平台判死不可接受。
func TestDolaInFlightLimit_UnsupportedStoreFailsOpen(t *testing.T) {
	svc := newReversalTestService(&fakeDolaSubmitStore{})

	require.NoError(t, svc.checkDolaInFlightLimit(context.Background(), 42),
		"不支持统计时必须放行而不是拦截")
}

// ── 编译期断言 ──

var _ dolaReversalStore = (*fakeReversalStore)(nil)
var _ dolaInFlightCounter = (*fakeReversalStore)(nil)
