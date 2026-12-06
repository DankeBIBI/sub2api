//go:build unit

package service

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组锁定「dola 分组的 video_model_prices 真的能被计费代码解析出金额」。
//
// 起因是一次真实部署里踩到的洞：分组建好了、账号导入了、API Key 也发了，
// dola 分组的 video_model_prices 却是空的。dola 模型不在
// getDefaultGrokImagineVideoPrice 的价卡里，于是每次出片都走
// ErrVideoPriceNotConfigured —— 视频正常交付，费用按 0 记，只在日志里留一条
// [Billing][ALERT]。用户拿到片子，平台一分钱没收，界面上也看不出异常。
//
// 这里把「运营方配了价 → 计费必须算出非零金额」钉死。注意只断言解析结果，
// 不断言具体数值：数值是运营方的商业决定（image2api 的 01-setup 文档也写明
// 「数值自定」），写死数值会让改价变成一次测试改动。

// dolaE2EGroupVideoPrices 是 dola 分组当前实际持久化的价卡形状。
//
// 键必须是**小写的对外模型名**原样：LookupVideoModelPrice 先试
// CanonicalGrokImagineVideoPriceFamily，对 dola 模型返回空，才回落到
// strings.ToLower(model)。写成 "Dola-Seedance-2.5" 或 "seedance-2.5" 都查不到。
func dolaE2EGroupVideoPrices() map[string]map[string]float64 {
	return map[string]map[string]float64{
		"dola-seedance-2.5": {"480p": 0.15, "720p": 0.20, "1080p": 0.30},
		"dola-seedance-2.0": {"480p": 0.06, "720p": 0.08, "1080p": 0.12},
	}
}

func dolaE2EGroupVideoConfig() *VideoPriceConfig {
	flat := 0.20
	return &VideoPriceConfig{
		Price720P:   &flat,
		ModelPrices: dolaE2EGroupVideoPrices(),
	}
}

// TestDolaVideoPricing_ConfiguredPriceResolvesToNonZeroCost 是本组的主用例：
// 两个 dola 模型 × 三个分辨率档位，都必须算出非零费用且**不报错**。
//
// 断言"非零"而不是某个具体金额：运营方改价不该让这个用例红，但
// "配了价却算出 0" 这种静默漏收必须红。
func TestDolaVideoPricing_ConfiguredPriceResolvesToNonZeroCost(t *testing.T) {
	t.Parallel()

	bs := &BillingService{}
	cfg := dolaE2EGroupVideoConfig()

	for _, model := range []string{"dola-seedance-2.5", "dola-seedance-2.0"} {
		for _, tier := range []string{
			VideoBillingResolution480P,
			VideoBillingResolution720P,
			VideoBillingResolution1080P,
		} {
			breakdown, err := bs.CalculateVideoCostWithError(model, tier, 1, 5, cfg, 1)
			require.NoError(t, err,
				"model=%s tier=%s 已配置价格却报缺价，说明键名或档位名对不上", model, tier)
			require.Positive(t, breakdown.TotalCost,
				"model=%s tier=%s 算出了 0 费用（静默漏收）", model, tier)
			require.Equal(t, string(BillingModeVideo), breakdown.BillingMode, "model=%s", model)
		}
	}
}

// TestDolaVideoPricing_UnparseableSizeFallsBackToPriced480pTier 锁住一个真实的坑。
//
// NormalizeVideoBillingResolutionOrDefault 的兜底档是 **480p**（不是 720p）。
// 客户端如果传的是比例串而不是像素串（"16:9"），dolaResolutionFromRawSize 会
// 因为 SplitN 拿不到两段而返回空串，随后就落到 480p。
//
// 后果：只配 720p 的运营方会遇到"明明配了价，出了片却零计费"，而且很难查
// —— 请求明明写的是 720p。所以 480p 档必须单独有价。
func TestDolaVideoPricing_UnparseableSizeFallsBackToPriced480pTier(t *testing.T) {
	t.Parallel()

	// 前置事实：比例串解析不出分辨率。
	require.Empty(t, dolaResolutionFromRawSize("16:9"),
		"比例串不应被解析成像素档位")

	// 兜底确实落在 480p。
	fallback := NormalizeVideoBillingResolutionOrDefault(dolaResolutionFromRawSize("16:9"))
	require.Equal(t, VideoBillingResolution480P, fallback,
		"兜底档是 480p —— 运营方若只配 720p 就会静默零计费")

	// 而 480p 有价，所以这条路径不会漏收。
	bs := &BillingService{}
	breakdown, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.5", fallback, 1, 5, dolaE2EGroupVideoConfig(), 1)
	require.NoError(t, err)
	require.Positive(t, breakdown.TotalCost, "480p 兜底档必须有价")
}

// TestDolaVideoPricing_ScarcerModelCostsMore 固化稀缺度定价的不变式。
//
// dola 的真实成本不是现金而是**每日次数额度**：2.5 只有 2 次/天，2.0 有 4 次/天。
// 因此更稀缺的那个模型必须定得更贵，否则用户会全部涌向 2.5，两次额度在
// 几分钟内被单用户吃光，其他人当天完全用不了。
//
// 这里只比较相对关系，不比较绝对值 —— 改价不影响本用例。
func TestDolaVideoPricing_ScarcerModelCostsMore(t *testing.T) {
	t.Parallel()

	require.Positive(t, DolaDailyPoints,
		"共享池点数基准不能为 0")
	// 稀缺度以前瞻条数上限表达：共享池 4 点下，2.0(1点/条) 最多 4 条，
	// 2.5(2点/条) 最多 2 条。所以「2.5 更稀缺」等价于「2.5 点成本更高」。
	require.Greater(t, DolaPointCostSeedance25, DolaPointCostSeedance20,
		"前提：2.5 每条吃的点数比 2.0 多，因此同样的池子它能生成的条数更少")
	require.Less(t, DolaDailyPoints/DolaPointCostSeedance25, DolaDailyPoints/DolaPointCostSeedance20,
		"前提：2.5 的推导条数上限比 2.0 少（%d < %d）",
		DolaDailyPoints/DolaPointCostSeedance25, DolaDailyPoints/DolaPointCostSeedance20)

	bs := &BillingService{}
	cfg := dolaE2EGroupVideoConfig()

	cheap, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.5", VideoBillingResolution720P, 1, 5, cfg, 1)
	require.NoError(t, err)
	plentiful, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.0", VideoBillingResolution720P, 1, 5, cfg, 1)
	require.NoError(t, err)

	require.Greater(t, cheap.TotalCost, plentiful.TotalCost,
		"更稀缺的 2.5 必须比 2.0 贵，否则额度会被单用户吃光")
}

// TestDolaVideoPricing_UnconfiguredModelRefusesToBill 是 W1 的漂移守卫。
//
// 历史上 getDefaultVideoPrice 会回落到图片单价，把 0.134×1.5 凭空当成
// 视频每秒价扣给用户。W1 删掉了这个兜底，改成 ErrVideoPriceNotConfigured。
//
// 这个用例保证它**不会被加回来**：缺价必须报错，绝不能悄悄扣一个编造的数。
func TestDolaVideoPricing_UnconfiguredModelRefusesToBill(t *testing.T) {
	t.Parallel()

	bs := &BillingService{}

	t.Run("完全没有任何配置时报错", func(t *testing.T) {
		t.Parallel()

		_, err := bs.CalculateVideoCostWithError(
			"some-unpriced-video-model", VideoBillingResolution720P, 1, 5, nil, 1)
		require.Error(t, err, "nil 分组配置时必须报错而不是回落到默认价")
		require.True(t, errors.Is(err, ErrVideoPriceNotConfigured),
			"必须是 ErrVideoPriceNotConfigured，实际: %v", err)

		// 关键：绝不能等于图片价 0.134（更不能是 0.134×1.5 那个历史兜底值）。
		_, priceErr := bs.getVideoUnitPrice(
			"some-unpriced-video-model", VideoBillingResolution720P, nil)
		require.Error(t, priceErr, "getVideoUnitPrice 也必须报错")
	})

	// 分组配了扁平 video_price_720p 时，那一档对**分组内所有模型**生效，
	// 包括没登记在 video_model_prices 里的新模型。这是运营方刻意留的兜底：
	// 以后加了新 dola 模型而忘了配价，不会立刻变成静默零计费。
	t.Run("扁平 720p 价兜住未登记的模型", func(t *testing.T) {
		t.Parallel()

		cfg := dolaE2EGroupVideoConfig()
		require.NotNil(t, cfg.Price720P, "本用例的前提是分组配了扁平 720p 价")

		breakdown, err := bs.CalculateVideoCostWithError(
			"dola-seedance-3.0", VideoBillingResolution720P, 1, 5, cfg, 1)
		require.NoError(t, err)
		require.Positive(t, breakdown.TotalCost,
			"扁平 720p 价应兜住未在 video_model_prices 登记的模型")
	})

	// 兜底只覆盖 720p 那一档。没配的档位必须老实报错，而不是回落到别的价。
	t.Run("扁平价未覆盖的档位仍然报错", func(t *testing.T) {
		t.Parallel()

		cfg := dolaE2EGroupVideoConfig()
		require.Nil(t, cfg.Price480P, "本用例的前提是分组没配扁平 480p 价")
		require.Nil(t, cfg.Price1080P, "本用例的前提是分组没配扁平 1080p 价")

		for _, tier := range []string{VideoBillingResolution480P, VideoBillingResolution1080P} {
			_, err := bs.CalculateVideoCostWithError(
				"dola-seedance-3.0", tier, 1, 5, cfg, 1)
			require.Error(t, err, "tier=%s 既没登记也没扁平价，必须报错", tier)
			require.True(t, errors.Is(err, ErrVideoPriceNotConfigured),
				"tier=%s 必须是 ErrVideoPriceNotConfigured，实际: %v", tier, err)
		}
	})
}

// TestDolaVideoPricing_DurationCapAppliesPerModel 确认 W1 的时长上限在计费时生效。
//
// 2.0 上游只给 5 秒，2.5 可以到 30 秒。两者都提交 30 秒时，2.0 必须按 5 秒
// 计费 —— 否则会按客户「以为能拿到的时长」收钱，账实不符。
func TestDolaVideoPricing_DurationCapAppliesPerModel(t *testing.T) {
	t.Parallel()

	bs := &BillingService{}
	cfg := dolaE2EGroupVideoConfig()

	at5s, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.0", VideoBillingResolution720P, 1, 30, cfg, 1)
	require.NoError(t, err)
	reference, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.0", VideoBillingResolution720P, 1, 5, cfg, 1)
	require.NoError(t, err)
	require.InDelta(t, reference.TotalCost, at5s.TotalCost, 1e-9,
		"2.0 请求 30 秒也只能按 5 秒计费（上游不出 30 秒）")

	// 2.5 反之：30 秒就该真按 30 秒收。
	at30s, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.5", VideoBillingResolution720P, 1, 30, cfg, 1)
	require.NoError(t, err)
	at5s25, err := bs.CalculateVideoCostWithError(
		"dola-seedance-2.5", VideoBillingResolution720P, 1, 5, cfg, 1)
	require.NoError(t, err)
	require.InDelta(t, at5s25.TotalCost*6, at30s.TotalCost, 1e-9,
		"2.5 支持 30 秒，必须按 30 秒计费")
}
