-- 20261129_learning_plane_constraints (rollback)
--
-- 只回滚本迁移新增的约束与索引，**不删表**。
--
-- 为什么不 DROP TABLE：五张表由 ent schema 拥有，`client.Schema.Create`
-- 是它们的创建者。在 SQL 回滚里删表会让「回滚迁移」与「ent 期望的 schema」
-- 直接冲突——下一次 bootstrap 会重建空表，看起来像回滚成功，实际是丢数据。
-- 需要彻底移除学习面时应同时删除 ent schema 并走一次评审，而不是靠 down SQL。
--
-- 幂等：DROP CONSTRAINT IF EXISTS / DROP INDEX IF EXISTS。

ALTER TABLE skill_versions       DROP CONSTRAINT IF EXISTS skill_versions_status_check;
ALTER TABLE learning_datasets    DROP CONSTRAINT IF EXISTS learning_datasets_status_check;
ALTER TABLE learning_jobs        DROP CONSTRAINT IF EXISTS learning_jobs_status_check;
ALTER TABLE skill_candidates     DROP CONSTRAINT IF EXISTS skill_candidates_status_check;
ALTER TABLE skill_evaluations    DROP CONSTRAINT IF EXISTS skill_evaluations_split_check;

DROP INDEX IF EXISTS idx_skill_candidates_publish_queue;
DROP INDEX IF EXISTS idx_learning_jobs_pending_queue;
