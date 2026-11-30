package bpmn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/middleware"
)

type unavailableScheduleGenerator struct {
	AIGeneratorCatalog
}

func (unavailableScheduleGenerator) GenerateBPMN(_ context.Context, _ *dto.GenerateBPMNRequest, _ bool) (*dto.GenerateBPMNResponse, error) {
	return nil, common.NewBusinessError(common.ServiceUnavailableCode,
		"流程部署 DEP-fixture 已保存，定时启动尚未确认", "workflow_schedule_unconfirmed")
}

func TestAutoDeployReturnsSavedDeploymentWhenScheduleIsUnavailable(t *testing.T) {
	engine := gin.New()
	group := engine.Group("/api/v1", func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: 1})
		c.Set("tenant_id", 1)
		c.Set("role", "super_admin")
		c.Set("client", (*ent.Client)(nil))
	})
	NewAIGeneratorHandler(unavailableScheduleGenerator{}).RegisterRoutes(group)

	request := httptest.NewRequest(http.MethodPost, "/api/v1/bpmn/ai/generate?autoDeploy=true",
		strings.NewReader(`{"requirement":"Create a scheduled business process","processType":"custom","enterpriseType":"startup"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
	var result common.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.Equal(t, common.ServiceUnavailableCode, result.Code)
	require.Contains(t, result.Message, "DEP-fixture")
	require.Nil(t, result.Data)
}
