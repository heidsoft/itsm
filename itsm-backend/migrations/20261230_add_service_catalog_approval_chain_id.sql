-- 20261230_add_service_catalog_approval_chain_id.sql
--
-- service_catalogs 加目录专属审批链绑定列：服务请求创建时按「目录绑定 > 租户激活链 >
-- 系统默认策略」解析审批计划，目录级配置此前无法落库也无法进入审批链路。
--
-- 列语义：0 = 未绑定目录专属链（回退租户激活链）；非 0 时必须是同租户、
-- entity_type=service_request 的有效审批链，由写入侧校验（失败关闭，不静默降级）。
--
-- 取可空整型而非 NOT NULL：存量行一律保持 NULL（等价于 0/未绑定），无需回填，
-- 避免在大表上做全量 UPDATE。ent schema 侧声明为 Optional()，语义一致。
--
-- 存量重复检测与修复方案：本列不参与任何唯一约束，不存在唯一性冲突面；
-- 无需去重迁移。跨租户/跨实体类型的非法绑定由写入侧与读取侧双层拒绝（fail closed）。
--
-- 执行顺序说明：bootstrap 先跑 ent 的 client.Schema.Create（它会按新 schema 建好该列），
-- 再跑本文件；本文件只对「跳过 auto-migrate、只跑版本化迁移」的库生效。
-- 幂等：ADD COLUMN IF NOT EXISTS，可重复执行。

ALTER TABLE service_catalogs
    ADD COLUMN IF NOT EXISTS approval_chain_id INTEGER;

CREATE INDEX IF NOT EXISTS idx_service_catalogs_tenant_approval_chain
    ON service_catalogs (tenant_id, approval_chain_id);
