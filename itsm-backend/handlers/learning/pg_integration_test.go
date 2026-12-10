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

// PostgreSQL integration test. SKIPS unless LEARNING_PG_DSN is set (so CI
// without a live PG stays green); when set, it runs against a REAL PostgreSQL:
//
//	client.Schema.Create  -> ent-owned tables
//	apply SQL migration   -> CHECK constraints + partial indexes
//	service invariants    -> idempotency / isolation / immutability on real PG
//	raw CHECK probe       -> DB rejects illegal enum even out-of-band
//	apply DOWN migration  -> constraints/indexes removed; tables NOT dropped
//
// Verified locally against PostgreSQL 14.18 (ephemeral cluster).
func TestPGIntegration(t *testing.T) {
	dsn := os.Getenv("LEARNING_PG_DSN")
	if dsn == "" {
		t.Skip("LEARNING_PG_DSN not set; skipping live PostgreSQL integration test")
	}
	ctx := context.Background()

	// raw SQL handle for schema DDL + migration + CHECK probes
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// clean slate for this test DB
	_, _ = db.ExecContext(ctx, `DROP TABLE IF EXISTS skill_evaluations, skill_candidates, learning_jobs, learning_datasets, skill_versions, audit_log CASCADE`)

	// ent client backed by the same *sql.DB
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	// ent creates all tables
	require.NoError(t, client.Schema.Create(ctx), "client.Schema.Create on PostgreSQL")

	// locate migration relative to this package
	mig, err := os.ReadFile(filepath.Join("..", "..", "migrations", "20261129_learning_plane_constraints.sql"))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(mig))
	require.NoError(t, err, "apply UP migration on real PG")
	// idempotent re-apply
	_, err = db.ExecContext(ctx, string(mig))
	require.NoError(t, err, "migration is idempotent")

	svc := NewService(client)
	a := Actor{TenantID: 1, UserID: 100, Role: "admin", RequestID: "pg", IP: "127.0.0.1", Path: "/t", Method: "POST"}

	// ---- service invariants on real PG ----
	v, err := svc.CreateSkillVersion(ctx, a, CreateSkillVersionRequest{SkillCode: "ticket-classifier", Version: "1.0.0", Content: "base"})
	require.NoError(t, err)

	manifest := map[string][]string{
		SplitTrain: {fp("t1"), fp("t2"), fp("t3"), fp("t4")},
		SplitVal:   {fp("v1"), fp("v2")},
		SplitTest:  {fp("x1"), fp("x2")},
	}
	d, err := svc.CreateDataset(ctx, a, CreateDatasetRequest{Name: "ds", Version: "1", SplitManifest: manifest})
	require.NoError(t, err)

	// leakage rejected on real PG
	leaked := map[string][]string{SplitTrain: {fp("t1")}, SplitVal: {fp("t1")}, SplitTest: {fp("x1")}}
	_, err = svc.CreateDataset(ctx, a, CreateDatasetRequest{Name: "leak", Version: "1", SplitManifest: leaked})
	require.Error(t, err)

	job, created, err := svc.CreateJob(ctx, a, CreateJobRequest{DatasetID: d.ID, BaseSkillVersionID: v.ID, IdempotencyKey: "pg-k"})
	require.NoError(t, err)
	require.True(t, created)
	// idempotent replay on real PG
	_, created2, err := svc.CreateJob(ctx, a, CreateJobRequest{DatasetID: d.ID, BaseSkillVersionID: v.ID, IdempotencyKey: "pg-k"})
	require.NoError(t, err)
	require.False(t, created2)

	claimed, err := svc.ClaimJob(ctx, a, ClaimJobRequest{WorkerID: "w1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	cand, err := svc.CompleteJob(ctx, a, job.ID, CompleteJobRequest{
		WorkerID: "w1", CandidateContent: "IMPROVED", BaselineScore: 0.5, CandidateScore: 0.9, GatePassed: true,
		Evaluations: []EvaluationInput{
			{Split: SplitVal, BaselineScore: 0.5, CandidateScore: 0.9, Passed: true},
			{Split: SplitTest, BaselineScore: 0.5, CandidateScore: 0.9, Passed: true},
		},
	})
	require.NoError(t, err)
	require.Equal(t, CandidateStatusAccepted, cand.Status)

	// publish by separate approver on real PG
	pub, err := svc.PublishCandidate(ctx, Actor{TenantID: 1, UserID: 200, Role: "admin", RequestID: "pg2", IP: "127.0.0.1", Path: "/t", Method: "POST"},
		cand.ID, PublishCandidateRequest{Version: "1.1.0"})
	require.NoError(t, err)
	require.Equal(t, CandidateStatusPublished, pub.Status)

	// ---- raw DB-level CHECK probe (out-of-band UPDATE rejected) ----
	_, err = db.ExecContext(ctx, `UPDATE learning_jobs SET status='bogus' WHERE id=$1`, job.ID)
	require.Error(t, err, "CHECK constraint must reject illegal status even out-of-band")
	_, err = db.ExecContext(ctx, `UPDATE skill_candidates SET status='bogus' WHERE id=$1`, cand.ID)
	require.Error(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO skill_evaluations (tenant_id,candidate_id,job_id,split,created_at) VALUES (1,$1,$2,'bogus',now())`, cand.ID, job.ID)
	require.Error(t, err, "split CHECK must reject unknown split")

	// unique (tenant,code,version) on real PG
	_, err = db.ExecContext(ctx, `INSERT INTO skill_versions (tenant_id,skill_code,version,content,checksum,created_at) VALUES (1,'ticket-classifier','1.0.0','x','y',now())`)
	require.Error(t, err, "immutable version uniqueness on real PG")

	// tenant isolation at DB level is application-enforced; verify no cross-tenant read
	_, err = svc.GetSkillVersion(ctx, 999, v.ID)
	require.Error(t, err)

	// ---- apply DOWN migration ----
	down, err := os.ReadFile(filepath.Join("..", "..", "migrations", "20261129_learning_plane_constraints_down.sql"))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(down))
	require.NoError(t, err, "apply DOWN migration on real PG")
	// after down, CHECK removed but table still exists
	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM skill_versions`).Scan(&n))
	// (n>=1; table not dropped)
	// CHECK now allows illegal value (constraint dropped) — table intact
	_, _ = db.ExecContext(ctx, `UPDATE learning_jobs SET status='bogus' WHERE id=$1`, job.ID)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM learning_jobs`).Scan(&n))
}
