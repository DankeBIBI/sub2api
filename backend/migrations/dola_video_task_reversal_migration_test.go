package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 迁移 236 给 dola_video_tasks 加冲正标记。
//
// 为什么要单测 SQL 内容：sub2api 不跑 ent auto-migrate，schema 改了但
// 迁移没跟上，代码会在**运行时**才炸（缺列），而那一刻可能已经有真实资金
// 流水在跑。这类「代码与迁移不同步」的失败必须在 CI 就拦住。

func TestMigration236AddsReversalColumns(t *testing.T) {
	content, err := FS.ReadFile("236_dola_video_task_reversal.sql")
	require.NoError(t, err)

	sql := string(content)

	// 两列必须都是 IF NOT EXISTS：迁移要求幂等，重复执行不能报错。
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS reversed BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS reversed_at TIMESTAMPTZ")
	require.Contains(t, sql, "ALTER TABLE dola_video_tasks")

	// 默认值必须是 FALSE 而不是 NULL：
	// ClaimReversal 的 CAS 依赖 reversed=false，
	// NULL 会让 `WHERE reversed = false` 永远匹配不到，表现为「冲正永远失败」。
	require.Contains(t, sql, "DEFAULT FALSE")
}

func TestMigration236DocumentsReversedSemantics(t *testing.T) {
	content, err := FS.ReadFile("236_dola_video_task_reversal.sql")
	require.NoError(t, err)

	sql := string(content)

	// 注释要写清与 billed 的正交关系 —— 这是最容易被人误改的字段。
	require.Contains(t, sql, "COMMENT ON COLUMN dola_video_tasks.reversed")
	require.Contains(t, sql, "reversed_at")
	require.Contains(t, sql, "billed=true")
}

func TestMigration236CreatesSweeperPartialIndex(t *testing.T) {
	content, err := FS.ReadFile("236_dola_video_task_reversal.sql")
	require.NoError(t, err)

	sql := string(content)

	// 补扣清扫器每分钟跑一次，主查询是
	// status='completed' AND billed=false AND completed_at<=?。
	// 没有这个部分索引，查询会退化成扫全表再过滤。
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS dolavideotask_unbilled_completed")
	require.Contains(t, sql, "ON dola_video_tasks (completed_at)")
	require.Contains(t, sql, "WHERE status = 'completed' AND billed = FALSE")
}

// TestMigration236DoesNotReuseExistingNumber 确认编号不与既有迁移冲突。
//
// 编号重复会让 applyMigrationsFS 的执行顺序变得不确定，且其中一个改动会被
// 静默跳过。
func TestMigration236DoesNotReuseExistingNumber(t *testing.T) {
	entries, err := FS.ReadDir(".")
	require.NoError(t, err)

	var sql236 int
	for _, entry := range entries {
		name := entry.Name()
		if len(name) > 4 && name[:4] == "236_" {
			sql236++
			require.Equal(t, "236_dola_video_task_reversal.sql", name,
				"编号 236 已被占用，本次迁移必须换号")
		}
	}

	require.Equal(t, 1, sql236, "必须恰好有一个 236_*.sql")
}
