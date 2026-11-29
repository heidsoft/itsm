package approval_chain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"
)

// 走真实 gin 路由 + 生产 service + Ent 仓储，验证守卫的 409 与中文诊断
// 确实透出到 HTTP 响应体，而不是被 FailWithErr 吞成「操作失败」。
// 管理员必须能据此定位到具体组名并补齐成员。
func TestReadinessGuard_HTTPCreateEmptyGroupReturns409WithDiagnostic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3", "file:approval_chain_readiness_http?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant := client.Tenant.Create().
		SetName("GuardTenant").SetCode("guard-tenant").SetDomain("guard.test").SaveX(ctx)
	client.Group.Create().SetName("guard-empty-group").SetTenantID(tenant.ID).SaveX(ctx)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Next()
	})
	h := NewHandler(service.NewApprovalChainService(client, zap.NewNop().Sugar()), zap.NewNop().Sugar())
	router.POST("/approval-chains", h.CreateChain)

	body := `{"name":"守卫链","entityType":"ticket","status":"active","chain":[{"level":1,"role":"group:guard-empty-group","name":"一级审批","isRequired":true}]}`
	req := httptest.NewRequest(http.MethodPost, "/approval-chains", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code, "空审批组必须被 409 阻断")
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
	assert.Equal(t, 4090, env.Code, "应用层码应为冲突码")
	assert.Contains(t, env.Message, "guard-empty-group", "诊断需含组名")
	assert.Contains(t, env.Message, "审批人", "诊断需说明是审批人就绪问题")
}
