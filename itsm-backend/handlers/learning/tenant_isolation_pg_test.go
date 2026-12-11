package learning

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"itsm-backend/ent"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// openPGClient 在真实 PostgreSQL 上建出学习控制面所需的表与约束。
// 未设置 LEARNING_PG_DSN 时跳过，让没有 PG 的 CI 保持绿。
func openPGClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("LEARNING_PG_DSN")
	if dsn == "" {
		t.Skip("LEARNING_PG_DSN not set; skipping live PostgreSQL isolation test")
	}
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
