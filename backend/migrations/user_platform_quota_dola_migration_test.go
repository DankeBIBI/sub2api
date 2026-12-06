package migrations

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestUserPlatformQuotasDolaMigration 校验 237 号迁移把 dola 加入
// user_platform_quotas.platform 的 CHECK 约束（承 157 号 grok、224 号国产供应商）。
// 约束未放宽时，注册预填充 9 平台默认配额会整条 INSERT 中止 → 新用户零配额行
// （缺失配额行 = 无限额），管理端设置 dola 配额直接失败。
func TestUserPlatformQuotasDolaMigration(t *testing.T) {
	content, err := FS.ReadFile("237_user_platform_quotas_add_dola.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check")
	require.Contains(t, sql,
		"CHECK (platform IN ('anthropic', 'openai', 'gemini', 'antigravity', 'grok', 'kimi', 'zhipu', 'deepseek', 'dola'))")
}

// quotedPlatforms 取出 CHECK 子句里引号包裹的平台名。
// 做法上先从 "CHECK (platform IN (" 截断，这样文件头的注释不会混进来
// （注释里出现过裸的平台名，若不截断会被误当成约束内容）。
func quotedPlatforms(t *testing.T, content []byte) []string {
	t.Helper()
	normalized := strings.Join(strings.Fields(string(content)), " ")
	start := strings.Index(normalized, "CHECK (platform IN (")
	require.GreaterOrEqual(t, start, 0, "迁移里找不到 CHECK 子句")
	clause := normalized[start:]

	matches := regexp.MustCompile(`'([a-z0-9_-]+)'`).FindAllStringSubmatch(clause, -1)
	platforms := make([]string, 0, len(matches))
	for _, m := range matches {
		platforms = append(platforms, m[1])
	}
	return platforms
}

// TestQuotaConstraintSupersetChain 钉住约束的演进链：新迁移必须是上一版约束的严格超集。
// 一旦有人在新迁移里「顺手清理」掉某个平台，存量行在 ADD CONSTRAINT 的校验阶段
// 就会被拒，迁移直接失败 —— 这类错误只有上线前发现。
func TestQuotaConstraintSupersetChain(t *testing.T) {
	previous, err := FS.ReadFile("224_user_platform_quotas_add_cn_providers.sql")
	require.NoError(t, err)
	current, err := FS.ReadFile("237_user_platform_quotas_add_dola.sql")
	require.NoError(t, err)

	prevPlatforms := quotedPlatforms(t, previous)
	curPlatforms := quotedPlatforms(t, current)

	require.NotEmpty(t, prevPlatforms)
	require.Equal(t, append(append([]string{}, prevPlatforms...), "dola"), curPlatforms,
		"237 的平台列表应当等于 224 的列表追加 'dola'；少任何一个都会让存量行校验失败")

	// 超集关系：238 之后的迁移也必须遵守同一条规则。
	for _, p := range prevPlatforms {
		require.Contains(t, curPlatforms, p, "新约束必须包含旧约束的全部平台 %q", p)
	}
}
