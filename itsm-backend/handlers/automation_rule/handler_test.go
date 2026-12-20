package automation_rule

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"itsm-backend/common"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestGetAutomationRule_MissingRuleReturnsNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewHandler(service.NewTicketAutomationRuleService(client, logger), logger)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("tenant_id", 1)
		c.Next()
	})
	// Match the production route registered in router/router.go.
	router.GET("/api/v1/tickets/automation-rules/:id", handler.GetAutomationRule)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/tickets/automation-rules/1", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusNotFound, recorder.Code)
	var response common.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, common.NotFoundCode, response.Code)
	require.Equal(t, "自动化规则不存在或无权访问", response.Message)
}

func TestCreateAutomationRuleTenantScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+t.Name()+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	ctx := t.Context()
	tenant := client.Tenant.Create().SetName("A").SetCode("a").SetDomain("a.example.com").SetStatus("active").SaveX(ctx)
	other := client.Tenant.Create().SetName("B").SetCode("b").SetDomain("b.example.com").SetStatus("active").SaveX(ctx)
	actor := client.User.Create().SetTenantID(tenant.ID).SetUsername("owner").SetEmail("owner@example.com").SetName("Owner").SetRole("agent").SetActive(true).SetPasswordHash("fixture").SaveX(ctx)
	logger := zaptest.NewLogger(t).Sugar()
	handler := NewHandler(service.NewTicketAutomationRuleService(client, logger), logger)
	const path = "/api/v1/tickets/automation-rules"
	for _, tc := range []struct {
		name                   string
		tenantID, status, code int
	}{
		{"foreign", other.ID, http.StatusForbidden, common.ForbiddenCode},
		{"missing", 0, http.StatusUnauthorized, common.AuthFailedCode},
		{"same", tenant.ID, http.StatusOK, common.SuccessCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.POST(path, func(c *gin.Context) { c.Set("tenant_id", tc.tenantID); c.Set("user_id", actor.ID) }, handler.CreateAutomationRule)
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"name":"scope-rule","conditions":[],"actions":[],"tenantId":999,"createdBy":999}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			var response common.Response
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Equal(t, tc.code, response.Code)
			if tc.status != http.StatusOK {
				require.Zero(t, client.TicketAutomationRule.Query().CountX(ctx))
				require.NotContains(t, w.Body.String(), actor.Email)
				return
			}
			rule := client.TicketAutomationRule.Query().OnlyX(ctx)
			require.Equal(t, tenant.ID, rule.TenantID)
			require.Equal(t, actor.ID, rule.CreatedBy)
		})
	}
}
