package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dolaDailyLimits 是「单账号单日可提交次数」表，键为上游模型键。
//
// 为什么要本地限：dola 的免费额度是**账号级**的，不是 API Key 级。
// 同一账号被多个分组/多个 Key 复用时，如果不做本地计数，
// 大家会并发把 4 次机会一次性打光，超额请求全部落到上游被拒，
// 表现为「偶发 710022002 / 额度错误」，很难排查。
var dolaDailyLimits = map[string]int{
	dola.ModelSeedance:   DolaDailyLimitSeedance20,
	dola.ModelSeedance25: DolaDailyLimitSeedance25,
}

// dolaUsageDay 取 UTC 日期作为用量统计的自然日。
// 用 UTC 而非本地时区：容器 TZ 不固定，用本地日会在跨日边界出现统计错位。
func dolaUsageDay(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// dolaDailyLimitFor 返回某上游模型的单日额度，未登记的模型返回 0（表示不限）。
func dolaDailyLimitFor(upstreamModel string) int {
	return dolaDailyLimits[upstreamModel]
}

// dolaDailyQuotaCounter 是每日额度统计的最小依赖面。
//
// 抽成接口而不是直接依赖仓储，是为了让 service 层在测试与降级路径下
// 可以只提供「读取」能力（例如历史任务表尚未建好时返回 0 而非报错）。
type dolaDailyQuotaCounter interface {
	// DolaDailyUsageCounts 统计指定账号在指定 UTC 日内、按上游模型分组的已提交次数。
	DolaDailyUsageCounts(ctx context.Context, accountID int64, day string) (map[string]int, error)
	// RecordDolaDailyUsage 记录一次提交占用。
	RecordDolaDailyUsage(ctx context.Context, accountID int64, upstreamModel string, day string) error
}

// dolaDailyQuotaState 是单账号当日额度快照。
type dolaDailyQuotaState struct {
	limit     int
	used      int
	remaining int
}

// quotaExceeded 判断该账号当日是否已用尽。
func (s dolaDailyQuotaState) quotaExceeded() bool {
	return s.limit > 0 && s.used >= s.limit
}

// ── 账号 extra 里的额度标记键 ──
//
// 为什么落 extra 而不是只靠任务表统计：管理员在账号列表一眼要看出
// 「这个号今天还剩几次」，不能每次点进去数任务行。
const (
	// dolaExtraKeyQuotaDay 是本次统计的 UTC 日期。
	dolaExtraKeyQuotaDay = "dola_quota_day"
	// dolaExtraKeyQuotaUsedMap 是各上游模型的已用次数，如 {"seedance_v2.0": 3}。
	dolaExtraKeyQuotaUsedMap = "dola_quota_used"
	// dolaExtraKeyQuotaLimitsMap 是各上游模型的每日上限。
	dolaExtraKeyQuotaLimitsMap = "dola_quota_limits"
	// dolaExtraKeyQuotaExhausted 标记当日是否已用尽。
	dolaExtraKeyQuotaExhausted = "dola_quota_exhausted"
	// dolaExtraKeyQuotaUpdatedAt 是最近一次统计时刻（Unix 秒）。
	dolaExtraKeyQuotaUpdatedAt = "dola_quota_updated_at"
)

// dolaQuotaMarker 是 extra 里写入的每日额度快照，供账号列表展示。
type dolaQuotaMarker struct {
	// Day 是统计的 UTC 日期（YYYY-MM-DD）。
	Day string
	// Used 是各上游模型已用次数。
	Used map[string]int
	// Limits 是各上游模型每日上限。
	Limits map[string]int
	// Exhausted 是当日是否已用尽。
	Exhausted bool
}

// dolaExtraMarker 把额度快照转成可写入 extra 的键值对。
func dolaExtraMarker(marker dolaQuotaMarker) map[string]any {
	used := make(map[string]any, len(marker.Used))
	for model, count := range marker.Used {
		used[model] = count
	}

	limits := make(map[string]any, len(marker.Limits))
	for model, limit := range marker.Limits {
		limits[model] = limit
	}

	return map[string]any{
		dolaExtraKeyQuotaDay:       marker.Day,
		dolaExtraKeyQuotaUsedMap:   used,
		dolaExtraKeyQuotaLimitsMap: limits,
		dolaExtraKeyQuotaExhausted: marker.Exhausted,
		dolaExtraKeyQuotaUpdatedAt: time.Now().Unix(),
	}
}

// loadDolaQuotaMarker 读取账号当日额度快照，写回 extra 供后台展示。
//
// 统计失败静默跳过：标记只是展示，缺失不该影响提交链路。
// 跨天时 used 会重新从 0 开始（查询按 UTC 日切分），因此天然实现
// 「第二天刷新」，不需要额外的重置任务。
func loadDolaQuotaMarker(
	ctx context.Context,
	counter dolaDailyQuotaCounter,
	writer dolaAccountExtraWriter,
	accountID int64,
	now time.Time,
) {
	if counter == nil || writer == nil {
		return
	}

	day := dolaUsageDay(now)

	queryCtx, cancel := context.WithTimeout(ctx, dolaQuotaQueryTimeout)
	defer cancel()

	counts, err := counter.DolaDailyUsageCounts(queryCtx, accountID, day)
	if err != nil {
		return
	}

	marker := dolaQuotaMarker{
		Day:    day,
		Used:   counts,
		Limits: dolaDailyLimits,
	}
	for model, limit := range dolaDailyLimits {
		if counts[model] >= limit {
			marker.Exhausted = true

			break
		}
	}

	if err := writer.UpdateDolaCheckResult(ctx, accountID, dolaExtraMarker(marker)); err != nil {
		slog.Warn("dola: 写回每日额度标记失败", "account_id", accountID, "err", err)
	}
}

// RefreshQuotaMarkers 为一批账号刷新每日额度标记。
//
// 在账号池筛选之后调用：只给真正进入候选池的号写标记，
// 避免每次提交都去扫整个账号表。
func RefreshQuotaMarkers(
	ctx context.Context,
	counter dolaDailyQuotaCounter,
	writer dolaAccountExtraWriter,
	accounts []Account,
	now time.Time,
) {
	if counter == nil || writer == nil {
		return
	}

	for _, acc := range accounts {
		loadDolaQuotaMarker(ctx, counter, writer, acc.ID, now)
	}
}

// dolaQuotaQueryTimeout 是单次额度统计查询的上限。
// 额度只是附加约束，不值得拖慢提交：查不动就当不限额。
const dolaQuotaQueryTimeout = 2 * time.Second

// loadDolaDailyQuota 读取账号当日对该模型的额度占用。
//
// 统计失败按「不限额」处理并把 used 记 0：宁可多提交一次让上游拒，
// 也不要因为本地统计查询报错就把整个 dola 平台判死。
func loadDolaDailyQuota(
	ctx context.Context,
	counter dolaDailyQuotaCounter,
	accountID int64,
	upstreamModel string,
	now time.Time,
) dolaDailyQuotaState {
	state := dolaDailyQuotaState{remaining: -1}
	if counter == nil {
		return state
	}

	limit := dolaDailyLimitFor(upstreamModel)
	if limit <= 0 {
		return state
	}

	// 每个账号一次查询，加超时防止慢查询把整个提交链路拖死。
	queryCtx, cancel := context.WithTimeout(ctx, dolaQuotaQueryTimeout)
	defer cancel()

	counts, err := counter.DolaDailyUsageCounts(queryCtx, accountID, dolaUsageDay(now))
	if err != nil {
		return state
	}

	state.limit = limit
	state.used = counts[upstreamModel]
	state.remaining = limit - state.used
	if state.remaining < 0 {
		state.remaining = 0
	}

	return state
}

// filterDolaDailyQuota 从候选账号里筛掉今日额度已用尽的账号。
//
// 筛选失败（额度查询报错）不会丢号：dolaAccountReady 已保证 cookie/设备完整，
// 额度只是附加约束。
func filterDolaDailyQuota(
	ctx context.Context,
	counter dolaDailyQuotaCounter,
	candidates []Account,
	upstreamModel string,
	now time.Time,
) []Account {
	if counter == nil || dolaDailyLimitFor(upstreamModel) <= 0 || len(candidates) == 0 {
		return candidates
	}

	available := make([]Account, 0, len(candidates))
	for _, acc := range candidates {
		if loadDolaDailyQuota(ctx, counter, acc.ID, upstreamModel, now).quotaExceeded() {
			continue
		}
		available = append(available, acc)
	}

	return available
}
