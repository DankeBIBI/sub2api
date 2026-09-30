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
	// written 记录写回 extra 的次数。
	written int
	// lastExtra 是最后一次写回的内容。
	lastExtra map[string]any
}

func newFakeDolaQuotaCounter() *fakeDolaQuotaCounter {
	return &fakeDolaQuotaCounter{counts: map[int64]map[string]int{}}
}

func (f *fakeDolaQuotaCounter) DolaDailyUsageCounts(
	_ context.Context,
	accountID int64,
	day string,
) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.fail {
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
	// 上游硬上限：seedance 2.0 每天 4 条，2.5 每天 2 条。
	// 数值来自 image2api 的 dolaDailyLimits（06 文档口径）。
	require.Equal(t, 4, dolaDailyLimitFor(dola.ModelSeedance))
	require.Equal(t, 2, dolaDailyLimitFor(dola.ModelSeedance25))
	require.Equal(t, 0, dolaDailyLimitFor("unknown-model"))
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
	// 账号 1 已用满 4 次，账号 2 只用了 1 次。
	counter.counts[1] = map[string]int{dola.ModelSeedance: 4}
	counter.counts[2] = map[string]int{dola.ModelSeedance: 1}

	candidates := []Account{{ID: 1}, {ID: 2}, {ID: 3}}
	got := filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now())

	require.Len(t, got, 2)
	require.Equal(t, int64(2), got[0].ID)
	require.Equal(t, int64(3), got[1].ID)
}

func TestFilterDolaDailyQuotaRespectsPerModelLimits(t *testing.T) {
	counter := newFakeDolaQuotaCounter()
	// 同一账号：2.0 用满 4 次，但 2.5 才用 1 次（上限 2）。
	// 每日额度按模型独立核算，不能因为 2.0 用尽就把 2.5 也毙了。
	counter.counts[1] = map[string]int{
		dola.ModelSeedance:   4,
		dola.ModelSeedance25: 1,
	}

	candidates := []Account{{ID: 1}}

	require.Empty(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance, time.Now()))
	require.Len(t, filterDolaDailyQuota(context.Background(), counter, candidates, dola.ModelSeedance25, time.Now()), 1)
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
