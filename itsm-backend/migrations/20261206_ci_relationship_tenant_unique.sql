-- 20261206_ci_relationship_tenant_unique.sql
--
-- ci_relationships 的去重唯一索引此前是
--   (source_ci_id, target_ci_id, relationship_type)
-- 不含 tenant_id。CI ID 目前全局唯一，所以跨租户碰撞暂时不会发生；但唯一键
-- 语义与 AGENTS.md「业务唯一键默认按 tenant 组合唯一」不一致，一旦未来引入
-- 租户内 ID 或 CI 复制，就会立刻变成跨租户阻塞。
--
-- 本迁移把唯一键改为
--   (tenant_id, source_ci_id, target_ci_id, relationship_type)
-- 并在建索引前 fail-closed 检查两类脏数据：
--   1) 新唯一键下的重复行；
--   2) relationship.tenant_id 与 source/target CI 的 tenant_id 不一致的越界行，
--      也包含 tenant_id 为 NULL 或 CI 已缺失的行——它们会绕过 tenant 唯一键，
--      因此用 IS DISTINCT FROM + LEFT JOIN 一并拦下。
-- 任何一类存在都拒绝执行，由人工修复后重跑；禁止静默去重或改写租户归属。
--
-- 索引名必须与 ent/schema/ci_relationship.go 的 StorageKey 逐字一致：
-- Ent 默认名有 68 字节，超过 PostgreSQL 63 字节标识符上限，Ent 会加哈希后缀
-- 截断，而本文件里的长名会被 PostgreSQL 截成另一个名字，结果同一张表上出现
-- 两个内容相同的唯一索引，且 DROP 不掉另一个。因此 schema 侧固定了短名
-- cirelationship_tenant_source_target_type。
--
-- 执行顺序：bootstrap 先跑 ent 的 client.Schema.Create（additive，会按新
-- schema 建好新索引，但不会删除旧索引），再跑本文件。本文件负责删除旧索引；
-- 对只跑版本化迁移的库同样成立，语句写成幂等。不写内嵌 BEGIN/COMMIT，
-- 由迁移执行器的托管事务保证原子性。

LOCK TABLE ci_relationships IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
    duplicate_groups INTEGER;
    cross_tenant_rows INTEGER;
BEGIN
    SELECT COUNT(*) INTO duplicate_groups
    FROM (
        SELECT tenant_id, source_ci_id, target_ci_id, relationship_type
        FROM ci_relationships
        GROUP BY tenant_id, source_ci_id, target_ci_id, relationship_type
        HAVING COUNT(*) > 1
    ) duplicates;

    IF duplicate_groups > 0 THEN
        RAISE EXCEPTION
            'ci_relationships has % duplicated (tenant_id, source_ci_id, target_ci_id, relationship_type) group(s); deduplicate before adding the tenant-scoped unique index',
            duplicate_groups
            USING ERRCODE = 'unique_violation';
    END IF;

    SELECT COUNT(*) INTO cross_tenant_rows
    FROM ci_relationships r
    LEFT JOIN configuration_items s ON s.id = r.source_ci_id
    LEFT JOIN configuration_items t ON t.id = r.target_ci_id
    WHERE r.tenant_id IS DISTINCT FROM s.tenant_id
       OR r.tenant_id IS DISTINCT FROM t.tenant_id;

    IF cross_tenant_rows > 0 THEN
        RAISE EXCEPTION
            'ci_relationships has % row(s) whose tenant_id disagrees with the source or target CI tenant (or whose CI is missing); fix or remove them before adding the tenant-scoped unique index',
            cross_tenant_rows
            USING ERRCODE = 'check_violation';
    END IF;
END $$;

-- 旧的全局唯一索引；若手工建过同名约束也一并清理。
ALTER TABLE ci_relationships DROP CONSTRAINT IF EXISTS cirelationship_source_ci_id_target_ci_id_relationship_type;
DROP INDEX IF EXISTS cirelationship_source_ci_id_target_ci_id_relationship_type;

CREATE UNIQUE INDEX IF NOT EXISTS cirelationship_tenant_source_target_type
    ON ci_relationships (tenant_id, source_ci_id, target_ci_id, relationship_type);
