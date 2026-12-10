package learning

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// fullRouter builds a real Gin engine + real middleware.RequirePermission
// (no permission mocking) backed by a real ent client. Role/tenant/user are
// injected the same way auth middleware would.
func fullRouter(t *testing.T, client *ent.Client, role string, tenantID, userID int) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	sugar := zap.NewNop().Sugar()
	h := NewHandler(NewService(client), sugar)
	// simulate authenticated + tenant middleware having run
	r.Use(func(c *gin.Context) {
		if role != "" {
			c.Set("role", role)
		}
		if tenantID != 0 {
			c.Set("tenant_id", tenantID)
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		}
		if userID != 0 {
			c.Set("user_id", userID)
		}
		c.Set("client", client)
		c.Next()
	})
	grp := r.Group("/api/v1")
	h.RegisterRoutes(grp)
	return r
}

func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func openClient(t *testing.T) *ent.Client {
	t.Helper()
	c := enttest.Open(t, "sqlite3", "file:learning-http-test?mode=memory&_fk=1")
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// --------------------------------------------------------------------------

func TestHTTPUnauthenticatedFailClosed(t *testing.T) {
	client := openClient(t)
	r := fullRouter(t, client, "", 0, 0) // no role, no tenant
	code, _ := doJSON(t, r, "GET", "/api/v1/learning/jobs", nil)
	require.Equal(t, http.StatusUnauthorized, code, "missing role → 401")

	// role present but no tenant → still 401 (fail closed)
	r2 := fullRouter(t, client, "super_admin", 0, 1)
	code, _ = doJSON(t, r2, "GET", "/api/v1/learning/jobs", nil)
	require.Equal(t, http.StatusUnauthorized, code, "missing tenant → 401")
}

func TestHTTPApproveRequiresAiApprovePermission(t *testing.T) {
	client := openClient(t)
	// seed a publishable candidate via super_admin creator user 100
	creator := fullRouter(t, client, "super_admin", 1, 100)
	candID := seedPublishableCandidate(t, creator)

	// end_user has NO ai:approve → 403 on publish
	endUser := fullRouter(t, client, "end_user", 1, 200)
	code, body := doJSON(t, endUser, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/publish", map[string]any{"version": "9.9.9"})
	require.Equal(t, http.StatusForbidden, code, body)
	// and NOT published
	_, check := doJSON(t, creator, "GET", "/api/v1/learning/candidates/"+itoa(candID), nil)
	require.Equal(t, "accepted", dig(check, "data", "status"))

	// ai:read alone is not enough for reject either
	code, _ = doJSON(t, endUser, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/reject", map[string]any{"reason": "x"})
	require.Equal(t, http.StatusForbidden, code)
}

func TestHTTPPublishHappyPathAndTwoPerson(t *testing.T) {
	client := openClient(t)
	creator := fullRouter(t, client, "super_admin", 1, 100) // creator user 100
	candID := seedPublishableCandidate(t, creator)

	// creator (user 100, super_admin) cannot self-approve → 409 (two-person)
	code, body := doJSON(t, creator, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/publish", map[string]any{"version": "1.1.0"})
	require.Equal(t, http.StatusConflict, code, body)

	// separate approver (user 200, super_admin) → 200 + published + immutable version
	approver := fullRouter(t, client, "super_admin", 1, 200)
	code, body = doJSON(t, approver, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/publish", map[string]any{"version": "1.1.0", "note": "ok"})
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, float64(0), body["code"])
	require.Equal(t, "published", dig(body, "data", "status"))
	vid := int(dig(body, "data", "publishedVersionId").(float64))
	require.Greater(t, vid, 0)

	// published version retrievable; checksum consistent
	code, ver := doJSON(t, approver, "GET", "/api/v1/learning/skill-versions/"+itoa(vid), nil)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "IMPROVED SKILL", dig(ver, "data", "content"))
}

func TestHTTPCrossTenant404(t *testing.T) {
	client := openClient(t)
	creator := fullRouter(t, client, "super_admin", 1, 100)
	candID := seedPublishableCandidate(t, creator)
	// tenant 2 cannot read or publish tenant 1's candidate
	other := fullRouter(t, client, "super_admin", 2, 999)
	code, _ := doJSON(t, other, "GET", "/api/v1/learning/candidates/"+itoa(candID), nil)
	require.Equal(t, http.StatusNotFound, code)
	code, _ = doJSON(t, other, "POST", "/api/v1/learning/candidates/"+itoa(candID)+"/publish", map[string]any{"version": "2.0.0"})
	require.Equal(t, http.StatusNotFound, code)
}

func TestHTTPListEnvelopeShape(t *testing.T) {
	client := openClient(t)
	r := fullRouter(t, client, "super_admin", 1, 1)
	code, body := doJSON(t, r, "GET", "/api/v1/learning/jobs", nil)
	require.Equal(t, http.StatusOK, code)
	d, ok := body["data"].(map[string]any)
	require.True(t, ok, body)
	for _, k := range []string{"items", "total", "page", "pageSize", "totalPages"} {
		_, has := d[k]
		require.True(t, has, "missing %s in %v", k, d)
	}
}

// seedPublishableCandidate drives the real HTTP flow to a gate-passed accepted candidate.
func seedPublishableCandidate(t *testing.T, r *gin.Engine) int {
	t.Helper()
	// base version
	code, body := doJSON(t, r, "POST", "/api/v1/learning/skill-versions", map[string]any{
		"skillCode": "ticket-classifier", "version": "1.0.0", "content": "base",
	})
	require.Equal(t, http.StatusOK, code, body)
	baseID := int(dig(body, "data", "id").(float64))

	// dataset (strict disjoint splits)
	code, body = doJSON(t, r, "POST", "/api/v1/learning/datasets", map[string]any{
		"name": "ds", "version": "1",
		"splitManifest": map[string][]string{
			"train": {fp("t1"), fp("t2"), fp("t3"), fp("t4")},
			"val":   {fp("v1"), fp("v2")},
			"test":  {fp("x1"), fp("x2")},
		},
	})
	require.Equal(t, http.StatusOK, code, body)
	dsID := int(dig(body, "data", "id").(float64))

	// job
	code, body = doJSON(t, r, "POST", "/api/v1/learning/jobs", map[string]any{
		"datasetId": dsID, "baseSkillVersionId": baseID, "idempotencyKey": "seed-k",
	})
	require.Equal(t, http.StatusOK, code, body)
	jobID := int(dig(body, "data", "id").(float64))

	// claim + complete (gate-passed, independent val+test)
	code, body = doJSON(t, r, "POST", "/api/v1/learning/jobs/claim", map[string]any{"workerId": "w1"})
	require.Equal(t, http.StatusOK, code, body)
	code, body = doJSON(t, r, "POST", "/api/v1/learning/jobs/"+itoa(jobID)+"/complete", map[string]any{
		"workerId": "w1", "candidateContent": "IMPROVED SKILL", "diff": "-base\n+IMPROVED SKILL",
		"baselineScore": 0.5, "candidateScore": 0.9, "gatePassed": true, "gateReason": "strict improvement",
		"evaluations": []map[string]any{
			{"split": "val", "sampleCount": 10, "baselineScore": 0.5, "candidateScore": 0.9, "passed": true},
			{"split": "test", "sampleCount": 10, "baselineScore": 0.5, "candidateScore": 0.9, "passed": true},
		},
	})
	require.Equal(t, http.StatusOK, code, body)
	return int(dig(body, "data", "id").(float64))
}

func itoa(i int) string { return jsonNumber(i) }

func jsonNumber(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func dig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}
