package router

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/analytics"
	"itsm-backend/handlers/prediction"
	service "itsm-backend/internal/services"
)

func TestReportArtifact(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:export%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	defer client.Close()
	logger := zap.NewNop().Sugar()
	r := gin.New()
	actor := 42
	tenantID := 7
	r.Use(func(c *gin.Context) {
		c.Set("client", client)
		c.Set("tenant_id", tenantID)
		c.Set("user_id", actor)
		c.Set("role", "admin")
	})
	SetupTicketRoutes(r.Group("/api/v1"), &RouterConfig{
		AnalyticsHandler:  analytics.NewHandler(service.NewAnalyticsService(client, logger)),
		PredictionHandler: prediction.NewHandler(service.NewPredictionService(client, logger), logger),
	})
	request := func(path, format string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path+"?format="+format, strings.NewReader(`{"tenantId":8,"userId":99,"timeRange":["2026-01-01","2026-01-31"],"dimensions":["status"],"predictionType":"volume","model":"private_model"}`)))
		return w
	}
	for _, kind := range []string{"analytics", "prediction"} {
		path := "/api/v1/tickets/" + kind + "/export"
		for _, format := range []string{"csv", "excel"} {
			w := request(path, format)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
			log := client.AuditLog.Query().OnlyX(t.Context())
			require.Equal(t, 7, log.TenantID)
			require.Equal(t, 42, log.UserID)
			require.Equal(t, path, log.Path)
			require.Equal(t, "export_generated", log.Action)
			require.NotNil(t, log.RequestBody)
			require.NotContains(t, *log.RequestBody, "private_model")
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(*log.RequestBody), &m))
			require.Equal(t, format, m["format"])
			require.Equal(t, "tenant", m["scope"])
			require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(w.Body.Bytes())), m["sha256"])
			require.EqualValues(t, w.Body.Len(), m["byteCount"])
			require.EqualValues(t, 0, m["sourceCount"])
			if kind == "analytics" {
				require.EqualValues(t, 0, m["rowCount"])
				require.Equal(t, "2026-02-01T00:00:00Z", m["windowEnd"])
			} else {
				require.EqualValues(t, 5, m["rowCount"])
				require.Equal(t, "2025-07-01T00:00:00Z", m["windowStart"])
			}
			client.AuditLog.Delete().ExecX(t.Context())
		}
	}
	ctx := t.Context()
	tenant := client.Tenant.Create().SetName("预测").SetCode("pred").SetDomain("pred.test").SetStatus("active").SaveX(ctx)
	tenantID = tenant.ID
	user := client.User.Create().SetUsername("pred").SetName("Report").SetEmail("pred@pred.test").SetRole("admin").SetActive(true).SetPasswordHash("h").SetTenantID(tenant.ID).SaveX(ctx)
	actor = user.ID
	client.Ticket.Create().SetTicketNumber("P-1").SetTitle("预测").SetDescription("test").SetType("incident").SetPriority("high").SetStatus("open").SetRequesterID(actor).SetTenantID(tenant.ID).SetCreatedAt(time.Date(2025, 12, 20, 0, 0, 0, 0, time.UTC)).SaveX(ctx)
	for _, tc := range []struct{ kind, header, value string }{{"type", "分类", "incident"}, {"priority", "优先级", "high"}} {
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"timeRange":["2026-01-01","2026-01-04"],"predictionType":%q}`, tc.kind)
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tickets/prediction/export?format=csv", strings.NewReader(body)))
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), "置信度,"+tc.header)
		require.Contains(t, w.Body.String(), ","+tc.value+"\n")
		require.Contains(t, w.Body.String(), "未经校准")
		require.NotContains(t, w.Body.String(), "Inf")
	}

	client.AuditLog.Use(func(ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) {
			return nil, fmt.Errorf("audit_logs unavailable")
		})
	})
	for _, kind := range []string{"analytics", "prediction"} {
		for _, tc := range []struct{ actor, status, code int }{{0, 401, 2001}, {42, 503, 5003}} {
			actor = tc.actor
			w := request("/api/v1/tickets/"+kind+"/export", "csv")
			require.Equal(t, tc.status, w.Code)
			require.Empty(t, w.Header().Get("Content-Disposition"))
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.EqualValues(t, tc.code, body["code"])
			require.NotContains(t, w.Body.String(), "audit_logs")
		}
	}
}
