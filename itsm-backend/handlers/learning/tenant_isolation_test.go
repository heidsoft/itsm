package learning

import (
	"context"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"itsm-backend/common"
	"itsm-backend/ent"
)

// 两个独立租户的隔离契约：对方租户即使同为 super_admin，也读不到、列不出、
// 改不动属主的任务与候选。
//
// 断言落在错误类别上而不只是「不是 200」：预读类路径跨租户必须 fail closed 为
// NotFound。若只看状态码，Heartbeat 这类「预读 → 判预算 → 条件更新」的路径在
// 丢掉租户谓词后仍可能因为末尾更新命中 0 行而碰巧返回非 200，却已经把属主的
// 预算与存在性泄漏给调用方。每个反向断言之后都回到属主租户复查副作用。
// 同一份契约在 sqlite 与真实 PostgreSQL 上各跑一遍（PG 版见 tenant_isolation_pg_test.go）。

// seedRunningJob 走真实 HTTP 流程建出「已被 w1 抢占、租约有效」的任务。
func seedRunningJob(t *testing.T, r *gin.Engine, workerID string) (baseID, datasetID, jobID int) {
	t.Helper()
	code, body := doJSON(t, r, "POST", "/api/v1/learning/skill-versions", map[string]any{
		"skillCode": "ticket-classifier", "version": "1.0.0", "content": "base",
	})
	require.Equal(t, http.StatusOK, code, body)
	baseID = int(dig(body, "data", "id").(float64))

	code, body = doJSON(t, r, "POST", "/api/v1/learning/datasets", map[string]any{
		"name": "ds", "version": "1",
		"splitManifest": map[string][]string{
			"train": {fp("t1"), fp("t2"), fp("t3"), fp("t4")},
			"val":   {fp("v1"), fp("v2")},
			"test":  {fp("x1"), fp("x2")},
		},
	})
	require.Equal(t, http.StatusOK, code, body)
	datasetID = int(dig(body, "data", "id").(float64))

	code, body = doJSON(t, r, "POST", "/api/v1/learning/jobs", map[string]any{
		"datasetId": datasetID, "baseSkillVersionId": baseID, "idempotencyKey": "iso-k",
	})
	require.Equal(t, http.StatusOK, code, body)
	jobID = int(dig(body, "data", "id").(float64))

	code, body = doJSON(t, r, "POST", "/api/v1/learning/jobs/claim", map[string]any{"workerId": workerID})
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, float64(jobID), dig(body, "data", "id"), body)
	return baseID, datasetID, jobID
}

// requireNotFound 断言跨租户访问以 NotFound 结束，而不是冲突、校验或成功。
func requireNotFound(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var appErr *common.AppError
	require.ErrorAs(t, err, &appErr, "跨租户访问必须返回 AppError，实际：%v", err)
	require.Equal(t, http.StatusNotFound, appErr.HTTPStatus,
		"跨租户访问必须 fail closed 为 404，实际 %d：%s", appErr.HTTPStatus, appErr.Message)
}

func workerActionsContract(t *testing.T, client *ent.Client) {
	t.Helper()
	ctx := context.Background()
	svc := NewService(client)
	owner := fullRouter(t, client, "super_admin", 1, 100)
	other := fullRouter(t, client, "super_admin", 2, 999)
	intruder := actor(2, 999, "admin")
	_, _, jobID := seedRunningJob(t, owner, "w1")

	code, body := doJSON(t, other, "GET", "/api/v1/learning/jobs/"+itoa(jobID), nil)
	require.Equal(t, http.StatusNotFound, code, body)
	_, err := svc.GetJob(ctx, 2, jobID)
	requireNotFound(t, err)

	// 消耗值远超预算：属主租户会走超预算分支，跨租户必须先在预读处 fail closed。
	overBudget := map[string]any{"workerId": "w1", "consumedTokens": 1 << 40, "leaseSeconds": 60}
	code, body = doJSON(t, other, "POST", "/api/v1/learning/jobs/"+itoa(jobID)+"/heartbeat", overBudget)
	require.Equal(t, http.StatusNotFound, code, body)
	_, err = svc.Heartbeat(ctx, intruder, jobID, HeartbeatRequest{WorkerID: "w1", ConsumedTokens: 1 << 40, LeaseSeconds: 60})
	requireNotFound(t, err)

	// FailJob 不预读，按租户+状态+租约条件更新：命中 0 行即冲突，不写任何东西。
	code, body = doJSON(t, other, "POST", "/api/v1/learning/jobs/"+itoa(jobID)+"/fail", map[string]any{
		"workerId": "w1", "errorClass": "boom",
	})
	require.Equal(t, http.StatusConflict, code, body)
	_, err = svc.FailJob(ctx, intruder, jobID, FailJobRequest{WorkerID: "w1", ErrorClass: "boom"})
	require.Error(t, err)

	code, body = doJSON(t, other, "POST", "/api/v1/learning/jobs/"+itoa(jobID)+"/cancel", nil)
	require.Equal(t, http.StatusNotFound, code, body)
	_, err = svc.CancelJob(ctx, intruder, jobID)
	requireNotFound(t, err)

	code, body = doJSON(t, other, "POST", "/api/v1/learning/jobs/"+itoa(jobID)+"/complete", map[string]any{
		"workerId": "w1", "candidateContent": "CROSS TENANT", "gatePassed": true,
	})
	require.Equal(t, http.StatusNotFound, code, body)
	_, err = svc.CompleteJob(ctx, intruder, jobID, CompleteJobRequest{WorkerID: "w1", CandidateContent: "CROSS TENANT"})
	requireNotFound(t, err)

	code, body = doJSON(t, other, "POST", "/api/v1/learning/jobs/claim", map[string]any{"workerId": "intruder"})
	require.Equal(t, http.StatusOK, code, body)
	require.Nil(t, dig(body, "data"), "对方租户不得抢占属主任务")
	claimed, err := svc.ClaimJob(ctx, intruder, ClaimJobRequest{WorkerID: "intruder"})
	require.NoError(t, err)
	require.Nil(t, claimed)

	// 属主复查：状态、租约、尝试次数与消耗都没被对方租户改动。
	code, body = doJSON(t, owner, "GET", "/api/v1/learning/jobs/"+itoa(jobID), nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "running", dig(body, "data", "status"))
	require.Equal(t, "w1", dig(body, "data", "leaseOwner"))
	require.Equal(t, float64(1), dig(body, "data", "attempts"))
	require.Equal(t, float64(0), dig(body, "data", "consumedTokens"))
	require.Equal(t, false, dig(body, "data", "cancelRequested"))
	require.Equal(t, "", dig(body, "data", "errorClass"))

	code, body = doJSON(t, other, "GET", "/api/v1/learning/candidates", nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, float64(0), dig(body, "data", "total"))
}

func approvalActionsContract(t *testing.T, client *ent.Client) {
	t.Helper()
	ctx := context.Background()
	svc := NewService(client)
	owner := fullRouter(t, client, "super_admin", 1, 100)
	other := fullRouter(t, client, "super_admin", 2, 999)
	intruder := actor(2, 999, "admin")
	candID := seedPublishableCandidate(t, owner)

	code, body := doJSON(t, other, "GET", "/api/v1/learning/candidates/"+itoa(candID), nil)
	require.Equal(t, http.StatusNotFound, code, body)
	_, err := svc.GetCandidate(ctx, 2, candID)
	requireNotFound(t, err)

	code, body = doJSON(t, other, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/reject",
		map[string]any{"reason": "cross tenant"})
	require.Equal(t, http.StatusNotFound, code, body)
	_, err = svc.RejectCandidate(ctx, intruder, candID, RejectCandidateRequest{Reason: "cross tenant"})
	requireNotFound(t, err)

	code, body = doJSON(t, other, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/publish",
		map[string]any{"version": "2.0.0"})
	require.Equal(t, http.StatusNotFound, code, body)
	_, err = svc.PublishCandidate(ctx, intruder, candID, PublishCandidateRequest{Version: "2.0.0"})
	requireNotFound(t, err)

	code, body = doJSON(t, owner, "GET", "/api/v1/learning/candidates/"+itoa(candID), nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "accepted", dig(body, "data", "status"))
	require.Equal(t, "", dig(body, "data", "approvedBy"))
	require.Equal(t, "", dig(body, "data", "rejectionReason"))
	require.Equal(t, float64(0), dig(body, "data", "publishedVersionId"))

	// 对方租户的发布请求不得凭空产出技能版本。
	code, body = doJSON(t, owner, "GET", "/api/v1/learning/skill-versions?skillCode=ticket-classifier", nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, float64(1), dig(body, "data", "total"), body)
}

func readAndListContract(t *testing.T, client *ent.Client) {
	t.Helper()
	ctx := context.Background()
	svc := NewService(client)
	owner := fullRouter(t, client, "super_admin", 1, 100)
	other := fullRouter(t, client, "super_admin", 2, 999)
	baseID, datasetID, jobID := seedRunningJob(t, owner, "w1")

	for _, tc := range []struct {
		path string
		id   int
		read func(tenantID int) error
	}{
		{"/api/v1/learning/skill-versions/", baseID, func(tenantID int) error {
			_, err := svc.GetSkillVersion(ctx, tenantID, baseID)
			return err
		}},
		{"/api/v1/learning/datasets/", datasetID, func(tenantID int) error {
			_, err := svc.GetDataset(ctx, tenantID, datasetID)
			return err
		}},
		{"/api/v1/learning/jobs/", jobID, func(tenantID int) error {
			_, err := svc.GetJob(ctx, tenantID, jobID)
			return err
		}},
	} {
		code, body := doJSON(t, other, "GET", tc.path+itoa(tc.id), nil)
		require.Equal(t, http.StatusNotFound, code, body)
		requireNotFound(t, tc.read(2))

		code, body = doJSON(t, owner, "GET", tc.path+itoa(tc.id), nil)
		require.Equal(t, http.StatusOK, code, body)
		require.NoError(t, tc.read(1))
	}

	for _, path := range []string{
		"/api/v1/learning/skill-versions",
		"/api/v1/learning/datasets",
		"/api/v1/learning/jobs",
		"/api/v1/learning/candidates",
	} {
		code, body := doJSON(t, other, "GET", path, nil)
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, float64(0), dig(body, "data", "total"), path)

		code, body = doJSON(t, owner, "GET", path, nil)
		require.Equal(t, http.StatusOK, code, body)
		if path != "/api/v1/learning/candidates" {
			require.Equal(t, float64(1), dig(body, "data", "total"), path)
		}
	}

	// 列表在 service 层同样不得混入对方租户的行。
	versions, total, err := svc.ListSkillVersions(ctx, 2, "", "", 1, 50)
	require.NoError(t, err)
	require.Equal(t, 0, total)
	require.Empty(t, versions)
	datasets, total, err := svc.ListDatasets(ctx, 2, "", 1, 50)
	require.NoError(t, err)
	require.Equal(t, 0, total)
	require.Empty(t, datasets)
	jobs, total, err := svc.ListJobs(ctx, 2, "", 1, 50)
	require.NoError(t, err)
	require.Equal(t, 0, total)
	require.Empty(t, jobs)
	candidates, total, err := svc.ListCandidates(ctx, 2, "", "", 1, 50)
	require.NoError(t, err)
	require.Equal(t, 0, total)
	require.Empty(t, candidates)
}

func TestTwoTenantWorkerActions_SQLite(t *testing.T) {
	workerActionsContract(t, openClient(t))
}

func TestTwoTenantApprovalActions_SQLite(t *testing.T) {
	approvalActionsContract(t, openClient(t))
}

func TestTwoTenantReadsAndLists_SQLite(t *testing.T) {
	readAndListContract(t, openClient(t))
}
