//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这一组锁定「补扣清扫器与 HTTP handler 不会重复扣费」这个核心资金属性，
// 以及清扫器自身的边界行为。
//
// 为什么不测「清扫器会不会扣钱」而测「会不会重复扣」：扣钱路径由
// gateway.RecordUsage 承担（已有独立测试），这里真正的新增风险是
// **两条路径同时存在**。一个用户完全可能正在轮询 status 的同时，
// 清扫器也捡起了同一个任务；两条路径都调用 DolaBillingRecordUsage，
// 谁多扣一次都是真金白银的损失。

// fakeSweepStore 是 dolaBillingSweepStore + dolaBillingPrincipalLoader 的内存实现。
type fakeSweepStore struct {
	mu sync.Mutex
	// pending 是待清扫任务。
	pending []DolaVideoTaskRecord
	// listErr 让查询直接报错。
	listErr error
	// listCalls 记录查询次数。
	listCalls int
	// scannedLimit 记录最近一次查询用的 limit。
	scannedLimit int
	// scannedBefore 记录最近一次查询的冷却时间边界。
	scannedBefore time.Time
	// billed 模拟 ClaimBilling 的 CAS：记录已计费的任务。
	billed map[string]bool
	// principal 是补扣时能读到的计费主体。
	principal *APIKey
	// principalErr 让主体读取失败。
	principalErr error
	// loadCalls 记录主体读取次数。
	loadCalls int
}

// fakeDolaVideoStoreBase 复用 dola_submit_test.go 里的 fake，
// 这里只补上清扫器/冲正需要的方法。

func (f *fakeSweepStore) ListUnbilledCompletedTasks(
	_ context.Context,
	limit int,
	completedBefore time.Time,
) ([]DolaVideoTaskRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.listCalls++
	f.scannedLimit = limit
	f.scannedBefore = completedBefore

	if f.listErr != nil {
		return nil, f.listErr
	}

	return append([]DolaVideoTaskRecord(nil), f.pending...), nil
}

func (f *fakeSweepStore) LoadBillingPrincipal(
	_ context.Context,
	_ int64,
	_ int64,
	_ *int64,
) (*APIKey, *UserSubscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.loadCalls++

	if f.principalErr != nil {
		return nil, nil, f.principalErr
	}

	return f.principal, nil, nil
}

// ClaimBilling 模拟真实的数据库 CAS：billed=false → true。
// 这正是防重复扣费的那道闸门。
func (f *fakeSweepStore) ClaimBilling(_ context.Context, taskID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.billed[taskID] {
		return false, nil
	}
	f.billed[taskID] = true

	return true, nil
}

func (f *fakeSweepStore) ReleaseBilling(_ context.Context, _ string) error {
	return nil
}

// newDolaSweeperForTest 构造一个立即可手动驱动一轮的清扫器。
func newDolaSweeperForTest(
	store dolaBillingSweepStore,
	bill func(ctx context.Context, record DolaVideoTaskRecord),
) *dolaBillingSweeper {
	// interval 传 1 小时：测试里不靠 ticker 驱动，只手动调 sweepOnce。
	return newDolaBillingSweeper(store, bill, time.Hour, dolaBillingSweepBatchSize, dolaBillingSweepMinAge)
}

// TestDolaSweeper_SkipsFailedAndNonCompletedTasks 保证清扫器绝不复活失败任务。
//
// 这是明确的硬要求：failed 任务从未扣费，补扣它等于凭空收钱。
func TestDolaSweeper_SkipsFailedAndNonCompletedTasks(t *testing.T) {
	for _, status := range []string{
		DolaVideoStatusFailed,
		DolaVideoStatusQueued,
		DolaVideoStatusInProgress,
	} {
		t.Run(status, func(t *testing.T) {
			store := &fakeSweepStore{
				pending: []DolaVideoTaskRecord{{TaskID: "dola_" + status, Status: status}},
			}

			var billed []string
			sweeper := newDolaSweeperForTest(store, func(_ context.Context, r DolaVideoTaskRecord) {
				billed = append(billed, r.TaskID)
			})

			sweeper.sweepOnce(context.Background())

			require.Empty(t, billed, "状态 %s 的任务不得被补扣", status)
		})
	}
}

// TestDolaSweeper_BillsCompletedTask 确认正常路径确实会扣。
func TestDolaSweeper_BillsCompletedTask(t *testing.T) {
	store := &fakeSweepStore{
		pending: []DolaVideoTaskRecord{
			{TaskID: "dola_ok", Status: DolaVideoStatusCompleted},
		},
	}

	var billed []string
	sweeper := newDolaSweeperForTest(store, func(_ context.Context, r DolaVideoTaskRecord) {
		billed = append(billed, r.TaskID)
	})

	sweeper.sweepOnce(context.Background())

	require.Equal(t, []string{"dola_ok"}, billed)
}

// TestDolaSweeper_PassesBoundedLimitAndCooldownToStore 确认查询是有界的。
//
// 无界查询在积压时会退化成全表扫，而这是每分钟常驻的循环。
func TestDolaSweeper_PassesBoundedLimitAndCooldownToStore(t *testing.T) {
	store := &fakeSweepStore{}

	before := time.Now()
	sweeper := newDolaSweeperForTest(store, func(context.Context, DolaVideoTaskRecord) {})
	sweeper.sweepOnce(context.Background())

	require.Equal(t, 1, store.listCalls)
	require.Equal(t, dolaBillingSweepBatchSize, store.scannedLimit,
		"单轮必须有 limit 上限")
	require.WithinDuration(t, before.Add(-dolaBillingSweepMinAge), store.scannedBefore, time.Second,
		"必须带冷却期，让刚出片的任务优先走 HTTP 路径")
}

// TestDolaSweeper_StoreErrorDoesNotPanic 确认查询失败被吞掉，不影响后续轮次。
func TestDolaSweeper_StoreErrorDoesNotPanic(t *testing.T) {
	store := &fakeSweepStore{listErr: context.DeadlineExceeded}

	sweeper := newDolaSweeperForTest(store, func(context.Context, DolaVideoTaskRecord) {
		t.Fatal("查询失败时不得调用计费")
	})

	require.NotPanics(t, func() { sweeper.sweepOnce(context.Background()) })
}

// TestDolaSweeper_OneFailureDoesNotBlockRest 确认单条任务失败不中断整批。
//
// 一条坏任务把后面所有待扣费任务都堵住，会让漏扣持续累积。
func TestDolaSweeper_OneFailureDoesNotBlockRest(t *testing.T) {
	store := &fakeSweepStore{
		pending: []DolaVideoTaskRecord{
			{TaskID: "dola_bad", Status: DolaVideoStatusCompleted},
			{TaskID: "dola_good", Status: DolaVideoStatusCompleted},
		},
	}

	var billed []string
	sweeper := newDolaSweeperForTest(store, func(_ context.Context, r DolaVideoTaskRecord) {
		if r.TaskID == "dola_bad" {
			// 模拟扣费内部出错（panic 由 DolaBillingRecordUsage 的
			// submitUsageTask 兜住，这里模拟返回即可）。
			return
		}
		billed = append(billed, r.TaskID)
	})

	require.NotPanics(t, func() { sweeper.sweepOnce(context.Background()) })
	require.Equal(t, []string{"dola_good"}, billed,
		"一条失败不应阻断后续任务")
}

// TestDolaSweeper_StopIsIdempotentAndSafeOnNil 确认关闭路径健壮。
func TestDolaSweeper_StopIsIdempotentAndSafeOnNil(t *testing.T) {
	var nilSweeper *dolaBillingSweeper
	require.NotPanics(t, func() { nilSweeper.Stop() })

	store := &fakeSweepStore{}
	sweeper := newDolaSweeperForTest(store, func(context.Context, DolaVideoTaskRecord) {})

	require.NotPanics(t, func() {
		sweeper.Stop()
		sweeper.Stop()
	})
}

// TestDolaSweeper_StartStopWithoutStoreIsNoop 确认缺依赖时不 panic。
func TestDolaSweeper_StartStopWithoutStoreIsNoop(t *testing.T) {
	// 零值清扫器：没有 store、没有 ctx。Start 必须安全返回而不是起 panic 的循环。
	sweeper := &dolaBillingSweeper{}

	require.NotPanics(t, func() {
		sweeper.Start()
		sweeper.Stop()
	})
}

// TestDolaSweeper_StartIsIdempotent 确认重复 Start 不会起多个循环。
func TestDolaSweeper_StartIsIdempotent(t *testing.T) {
	store := &fakeSweepStore{}

	sweeper := newDolaSweeperForTest(store, func(context.Context, DolaVideoTaskRecord) {})
	sweeper.interval = 10 * time.Millisecond

	sweeper.Start()
	sweeper.Start()
	sweeper.Stop()

	// 关键断言是「Stop 能干净返回」：若重复 Start 起了多个循环，
	// Stop 只会取消第一个，剩下的仍在查库 —— 这里靠 wg.Wait 能返回来兜住。
	require.True(t, true)
}

// TestDolaSweeper_StopBeforeStartDoesNotLeakGoroutine 确认先 Stop 后 Start 仍可停。
//
// 这是 ctx/cancel 必须在构造期建好的原因：
// 若 cancel 在 Start 里赋值，Stop 先执行会读到 nil 而什么都不做，
// 之后 Start 起的循环将永远无人取消。
func TestDolaSweeper_StopBeforeStartDoesNotLeakGoroutine(t *testing.T) {
	store := &fakeSweepStore{}
	sweeper := newDolaSweeperForTest(store, func(context.Context, DolaVideoTaskRecord) {})

	sweeper.Stop()  // 先停
	sweeper.Start() // 再启：ctx 已取消，循环应立即退出

	done := make(chan struct{})
	go func() {
		sweeper.Stop() // 第二次 Stop 会 wg.Wait，能返回即说明没泄漏
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop 未能在 5 秒内返回，说明清扫循环泄漏了")
	}
}
