-- 服务申请提交幂等键：service_requests.request_key 与 (tenant, requester, key) 唯一索引
--
-- 背景：提交幂等（PR #158）只改了 ent schema，列与唯一索引一直由 ent Schema.Create
-- 隐式建出，从未进入版本化迁移（schema_migrations 里查不到任何 request_key 记录）。
-- 后果：凡「表在加列之前就已存在」且不跑 Schema.Create 的实例——用 migrate-tool -up
-- 做版本化升级、或以 ITSM_AUTO_MIGRATE=false 长期运行的部署——永远拿不到这一列，
-- 升级后 service_requests 的任何查询都会因列不存在而失败。
--
-- 幂等：ADD COLUMN IF NOT EXISTS / CREATE INDEX IF NOT EXISTS，可重复执行；
-- 全新安装时 Schema.Create 已建好列与索引，本迁移退化为纯记账。
--
-- 锁：唯一索引用 CONCURRENTLY 建，避免大表升级期间阻塞写入（本文件因此走
-- migrator 的非事务路径）。存量行 request_key 为 NULL，PG 下多个 NULL 互不相等，
-- 故建唯一索引不需要回填、也不会撞历史数据。
ALTER TABLE service_requests ADD COLUMN IF NOT EXISTS request_key VARCHAR(128);

CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS servicerequest_tenant_id_requester_id_request_key
    ON service_requests (tenant_id, requester_id, request_key);
