//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组锁定 dola 的**计费分辨率档位回落规则**。
//
// 规则（三级，顺序不能改）：
//  1. 实测出片尺寸能映射到已知档位 → 用实测档位
//  2. 实测映射不出来（典型 360p）→ 保留客户请求的档位
//  3. 请求档位也没有或不可解析 → 收敛到最低档（480p）
//
// 为什么第 2 步关键：dola 的实际出片分辨率由**上游账号档位**决定，不由请求
// 决定。参考项目实测记录里存在「请求 720p、实际出 360p」的账号。
// 360p 映射不到任何档位，若此时回落 480p，等于客户按 720p 付费、按 480p
// 收费 —— 静默少收，而且是往对平台有利的方向少收。

func TestDolaBillingResolution_1280x720UsesMeasuredTier(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_720p",
		Width:             1280,
		Height:            720,
		BillingResolution: VideoBillingResolution720P,
	}

	// 实测能映射 → 用实测档位（等于请求档位）。
	require.Equal(t, VideoBillingResolution720P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_MeasuredHigherTierWins(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_1080p",
		Width:             1920,
		Height:            1080,
		BillingResolution: VideoBillingResolution720P,
	}

	// 上游真的吐出了 1080p：按低档收钱同样是少收，所以以实测为准。
	require.Equal(t, VideoBillingResolution1080P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_360pFallsBackToRequestedTier(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_360p",
		Width:             640,
		Height:            360,
		BillingResolution: VideoBillingResolution720P,
	}

	// 这是本组最核心的一条：640x360 的短边 360 < 460，映射不到任何档位。
	// 必须保留客户请求的 720p，而不是掉到 480p。
	require.Equal(t, VideoBillingResolution720P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_360pRequestedTierAliasIsNormalized(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_360p_alias",
		Width:             640,
		Height:            360,
		BillingResolution: "hd", // 720p 的同义写法
	}

	// 请求档位走 Lookup 归一，别让 "hd" 掉进未知值分支。
	require.Equal(t, VideoBillingResolution720P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_UnmappableMeasuredAndRequestedCoercesToLowest(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_360p_no_request",
		Width:             640,
		Height:            360,
		BillingResolution: "",
	}

	// 两者都拿不到：收敛到最低档，保证仍可计费。
	// 宁可少收也不能不计费（不计费 = 白送）。
	require.Equal(t, VideoBillingResolution480P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_UnparseableRequestedTierCoercesToLowest(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_measured_360p_garbage_request",
		Width:             640,
		Height:            360,
		BillingResolution: "not-a-tier",
	}

	require.Equal(t, VideoBillingResolution480P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_NoMeasuredSizeUsesRequestedTier(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_no_measured_size",
		Width:             0,
		Height:            0,
		BillingResolution: VideoBillingResolution720P,
	}

	// 拿不到实测尺寸时以请求为准。
	require.Equal(t, VideoBillingResolution720P, dolaBillingResolution(record))
}

func TestDolaBillingResolution_NothingAvailableCoercesToLowest(t *testing.T) {
	record := DolaVideoTaskRecord{TaskID: "dola_nothing"}

	require.Equal(t, VideoBillingResolution480P, dolaBillingResolution(record))
}

// TestDolaBillingResolution_PortraitUsesShortSide 确认竖屏与横屏同档。
// 9:16 的 720x1280 短边是 720，必须是 720p 而不是按高度判成 1080p。
func TestDolaBillingResolution_PortraitUsesShortSide(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_portrait",
		Width:             720,
		Height:            1280,
		BillingResolution: VideoBillingResolution720P,
	}

	require.Equal(t, VideoBillingResolution720P, dolaBillingResolution(record))
}

// TestDolaVideoBillingResult_UsesRequestedTierFor360pOutput 端到端验证：
// 走完整的 dolaVideoBillingResult，确认最终写进用量行的档位是请求档位。
//
// 只测 dolaBillingResolution 不够：真正的风险是有人以后把
// NormalizeVideoBillingResolutionOrDefault 的调用位置改回去，
// 让 360p 又被归一成 480p。这条测试锁的是最终产物。
func TestDolaVideoBillingResult_UsesRequestedTierFor360pOutput(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_result_360p",
		Model:             "dola-seedance-2.0",
		BillingModel:      "dola-seedance-2.0",
		Width:             640,
		Height:            360,
		OutputDuration:    5,
		BillingResolution: VideoBillingResolution720P,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, VideoBillingResolution720P, result.VideoResolution,
		"360p 出片必须按请求的 720p 档计费，不能被归一成 480p")
}

// ── 时长归一化：dola 30 秒不得被砍成 15 秒 ──
//
// 背景：dola 的时长上限逐模型不同（2.5 卖到 30 秒，2.0 只有 5 秒），
// 而 xAI/Grok 的常量是 1-15 秒。归一化入口选错时，30 秒会在抵达
// CalculateVideoCost 之前就被截断成 15 秒 —— 下游定价数学再正确也没用，
// 端到端就是少收 50%。
//
// 这些用例走完整的 dolaVideoBillingResult（而不是直接测归一化函数），
// 因为真正的回归是「有人把这里的调用改回 xAI 常量」。

// TestDolaVideoBillingResult_2_5Keeps30Seconds 是本组最关键的一条。
func TestDolaVideoBillingResult_2_5Keeps30Seconds(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_2_5_30s",
		Model:             "dola-seedance-2.5",
		BillingModel:      "dola-seedance-2.5",
		UpstreamModel:     "seedance_v2.5",
		DurationSeconds:   30,
		OutputDuration:    30,
		Width:             1280,
		Height:            720,
		BillingResolution: VideoBillingResolution720P,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, 30, result.VideoDurationSeconds,
		"dola-seedance-2.5 的 30 秒不得被 xAI 的 15 秒上限截断（否则少收 50%）")
	require.Equal(t, VideoBillingResolution720P, result.VideoResolution)
}

// TestDolaVideoBillingResult_2_0Clamps30SecondsTo5 确认 2.0 仍按自己的上限收敛。
//
// 反向断言同样重要：不能因为放开了 2.5 就让 2.0 也收 30 秒的钱
// —— 2.0 上游根本不出 30 秒片，按 30 秒收是凭空多收。
func TestDolaVideoBillingResult_2_0Clamps30SecondsTo5(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_2_0_30s",
		Model:             "dola-seedance-2.0",
		BillingModel:      "dola-seedance-2.0",
		UpstreamModel:     "seedance_v2.0",
		DurationSeconds:   30,
		OutputDuration:    30,
		Width:             1280,
		Height:            720,
		BillingResolution: VideoBillingResolution720P,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, 5, result.VideoDurationSeconds,
		"dola-seedance-2.0 只支持 5 秒，30 秒必须收敛到 5")
}

// TestDolaVideoBillingResult_PrefersOutputDurationOverRequest 确认出片实际时长优先。
func TestDolaVideoBillingResult_PrefersOutputDurationOverRequest(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_output_wins",
		Model:             "dola-seedance-2.5",
		BillingModel:      "dola-seedance-2.5",
		DurationSeconds:   5,
		OutputDuration:    30,
		Width:             1280,
		Height:            720,
		BillingResolution: VideoBillingResolution720P,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, 30, result.VideoDurationSeconds,
		"上游实际出片时长比请求时长更可信，且必须能突破 15 秒上限")
}

// TestDolaVideoBillingResult_FallsBackToModelWhenBillingModelEmpty 确认
// BillingModel 缺失时回退到 Model 仍能命中 dola 档位表。
//
// 少了这一步，计费会静默走 xAI 的 15 秒上限，且没有任何报错。
func TestDolaVideoBillingResult_FallsBackToModelWhenBillingModelEmpty(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:            "dola_no_billing_model",
		Model:             "dola-seedance-2.5",
		BillingModel:      "",
		DurationSeconds:   30,
		Width:             1280,
		Height:            720,
		BillingResolution: VideoBillingResolution720P,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, 30, result.VideoDurationSeconds,
		"BillingModel 为空时应回退到 Model，不能退回 xAI 的 15 秒上限")
}

// TestDolaVideoBillingResult_NonDolaModelKeepsGrokBehaviour 确认非 dola 模型不受影响。
func TestDolaVideoBillingResult_NonDolaModelKeepsGrokBehaviour(t *testing.T) {
	record := DolaVideoTaskRecord{
		TaskID:          "dola_grok_like",
		Model:           "grok-imagine-video",
		BillingModel:    "grok-imagine-video",
		DurationSeconds: 30,
		Width:           1920,
		Height:          1080,
	}

	result := dolaVideoBillingResult(record)

	require.NotNil(t, result)
	require.Equal(t, VideoBillingMaxDurationSeconds, result.VideoDurationSeconds,
		"未命中 dola 档位表的模型必须保持 xAI 的既有行为")
}
