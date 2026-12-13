-- 20261213_create_on_call_acknowledgements.sql
--
-- QA-0303（值班人员确认回执）的表结构。此前 on_call 域只有排班
-- (on_call_schedules / on_call_shifts)，没有任何"值班人是否已知晓派单"的
-- 责任凭证——值班人被派单后无任何确认/拒绝/超时升级入口，SLA 责任边界悬空。
--
-- 契约见 docs/engineering/qa-0303-oncall-ack-contract.md：
--   - 四态闭集：pending / acknowledged / declined / escalated
--   - 业务唯一键 (tenant_id, target_type, target_id)：同一派单事件只能有一条回执行
--   - version 乐观锁：ack/decline 携带 expected_version，并发双确认只有一个成功
--   - 行级租户隔离：所有读写强制 tenant_id 谓词
--
-- 本仓纪律：禁跑 ent codegen，新表一律走原生 SQL 迁移（见 AGENTS.md
-- 「数据模型：可手写 ENT schema，禁跑 generate；迁移一律 SQL」）。因此本表
-- 不进 ent/schema，也不出现在 ent.Client 上——仓储层用 database/sql 直连，
-- 与 handlers/cmdb/scope_state_repository.go 同范式。
--
-- 执行顺序：bootstrap 先跑 ent 的 client.Schema.Create（不建本表，因为它不在
-- ent schema 里），再跑本文件。语句写成幂等，可重复执行。
-- 不写内嵌 BEGIN/COMMIT，由迁移执行器的托管事务保证原子性。

CREATE TABLE IF NOT EXISTS on_call_acknowledgements (
    id                BIGSERIAL PRIMARY KEY,
    tenant_id         BIGINT      NOT NULL,
    -- 派单目标：incident / ticket。契约 §2 首选 incident，字段保持开放以承接后续。
    target_type       VARCHAR(32) NOT NULL,
    target_id         BIGINT      NOT NULL,
    -- 当前被指派的值班人（只有此人可 ack / decline）。
    assignee_id       BIGINT      NOT NULL,
    -- 四态闭集，见 status_check 约束。
    status            VARCHAR(24) NOT NULL DEFAULT 'pending',
    -- 乐观锁版本；每次成功转换 +1。
    version           INTEGER    NOT NULL DEFAULT 1,
    -- decline 原因（可选字段；decline 时应用层强制必填，见服务层）。
    reason            TEXT,
    -- 被指派人确认/拒绝的记录时刻；escalated 时为自动升级时刻。
    decided_at        TIMESTAMPTZ,
    -- 升级策略版本快照，写入时由调用方传入（审计用）。
    policy_version    VARCHAR(64),
    -- 链路追踪 ID，便于把回执与派单、通知、审计串起来。
    trace_id          VARCHAR(128),
    -- 预留：升级改派后的上一级用户（方案 A 阶段不写，留给 Slice C）。
    escalated_to      BIGINT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 业务唯一键：同一租户同一派单事件只能有一条回执行（契约 §3.1）。
-- 命名与 ent 的 StorageKey 风格保持一致，避免未来若纳入 ent 出现双索引。
CREATE UNIQUE INDEX IF NOT EXISTS on_call_ack_tenant_target_unique
    ON on_call_acknowledgements (tenant_id, target_type, target_id);

-- 状态闭集用 CHECK 约束兜底（ent 表达不了时由迁移承担）。
ALTER TABLE on_call_acknowledgements
    DROP CONSTRAINT IF EXISTS on_call_ack_status_check;
ALTER TABLE on_call_acknowledgements
    ADD CONSTRAINT on_call_ack_status_check
    CHECK (status IN ('pending', 'acknowledged', 'declined', 'escalated'));

-- 列表读面：按租户 + 状态过滤（值班工作台「待我确认」）。
CREATE INDEX IF NOT EXISTS on_call_ack_tenant_status_idx
    ON on_call_acknowledgements (tenant_id, status);

-- 超时升级扫描（Slice C）：按状态 + 创建时刻找过期待升级的回执。
CREATE INDEX IF NOT EXISTS on_call_ack_status_created_idx
    ON on_call_acknowledgements (status, created_at);

-- 值班人视图：查"派给我的待确认"（边级隔离在应用层用 assignee_id 谓词）。
CREATE INDEX IF NOT EXISTS on_call_ack_assignee_idx
    ON on_call_acknowledgements (tenant_id, assignee_id, status);
