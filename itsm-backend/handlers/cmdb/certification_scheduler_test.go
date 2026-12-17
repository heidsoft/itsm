package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func scheduleFixture(t *testing.T, client *ent.Client) (*CertificationScheduler, certificationRule, int) {
	t.Helper()
	ctx := t.Context()
	tenant := client.Tenant.Create().SetName("schedule").SetCode("cert-schedule").SetDomain("schedule.test").SetStatus("active").SaveX(ctx)
	typ := client.CIType.Create().SetName("Server").SetTenantID(tenant.ID).SaveX(ctx)
	actor := client.User.Create().SetUsername("cert-manager").SetName("cert manager").SetEmail("cert@example.test").SetRole("admin").SetActive(true).SetPasswordHash("test").SetTenantID(tenant.ID).SaveX(ctx)
	ci := client.ConfigurationItem.Create().SetTenantID(tenant.ID).SetName("first").SetOwnerID(actor.ID).SetCiTypeID(typ.ID).SetCriticality("high").SaveX(ctx)
	r := certificationRule{TenantID: tenant.ID, TypeID: typ.ID, Criticality: "high", AssigneeID: actor.ID, IntervalDays: 90, DueDays: 7}
	raw, err := json.Marshal([]certificationRule{r})
	require.NoError(t, err)
	w, err := NewCICertificationService(client, zap.NewNop().Sugar()).Scheduler(string(raw))
	require.NoError(t, err)
	return w, r, ci.ID
}

func TestCertificationSchedulerLifecycle(t *testing.T) {
	f := newCertHandlerFixture(t)
	ctx, db := t.Context(), f.client
	w, r, id := scheduleFixture(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	for _, raw := range []string{"[]", "[{}]", "[{\"unknown\":true}]", "null"} {
		_, err := w.svc.Scheduler(raw)
		require.Error(t, err)
	}
	raw, _ := json.Marshal([]certificationRule{r, r})
	_, err := w.svc.Scheduler(string(raw))
	require.Error(t, err)
	off, err := w.svc.Scheduler("")
	require.NoError(t, err)
	require.Nil(t, off)
	_, err = w.svc.scheduleBatch(tenantctx.WithTenantID(ctx, f.tenantID), r, now)
	require.ErrorIs(t, err, errInactiveScope)

	create := func(name string) *ent.ConfigurationItemCreate {
		return db.ConfigurationItem.Create().SetName(name).SetTenantID(r.TenantID).SetCiTypeID(r.TypeID).SetOwnerID(r.AssigneeID).SetCriticality("high")
	}
	create("scrapped").SetLifecycleStatus(common.CILifecycleStatusScrapped).SaveX(ctx)
	create("low").SetCriticality("low").SaveX(ctx)
	create("fresh").SetLastConfirmedAt(now.AddDate(0, 0, -89)).SaveX(ctx)
	tick := func(want, fail int) {
		t.Helper()
		n, bad := w.runOnce(ctx, now)
		require.Equal(t, fail, bad)
		require.Equal(t, want, n)
	}
	db.User.UpdateOneID(r.AssigneeID).SetActive(false).ExecX(ctx)
	tick(0, 1)
	db.User.UpdateOneID(r.AssigneeID).SetActive(true).SetRole("end_user").ExecX(ctx)
	tick(0, 1)
	db.User.UpdateOneID(r.AssigneeID).SetRole("admin").ExecX(ctx)
	tick(1, 0)
	tick(0, 0)
	task := db.CICertificationTask.Query().OnlyX(ctx)
	require.Equal(t, id, task.CiID)
	require.Equal(t, "schedule", task.Source)
	require.Equal(t, r.AssigneeID, task.AssigneeID)
	require.True(t, task.DueAt.Equal(now.AddDate(0, 0, 7)))
	_, err = w.svc.ConfirmTask(ctx, r.TenantID, r.AssigneeID, task.ID, nil)
	require.NoError(t, err)
	tick(0, 0)
	db.ConfigurationItem.UpdateOneID(id).SetLastConfirmedAt(now.AddDate(0, 0, -90)).ExecX(ctx)
	tick(1, 0)
	db.Tenant.UpdateOneID(r.TenantID).SetStatus("suspended").ExecX(ctx)
	tick(0, 1)
}

func TestCertificationQueueFiltersBeforePagination(t *testing.T) {
	f := newCertHandlerFixture(t)
	ctx := t.Context()
	h := NewCICertificationHandler(NewCICertificationService(f.client, zap.NewNop().Sugar()), zap.NewNop().Sugar())
	f.router.GET("/api/v1/cmdb/certification/tasks", h.ListTasks)
	past := time.Now().Add(-time.Hour)
	f.client.CICertificationTask.Create().SetCiID(f.ciID).SetTenantID(f.tenantID).SetDueAt(past).SetStatus("pending").SaveX(ctx)
	f.client.CICertificationTask.Create().SetCiID(f.ciID).SetTenantID(f.tenantID).SetStatus("confirmed").SaveX(ctx)
	other := f.client.Tenant.Create().SetName("other").SetCode("foreign").SetDomain("foreign.test").SaveX(ctx)
	f.client.CICertificationTask.Create().SetCiID(f.ciID).SetTenantID(other.ID).SetDueAt(past).SetStatus("pending").SaveX(ctx)
	for _, tc := range []struct {
		status     string
		http, code int
	}{{"overdue", 200, 0}, {"invalid", 400, common.ParamErrorCode}} {
		res := httptest.NewRecorder()
		f.router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/cmdb/certification/tasks?page=1&pageSize=1&status="+tc.status, nil))
		require.Equal(t, tc.http, res.Code)
		var env struct {
			Code int                             `json:"code"`
			Data dto.CICertificationListResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &env))
		require.Equal(t, tc.code, env.Code)
		require.NotContains(t, res.Body.String(), "tenant_id")
		if tc.code != 0 {
			continue
		}
		require.Equal(t, 1, env.Data.Total)
		require.Equal(t, 2, env.Data.AllTotal)
		require.Equal(t, 1, env.Data.TotalPages)
		require.Len(t, env.Data.Items, 1)
		require.True(t, env.Data.Items[0].IsOverdue)
		require.Equal(t, "cert-ci", env.Data.Items[0].CIName)
		require.Contains(t, res.Body.String(), `"isOverdue":true`)
	}
}

// Each PostgreSQL run uses a private schema in a dedicated, local test cluster.
func TestCertificationSchedulerPostgres(t *testing.T) {
	socket := os.Getenv("ITSM_CERT_TEST_SOCKET")
	if socket == "" {
		t.Skip("set ITSM_CERT_TEST_SOCKET to the private PostgreSQL test socket directory")
	}
	if socket[0] != '/' {
		t.Fatal("local socket directory required")
	}
	ctx := t.Context()
	dsn := fmt.Sprintf("host=%s port=56542 dbname=itsm_cert_test sslmode=disable", socket)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	schema := fmt.Sprintf("cert_%d", time.Now().UnixNano())
	_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer db.ExecContext(context.WithoutCancel(ctx), "DROP SCHEMA "+schema+" CASCADE")
	scoped := dsn + " search_path=" + schema
	client := enttest.Open(t, "postgres", scoped)
	defer client.Close()
	setup, err := sql.Open("postgres", scoped)
	require.NoError(t, err)
	defer setup.Close()
	migration, err := os.ReadFile("../../migrations/20261126_certification_pending_unique.sql")
	require.NoError(t, err)
	_, err = setup.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	w, r, _ := scheduleFixture(t, client)
	for i := 0; i < certificationBatchSize; i++ {
		client.ConfigurationItem.Create().SetTenantID(r.TenantID).SetName(fmt.Sprintf("ci-%d", i)).SetOwnerID(r.AssigneeID).SetCiTypeID(r.TypeID).SetCriticality("high").SaveX(ctx)
	}
	now := time.Now()
	// A database constraint failure must leave no partial batch.
	_, err = setup.ExecContext(ctx, "ALTER TABLE ci_certification_tasks ADD CONSTRAINT reject_second CHECK (ci_id <> 2)")
	require.NoError(t, err)
	n0, f0 := w.runOnce(ctx, now)
	require.Zero(t, n0)
	require.Equal(t, 1, f0)
	require.Zero(t, client.CICertificationTask.Query().CountX(ctx))
	_, err = setup.ExecContext(ctx, "ALTER TABLE ci_certification_tasks DROP CONSTRAINT reject_second")
	require.NoError(t, err)
	var wg sync.WaitGroup
	counts := [2]int{}
	failures := [2]int{}
	for i := range counts {
		wg.Add(1)
		go func() { defer wg.Done(); counts[i], failures[i] = w.runOnce(ctx, now) }()
	}
	wg.Wait()
	require.Zero(t, failures)
	require.Equal(t, certificationBatchSize+1, counts[0]+counts[1])
	n, failed := w.runOnce(ctx, now)
	require.Zero(t, failed)
	require.Zero(t, n)
	require.Equal(t, certificationBatchSize+1, client.CICertificationTask.Query().CountX(ctx))
}
