//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/stretchr/testify/require"
)

// 这一组锁定「终端用户能看到的 dola 额度视图」。
//
// 核心约束是**不泄漏**：账号 id、账号名、单账号余量都是平台运营信息，
// 按账号粒度暴露等于告诉用户平台有几个 dola 号、各自还剩几次。
// 因此这里既测「数字对」，也测「不该出现的字段确实没出现」。

// fakeCapacityStore 支持按账号返回不同的当日用量。
type fakeCapacityStore struct {
	fakeDolaSubmitStore

	// counts 是 accountID → upstreamModel → 已用次数。
	counts map[int64]map[string]int
	// err 让统计报错。
	err error
	// inflight 是 CountUserInflightTasks 返回值。
	inflight int
}

func (f *fakeCapacityStore) DolaDailyUsageCounts(
	_ context.Context,
	accountID int64,
	_ string,
) (map[string]int, error) {
	if f.err != nil {
		return nil, f.err
	}

	return f.counts[accountID], nil
}

func (f *fakeCapacityStore) CountUserInflightTasks(_ context.Context, _ int64) (int, error) {
	return f.inflight, nil
}

func newCapacityService(store DolaVideoStore, accounts []Account) *DolaVideoService {
	return &DolaVideoService{
		store: store,
		pool:  &fakeDolaSubmitPool{accounts: accounts},
	}
}

// TestDolaCapacity_AggregatesAcrossReadyAccounts 确认额度按可用账号聚合。
//
// 共享池口径：两个账号 = 8 点，扣掉 1+2 = 3 点，剩 5 点。
// **两个模型的 limit/used/remaining 必须完全相同** —— 它们花的是同一个池子。
func TestDolaCapacity_AggregatesAcrossReadyAccounts(t *testing.T) {
	store := &fakeCapacityStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 1}, // 2.0 ×1 = 1 点
		2: {dola.ModelSeedance: 2}, // 2.0 ×2 = 2 点
	}}
	svc := newCapacityService(store, []Account{readyDolaAccount(1), readyDolaAccount(2)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, capacity)

	byModel := map[string]DolaModelCapacity{}
	for _, m := range capacity.Models {
		byModel[m.Model] = m
	}

	twoPointZero, ok := byModel["dola-seedance-2.0"]
	require.True(t, ok, "必须包含 2.0 档位")
	require.Equal(t, 3, twoPointZero.Used, "两个账号的点数要相加（1+2）")
	require.Equal(t, 8, twoPointZero.Limit, "共享池 = 4 点 × 2 个账号")
	require.Equal(t, 5, twoPointZero.Remaining)
	require.True(t, twoPointZero.Available)
	require.Equal(t, DolaPointCostSeedance20, twoPointZero.PointCost)

	twoPointFive, ok := byModel["dola-seedance-2.5"]
	require.True(t, ok)
	require.Equal(t, DolaPointCostSeedance25, twoPointFive.PointCost)
	// 共享池下 2.5 不再有自己的 2 次桶：它和 2.0 花的是同一批点数。
	require.Equal(t, twoPointZero.Limit, twoPointFive.Limit,
		"共享池：两个模型的 limit 必须相同")
	require.Equal(t, twoPointZero.Used, twoPointFive.Used,
		"共享池：已用点数是跨模型求和，不分模型")
	require.Equal(t, twoPointZero.Remaining, twoPointFive.Remaining,
		"共享池：剩余点数不分模型")
	require.True(t, twoPointFive.Available, "剩 5 点 ≥ 2 点，还能出一条 2.5")
}

// TestDolaCapacity_SharingPoolBlocksExpensiveModel 是本组最关键的一条。
//
// 场景：账号当天 4 点全被 2.0 用完（4 × 1 点 = 4 点），池子空了。
//
// 旧模型（每模型独立桶）下，2.5 的桶还是满的 → 界面显示
// 「2.5 剩 2 次，可用」→ 用户提交 → 上游 0 秒拒，白烧一次额度。
// 共享池模型下，2.5 必须同样显示不可用。
func TestDolaCapacity_SharingPoolBlocksExpensiveModel(t *testing.T) {
	store := &fakeCapacityStore{counts: map[int64]map[string]int{
		// 4 条 2.0 × 1 点 = 4 点，正好打满共享池。
		1: {dola.ModelSeedance: DolaDailyPoints / DolaPointCostSeedance20},
	}}
	svc := newCapacityService(store, []Account{readyDolaAccount(1)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)

	byModel := map[string]DolaModelCapacity{}
	for _, m := range capacity.Models {
		byModel[m.Model] = m
	}

	// 池子被 2.0 用空，2.5 必须一起下架 —— 这正是旧模型会漏掉的那一步。
	twoPointFive, ok := byModel["dola-seedance-2.5"]
	require.True(t, ok)
	require.Zero(t, twoPointFive.Remaining)
	require.False(t, twoPointFive.Available,
		"池子已被 2.0 用空，2.5 不得因为「自己的桶还满着」而显示可提交")
}

// TestDolaCapacity_PartialPoolGatesByPointCost 锁定 available 的判据。
//
// 剩 1 点时：2.0（1 点）能提交，2.5（2 点）不能。
// 判据是 remaining >= PointCost，不是 remaining > 0 —— 后者会让 2.5
// 在只剩 1 点时仍显示可用，提交后必被上游拒。
func TestDolaCapacity_PartialPoolGatesByPointCost(t *testing.T) {
	store := &fakeCapacityStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 3}, // 用掉 3 点，剩 1 点
	}}
	svc := newCapacityService(store, []Account{readyDolaAccount(1)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)

	byModel := map[string]DolaModelCapacity{}
	for _, m := range capacity.Models {
		byModel[m.Model] = m
	}

	require.Equal(t, 1, byModel["dola-seedance-2.0"].Remaining)
	require.True(t, byModel["dola-seedance-2.0"].Available, "剩 1 点够 2.0 的 1 点")
	require.Equal(t, 1, byModel["dola-seedance-2.5"].Remaining)
	require.False(t, byModel["dola-seedance-2.5"].Available, "剩 1 点不够 2.5 的 2 点")
}

// TestDolaCapacity_ExhaustedWhenAllUsed 确认用尽时标记为不可提交。
func TestDolaCapacity_ExhaustedWhenAllUsed(t *testing.T) {
	store := &fakeCapacityStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: DolaDailyPoints / DolaPointCostSeedance20},
	}}
	svc := newCapacityService(store, []Account{readyDolaAccount(1)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)

	for _, m := range capacity.Models {
		if m.Model == "dola-seedance-2.0" {
			require.Equal(t, 0, m.Remaining)
			require.False(t, m.Available)
		}
	}
}

// TestDolaCapacity_NoReadyAccountsBlocksSubmit 确认无可用账号时明确告知。
func TestDolaCapacity_NoReadyAccountsBlocksSubmit(t *testing.T) {
	svc := newCapacityService(&fakeCapacityStore{}, nil)

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, capacity.SubmitBlocked)
	require.Contains(t, capacity.SubmitBlockedReason, "管理员")
}

// TestDolaCapacity_ExcludesUnreadyAccounts 确认不可用账号不计入额度。
//
// 号都登录态过期了，它的额度对用户毫无意义；算进去只会让用户以为
// 还能生成，一提交就被拒。
func TestDolaCapacity_ExcludesUnreadyAccounts(t *testing.T) {
	stopped := Account{ID: 9, Name: "dead", Platform: PlatformDola, Status: StatusDisabled}

	svc := newCapacityService(&fakeCapacityStore{}, []Account{stopped})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, capacity.SubmitBlocked,
		"只有停用账号时不应报出任何可用额度")
}

// TestDolaCapacity_StatsFailureIsOptimistic 确认统计失败不谎报「用尽」。
//
// 少算 used = 偏乐观（用户以为还有额度），反过来会让用户以为额度没了
// 而放弃尝试。真正的闸门在提交路径上，不靠这个视图拦截。
func TestDolaCapacity_StatsFailureIsOptimistic(t *testing.T) {
	store := &fakeCapacityStore{err: errors.New("db down")}
	svc := newCapacityService(store, []Account{readyDolaAccount(1)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)

	for _, m := range capacity.Models {
		require.Equal(t, 0, m.Used)
		require.Greater(t, m.Remaining, 0, "统计失败时不得谎报额度用尽")
	}
}

// TestDolaCapacity_PoolErrorPropagates 确认账号池读失败会报错。
func TestDolaCapacity_PoolErrorPropagates(t *testing.T) {
	svc := &DolaVideoService{
		store: &fakeCapacityStore{},
		pool:  &fakeDolaSubmitPool{listErr: errors.New("pool down")},
	}

	_, err := svc.DolaCapacity(context.Background(), nil)
	require.Error(t, err)
}

// TestDolaCapacity_DoesNotExposeAccountIdentifiers 是防泄漏的回归锁。
//
// 一旦有人「顺手」把账号明细加进响应，这里会立刻失败。
func TestDolaCapacity_DoesNotExposeAccountIdentifiers(t *testing.T) {
	store := &fakeCapacityStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 1},
	}}
	svc := newCapacityService(store, []Account{readyDolaAccount(1)})

	capacity, err := svc.DolaCapacity(context.Background(), nil)
	require.NoError(t, err)

	// DTO 里只有这些字段；用反射确认没有任何 account 相关字段混进来。
	raw := marshalCapacityForTest(t, capacity)
	for _, forbidden := range []string{"account_id", "accountId", "cookie", "device"} {
		require.NotContains(t, raw, forbidden,
			"额度视图不得泄漏账号级信息（%s）", forbidden)
	}
}

// marshalCapacityForTest 把额度视图序列化成 JSON，供防泄漏断言使用。
func marshalCapacityForTest(t *testing.T, capacity *DolaCapacity) string {
	t.Helper()

	raw, err := json.Marshal(capacity)
	require.NoError(t, err)

	return string(raw)
}

// TestDolaUserInflight 确认在飞数按 user_id 统计并容错。
func TestDolaUserInflight(t *testing.T) {
	store := &fakeCapacityStore{inflight: 2}
	svc := newCapacityService(store, nil)

	require.Equal(t, 2, svc.DolaUserInflight(context.Background(), 42))

	// 不支持统计的存储层返回 0 而不是报错。
	plain := &DolaVideoService{store: &fakeDolaSubmitStore{}}
	require.Equal(t, 0, plain.DolaUserInflight(context.Background(), 42))
}

// TestDolaNextUTCDayStart 确认重置时刻是下一个 UTC 零点。
func TestDolaNextUTCDayStart(t *testing.T) {
	now := time.Date(2026, 3, 15, 23, 30, 0, 0, time.UTC)
	got := dolaNextUTCDayStart(now)

	require.Equal(t, time.Date(2026, 3, 16, 0, 0, 0, 0, time.UTC), got)
	require.True(t, got.After(now))
}
