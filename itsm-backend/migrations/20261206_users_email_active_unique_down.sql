-- 20261206_users_email_active_unique_down.sql
--
-- 回滚 20261206_users_email_active_unique.sql：恢复 email 的全表唯一（含墓碑）。
--
-- 这是「有前提的回滚」：本迁移之后允许「已删除账号 + 活跃账号」共用同一 email，
-- 这类重复在全表唯一下不合法。直接重建必然失败，因此本文件只检测并拒绝，不自动
-- 删除墓碑或改写 email。前提不成立时的正确处置是前滚修复，而不是回滚。
--
-- 错误只报告重复组数，不输出 email 明文（避免把 PII 写进迁移日志）。运维可用：
--   SELECT email FROM users GROUP BY email HAVING COUNT(*) > 1;

LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
    duplicate_groups INTEGER;
BEGIN
    SELECT COUNT(*) INTO duplicate_groups
    FROM (
        SELECT email
        FROM users
        GROUP BY email
        HAVING COUNT(*) > 1
    ) duplicates;

    IF duplicate_groups > 0 THEN
        RAISE EXCEPTION
            'users has % email group(s) shared across active/soft-deleted rows; remove or rename the tombstones before restoring the global unique constraint (query: SELECT email FROM users GROUP BY email HAVING COUNT(*) > 1)',
            duplicate_groups
            USING ERRCODE = 'unique_violation';
    END IF;
END $$;

DROP INDEX IF EXISTS users_email_active_unique;

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_email_key;
ALTER TABLE users ADD CONSTRAINT users_email_key UNIQUE (email);
