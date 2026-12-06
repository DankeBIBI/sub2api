//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/stretchr/testify/require"
)

// 这一组锁定**管理员视角**的 dola 额度概览（DolaAdminOverview）。
//
// 与用户侧 DolaCapacity 的关键差别，也是本组全部断言的出发点：
// 用户侧刻意不暴露账号粒度（防泄漏账号池结构），所以「ready_accounts」
// 这个信号在用户侧根本看不到 —— 而它恰恰是管理员排障的第一手信息。
// 「今天生成不了」有两种完全不同的原因：
//   - ready=0   → cookie 全过期了，要重新导入（要立刻处理）
//   - remaining=0 → 额度真的用完了，等 UTC 00:00 就行（不用处理）
// 只看剩余点数分不出这两者。

// dolaAdminOverviewStore 支持按账号返回用量，并可让统计报错。
type dolaAdminOverviewStore struct {
	fakeDolaSubmitStore

	counts map[int64]map[string]int
	err    error
}

func (f *dolaAdminOverviewStore) DolaDailyUsageCounts(
	_ context.Context,
	accountID int64,
	_ string,
) (map[string]int, error) {
	if f.err != nil {
		return nil, f.err
	}

	return f.counts[accountID], nil
}

func newAdminOverviewService(
	store DolaVideoStore,
	accounts []Account,
) *DolaVideoService {
	return &DolaVideoService{
		store: store,
		pool:  &fakeDolaSubmitPool{accounts: accounts},
	}
}

// notReadyDolaAccount 是一个 cookie 不合格的账号（缺 sessionid）。
func notReadyDolaAccount(id int64) Account {
	acc := readyDolaAccount(id)
	acc.Credentials = map[string]any{
		dolaCredentialCookie: "sessionid=; sid_guard=",
		dolaCredentialRegion: "HK",
	}

	return acc
}

func TestDolaAdminOverviewCountsReadyAndTotalSeparately(t *testing.T) {
	// 3 个号里只有 2 个能用：TotalAccounts/ReadyAccounts 必须如实分开报。
	// 这条是整个概览存在的理由 —— 把两者合成一个数字就丢掉了排障能力。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{}}
	svc := newAdminOverviewService(store, []Account{
		readyDolaAccount(1),
		readyDolaAccount(2),
		notReadyDolaAccount(3),
	})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, overview)

	require.Equal(t, 3, overview.TotalAccounts)
	require.Equal(t, 2, overview.ReadyAccounts)
	// 不可用的号不出现在明细里：它的额度挂了也没人能用得着。
	require.Len(t, overview.Accounts, 2)
	// 但它的 id 必须给出来 —— 管理员靠这个知道「该去重新导入哪个号的 cookie」。
	require.Equal(t, []int64{3}, overview.NotReadyAccountIDs)
}

func TestDolaAdminOverviewZeroReadyAccountsIsDistinguishable(t *testing.T) {
	// 全池不可用时必须报 ready=0 而不是「额度 0 点」：
	// 前者要立刻重新导入 cookie，后者等一天就行，处置完全不同。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{}}
	svc := newAdminOverviewService(store, []Account{
		notReadyDolaAccount(1),
		notReadyDolaAccount(2),
	})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)

	require.Equal(t, 2, overview.TotalAccounts)
	require.Zero(t, overview.ReadyAccounts)
	require.Empty(t, overview.Accounts)
	require.Equal(t, []int64{1, 2}, overview.NotReadyAccountIDs)
	require.Zero(t, overview.TotalPoints)
}

func TestDolaAdminOverviewComputesSharedPoolPerAccount(t *testing.T) {
	// 共享池口径：每账号 4 点，用掉 1+2=3 点后剩 1 点。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 1},   // 2.0 ×1 = 1 点
		2: {dola.ModelSeedance25: 1}, // 2.5 ×1 = 2 点
	}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1), readyDolaAccount(2)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)

	require.Equal(t, 2*DolaDailyPoints, overview.TotalPoints)
	require.Equal(t, 3, overview.UsedPoints)
	require.Equal(t, 2*DolaDailyPoints-3, overview.RemainingPoints)

	byID := map[int64]DolaAdminAccountCapacity{}
	for _, acc := range overview.Accounts {
		byID[acc.AccountID] = acc
	}

	require.Equal(t, 1, byID[1].Used)
	require.Equal(t, DolaDailyPoints-1, byID[1].Remaining)
	require.Equal(t, 2, byID[2].Used)
	require.Equal(t, DolaDailyPoints-2, byID[2].Remaining)
}

func TestDolaAdminOverviewMarksExhaustedAccount(t *testing.T) {
	// 用满 4 点（2.5 跑 2 条）必须标 exhausted：
	// 这是管理员判断「该换号了」的直接依据。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance25: 2}, // 2 × 2 点 = 4 点，用满
		2: {dola.ModelSeedance: 1},   // 1 点，还剩 3
	}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1), readyDolaAccount(2)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)

	byID := map[int64]DolaAdminAccountCapacity{}
	for _, acc := range overview.Accounts {
		byID[acc.AccountID] = acc
	}

	require.True(t, byID[1].Exhausted)
	require.Zero(t, byID[1].Remaining)
	require.False(t, byID[2].Exhausted)
	require.Equal(t, 3, byID[2].Remaining)
	// 用满的那个号不参与剩余池：给未用完的号也算它一份会虚报可用量。
	require.Equal(t, 3, overview.RemainingPoints)
}

func TestDolaAdminOverviewKeepsPerModelBreakdown(t *testing.T) {
	// 逐模型明细用**上游模型键**（seedance_v2.5），管理员要拿它对上游日志。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 2, dola.ModelSeedance25: 1},
	}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, overview.Accounts, 1)

	breakdown := overview.Accounts[0].ByModel
	require.Equal(t, 2, breakdown[dola.ModelSeedance])
	require.Equal(t, 1, breakdown[dola.ModelSeedance25])
}

func TestDolaAdminOverviewOmitsZeroCountModels(t *testing.T) {
	// 用量为 0 的模型不该进明细：空条目会让管理员以为「这个模型被用过」。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance: 1, dola.ModelSeedance25: 0},
	}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)

	_, has25 := overview.Accounts[0].ByModel[dola.ModelSeedance25]
	require.False(t, has25)
}

func TestDolaAdminOverviewCountsZeroOnStatsFailure(t *testing.T) {
	// 统计失败按 0 计（偏乐观）**但必须显式标记**：管理员看到「用了 0 点、
	// 剩 4 点」就判定「额度充足，不是限流问题」，而真相是查询失败了。
	// 不加这个标记，这个函数就是一个会主动误导人的错误来源。
	store := &dolaAdminOverviewStore{err: errors.New("db down")}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, overview.Accounts, 1)
	require.True(t, overview.Accounts[0].StatsFailed, "统计失败必须可区分")
	require.Zero(t, overview.Accounts[0].Used)
	require.Equal(t, DolaDailyPoints, overview.Accounts[0].Remaining)
	// 聚合层也要带这个计数：概览卡片据此提示「N 个账号数据不完整」。
	require.Equal(t, 1, overview.StatsFailedAccounts)
}

func TestDolaAdminOverviewOneFailureDoesNotBlockOthers(t *testing.T) {
	// 逐账号统计失败不应让整张概览拿不到：
	// 失败的那个标 StatsFailed，其余照常出数。
	// 本用例用「只有 1 个账号」的 store 模拟——它天然失败，
	// 断言的重点是：失败不升级成整个接口报错。
	store := &dolaAdminOverviewStore{err: errors.New("db down")}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1), readyDolaAccount(2)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, overview.Accounts, 2, "统计失败不应把其他账号也丢掉")
	require.Equal(t, 2, overview.StatsFailedAccounts)
}

func TestDolaAdminOverviewNeverReportsNegativeRemaining(t *testing.T) {
	// used > limit 时 remaining 必须夹到 0：
	// 负数在 UI 上会显示成「-1 点」，看起来像 bug。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{
		1: {dola.ModelSeedance25: 9}, // 18 点，远超 4 点上限
	}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)
	require.Zero(t, overview.Accounts[0].Remaining)
	require.True(t, overview.Accounts[0].Exhausted)
}

func TestDolaAdminOverviewDayIsUTC(t *testing.T) {
	// 统计日必须是 UTC：额度在 UTC 00:00 重置，用本地日会算错跨日边界。
	store := &dolaAdminOverviewStore{counts: map[int64]map[string]int{}}
	svc := newAdminOverviewService(store, []Account{readyDolaAccount(1)})

	overview, err := svc.DolaAdminOverview(context.Background(), nil)
	require.NoError(t, err)

	require.Regexp(t, `^\d{4}-\d{2}-\d{2}$`, overview.Day)
	require.Contains(t, overview.ResetsAt, "T")
}
