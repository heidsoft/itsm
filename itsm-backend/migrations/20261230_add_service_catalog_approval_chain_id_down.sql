-- 20261230_add_service_catalog_approval_chain_id_down.sql
--
-- 回滚：删除 service_catalogs.approval_chain_id 列及其索引。
-- 注意：回滚会丢失已配置的目录级审批链绑定（数据不可恢复），
-- 仅在确认无存量绑定或已完成数据备份时执行。

DROP INDEX IF EXISTS idx_service_catalogs_tenant_approval_chain;

ALTER TABLE service_catalogs
    DROP COLUMN IF EXISTS approval_chain_id;
