-- dola 视频任务表（dola_video_tasks）
--
-- 与 ent/schema/dola_video_task.go 一一对应。sub2api 不用 ent auto-migrate，
-- schema 变更必须落成 migrations/*.sql 才会被 applyMigrationsFS 应用。
--
-- 这张表承载三件事，缺一不可：
--   1. 异步任务状态（dola 上游没有可透传的 job 接口，状态只能本地存）
--   2. 计费快照（完成观测发生在另一次 HTTP 请求，那时拿不到提交参数）
--   3. 每日额度统计口径（conversation_id 非空即算已消耗，避免双写不一致）
CREATE TABLE IF NOT EXISTS dola_video_tasks (
    id                      BIGSERIAL PRIMARY KEY,
    -- 对外暴露的 job id（/v1/videos/{id}），加前缀便于排错，随机部分防枚举
    task_id                 VARCHAR(64)  NOT NULL,
    user_id                 BIGINT       NOT NULL,
    api_key_id              BIGINT,
    -- 提交时真正建会话的账号；status/content 阶段必须用同一账号的凭据去轮询
    account_id              BIGINT       NOT NULL,
    group_id                BIGINT,
    model                   VARCHAR(128) NOT NULL,
    -- 上游模型键（seedance_v2.0 / seedance_v2.5），每日额度按这个键统计
    upstream_model          VARCHAR(64)  NOT NULL DEFAULT '',
    prompt                  TEXT         NOT NULL DEFAULT '',
    ratio                   VARCHAR(16)  NOT NULL DEFAULT '',
    duration_seconds        INTEGER      NOT NULL DEFAULT 0,
    -- queued / in_progress / completed / failed（与 OpenAI Videos API 对齐）
    status                  VARCHAR(32)  NOT NULL DEFAULT 'queued',
    -- dola 侧会话 id，轮询 /im/chain/single 必需
    conversation_id         VARCHAR(64),
    -- 上游产物直链（自带签名，不需要 cookie）
    video_url               TEXT,
    vid                     VARCHAR(128),
    output_duration         DOUBLE PRECISION NOT NULL DEFAULT 0,
    width                   INTEGER      NOT NULL DEFAULT 0,
    height                  INTEGER      NOT NULL DEFAULT 0,
    size                    VARCHAR(32)  NOT NULL DEFAULT '',
    -- 上游回复里抓到的「今日剩余额度」，-1 表示未解析到
    remaining_quota         INTEGER      NOT NULL DEFAULT -1,
    last_error_message      TEXT,
    -- 计费快照：完成观测在另一次请求里发生，不存快照就拿不到定价参数
    billing_model           VARCHAR(128) NOT NULL DEFAULT '',
    -- 提交时刻（毫秒），作为定价锚点，避免跨时段出片时定价错位
    created_at_utc_ms       BIGINT       NOT NULL DEFAULT 0,
    billing_resolution      VARCHAR(32)  NOT NULL DEFAULT '',
    -- 轮询节流：客户端按秒级轮询时不节流会打出上百次上游请求
    last_polled_at          TIMESTAMPTZ,
    -- 连续轮询失败次数：上游把风控也归成临时错误，不计数会让任务永久挂起
    poll_failures           INTEGER      NOT NULL DEFAULT 0,
    -- 计费幂等：ClaimBilling 用它做 CAS，防止 status/content 双重观测重复扣费
    billed                  BOOLEAN      NOT NULL DEFAULT FALSE,
    billed_at               TIMESTAMPTZ,
    user_deleted_at         TIMESTAMPTZ,
    created_at              TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    completed_at            TIMESTAMPTZ
);

-- task_id 唯一：既是业务幂等键，也让按 id 查询走索引
CREATE UNIQUE INDEX IF NOT EXISTS dolavideotask_task_id
    ON dola_video_tasks (task_id);

CREATE INDEX IF NOT EXISTS dolavideotask_user_id_created_at
    ON dola_video_tasks (user_id, created_at);

CREATE INDEX IF NOT EXISTS dolavideotask_account_id_status
    ON dola_video_tasks (account_id, status);

CREATE INDEX IF NOT EXISTS dolavideotask_status
    ON dola_video_tasks (status);
