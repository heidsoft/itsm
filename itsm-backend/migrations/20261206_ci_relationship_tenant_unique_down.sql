-- 20261206_ci_relationship_tenant_unique_down.sql
--
-- 回滚 20261206_ci_relationship_tenant_unique.sql：恢复
--   (source_ci_id, target_ci_id, relationship_type)
-- 的全表唯一索引。
--
-- 这是「有前提的回滚」：迁移后不同租户可以各自建立 source/target/type 相同的
-- 关系，这类组合在旧唯一键下不合法。直接重建必然失败，因此本文件只检测并拒绝，
-- 不自动删除关系或改写 tenant_id。前提不成立时应前滚修复，而不是回滚。

LOCK TABLE ci_relationships IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
    duplicate_groups INTEGER;
BEGIN
    SELECT COUNT(*) INTO duplicate_groups
    FROM (
        SELECT source_ci_id, target_ci_id, relationship_type
        FROM ci_relationships
        GROUP BY source_ci_id, target_ci_id, relationship_type
        HAVING COUNT(*) > 1
    ) duplicates;

    IF duplicate_groups > 0 THEN
        RAISE EXCEPTION
            'ci_relationships has % (source_ci_id, target_ci_id, relationship_type) group(s) spanning multiple tenants; resolve them before restoring the global relationship unique index',
            duplicate_groups
            USING ERRCODE = 'unique_violation';
    END IF;
END $$;

DROP INDEX IF EXISTS cirelationship_tenant_source_target_type;

ALTER TABLE ci_relationships DROP CONSTRAINT IF EXISTS cirelationship_source_ci_id_target_ci_id_relationship_type;
CREATE UNIQUE INDEX IF NOT EXISTS cirelationship_source_ci_id_target_ci_id_relationship_type
    ON ci_relationships (source_ci_id, target_ci_id, relationship_type);
