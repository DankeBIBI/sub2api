//go:build unit

package service

import (
	"testing"

	// 引入 ent/runtime 以触发 ent 的 init()，把 schema.UserPlatformQuota{}.Fields()
	// 里的 Validate 闭包装配进 userplatformquota.PlatformValidator。
	// 该变量正是生成的 userplatformquota_create.go:292 在 check() 中调用的同一个，
	// 因此这里断言的是真实生成代码路径，而非手抄一份校验逻辑。
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/ent/userplatformquota"
	"github.com/stretchr/testify/require"
)

// TestIsAllowedQuotaPlatform_Dola 回归：dola 必须进入 user × platform quota 白名单。
// 缺失时管理员无法为 dola 建限额行，HasUserPlatformQuotaLimit 恒 false，
// dola 消费永不累计 → 该平台对 quota 功能静默失效。
func TestIsAllowedQuotaPlatform_Dola(t *testing.T) {
	require.Equal(t, "dola", PlatformDola)
	require.True(t, IsAllowedQuotaPlatform(PlatformDola), "dola 必须是合法 quota platform")

	// 存量平台不得被本次改动挤掉。
	for _, p := range []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
		PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek,
	} {
		require.True(t, IsAllowedQuotaPlatform(p), "存量平台 %q 仍在白名单内", p)
	}

	// 白名单外仍须拒绝，避免校验被放宽成任意字符串。
	for _, p := range []string{"", "not-a-platform", "DOLA", "composite", "kiro"} {
		require.False(t, IsAllowedQuotaPlatform(p), "非法平台 %q 必须被拒绝", p)
	}
}

// TestUserPlatformQuotaEntValidator_Dola 覆盖 ent 侧（构建期约束）。
// 该列表与 service.AllowedQuotaPlatforms 是有意重复的两份，必须同步修改。
func TestUserPlatformQuotaEntValidator_Dola(t *testing.T) {
	require.NotNil(t, userplatformquota.PlatformValidator, "ent runtime 未装配 platform validator")

	// dola 通过 ent 校验 —— 管理员才可能真正建出 dola 限额行。
	require.NoError(t, userplatformquota.PlatformValidator(PlatformDola),
		"ent platform 校验必须接受 dola")

	// 垃圾输入仍被 ent 拒绝：平台白名单是枚举约束，不是前缀/子串匹配。
	for _, p := range []string{"", "not-a-platform", "dola2", "DOLA", "composite"} {
		require.Error(t, userplatformquota.PlatformValidator(p), "非法平台 %q 必须被 ent 拒绝", p)
	}
}

// TestQuotaPlatformListsStayInSync 是两份重复列表的漂移守卫：
// service.AllowedQuotaPlatforms 与 ent schema 的 Validate 必须逐项一致。
// 历史上 kimi/zhipu/deepseek 就因漏改 ent schema 而出现「能过 handler、过不了 ent」的偏差。
func TestQuotaPlatformListsStayInSync(t *testing.T) {
	seen := make(map[string]struct{}, len(AllowedQuotaPlatforms))
	for _, p := range AllowedQuotaPlatforms {
		require.NoError(t, userplatformquota.PlatformValidator(p),
			"service 白名单里的 %q 未同步到 ent schema 校验", p)
		_, dup := seen[p]
		require.False(t, dup, "AllowedQuotaPlatforms 出现重复项 %q", p)
		seen[p] = struct{}{}
	}
	require.Len(t, seen, len(AllowedQuotaPlatforms))
}

// TestAllowedSchedulingThresholdPlatforms_NoDola 确认 dola 未被误纳入自动停调阈值。
// dola 没有原生用量窗口（配额由本地表/按日限额承载），纳入会让调度器拿到
// 恒不触发的阈值，属于语义错误而非冗余配置。
func TestAllowedSchedulingThresholdPlatforms_NoDola(t *testing.T) {
	for _, p := range AllowedSchedulingThresholdPlatforms {
		require.NotEqual(t, PlatformDola, p, "dola 不得进入 AllowedSchedulingThresholdPlatforms")
	}
}
