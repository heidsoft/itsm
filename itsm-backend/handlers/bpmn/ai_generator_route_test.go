package bpmn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type recordingAIGenerator struct {
	AIGeneratorCatalog
	calls      int
	tenantID   int
	autoDeploy bool
}

func (r *recordingAIGenerator) GenerateBPMN(_ context.Context, req *dto.GenerateBPMNRequest, autoDeploy bool) (*dto.GenerateBPMNResponse, error) {
	r.calls++
	r.tenantID = req.TenantID
	r.autoDeploy = autoDeploy
	return &dto.GenerateBPMNResponse{BPMNXML: "<definitions/>"}, nil
}

func TestAIGenerationRouteOnlyProducesDraft(t *testing.T) {
	const body = `{"requirement":"Handle network incidents with approval","processType":"incident","enterpriseType":"cn_enterprise","tenantId":99}`
	for _, tc := range []struct {
		name   string
		path   string
		status int
		code   int
		calls  int
	}{
		{name: "default draft", status: http.StatusOK, calls: 1},
		{name: "explicit draft", path: "?autoDeploy=false", status: http.StatusOK, calls: 1},
		{name: "legacy automatic deployment rejected", path: "?auto_deploy=true", status: http.StatusBadRequest, code: common.ParamErrorCode},
		{name: "automatic deployment rejected", path: "?autoDeploy=true", status: http.StatusBadRequest, code: common.ParamErrorCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &recordingAIGenerator{}
			r := gin.New()
			r.Use(func(c *gin.Context) {
				c.Set("role", "super_admin")
				c.Set("tenant_id", 7)
				c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: 7})
				c.Set("client", (*ent.Client)(nil))
			})
			NewAIGeneratorHandler(svc).RegisterRoutes(r.Group("/api/v1"))

			req := httptest.NewRequest(http.MethodPost, "/api/v1/bpmn/ai/generate"+tc.path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.status, w.Code, w.Body.String())
			var response struct {
				Code int            `json:"code"`
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Equal(t, tc.code, response.Code)
			require.Equal(t, tc.calls, svc.calls)
			require.False(t, svc.autoDeploy)
			if tc.calls > 0 {
				require.Equal(t, 7, svc.tenantID)
				require.Equal(t, "<definitions/>", response.Data["bpmnXml"])
				require.NotContains(t, response.Data, "deploymentId")
			}
		})
	}
}
