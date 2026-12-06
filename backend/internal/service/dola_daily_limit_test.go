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

// fakeDolaQuotaCounter 是 dolaDailyQuotaCounter 的内存实现。
type fakeDolaQuotaCounter struct {
	mu     sync.Mutex
	counts map[int64]map[string]int
	// fail 为 true 时统计查询直接报错，用于验证降级路径。
	fail bool
	// failAccounts 只让指定账号的查询报错，用于验证「个别号查不到」的降级。
	failAccounts map[int64]bool
	// written 记录写回 extra 的次数。
	written int
	// lastExtra 是最后一次写回的内容。
	lastExtra map[string]any
}

func newFakeDolaQuotaCounter() *fakeDolaQuotaCounter {
	return &fakeDolaQuotaCounter{
		counts:       map[int64]map[string]int{},
		failAccounts: map[int64]bool{},
	}
}

func (f *fakeDolaQuotaCounter) DolaDailyUsageCounts(
	_ context.Context,
	accountID int64,
	day string,
) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.fail || f.failAccounts[accountID] {
		return nil, context.DeadlineExceeded
	}

	// day 不参与匹配：调用方已把日期切分在 SQL 条件里，
	// 这里只按账号 + 模型返回累计值，跨日重置由调用方的日期口径保证。
	out := map[string]int{}
	for model, count := range f.counts[accountID] {
		out[model] = count
	}

	return out, nil
}

func (f *fakeDolaQuotaCounter) RecordDolaDailyUsage(
	_ context.Context,
	accountID int64,
	upstreamModel string,
	_ string,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.counts[accountID] == nil {
		f.counts[accountID] = map[string]int{}
	}
	f.counts[accountID][upstreamModel]++

	return nil
}

func (f *fakeDolaQuotaCounter) UpdateDolaCheckResult(
	_ context.Context,
	_ int64,
	extra map[string]any,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.written++
	f.lastExtra = extra

	return nil
}

func TestDolaDailyLimitPerModel(t *testing.T) {
	// dola 的额度是**共享点池**而不是各模型独立桶：单账号单日共 DolaDailyPoints(4) 点，
	// 每个模型按自己的点成本从这一个池子里扣。
	//
	// 因此这里断言的是「点成本」而不是「每日条数上限」。条数上限是推导量
	// （DolaDailyPoints ÷ 点成本 = 2.0→4、2.5→2），只用于后台展示；
	// 判定能否提交走的是 dolaDailyQuotaState.canServe 的 remaining >= cost。
	require.Equal(t, DolaPointCostSeedance20, dolaDailyPointCostFor(dola.ModelSeedance))
	require.Equal(t, DolaPointCostSeedance25, dolaDailyPointCostFor(dola.ModelSeedance25))
	require.Equal(t, 0, dolaDailyPointCostFor("unknown-model"),
		"未登记模型成本为 0，调用方据此判定不限额、不参与共享池扣减")

	// 共享池不变式：2.5 单条吃掉 2 点的点数必须比 2.0 的 1 点多，
	// 否则「剩余 1 点」时两者都会被放行，2.5 就会撞上游拒绝。
	require.Greater(t, dolaDailyPointCostFor(dola.ModelSeedance25), dolaDailyPointCostFor(dola.ModelSeedance))

	// 推导出的展示用条数上限：2.0 = 4/1 = 4，2.5 = 4/2 = 2。
	require.Equal(t, 4, DolaDailyPoints/DolaPointCostSeedance20)
	require.Equal(t, 2, DolaDailyPoints/DolaPointCostSeedance25)
}

func TestDolaDailyPointsUsedSharedPool(t *testing.T) {
	// 跨模型求和：2.0 一条(1点) + 2.5 一条(2点) = 3 点。
	// 这是共享池的核心 —— 两个模型的消耗必须加到一起，
	// 各算各的会以为还剩 4 点，实际只剩 1 点。
	require.Equal(t, 3, dolaDailyPointsUsed(map[string]int{
		dola.ModelSeedance:   1,
		dola.ModelSeedance25: 1,
	}))

	// 未登记模型不计点：宁可少算（上游多拒一次）也不能凭空多扣
	// （把用户还没用过的额度判死）。
	require.Equal(t, 1, dolaDailyPointsUsed(map[string]int{
		dola.ModelSeedance: 1,
		"unknown-model":    99,
	}))

	// 负数与 0 一律跳过，避免脏数据把已用点数算成负的。
	require.Equal(t, 1, dolaDailyPointsUsed(map[string]int{
		dola.ModelSeedance:   1,
		dola.ModelSeedance25: -5,
	}))
}

func TestDolaDailyQuotaStateCanServeUsesRemainingNotUsed(t *testing.T) {
	// 共享池下判定必须是 remaining >= cost，不能是 used >= limit。
	// 「还剩 1 点」时：2.0（1 点）能提交，2.5（2 点）必须被拦。
	onlyOneLeft := dolaDailyQuotaState{limit: DolaDailyPoints, used: 3, remaining: 1}

	require.True(t, onlyOneLeft.canServe(), "2.0 成本 1 点，剩 1 点应放行")
	require.False(t, (dolaDailyQuotaState{
		limit: DolaDailyPoints, used: 3, remaining: 1, cost: DolaPointCostSeedance25,
	}).canServe(), "2.5 成本 2 点，剩 1 点必须拦下，否则白白消耗一次上游拒")
}

func TestDolaUsageDayIsUTC(t *testing.T) {
	// 跨 UTC 零点必须切到新的一天：这是「次日自动刷新」的实现基础。
	justBefore := time.Date(2026, 10, 1, 23, 59, 59, 0, time.UTC)
	justAfter := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)

	require.Equal(t, "2026-10-01", dolaUsageDay(justBefore))
	require.Equal(t, "2026-10-02", dolaUsageDay(justAfter))

	// 本地时区偏移不得影响统计日：容器 TZ 不固定。
	east := justBefore.In(time.FixedZone("UTC+8", 8*3600))
	require.Equal(t, "2026-10-01", dolaUsageDay(east))
}

func TestFilterDolaDailyQuotaSkipsExhausted(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// 账号 1 已用满 4 次，账号 2 只用了 1 次，账号 3 一次没用。
	counter.counts[1] = map[string]int{dola.ModelSeedance: 4}
	counter.counts[2] = map[string]int{dola.ModelSeedance: 1}

	candidates := []Account{{ID: 1}, {ID: 2}, {ID: 3}}
	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now())

	require.Len(t, got, 2)
	// 剩余额度多的排前面：账号 3 剩 4 次，账号 2 剩 3 次。
	// 底层顺序是 1、2、3，排序前这里会是 [2, 3]；现在 [3, 2]。
	require.Equal(t, int64(3), got[0].ID)
	require.Equal(t, int64(2), got[1].ID)
}

// TestFilterDolaDailyQuotaPrefersLargestRemaining 钉住「剩余额度优先」这条策略。
//
// 调用方取 available[0] 去提交，所以排在前面的号会先被消耗。池子里每个号
// 的单日上限相同（2.0=4、2.5=2），因此按剩余额度降序才能让整池的当日总产出最大；
// 否则会先把第一个号榨干再动第二个，而此期间后面那些号的额度在白白过期。
func TestFilterDolaDailyQuotaPrefersLargestRemaining(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// seedance_v2.5 上限 2 次：账号 4 用满，账号 2 用 1 次，账号 1/3 都没用过。
	counter.counts[2] = map[string]int{dola.ModelSeedance25: 1}
	counter.counts[4] = map[string]int{dola.ModelSeedance25: 2}

	candidates := []Account{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}}
	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now())

	// 账号 4 被滤掉（已用尽）；1 和 3 剩余相同，稳定排序下保持底层先后。
	require.Equal(t, []int64{1, 3, 2}, accountIDs(got))
}

// TestFilterDolaDailyQuotaSpreadsAcrossPool 模拟「4 个号各剩 2 次，连续提交 4 次」
// 的真实场景：每次都应该落到当前剩余最多的号上，从而把 4 次机会吃满，
// 而不是全部打在同一个号上被上游拒。
func TestFilterDolaDailyQuotaSpreadsAcrossPool(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	candidates := []Account{{ID: 1}, {ID: 2}}

	used := map[int64]int{}
	for i := 0; i < 4; i++ {
		got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now())
		require.NotEmpty(t, got, "第 %d 次提交时不该出现全池用尽", i+1)

		// 模拟 RecordDolaDailyUsage：被选中的号用掉一次。
		used[got[0].ID]++
		counter.counts[got[0].ID] = map[string]int{dola.ModelSeedance25: used[got[0].ID]}
	}

	// 4 次提交摊在 2 个号上 = 2 + 2，各打满当日上限，无一被浪费。
	require.Equal(t, map[int64]int{1: 2, 2: 2}, used)
}

// TestFilterDolaDailyQuotaKeepsStableOrderOnTie 保证同剩余额度时顺序确定，
// 避免「同样输入不同结果」这种极难排查的问题。
// TestFilterDolaDailyQuotaKeepsStableOrderOnTie 保证同剩余额度时顺序确定，
// 避免「同样输入不同结果」这类极难排查的问题。
//
// 局限（写下来是为了别有人误以为它能防住非稳定排序）：Go 的 sort 对长度 < 12
// 的切片走插入排序，本身稳定，所以本用例分不出 sort.Slice 与 sort.SliceStable。
// 它锁的是「当前实现下同分保持底层顺序」这个**行为契约**——将来换了实现或改动
// 排序代码导致顺序漂移，这里会红。真正防丢号/防重复的是下面那条排列守恒用例。
func TestFilterDolaDailyQuotaKeepsStableOrderOnTie(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	candidates := []Account{{ID: 7}, {ID: 5}, {ID: 9}}

	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now())

	require.Equal(t, []int64{7, 5, 9}, accountIDs(got))
}

// TestFilterDolaDailyQuotaPreservesSetInvariant 守住最重要的一条不变量：
// 输出必须**恰好**是「输入减去用尽的号」的一个排列——不丢号、不重复、不凭空造。
//
// 这条与排序策略无关：无论按什么顺序排、是否稳定，结果集合都必须守恒。
// 账号池是钱账相关路径，凭空多出一个号会重复扣额度，丢号则会让整个池子判死。
func TestFilterDolaDailyQuotaPreservesSetInvariant(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// 上限 4：ID 2 用满被滤掉；其余各不相同，用来暴露顺序变化。
	counter.counts[2] = map[string]int{dola.ModelSeedance: 4}
	counter.counts[3] = map[string]int{dola.ModelSeedance: 3}
	counter.counts[5] = map[string]int{dola.ModelSeedance: 1}
	// ID 1、4、6、7 无记录 -> remaining 4
	// ID 8 查询失败 -> remaining -1，但必须保留
	counter.failAccounts[8] = true

	candidates := []Account{
		{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}, {ID: 5}, {ID: 6}, {ID: 7}, {ID: 8},
	}

	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now())
	gotIDs := accountIDs(got)

	// 用尽的那个号必须消失。
	require.NotContains(t, gotIDs, int64(2))
	// 长度守恒：只少一个。
	require.Len(t, got, len(candidates)-1)
	// 集合守恒：剩下的正好是输入去掉 2。
	require.ElementsMatch(t, []int64{1, 3, 4, 5, 6, 7, 8}, gotIDs)
	// 且元素唯一：防「重复一个 + 漏掉一个」这种互相抵消的错误。
	seen := map[int64]bool{}
	for _, id := range gotIDs {
		require.False(t, seen[id], "账号 %d 出现重复", id)
		seen[id] = true
	}
}

// TestFilterDolaDailyQuotaRanksUnknownLast 额度查询失败的号 remaining 为 -1：
// 不能被当成「剩得最多」而优先占用，但也不能因此丢号。
func TestFilterDolaDailyQuotaRanksUnknownLast(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.counts[1] = map[string]int{dola.ModelSeedance25: 1} // remaining 1
	counter.counts[2] = map[string]int{dola.ModelSeedance25: 0} // remaining 2
	counter.failAccounts[3] = true                              // remaining -1（未知）

	candidates := []Account{{ID: 1}, {ID: 2}, {ID: 3}}
	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now())

	// 未知额度排最后，但仍在候选里 —— 单号可用时它就是唯一选择。
	require.Equal(t, []int64{2, 1, 3}, accountIDs(got))
}

// TestFilterDolaDailyQuotaSharesPointsAcrossModels 钉死「共享池」这条建模。
//
// 曾经按各模型独立桶建模（2.0 给 4 条、2.5 给 2 条），失败方向很坏：
// 本地会放行 6 个任务，上游只有 4 点，于是第 3 个任务开始就被拒
// （710022002）—— 用户的稀缺额度拿去撞墙，而本地已扣账、落了任务行、
// 可能还计了费。现在是 4 点共享池，跨模型消耗必须加到一起判定。
func TestFilterDolaDailyQuotaSharesPointsAcrossModels(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// 2.0 已用 2 条(2点) + 2.5 已用 1 条(2点) = 4 点，池子正好见底。
	counter.counts[1] = map[string]int{
		dola.ModelSeedance:   2,
		dola.ModelSeedance25: 1,
	}

	candidates := []Account{{ID: 1}}

	// 池子空了：2.0 只差 1 点也放不进去。
	require.Empty(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now()))
	// 旧独立桶模型在这里会放行 2.5（它自己才用了 1/2），共享池必须拦。
	require.Empty(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now()))
}

func TestFilterDolaDailyQuotaKeepsCheaperModelWhenPoolRunsLow(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// 2.0 用 3 条(3点)，池子剩 1 点。
	counter.counts[1] = map[string]int{dola.ModelSeedance: 3}

	candidates := []Account{{ID: 1}}

	// 剩 1 点：2.0 成本 1 点，刚好够 → 放行。
	require.Len(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now()), 1)
	// 同一时刻 2.5 成本 2 点 > 剩余 1 点 → 必须拦。
	// 这条正是 canServe 用 remaining >= cost 而非 used >= limit 的意义。
	require.Empty(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now()))
}

func TestFilterDolaDailyQuotaKeepsAllOnReadFailure(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.fail = true

	candidates := []Account{{ID: 1}, {ID: 2}}
	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now())

	// 统计失败按「不限额」处理：宁可多提交一次让上游拒，
	// 也不能因为一次查询失败把整个账号池判死。
	require.Len(t, got, 2)
}

func TestFilterDolaDailyQuotaUnknownModelNoLimit(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.counts[1] = map[string]int{"unknown-model": 999}

	candidates := []Account{{ID: 1}}
	require.Len(t, filterDolaDailyQuota(context.Background(), counter, candidates, "unknown-model", time.Now()), 1)
}

func TestLoadDolaQuotaMarkerFlagsExhausted(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.counts[7] = map[string]int{dola.ModelSeedance: 4}

	loadDolaQuotaMarker(context.Background(), counter, counter, 7, time.Now())

	require.Equal(t, 1, counter.written)
	require.Equal(t, true, counter.lastExtra[dolaExtraKeyQuotaExhausted])

	used, ok := counter.lastExtra[dolaExtraKeyQuotaUsedMap].(map[string]any)
	require.True(t, ok)
	require.Equal(t, 4, used[dola.ModelSeedance])
}

func TestLoadDolaQuotaMarkerNotExhausted(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.counts[7] = map[string]int{dola.ModelSeedance: 2}

	loadDolaQuotaMarker(context.Background(), counter, counter, 7, time.Now())

	require.Equal(t, false, counter.lastExtra[dolaExtraKeyQuotaExhausted])
}

func TestLoadDolaQuotaMarkerSkipsWriteOnReadFailure(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.fail = true

	loadDolaQuotaMarker(context.Background(), counter, counter, 7, time.Now())

	// 统计失败时不能写「未用尽」的假标记：那会让管理员以为号还好，
	// 实际提交仍会被跳过。
	require.Equal(t, 0, counter.written)
}

func TestLoadDolaQuotaMarkerNilPortsAreSafe(t *testing.T) {
	// 降级路径：store 尚未实现写端口时不能 panic。
	counter := newFakeDolaQuotaCounter()

	loadDolaQuotaMarker(context.Background(), counter, nil, 1, time.Now())
	loadDolaQuotaMarker(context.Background(), nil, counter, 1, time.Now())

	require.Equal(t, 0, counter.written)
}

func TestRefreshQuotaMarkersWritesEveryAccount(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	counter.counts[1] = map[string]int{dola.ModelSeedance: 1}
	counter.counts[2] = map[string]int{dola.ModelSeedance: 4}

	RefreshQuotaMarkers(
		context.Background(),
		counter,
		counter,
		[]Account{{ID: 1}, {ID: 2}},
		time.Now(),
	)

	require.Equal(t, 2, counter.written)
}

func TestDolaExtraMarkerShape(t *testing.T) {
	marker := dolaQuotaMarker{
		Day:       "2026-10-01",
		Used:      map[string]int{dola.ModelSeedance: 3, dola.ModelSeedance25: 1},
		Limits:    map[string]int{dola.ModelSeedance: 4, dola.ModelSeedance25: 2},
		Exhausted: false,
	}

	extra := dolaExtraMarker(marker)

	require.Equal(t, "2026-10-01", extra[dolaExtraKeyQuotaDay])
	require.IsType(t, map[string]any{}, extra[dolaExtraKeyQuotaUsedMap])
	require.IsType(t, map[string]any{}, extra[dolaExtraKeyQuotaLimitsMap])
	require.Equal(t, false, extra[dolaExtraKeyQuotaExhausted])
	require.IsType(t, int64(0), extra[dolaExtraKeyQuotaUpdatedAt])
}
