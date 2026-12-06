-- dola 视频任务：补「计费冲正」标记（dola_video_tasks）
--
-- 与 ent/schema/dola_video_task.go 的 reversed / reversed_at 一一对应。
-- sub2api 不用 ent auto-migrate，schema 变更必须落成 migrations/*.sql 才会被
-- applyMigrationsFS 应用（见 ent/schema/dola_video_task.go 顶部说明）。
--
-- 为什么需要这一列：
--   dola 视频的计费是「完成后一次性扣费」，漏扣与多扣都会直接变成用户的钱。
--   管理员退款时如果只是把 billed 置回 false，任务就退化成「从未计费」，
--   后台补扣清扫器（service/dola_billing_sweeper.go）会把它当成漏网任务再扣一次
--   —— 退款操作反而变成一次新的扣款。reversed 让「收过」与「退过」两个事实
--   各自独立可查，幂等由 ClaimReversal 的 CAS（billed=true AND reversed=false）保证。
--
-- 退款金额本身不落在这张表：它取自 usage_logs 里的原计费行 actual_cost，
-- 冲正时另写一条负成本补偿行（service/dola_reversal.go）。
-- 这张表只回答「这笔钱收过没有、退过没有」。

-- 存量行统一按「未冲正」处理：加列之前不存在退款功能，
-- 不可能有已冲正但没打标的任务。
ALTER TABLE dola_video_tasks
    ADD COLUMN IF NOT EXISTS reversed BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE dola_video_tasks
    ADD COLUMN IF NOT EXISTS reversed_at TIMESTAMPTZ;

COMMENT ON COLUMN dola_video_tasks.reversed IS
    '计费是否已被管理员冲正（退款）。与 billed 正交：billed=true 且 reversed=false 才是正常已结算';

COMMENT ON COLUMN dola_video_tasks.reversed_at IS
    '冲正发生时刻（NULL 表示未冲正）';

-- 补扣清扫器的主查询：status=completed AND billed=false AND completed_at<=?。
-- 现有 dolavideotask_status 索引只覆盖 status，等值过滤后仍要回表判断 billed，
-- 且排序键 completed_at 不在索引里，会触发排序。dola 任务量级很小
-- （单账号每天 4 次），但这个查询是每分钟常驻的常驻循环，补一个窄部分索引，
-- 让它只扫「已完成未计费」这个极小的集合。
CREATE INDEX IF NOT EXISTS dolavideotask_unbilled_completed
    ON dola_video_tasks (completed_at)
    WHERE status = 'completed' AND billed = FALSE;
