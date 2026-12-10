-- 20261206_users_email_active_unique.sql
--
-- users.email 的唯一性从「全表唯一（含墓碑）」收窄为「未删除行内唯一」。
--
-- 背景：20261029_users_soft_delete.sql 给 users 加了 deleted_at，DELETE /users/:id
-- 改为写墓碑。但 email 一直是字段级 Unique()（Postgres 名 users_email_key），
-- 于是一个账号被删除后，它的邮箱被墓碑永久占用：同一个人无法重新注册、管理员
-- 无法用原邮箱再邀请，且没有回收入口。email 的产品语义仍是「全局唯一」——找回
-- 密码按 email 单独定位账号（handlers/auth/service.go），不能按租户拆分。
--
-- 这里保留全局唯一，只把约束限定在 deleted_at IS NULL 的行：
--   users_email_active_unique ON users (email) WHERE deleted_at IS NULL
-- 因此「两个活跃账号同 email」仍由数据库拒绝；软删账号不占位。
--
-- Ent v0.14.6 无法在 schema 中表达 partial unique，所以 ent/schema/user.go 不再
-- 声明字段级 Unique()，唯一性只由本文件保证。不要把它改回 Unique()：ent 自动
-- 建表会重新加回全表唯一键。
--
-- 执行顺序：bootstrap 先跑 ent 的 client.Schema.Create（additive，不会删除已存在
-- 的 users_email_key），再跑本文件。本文件负责删除旧键并建 partial unique；
-- 对只跑版本化迁移的库同样成立，语句写成幂等。
--
-- 数据策略：存量「两个活跃账号同 email」必须让迁移失败，由人工合并/停用后重跑；
-- 禁止静默去重或伪造数据。

-- 预检与建索引共用一个排他锁，关闭「检查通过后、建索引前又有并发写入」的窗口。
LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
    duplicate_groups INTEGER;
BEGIN
    SELECT COUNT(*) INTO duplicate_groups
    FROM (
        SELECT email
        FROM users
        WHERE deleted_at IS NULL
        GROUP BY email
        HAVING COUNT(*) > 1
    ) duplicates;

    IF duplicate_groups > 0 THEN
        RAISE EXCEPTION
            'users has % active email group(s) shared by multiple accounts; merge or deactivate the duplicates before applying users_email_active_unique. Inspect with: SELECT email FROM users WHERE deleted_at IS NULL GROUP BY email HAVING COUNT(*) > 1',
            duplicate_groups
            USING ERRCODE = 'unique_violation';
    END IF;
END $$;

-- 旧的全表唯一键：ent 用字段级 Unique() 生成索引 users_email_key；
-- 手工建表可能是同名唯一约束。先删约束（若存在），再删索引（若存在），两者都幂等。
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_email_key;
DROP INDEX IF EXISTS users_email_key;

CREATE UNIQUE INDEX IF NOT EXISTS users_email_active_unique
    ON users (email) WHERE deleted_at IS NULL;
