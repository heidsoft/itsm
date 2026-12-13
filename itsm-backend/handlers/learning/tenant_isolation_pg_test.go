package learning

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"itsm-backend/ent"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// learningTestDBPrefix 是本守卫的库名前缀护栏。
//
// 为什么必须校验库名：本守卫在连接后会
// `DROP TABLE IF EXISTS skill_evaluations, skill_candidates, ... CASCADE`
// ——**删表**。DSN 一旦拼错（例如误指向生产库或某个业务库），就是不可逆的
// 数据破坏。与 ci_ticket_link_tenant_postgres_test.go 的 ciLinkTestDBPrefix
// 同一约定：不满足前缀就 fail-closed 报错，而不是继续跑。
const learningTestDBPrefix = "itsm_init_test_learning"

// validateLearningTestDatabase 校验 DSN 指向的库名满足护栏。
//
// 判据：库名必须以 itsm_init_test_learning 开头——前缀本身（恰好相等）
// 也接受，因为 CI 与本地都用这一个库名；护栏拦的是「完全不同的库」
// （生产库、其它守卫的库）。
func validateLearningTestDatabase(dsn string) error {
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	if !strings.HasPrefix(name, learningTestDBPrefix) {
		return errors.New("this regression requires a database named " + learningTestDBPrefix + "...")
	}
	return nil
}

// openPGClient 在真实 PostgreSQL 上建出学习控制面所需的表与约束。
// 未设置 LEARNING_PG_DSN 时跳过，让没有 PG 的 CI 保持绿。
func openPGClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("LEARNING_PG_DSN")
	if dsn == "" {
		t.Skip("LEARNING_PG_DSN not set; skipping live PostgreSQL isolation test")
	}
	require.NoError(t, validateLearningTestDatabase(dsn),
		"DSN 指向的库不满足 %s 前缀护栏——拒绝连接（本守卫会 DROP TABLE，配错会破坏目标库）",
		learningTestDBPrefix)
	ctx := context.Background()

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, _ = db.ExecContext(ctx, `DROP TABLE IF EXISTS skill_evaluations, skill_candidates, learning_jobs, learning_datasets, skill_versions, audit_log CASCADE`)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx), "client.Schema.Create on PostgreSQL")

	mig, err := os.ReadFile(filepath.Join("..", "..", "migrations", "20261129_learning_plane_constraints.sql"))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(mig))
	require.NoError(t, err, "apply UP migration on real PG")

	return client
}

func TestTwoTenantWorkerActions_Postgres(t *testing.T) {
	workerActionsContract(t, openPGClient(t))
}

func TestTwoTenantApprovalActions_Postgres(t *testing.T) {
	approvalActionsContract(t, openPGClient(t))
}

func TestTwoTenantReadsAndLists_Postgres(t *testing.T) {
	readAndListContract(t, openPGClient(t))
}
