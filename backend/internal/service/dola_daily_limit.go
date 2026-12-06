package service

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dolaDailyPointCost 是「单次生成消耗多少点」表，键为上游模型键。
//
// 上限只有一个：DolaDailyPoints（4 点），所有模型从这一个池子里扣。
// 所以这张表存的是**成本**而不是**上限** —— 曾经把它写成各模型的上限
// （2.0→4、2.5→2）就是那个会让用户额度被撞光的错误建模。
//
// 为什么要本地限：dola 的免费额度是**账号级**的，不是 API Key 级。
// 同一账号被多个分组/多个 Key 复用时，如果不做本地计数，
// 大家会并发把 4 点机会一次性打光，超额请求全部落到上游被拒，
// 表现为「偶发 710022002 / 额度错误」，很难排查。
var dolaDailyPointCost = map[string]int{
	dola.ModelSeedance:   DolaPointCostSeedance20,
	dola.ModelSeedance25: DolaPointCostSeedance25,
}

// dolaUsageDay 取 UTC 日期作为用量统计的自然日。
// 用 UTC 而非本地时区：容器 TZ 不固定，用本地日会在跨日边界出现统计错位。
func dolaUsageDay(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// dolaDailyPointCostFor 返回某上游模型单次生成的点数成本。
// 未登记的模型返回 0 —— 调用方据此判定「不限额」，不参与共享池扣减。
func dolaDailyPointCostFor(upstreamModel string) int {
	return dolaDailyPointCost[upstreamModel]
}

// dolaDailyPointsUsed 把「各模型各生成几条」换算成「共消耗多少点」。
//
// counts 来自 DolaDailyUsageCounts，键是上游模型、值是当日成功提交条数。
// 例：{"seedance_v2.0": 1, "seedance_v2.5": 1} → 1×1 + 1×2 = 3 点。
//
// 未登记的模型按 0 计（不计费也不扣点）：宁可少算也不能凭空多扣，
// 少算的后果是上游多拒一次，多算的后果是把用户还没用过的额度判死。
func dolaDailyPointsUsed(counts map[string]int) int {
	used := 0
	for model, count := range counts {
		if count <= 0 {
			continue
		}
		used += count * dolaDailyPointCostFor(model)
	}

	return used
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

// dolaDailyQuotaState 是单账号当日**共享点池**快照。
type dolaDailyQuotaState struct {
	// limit 是共享池总点数（DolaDailyPoints），不是本模型的独立上限。
	limit int
	// used 是当日已被所有模型合计消耗的点数。
	used int
	// remaining 是池子里的剩余点数；-1 表示不限额（未登记模型 / 统计不可用）。
	remaining int
	// cost 是待提交模型单次生成的点数成本。
	cost int
}

// canServe 判断该账号当日是否还接得住一次 cost 点的生成。
//
// 判定不是 used >= limit，而是 **remaining >= cost**：共享池下，
// 「还剩 1 点」时 2.0（1 点）还能提交，2.5（2 点）已经不能提交了。
// 用 used >= limit 会把 2.5 提前放行到只剩 1 点时才拦，白白消耗一次上游拒。
func (s dolaDailyQuotaState) canServe() bool {
	if s.limit <= 0 {
		return true
	}
	if s.remaining < 0 {
		return true
	}

	return s.remaining >= s.cost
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
	// dolaExtraKeyQuotaLimitsMap 是各上游模型的「独占全部点数时最多几条」，
	// 由 DolaDailyPoints ÷ 点数成本 推导（2.0→4、2.5→2），仅供后台展示。
	dolaExtraKeyQuotaLimitsMap = "dola_quota_limits"
	// dolaExtraKeyQuotaExhausted 标记当日是否已用尽。
	dolaExtraKeyQuotaExhausted = "dola_quota_exhausted"
	// dolaExtraKeyQuotaUpdatedAt 是最近一次统计时刻（Unix 秒）。
	dolaExtraKeyQuotaUpdatedAt = "dola_quota_updated_at"
	// dolaExtraKeyQuotaPointsUsed 是当日合计消耗点数（跨模型求和）。
	dolaExtraKeyQuotaPointsUsed = "dola_quota_points_used"
	// dolaExtraKeyQuotaPointsTotal 是共享池总点数。
	dolaExtraKeyQuotaPointsTotal = "dola_quota_points_total"
)

// dolaQuotaMarker 是 extra 里写入的每日额度快照，供账号列表展示。
type dolaQuotaMarker struct {
	// Day 是统计的 UTC 日期（YYYY-MM-DD）。
	Day string
	// Used 是各上游模型当日成功提交条数，如 {"seedance_v2.0": 1, "seedance_v2.5": 1}。
	Used map[string]int
	// Limits 是各上游模型独占全部点数时最多能生成几条（展示用）。
	Limits map[string]int
	// PointsUsed 是当日合计消耗的点数（跨模型求和）。
	PointsUsed int
	// PointsTotal 是共享池总点数。
	PointsTotal int
	// Exhausted 是当日共享池是否已用尽。
	//
	// 判据是**池子空了**（used >= 总点数），不是「某个模型用满了自己的桶」——
	// 共享池下后者毫无意义。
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
		// 共享池口径：把点数层面的事实也一并落库，省得管理员自己把
		// 各模型条数换算成点（而这正是历史上算错的地方）。
		dolaExtraKeyQuotaPointsUsed:  marker.PointsUsed,
		dolaExtraKeyQuotaPointsTotal: marker.PointsTotal,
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

	limits := make(map[string]int, len(dolaDailyPointCost))
	for model, cost := range dolaDailyPointCost {
		if cost > 0 {
			limits[model] = DolaDailyPoints / cost
		}
	}

	marker := dolaQuotaMarker{
		Day:         day,
		Used:        counts,
		Limits:      limits,
		PointsUsed:  dolaDailyPointsUsed(counts),
		PointsTotal: DolaDailyPoints,
	}
	// 共享池判空：点数打满就是用尽，跟用了哪个模型无关。
	marker.Exhausted = marker.PointsUsed >= DolaDailyPoints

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

// loadDolaDailyQuota 读取账号当日共享点池的占用情况。
//
// 统计失败按「不限额」处理并把 remaining 记 -1：宁可多提交一次让上游拒，
// 也不要因为本地统计查询报错就把整个 dola 平台判死。
//
// 注意 used 是**所有模型合计**的点数，不是本次要提交那个模型的条数 ——
// 共享池下只看单模型会严重高估余额（1 条 2.5 已吃掉一半池子，
// 但 2.0 的桶看起来还是满的）。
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

	cost := dolaDailyPointCostFor(upstreamModel)
	if cost <= 0 {
		// 未登记点数成本的模型不参与本地限额，放行给上游裁决。
		return state
	}

	// 每个账号一次查询，加超时防止慢查询把整个提交链路拖死。
	queryCtx, cancel := context.WithTimeout(ctx, dolaQuotaQueryTimeout)
	defer cancel()

	counts, err := counter.DolaDailyUsageCounts(queryCtx, accountID, dolaUsageDay(now))
	if err != nil {
		return state
	}

	state.limit = DolaDailyPoints
	state.cost = cost
	state.used = dolaDailyPointsUsed(counts)
	state.remaining = state.limit - state.used
	if state.remaining < 0 {
		state.remaining = 0
	}

	return state
}

// filterDolaDailyQuota 筛掉当日接不住本次生成的账号，并按「剩余点数」降序返回。
//
// 筛选用的是 canServe()（remaining >= cost）而不是「池子是否清零」：
// 共享池剩 1 点时，2.0 还能再出一条，2.5 已经出不了。若一律按清零才拦，
// 2.5 会在只剩 1 点时仍然被放行，白白撞一次上游 0 秒拒。
//
// 为什么排序：dola 的选号不参与并发/权重/亲和性调度（见 dola_wire.go），
// 调用方直接取 available[0] 去提交。保持底层顺序就等于「用满第一个号再用第二个」，
// 池子里其它号当天的额度白白浪费。改成剩余多的优先后，同样一批号能出的片子最多。
//
// 排序键复用 loadDolaDailyQuota 已经算出的 remaining —— 筛选本来就要查每个号，
// 把结果丢掉再重查一次是纯浪费，本函数不引入任何额外查询。
//
// 稳定性：同剩余额度时保持底层顺序（sort.SliceStable），所以额度完全一致时
// 行为与排序前相同，不引入"同样输入不同结果"这类难查的问题。
//
// 已知限制：并发提交仍可能同时选中同一个号。remaining 读到的是同一时刻的快照，
// 几个请求可能都在任务行落库前完成读取，于是一起选中最优的同一个号，
// 靠 submitWithFailover 接住上游的额度错误再换号。根治要把额度占用改成
// 「原子递增 + 影响行数为 0 即换号」，那是账本语义变更，不在本次范围。
//
// 筛选失败（额度查询报错）不会丢号：dolaAccountReady 已保证 cookie/设备完整，
// 额度只是附加约束。查询失败时 remaining 为 -1，会被排到最后但仍然留在候选里。
func filterDolaDailyQuota(
	ctx context.Context,
	counter dolaDailyQuotaCounter,
	candidates []Account,
	upstreamModel string,
	now time.Time,
) []Account {
	if counter == nil || dolaDailyPointCostFor(upstreamModel) <= 0 || len(candidates) == 0 {
		return candidates
	}

	type scoredAccount struct {
		account   Account
		remaining int
	}

	scored := make([]scoredAccount, 0, len(candidates))
	for _, acc := range candidates {
		state := loadDolaDailyQuota(ctx, counter, acc.ID, upstreamModel, now)
		if !state.canServe() {
			continue
		}
		scored = append(scored, scoredAccount{account: acc, remaining: state.remaining})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].remaining > scored[j].remaining
	})

	available := make([]Account, 0, len(scored))
	for _, item := range scored {
		available = append(available, item.account)
	}

	return available
}
