package service_request

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
)

func TestStatusRowScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "scope.db")+"?_fk=1")
	defer client.Close()
	checkStatusRowScope(t, client)
}

func TestPostgresStatusRowScope(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkStatusRowScope(t, client)
}

func checkStatusRowScope(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(NewEntRepository(client), service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client), client, zaptest.NewLogger(t).Sugar(), nil))
	// Observe every Ent mutation, including follow-up writes outside the request table.
	var writes []string
	client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			writes = append(writes, m.Type())
			return next.Mutate(ctx, m)
		})
	})
	for _, tc := range []struct {
		tenant, actor, processor int
		role, current, next      string
		httpCode, code           int
	}{
		{1, 13, 0, "agent", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusNotFound, common.NotFoundCode},
		{1, 14, 12, "technician", SRStatusProvisioning, SRStatusDelivered, http.StatusNotFound, common.NotFoundCode},
		{1, 13, 12, "agent", SRStatusSecurityApproved, SRStatusDelivered, http.StatusNotFound, common.NotFoundCode},
		{1, 13, 12, "agent", SRStatusSecurityApproved, SRStatusCancelled, http.StatusNotFound, common.NotFoundCode},
		{1, 13, 12, "agent", SRStatusProvisioning, SRStatusProvisioning, http.StatusNotFound, common.NotFoundCode},
		{2, 12, 12, "admin", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusNotFound, common.NotFoundCode},
		{1, 11, 12, "end_user", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusForbidden, common.ForbiddenCode},
		{1, 15, 12, "manager", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusForbidden, common.ForbiddenCode},
		{1, 12, 12, "technician", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusOK, common.SuccessCode},
		{1, 16, 0, "admin", SRStatusSecurityApproved, SRStatusProvisioning, http.StatusOK, common.SuccessCode},
	} {
		create := client.ServiceRequest.Create().SetTenantID(1).SetCatalogID(1).SetRequesterID(11).
			SetStatus(tc.current).SetComplianceAck(true).SetDataClassification("internal").
			SetExpireAt(time.Now().Add(time.Hour)).SetTitle("VPN")
		if tc.processor != 0 {
			create.SetProcessorID(tc.processor)
		}
		req := create.SaveX(ctx)
		approval := client.ServiceRequestApproval.Create().SetTenantID(1).SetServiceRequestID(req.ID).
			SetLevel(1).SetApproverID(15).SetStatus("approved").SaveX(ctx)
		path := fmt.Sprintf("/api/v1/service-requests/%d/status", req.ID)
		writes = nil
		r := gin.New()
		r.Use(_srAuthRole(tc.tenant, tc.actor, tc.role, "IT"))
		r.PUT("/api/v1/service-requests/:id/status", h.UpdateStatus)
		status, resp := srDoHTTPReq(t, r, http.MethodPut, path, map[string]string{"status": tc.next})
		t.Logf("tenant=%d actor=%d role=%s PUT %s target=%s HTTP=%d code=%d writes=%v", tc.tenant, tc.actor, tc.role, path, tc.next, status, resp.Code, writes)
		assert.Equal(t, tc.httpCode, status)
		assert.EqualValues(t, tc.code, resp.Code)
		after := client.ServiceRequest.GetX(ctx, req.ID)
		if tc.httpCode != http.StatusOK {
			assert.Empty(t, writes)
			assert.Equal(t, req.Status, after.Status)
			assert.Equal(t, req.Version, after.Version)
			assert.Equal(t, req.ProcessorID, after.ProcessorID)
			assert.Equal(t, approval.Version, client.ServiceRequestApproval.GetX(ctx, approval.ID).Version)
			assert.NotContains(t, srStr(resp), "VPN")
		} else {
			require.Equal(t, tc.next, after.Status)
			require.Equal(t, req.Version+1, after.Version)
			require.Equal(t, tc.actor, after.ProcessorID)
			require.Equal(t, tc.next, resp.Data.(map[string]interface{})["status"])
		}
	}
}
