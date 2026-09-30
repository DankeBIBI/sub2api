//go:build unit

package service

import (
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
	require.Equal(t, []string{"16:9"}, tiers.Ratios)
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
	require.Equal(t, []string{"16:9"}, tiers.Ratios)
	// 只出 720p；resolutions 仅作价档，不传上游。
	require.Equal(t, []string{"720p"}, tiers.Resolutions)
	require.Equal(t, ModelReferenceModeNone, tiers.ReferenceMode)
	require.Equal(t, 0, tiers.MaxReferenceImages)
}

func TestBuiltinModelTiersHasNoNonDolaModels(t *testing.T) {
	// 内置档位只覆盖 dola：其它平台的参数由各自协议决定，
	// 塞进这里会让 /v1/models 对非 dola 模型输出错误的能力声明。
	for name := range builtinModelTiers {
		require.Contains(t, []string{"dola-seedance-2.0", "dola-seedance-2.5"}, name)
	}
}

func TestBuiltinModelTiersCloneIsDeep(t *testing.T) {
	// clone 必须深拷贝切片：调用方改返回值会污染全局内置档位，
	// 表现为「改了一个请求的 ratios，后续所有请求都变了」。
	original := builtinModelTiers["dola-seedance-2.5"]
	cloned := original.clone()

	cloned.Ratios[0] = "9:16"
	cloned.Durations[0] = 99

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
	require.Equal(t, []string{"16:9"}, seedance20.Ratios)
	require.Equal(t, 5, seedance20.MaxDurationSeconds)
	require.Equal(t, dola.ModelSeedance, seedance20.UpstreamModel)

	seedance25 := byModel["dola-seedance-2.5"]
	require.Equal(t, []string{"16:9"}, seedance25.Ratios)
	require.Equal(t, 30, seedance25.MaxDurationSeconds)
	require.Equal(t, dola.ModelSeedance25, seedance25.UpstreamModel)
}

func TestIsDolaRatioOnlyAcceptsLandscape(t *testing.T) {
	// dola 网页端只有横屏入口。
	require.True(t, IsDolaRatio("16:9"))
	require.False(t, IsDolaRatio("9:16"))
	require.False(t, IsDolaRatio("1:1"))
	require.False(t, IsDolaRatio("4:3"))
	require.False(t, IsDolaRatio(""))
}

func TestNormalizeDolaRatioDefaultsToLandscape(t *testing.T) {
	require.Equal(t, DolaSupportedRatio, normalizeDolaRatio(""))
	require.Equal(t, "16:9", normalizeDolaRatio("16:9"))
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

func TestIsDolaDurationUnknownModelNotRestricted(t *testing.T) {
	// 未登记模型不额外限制：宁可让上游拒，也不要本地瞎猜。
	require.True(t, IsDolaDuration(7, "dola-seedance-9.9"))
}

func TestDolaDurationOptionsSorted(t *testing.T) {
	require.Equal(t, []int{5}, DolaDurationOptions("dola-seedance-2.0"))
	require.Equal(t, []int{5, 10, 15, 30}, DolaDurationOptions("dola-seedance-2.5"))
	require.Nil(t, DolaDurationOptions("dola-seedance-9.9"))
}
