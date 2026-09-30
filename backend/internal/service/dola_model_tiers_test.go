//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/stretchr/testify/require"
)

// 下面的档位断言逐条锁 image2api 的实测口径
// （image2api/backend/internal/http/handler/user_generation.go 的 catalog：
// dola-seedance-2.0 与 dola-seedance-2.5 两个条目）。
//
// 为什么要锁死：档位是「从网页端抓包反推」的结论，写宽了会让画布
// 渲染出上游根本不认的选项（用户选了 30s 2.0，出片却是 5s 且无提示）。

func TestBuiltinModelTiersDolaSeedance20(t *testing.T) {
	tiers := builtinModelTiers["dola-seedance-2.0"]

	// 上游 chat_ability 只透传 duration=5（实测）。
	require.Equal(t, []int{5}, tiers.Durations)
	require.Equal(t, DolaRatios, tiers.Ratios)
	require.Equal(t, []string{"720p"}, tiers.Resolutions)
	// 参考资产上传结构未验证 → 不放开。
	require.Equal(t, ModelReferenceModeNone, tiers.ReferenceMode)
	require.Equal(t, 0, tiers.MaxReferenceImages)
	require.Equal(t, 0, tiers.MaxVideos)
	require.Equal(t, 0, tiers.MaxAudios)
}

func TestBuiltinModelTiersDolaSeedance25(t *testing.T) {
	tiers := builtinModelTiers["dola-seedance-2.5"]

	// 2.5 有 4 档时长，透传给上游。
	require.Equal(t, []int{5, 10, 15, 30}, tiers.Durations)
	require.Equal(t, DolaRatios, tiers.Ratios)
	// 只出 720p；resolutions 仅作价档，不传上游。
	require.Equal(t, []string{"720p"}, tiers.Resolutions)
	require.Equal(t, ModelReferenceModeNone, tiers.ReferenceMode)
	require.Equal(t, 0, tiers.MaxReferenceImages)
	require.Equal(t, 0, tiers.MaxVideos)
	require.Equal(t, 0, tiers.MaxAudios)
}

func TestBuiltinModelTiersHasNoNonDolaModels(t *testing.T) {
	// 内置档位只覆盖 dola：其它平台的参数由各自协议决定，
	// 塞进这里会让 /v1/models 对非 dola 模型输出错误的能力声明。
	// 必须同时锁数量：只约束白名单的话，整条删掉 2.5 测试仍绿，
	// 而线上会少一个模型、画布少一个选项。
	require.Len(t, builtinModelTiers, 2)
	for name := range builtinModelTiers {
		require.Contains(t, []string{"dola-seedance-2.0", "dola-seedance-2.5"}, name)
	}
}

func TestBuiltinModelTiersCloneIsDeep(t *testing.T) {
	// clone 必须深拷贝切片：调用方改返回值会污染全局内置档位，
	// 表现为「改了一个请求的 ratios，后续所有请求都变了」。
	// 走生产入口 BuiltinModelTiers()，而不是直接调 clone()：
	// 只测 clone 测不到入口漏拷贝的情况。
	cloned := BuiltinModelTiers()

	cloned["dola-seedance-2.5"].Ratios[0] = "9:16"
	cloned["dola-seedance-2.5"].Durations[0] = 99

	original := builtinModelTiers["dola-seedance-2.5"]
	require.Equal(t, "16:9", original.Ratios[0])
	require.Equal(t, 5, original.Durations[0])
}

func TestDolaModelCatalogMatchesImage2apiTiers(t *testing.T) {
	// 模型目录的 Ratios / 时长上限必须与档位口径一致，
	// 否则会出现「/v1/models 说只有 5s，Submit 却按 30s 归一」。
	byModel := map[string]DolaModel{}
	for _, m := range dolaModelCatalog {
		byModel[m.Model] = m
	}

	seedance20 := byModel["dola-seedance-2.0"]
	// 画幅口径必须三处同源：档位表、模型目录、导出常量。
	// 任一处的 ratios 与另两处漂移，画布下拉就会给出与后端不一致的选项。
	require.Equal(t, DolaRatios, seedance20.Ratios)
	require.Equal(t, 5, seedance20.MaxDurationSeconds)
	require.Equal(t, dola.ModelSeedance, seedance20.UpstreamModel)

	seedance25 := byModel["dola-seedance-2.5"]
	require.Equal(t, DolaRatios, seedance25.Ratios)
	require.Equal(t, 30, seedance25.MaxDurationSeconds)
	require.Equal(t, dola.ModelSeedance25, seedance25.UpstreamModel)
}

func TestBuiltinModelTiersMatchesCatalogRatios(t *testing.T) {
	// 画幅口径必须三处同源：builtinModelTiers、dolaModelCatalog、DolaRatios。
	// 任一处单独改都会让 /v1/models 下发的下拉选项与 Submit 的实际行为分叉。
	byModel := map[string]DolaModel{}
	for _, m := range dolaModelCatalog {
		byModel[m.Model] = m
	}

	for name, tiers := range builtinModelTiers {
		meta, ok := byModel[name]
		require.True(t, ok, name)
		require.Equal(t, DolaRatios, tiers.Ratios, name)
		require.Equal(t, DolaRatios, meta.Ratios, name)
	}
}

func TestNormalizeDolaRatioPassesThrough(t *testing.T) {
	// 与 image2api 的 guessRatioWH 一致：不做白名单拦截。
	// 实测 9:16 / 1:1 都能出片（image2api/docs/dola/06 §6），
	// 硬校验成只放行 16:9 会让竖屏需求直接不可用。
	require.Equal(t, DolaDefaultRatio, normalizeDolaRatio(""))
	require.Equal(t, DolaDefaultRatio, normalizeDolaRatio("   "))
	require.Equal(t, "16:9", normalizeDolaRatio("16:9"))
	require.Equal(t, "9:16", normalizeDolaRatio("9:16"))
	require.Equal(t, "1:1", normalizeDolaRatio("1:1"))
	require.Equal(t, "21:9", normalizeDolaRatio("21:9"))
}

func TestNormalizeDolaDurationClampsPerModel(t *testing.T) {
	// 2.0 实测只支持 5s：传 30 必须被压回 5，不能静默按 30 发给上游。
	require.Equal(t, 5, normalizeDolaDuration(30, "dola-seedance-2.0"))
	require.Equal(t, 5, normalizeDolaDuration(0, "dola-seedance-2.0"))
	require.Equal(t, 5, normalizeDolaDuration(5, "dola-seedance-2.0"))

	// 2.5 支持到 30s。
	require.Equal(t, 30, normalizeDolaDuration(30, "dola-seedance-2.5"))
	require.Equal(t, 15, normalizeDolaDuration(15, "dola-seedance-2.5"))
	// 未提供时回落 5s。
	require.Equal(t, 5, normalizeDolaDuration(0, "dola-seedance-2.5"))
	// 超上限裁剪。
	require.Equal(t, 30, normalizeDolaDuration(60, "dola-seedance-2.5"))
}

func TestIsDolaDurationPerModelTiers(t *testing.T) {
	// 2.0 只有 5s 一档：7 / 10 / 30 都必须判非法。
	require.True(t, IsDolaDuration(5, "dola-seedance-2.0"))
	require.False(t, IsDolaDuration(7, "dola-seedance-2.0"))
	require.False(t, IsDolaDuration(10, "dola-seedance-2.0"))
	require.False(t, IsDolaDuration(30, "dola-seedance-2.0"))

	// 2.5 四档。
	for _, allowed := range []int{5, 10, 15, 30} {
		require.True(t, IsDolaDuration(allowed, "dola-seedance-2.5"), allowed)
	}
	require.False(t, IsDolaDuration(7, "dola-seedance-2.5"))
	require.False(t, IsDolaDuration(60, "dola-seedance-2.5"))
}

func TestIsDolaDurationNormalizesModelName(t *testing.T) {
	// 大写变体与上游键必须与规范名同结果。
	// 之前这两条会因 builtinModelTiers 精确匹配失败而返回 true（放行），
	// 非法时长直达上游。
	require.False(t, IsDolaDuration(7, "DOLA-SEEDANCE-2.0"))
	require.False(t, IsDolaDuration(7, "seedance_v2.0"))
	require.False(t, IsDolaDuration(7, "  dola-seedance-2.0  "))
	require.True(t, IsDolaDuration(5, "DOLA-SEEDANCE-2.0"))
	require.True(t, IsDolaDuration(10, "seedance_v2.5"))

	require.Equal(t, []int{5}, DolaDurationOptions("DOLA-SEEDANCE-2.0"))
	require.Equal(t, []int{5, 10, 15, 30}, DolaDurationOptions("seedance_v2.5"))
}

func TestIsDolaDurationUnregisteredModelNotRestricted(t *testing.T) {
	// 形态上与目录里的都不同，才是真正的"未登记"。
	// Submit 会先用 ErrDolaModelNotSupported 拦掉，这里只是不让本地瞎猜。
	require.True(t, IsDolaDuration(7, "some-other-model"))
	require.Nil(t, DolaDurationOptions("some-other-model"))
}

func TestDolaDurationOptionsReturnsCopy(t *testing.T) {
	// 调用方改返回值不能污染内置表，否则后续请求的档位全错。
	out := DolaDurationOptions("dola-seedance-2.5")
	require.Len(t, out, 4)
	out[0] = 999
	require.Equal(t, 5, builtinModelTiers["dola-seedance-2.5"].Durations[0])
}

func TestDolaServiceIsDolaDurationUsesEffectiveTiers(t *testing.T) {
	// 管理员把 2.5 覆盖成 [8,16] 后，校验必须跟着生效值走，
	// 否则画布按 model_capabilities=[8,16] 渲染并提交 16 会被 400 拒自己声明的档位。
	svc := &DolaVideoService{
		resolveTierDurations: func(_ context.Context, model string) []int {
			if model == "dola-seedance-2.5" {
				return []int{8, 16}
			}

			return builtinModelTiers[model].Durations
		},
	}
	require.True(t, svc.isDolaDuration(context.Background(), 16, "dola-seedance-2.5"))
	require.True(t, svc.isDolaDuration(context.Background(), 8, "dola-seedance-2.5"))
	require.False(t, svc.isDolaDuration(context.Background(), 10, "dola-seedance-2.5"))
	require.Equal(t, []int{8, 16}, svc.durationOptions(context.Background(), "dola-seedance-2.5"))
	// 未注入时回落内置值。
	require.True(t, (&DolaVideoService{}).isDolaDuration(context.Background(), 5, "dola-seedance-2.0"))
}

func TestFormatDolaSeconds(t *testing.T) {
	require.Equal(t, "5s / 10s / 15s / 30s", formatDolaSeconds([]int{5, 10, 15, 30}))
	require.Equal(t, "无", formatDolaSeconds(nil))
}

/** 返回切片中的最大值，测试专用 */
func highestOf(values []int) int {
	out := values[0]
	for _, v := range values[1:] {
		if v > out {
			out = v
		}
	}

	return out
}

func TestBuiltinModelTiersMatchesCatalogMaxDuration(t *testing.T) {
	// 不变式：档位最大值必须等于目录里的 MaxDurationSeconds。
	// 两处独立硬编码，只改一处就会出现「校验通过但归一层裁剪」，
	// 用户选了 40s 拿到 30s 且无提示。
	for name, tiers := range builtinModelTiers {
		meta, ok := resolveDolaPublicModel(name)
		require.True(t, ok, name)
		require.NotEmpty(t, tiers.Durations, name)
		require.Equal(t, highestOf(tiers.Durations), meta.MaxDurationSeconds, name)
	}
}
