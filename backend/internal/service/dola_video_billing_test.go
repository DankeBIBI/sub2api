//go:build unit

package service

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDolaVideoBillingDurationRulesMatchBuiltinModelTiers 是 BUG 1 的漂移守卫。
//
// dola_video_pricing.go 的时长表和 model_tiers.go 的 builtinModelTiers 是同一份
// 事实的两处副本：后台画布按 builtinModelTiers 渲染可选时长，计费按本表收敛。
// 两边一旦漂移，用户就会「选了 30 秒、按 5 秒付钱」或者被收一个上游根本不认的
// 时长。这里把两边的上限/下限钉死，任何一侧单独改动都会让本用例失败。
func TestDolaVideoBillingDurationRulesMatchBuiltinModelTiers(t *testing.T) {
	t.Parallel()

	catalog := BuiltinModelTiers()
	require.NotEmpty(t, catalog, "builtin model tiers must not be empty")

	// 表里每一条都必须在内置档位目录里登记过，杜绝"计费认得、画布不认"的模型。
	for _, entry := range dolaVideoBillingDurationRules {
		tiers, ok := catalog[entry.modelPrefix]
		require.True(t, ok, "dola billing rule %q has no BuiltinModelTiers entry", entry.modelPrefix)
		require.NotEmpty(t, tiers.Durations, "model %q declares no durations", entry.modelPrefix)

		maxDuration := 0
		minDuration := 0
		for i, d := range tiers.Durations {
			require.Positive(t, d, "model %q has a non-positive duration", entry.modelPrefix)
			if i == 0 || d > maxDuration {
				maxDuration = d
			}
			if i == 0 || d < minDuration {
				minDuration = d
			}
		}
		require.Equal(t, maxDuration, entry.rule.maxBillingSeconds,
			"model %q: billing ceiling drifted from the max sellable duration; "+
				"under-charging is the failure mode (a 30s clip billed as 15s)", entry.modelPrefix)
		require.Equal(t, minDuration, entry.rule.defaultBillingSeconds,
			"model %q: billing default drifted from the upstream default duration; "+
				"over-charging is the failure mode", entry.modelPrefix)
	}
}

// TestDolaVideoBillingDurationRulesCoverBothSeedanceModels 保证 2.0 / 2.5 都登记了。
// 两个模型时长档位不同（2.0 只有 5s），漏掉任一个都会退回 xAI 的 15s/8s 口径。
func TestDolaVideoBillingDurationRulesCoverBothSeedanceModels(t *testing.T) {
	t.Parallel()

	for _, model := range []string{"dola-seedance-2.0", "dola-seedance-2.5"} {
		rule, ok := lookupDolaVideoBillingDurationRule(model)
		require.True(t, ok, "model %q must have a dola billing rule", model)
		require.Positive(t, rule.maxBillingSeconds, "model %q", model)
		require.Positive(t, rule.defaultBillingSeconds, "model %q", model)
		require.LessOrEqual(t, rule.defaultBillingSeconds, rule.maxBillingSeconds, "model %q", model)
	}
}

// TestNormalizeVideoBillingDurationSecondsForModelIsModelAware 覆盖时长归一化本体。
func TestNormalizeVideoBillingDurationSecondsForModelIsModelAware(t *testing.T) {
	t.Parallel()

	t.Run("2.5 keeps 30s instead of clamping to 15", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, 30, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.5", 30))
		// 超过上游最长档位仍应收敛到 30，不能放过 60。
		require.Equal(t, 30, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.5", 60))
	})

	t.Run("2.0 clamps to its single 5s tier", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, 5, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.0", 5))
		require.Equal(t, 5, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.0", 30))
	})

	t.Run("unspecified duration uses each model's own default", func(t *testing.T) {
		t.Parallel()
		// dola 上游默认 5 秒，不是 xAI 的 8 秒。
		require.Equal(t, 5, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.5", 0))
		require.Equal(t, 5, NormalizeVideoBillingDurationSecondsOrDefaultForModel("dola-seedance-2.0", -3))
		// grok 仍走 8 秒默认。
		require.Equal(t, 8, NormalizeVideoBillingDurationSecondsOrDefaultForModel("grok-imagine-video", 0))
	})

	t.Run("prefix match is case-insensitive and whitespace tolerant", func(t *testing.T) {
		t.Parallel()
		for _, model := range []string{
			"  DOLA-Seedance-2.5  ",
			"\tdola-seedance-2.5\n",
			"dola-seedance-2.5-preview",
			"Dola-Seedance-2.5",
		} {
			require.Equal(t, 30, NormalizeVideoBillingDurationSecondsOrDefaultForModel(model, 30), "model=%q", model)
		}
		// 2.0 的前缀不能被 2.5 抢走。
		require.Equal(t, 5, NormalizeVideoBillingDurationSecondsOrDefaultForModel("  DOLA-SEEDANCE-2.0 ", 30))
	})

	t.Run("unknown models keep xAI behaviour", func(t *testing.T) {
		t.Parallel()
		for _, model := range []string{"grok-imagine-video", "grok-imagine-video-1.5", "sora-2", "", "   "} {
			require.Equal(t,
				NormalizeVideoBillingDurationSecondsOrDefault(30),
				NormalizeVideoBillingDurationSecondsOrDefaultForModel(model, 30),
				"model=%q", model)
			require.Equal(t,
				NormalizeVideoBillingDurationSecondsOrDefault(0),
				NormalizeVideoBillingDurationSecondsOrDefaultForModel(model, 0),
				"model=%q", model)
		}
	})
}

// TestCalculateVideoCostBillsDolaThirtySecondsAtFullDuration 是 BUG 1 的验收用例。
// 修复前：30s 被收敛成 15s，0.02×15 = 0.30（少收 50%）。
// 修复后：0.02×30×1 = 0.60。
func TestCalculateVideoCostBillsDolaThirtySecondsAtFullDuration(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	perSecond := 0.02
	cfg := &VideoPriceConfig{ModelPrices: map[string]map[string]float64{
		"dola-seedance-2.5": {VideoBillingResolution720P: perSecond},
	}}

	thirty := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 1, 30, cfg, 1.0)
	require.InDelta(t, 0.60, thirty.TotalCost, 1e-10)
	require.InDelta(t, 0.60, thirty.ActualCost, 1e-10)
	require.Equal(t, string(BillingModeVideo), thirty.BillingMode)

	// 成本必须随时长线性增长；30s 恰好是 15s 的两倍。
	fifteen := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 1, 15, cfg, 1.0)
	require.InDelta(t, 0.30, fifteen.TotalCost, 1e-10)
	require.InDelta(t, 2*0.30, thirty.TotalCost, 1e-10)

	// 倍率仍然照常作用在总额上。
	multiplied := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 1, 30, cfg, 0.5)
	require.InDelta(t, 0.60, multiplied.TotalCost, 1e-10)
	require.InDelta(t, 0.30, multiplied.ActualCost, 1e-10)

	// 多条视频按条数相乘。
	two := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 2, 30, cfg, 1.0)
	require.InDelta(t, 1.20, two.TotalCost, 1e-10)
}

// TestCalculateVideoCostDolaUnspecifiedDurationUsesFiveSeconds 防止把 dola 收成 8 秒。
func TestCalculateVideoCostDolaUnspecifiedDurationUsesFiveSeconds(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	cfg := &VideoPriceConfig{ModelPrices: map[string]map[string]float64{
		"dola-seedance-2.5": {VideoBillingResolution720P: 0.02},
	}}

	unspecified := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 1, 0, cfg, 1.0)
	require.InDelta(t, 0.02*5, unspecified.TotalCost, 1e-10, "dola default must be 5s, not xAI's 8s")
}

// TestCalculateVideoCostGrokDefaultsUnchanged 守住 xAI 口径不回归。
func TestCalculateVideoCostGrokDefaultsUnchanged(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	require.InDelta(t, 0.07, svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 1, nil, 1.0).TotalCost, 1e-10)
	require.InDelta(t, 0.07*15, svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 15, nil, 1.0).TotalCost, 1e-10)
	require.InDelta(t, 0.07*8, svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 0, nil, 1.0).TotalCost, 1e-10)
	require.InDelta(t, 0.07*15, svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 999, nil, 1.0).TotalCost, 1e-10)
}

// TestVideoPriceNotConfiguredRefusesToBill 是 BUG 2 的核心用例。
//
// 修复前：没有 dola 价目时回落到图片价 0.134×1.5 = 0.201/秒，
// 30s 请求被凭空扣掉 $6.03。
// 修复后：返回零费用 + ErrVideoPriceNotConfigured，由上层报警，不扣钱。
func TestVideoPriceNotConfiguredRefusesToBill(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	perSecond := 0.02
	cfg := &VideoPriceConfig{ModelPrices: map[string]map[string]float64{
		"dola-seedance-2.5": {VideoBillingResolution720P: perSecond},
	}}

	// 720p 配好了，1080p 没配 —— 不能借图片价或别的档位填坑。
	_, err := svc.CalculateVideoCostWithError("dola-seedance-2.5", "1080p", 1, 30, cfg, 1.0)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrVideoPriceNotConfigured), "got %v", err)
	require.Contains(t, err.Error(), "dola-seedance-2.5")
	require.Contains(t, err.Error(), "1080p")

	// 兜底签名：返回零费用而不是编造价格，且必须非 nil。
	cost := svc.CalculateVideoCost("dola-seedance-2.5", "1080p", 1, 30, cfg, 1.0)
	require.NotNil(t, cost, "callers dereference the breakdown without a nil check")
	require.Zero(t, cost.TotalCost)
	require.Zero(t, cost.ActualCost)
	require.Equal(t, string(BillingModeVideo), cost.BillingMode)
}

// TestVideoPriceNotConfiguredWithoutAnyConfig 覆盖"完全没配 dola 价"的部署。
func TestVideoPriceNotConfiguredWithoutAnyConfig(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	// 历史行为会走到 getDefaultImagePrice → 0.134×1.5 = 0.201/秒。
	const inventedImagePricePerSecond = 0.201

	_, err := svc.CalculateVideoCostWithError("dola-seedance-2.5", "720p", 1, 30, nil, 1.0)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrVideoPriceNotConfigured), "got %v", err)

	cost := svc.CalculateVideoCost("dola-seedance-2.5", "720p", 1, 30, nil, 1.0)
	require.Zero(t, cost.TotalCost, "must not bill the invented image price per second")
	require.Zero(t, cost.ActualCost)
	require.NotEqual(t, inventedImagePricePerSecond*30, cost.TotalCost)
}

// TestVideoPriceAlertTextNamesTheConfigKeys 保证告警文本真的能指导运营操作。
func TestVideoPriceAlertTextNamesTheConfigKeys(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}
	_, err := svc.CalculateVideoCostWithError("dola-seedance-2.5", "720p", 1, 5, nil, 1.0)
	require.Error(t, err)

	text := videoPriceAlertText(err)
	require.Contains(t, text, "ALERT")
	require.Contains(t, text, "video_model_prices")
	require.Contains(t, text, "video_price_720p")
	require.Contains(t, text, "dola-seedance-2.5")
}

// TestConfiguredGroupVideoPriceStillBillsNormally 保证已配置场景逐字节不变。
func TestConfiguredGroupVideoPriceStillBillsNormally(t *testing.T) {
	t.Parallel()

	svc := &BillingService{}

	// (a) per-model 覆盖价优先级最高
	perModel := 0.06
	flat720 := 0.7
	cost, err := svc.CalculateVideoCostWithError("dola-seedance-2.5", "720p", 1, 10, &VideoPriceConfig{
		Price720P: &flat720,
		ModelPrices: map[string]map[string]float64{
			"dola-seedance-2.5": {VideoBillingResolution720P: perModel},
		},
	}, 1.0)
	require.NoError(t, err)
	require.InDelta(t, perModel*10, cost.TotalCost, 1e-10)

	// (b) 扁平档位价可用
	cost, err = svc.CalculateVideoCostWithError("dola-seedance-2.5", "720p", 1, 10, &VideoPriceConfig{Price720P: &flat720}, 1.0)
	require.NoError(t, err)
	require.InDelta(t, flat720*10, cost.TotalCost, 1e-10)

	// (c) grok 内置价卡继续工作（未受 BUG 2 影响）
	cost, err = svc.CalculateVideoCostWithError("grok-imagine-video-1.5", "720p", 1, 10, nil, 1.0)
	require.NoError(t, err)
	require.Positive(t, cost.TotalCost)

	// videoCount <= 0 仍返回空 breakdown 且不算错误
	empty, err := svc.CalculateVideoCostWithError("dola-seedance-2.5", "720p", 0, 30, nil, 1.0)
	require.NoError(t, err)
	require.Zero(t, empty.TotalCost)
}
