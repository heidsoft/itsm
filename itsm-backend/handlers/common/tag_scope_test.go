package common

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestOrganizationTagScope(t *testing.T) {
	env := newTeamTestEnv(t)
	h := NewHandler(NewService(NewEntRepository(env.client), "test-secret", zaptest.NewLogger(t).Sugar(), env.client))
	env.client.Tag.Create().SetTenantID(env.tenantA).SetName("Operations").SetCode("ops").SaveX(context.Background())
	for _, tenantID := range []int{0, env.tenantA, env.tenantB} {
		r := gin.New()
		r.GET("/api/v1/tags", func(c *gin.Context) { c.Set("tenant_id", tenantID); h.ListTags(c) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tags?tenantId=1", nil))
		var envData struct {
			Code int
			Data []map[string]any
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envData))
		if tenantID == 0 {
			require.Equal(t, 401, w.Code)
			require.Equal(t, 2001, envData.Code)
			continue
		}
		require.Equal(t, 200, w.Code)
		require.Zero(t, envData.Code)
		require.NotNil(t, envData.Data)
		if tenantID == env.tenantA {
			require.Len(t, envData.Data, 1)
			require.Equal(t, "ops", envData.Data[0]["code"])
			require.Equal(t, float64(tenantID), envData.Data[0]["tenantId"])
		} else {
			require.Empty(t, envData.Data)
		}
	}
}
