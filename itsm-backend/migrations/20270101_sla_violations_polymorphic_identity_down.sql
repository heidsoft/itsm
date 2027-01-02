-- 20270101_sla_violations_polymorphic_identity_down.sql
--
-- 回滚：恢复旧未解决唯一索引 (ticket_id, violation_type)。
--
-- 注意：
--   - 若库中已存在 ticket_type 不同但 (ticket_id, violation_type) 相同的未解决
--     记录（修复后事件/问题违约已真实落库），重建旧索引会因唯一冲突失败；
--     回滚前必须先人工处置这些跨类型同号记录，本脚本不做静默删除。
--   - 不恢复指向 tickets(id) 的外键 sla_violations_tickets_sla_violations：
--     修复后落库的事件/问题违约没有同 ID 工单行，恢复外键必然失败（且该外键
--     正是本缺陷根因）。若确需恢复，须先手工清理所有 ticket_type <> 'ticket'
--     的违约记录（会永久丢失事件/问题违约事实）后再手工 ADD CONSTRAINT。

DROP INDEX IF EXISTS sla_violation_unique_open_idx;

CREATE UNIQUE INDEX sla_violation_unique_open_idx
    ON sla_violations (ticket_id, violation_type)
    WHERE is_resolved = false;
