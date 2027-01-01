-- 20270101_sla_violations_polymorphic_identity.sql
--
-- 背景：sla_violations 用 ticket_type + ticket_id 多态定位聚合根
-- （ticket / incident / problem 共用同一张表），但 ticket_id 上存在指向
-- tickets(id) 的必填外键，且未解决唯一索引只覆盖 (ticket_id, violation_type)。
-- PostgreSQL 实测：事件/问题违约以 ticket_id=<incident/problem id> 写入时，
-- 没有同 ID 工单即触发外键约束失败，而服务层把约束错误一律当「重复跳过」
-- 静默吞掉 → 事件/问题违约记录永不落库、通知/升级/报表拿不到真实违约事实；
-- 即使恰好存在同 ID 工单，跨表同 ID 又会撞旧唯一索引（三张表各自从 1 起编）。
--
-- 本迁移做两件事：
--   1. 删除 sla_violations_tickets_sla_violations 外键。ticket_id 是多态聚合根
--      ID，不能绑定单表；引用完整性由写入侧（只写已存在且同租户的聚合根）+
--      ticket_type 词表保证。
--   2. 重建未解决部分唯一索引，键加入 tenant_id 与 ticket_type，使工单/事件/
--      问题三域同号同类型违约互不挤占。
--
-- 存量数据与重复性：旧唯一索引 (ticket_id, violation_type) WHERE is_resolved=false
-- 比新键 (tenant_id, ticket_type, ticket_id, violation_type) 更严格（新键是旧键
-- 的超集），因此凡旧索引生效过的库，存量行不可能在新键上重复；若某库从未建过
-- 旧索引且已有重复，CREATE UNIQUE INDEX 会显式失败并阻止启动（fail closed），
-- 需先人工合并重复的未解决违约行，不做静默丢弃。
--
-- 回滚：见同名 _down.sql（恢复旧唯一索引；不恢复外键——修复后写入的事件/问题
-- 违约没有对应工单行，恢复外键必然失败，且该外键正是本缺陷根因）。
--
-- 幂等：DROP CONSTRAINT IF EXISTS + DROP INDEX IF EXISTS + CREATE UNIQUE INDEX。

ALTER TABLE sla_violations
    DROP CONSTRAINT IF EXISTS sla_violations_tickets_sla_violations;

DROP INDEX IF EXISTS sla_violation_unique_open_idx;

CREATE UNIQUE INDEX sla_violation_unique_open_idx
    ON sla_violations (tenant_id, ticket_type, ticket_id, violation_type)
    WHERE is_resolved = false;
