-- 20261129_learning_plane_constraints
--
-- Agent Learning Plane（批次 A）的**追加约束**迁移。
--
-- 边界声明（重要，不要在这里建表）：
--   五张表（skill_versions / learning_datasets / learning_jobs /
--   skill_candidates / skill_evaluations）由 ent schema 定义，表结构由
--   `client.Schema.Create` 在 ITSM_AUTO_MIGRATE=true 的 bootstrap job 中创建。
--   本迁移只补 ent 无法表达、但线上必须存在的两类对象：
--
--     1. status / split 的 CHECK 约束——状态机真源在 Go service，但数据库层
--        仍要拒绝非法枚举值。只靠应用层校验时，一次运维手工 UPDATE 就能写入
--        一个 service 不认识的状态，之后所有状态流转都会静默失败。
--     2. 发布队列的**部分索引**——审批人只看 accepted+gate_passed 的候选，
--        这是唯一的待办面；部分索引让该查询不随历史候选线性变慢。
--
-- 幂等：全部用 IF NOT EXISTS 语义（DO 块检查 pg_constraint），可重复执行。

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'skill_versions_status_check'
    ) THEN
        ALTER TABLE skill_versions
            ADD CONSTRAINT skill_versions_status_check
            CHECK (status IN ('draft', 'candidate', 'approved', 'published', 'retired'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'learning_datasets_status_check'
    ) THEN
        ALTER TABLE learning_datasets
            ADD CONSTRAINT learning_datasets_status_check
            CHECK (status IN ('draft', 'ready', 'archived'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'learning_jobs_status_check'
    ) THEN
        ALTER TABLE learning_jobs
            ADD CONSTRAINT learning_jobs_status_check
            CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'cancelled'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'skill_candidates_status_check'
    ) THEN
        ALTER TABLE skill_candidates
            ADD CONSTRAINT skill_candidates_status_check
            CHECK (status IN ('proposed', 'evaluating', 'accepted', 'rejected', 'published'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'skill_evaluations_split_check'
    ) THEN
        ALTER TABLE skill_evaluations
            ADD CONSTRAINT skill_evaluations_split_check
            CHECK (split IN ('train', 'val', 'test'));
    END IF;
END $$;

-- 审批待办面：只看已通过门禁且状态为 accepted 的候选。
CREATE INDEX IF NOT EXISTS idx_skill_candidates_publish_queue
    ON skill_candidates (tenant_id, created_at)
    WHERE status = 'accepted' AND gate_passed = TRUE;

-- Worker 抢占扫描的补充索引：pending 任务按创建时间先后被抢占。
CREATE INDEX IF NOT EXISTS idx_learning_jobs_pending_queue
    ON learning_jobs (tenant_id, created_at)
    WHERE status = 'pending';
