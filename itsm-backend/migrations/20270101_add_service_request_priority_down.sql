-- 20270101_add_service_request_priority_down.sql
--
-- 回滚：删除 service_requests.priority 列及其索引。
-- 注意：回滚会丢失已录入的优先级，且审批链的 ConditionPriorities 在服务请求上
-- 将重新退化为「恒不匹配」；仅在确认无存量依赖或已完成数据备份时执行。

DROP INDEX IF EXISTS idx_service_requests_tenant_priority;

ALTER TABLE service_requests
    DROP COLUMN IF EXISTS priority;
