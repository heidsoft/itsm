-- 回滚：移除服务申请提交幂等键
--
-- 注意这是**有损**回滚：已写入的 request_key 会随列一起消失，重复提交保护随之失效
-- （同一业务请求重复提交会重新产生多行申请）。仅在确认要放弃提交幂等时使用。
--
-- 用普通 DROP INDEX 而非 CONCURRENTLY：RollbackMigration 在事务内执行，
-- CONCURRENTLY 形式在事务块内会被 PG 拒绝（25001）。回滚属维护动作，短暂持锁可接受。
DROP INDEX IF EXISTS servicerequest_tenant_id_requester_id_request_key;

ALTER TABLE service_requests DROP COLUMN IF EXISTS request_key;
