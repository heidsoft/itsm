package migration

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 本文件是 migrations/20261201_service_request_request_key.sql 的实测证明：
// 在「表已存在但没有 request_key 列」的升级起点上跑真实脚本字节，
// 断言列/唯一索引/账本三件事，并验证重复执行与回滚。
//
// 为什么需要这条迁移：提交幂等（PR #158）只改了 ent schema，列与唯一索引
// 一直由 Schema.Create 隐式建出。版本化账本里查不到它，凡是只跑
// `migrate-tool -up`（不跑 Schema.Create）的升级路径都拿不到这一列。

const srRequestKeyVersion = "20261201_service_request_request_key"

// legacyServiceRequestsDDL 复现 #158 之前的形状：表在、列不在。
const legacyServiceRequestsDDL = `
CREATE TABLE service_requests (
	id serial PRIMARY KEY,
	tenant_id integer NOT NULL,
	catalog_id integer NOT NULL,
	requester_id integer NOT NULL,
	status text NOT NULL DEFAULT 'submitted',
	created_at timestamptz NOT NULL DEFAULT now()
)`

func findMigration(t *testing.T, version string) Migration {
	t.Helper()
	migs, err := FilesystemMigrations("../migrations")
	require.NoError(t, err)
	for _, m := range migs {
		if m.Version == version {
			return m
		}
	}
	t.Fatalf("migration %s not discovered on disk", version)
	return Migration{}
}

func srHasColumn(t *testing.T, ctx context.Context, db *sql.DB, column string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'service_requests'
			  AND column_name = $1
		)`, column).Scan(&exists))
	return exists
}

func srHasUniqueIndex(t *testing.T, ctx context.Context, db *sql.DB, indexName string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = current_schema()
			  AND tablename = 'service_requests'
			  AND indexname = $1
		)`, indexName).Scan(&exists))
	return exists
}

// TestServiceRequestRequestKeyMigration 版本化迁移在「列缺失的存量库」上的完整行为：
// 加列 → 建唯一索引 → 记账 → 重复执行不重复记账 → 唯一语义生效 → 可回滚。
func TestServiceRequestRequestKeyMigration(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)

	_, err := db.ExecContext(ctx, legacyServiceRequestsDDL)
	require.NoError(t, err)
	require.False(t, srHasColumn(t, ctx, db, "request_key"), "前置条件：升级起点没有 request_key 列")

	mig := findMigration(t, srRequestKeyVersion)
	require.NotEmpty(t, mig.SQLContent, "迁移必须携带 SQL")
	require.NotEmpty(t, mig.RollbackSQL, "迁移必须携带回滚 SQL")

	migrator := NewMigrator(db, zaptest.NewLogger(t).Sugar())
	require.NoError(t, migrator.EnsureMigrationsTable(ctx))

	applied, err := migrator.RunMigrations(ctx, []Migration{mig})
	require.NoError(t, err)
	require.Equal(t, 1, applied, "首次应应用 1 条迁移")

	require.True(t, srHasColumn(t, ctx, db, "request_key"), "迁移后必须存在 request_key 列")
	require.True(t, srHasUniqueIndex(t, ctx, db, "servicerequest_tenant_id_requester_id_request_key"),
		"迁移后必须存在提交幂等唯一索引")

	recorded, err := migrator.GetAppliedMigrations(ctx)
	require.NoError(t, err)
	var found bool
	for _, m := range recorded {
		if m.Version == srRequestKeyVersion {
			found = true
		}
	}
	require.True(t, found, "迁移必须记入 schema_migrations（否则账本仍无法解释这一列从哪来）")

	// 幂等：已记账后再跑不重复执行。
	again, err := migrator.RunMigrations(ctx, []Migration{mig})
	require.NoError(t, err)
	require.Equal(t, 0, again, "已应用的迁移不应重复执行")

	// 唯一语义：同 (tenant, requester, key) 冲突，跨申请人/跨租户互不影响，多 NULL 共存。
	insert := func(tenant, requester int, key any) error {
		_, err := db.ExecContext(ctx, `
			INSERT INTO service_requests (tenant_id, catalog_id, requester_id, request_key)
			VALUES ($1, 1, $2, $3)`, tenant, requester, key)
		return err
	}
	require.NoError(t, insert(1, 10, "k1"))
	require.Error(t, insert(1, 10, "k1"), "同一 (tenant, requester, key) 必须撞唯一约束")
	require.NoError(t, insert(1, 11, "k1"), "不同申请人的同 key 应各自独立")
	require.NoError(t, insert(2, 10, "k1"), "跨租户同 key 应各自独立")
	require.NoError(t, insert(1, 10, nil), "存量行 NULL 不受唯一索引影响")
	require.NoError(t, insert(1, 10, nil), "多个 NULL 必须共存（无需回填历史数据）")

	// 回滚：列与索引一起消失，账本记录被删除。
	require.NoError(t, migrator.RollbackMigration(ctx, mig))
	require.False(t, srHasColumn(t, ctx, db, "request_key"), "回滚后列必须消失")
	require.False(t, srHasUniqueIndex(t, ctx, db, "servicerequest_tenant_id_requester_id_request_key"),
		"回滚后索引必须消失")
	afterRollback, err := migrator.GetAppliedMigrations(ctx)
	require.NoError(t, err)
	for _, m := range afterRollback {
		require.NotEqual(t, srRequestKeyVersion, m.Version, "回滚后账本记录必须删除")
	}
}
