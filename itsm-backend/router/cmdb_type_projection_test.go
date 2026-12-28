package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestCMDBTypeTemplateProjection(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:type_projection?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()
	router := setupCMDBListRouter(t, client, logger)
	a := seedCMDBListTenant(ctx, t, client, "schema-a", 1)
	b := seedCMDBListTenant(ctx, t, client, "schema-b", 1)
	ciID := seededCIIDs(ctx, t, client, a.tenantID)[0]
	ci := client.ConfigurationItem.GetX(ctx, ciID)
	id := ci.CiTypeID
	put := func(actor cmdbListTenantFixture, path, schema string) cmdbListEnvelope {
		t.Helper()
		token, err := middleware.GenerateAccessToken(actor.adminID, actor.adminName, "super_admin", actor.tenantID, cmdbListSecret, time.Hour)
		require.NoError(t, err)
		body, err := json.Marshal(map[string]string{"attributeSchema": schema})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/%s/%d", path, id), bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var env cmdbListEnvelope
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
		if actor.tenantID == a.tenantID {
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Zero(t, env.Code, w.Body.String())
		} else {
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.Equal(t, 4004, env.Code)
		}
		return env
	}
	const manual = `{"fields":[{"key":"rack","type":"string"}],"layout":"wide","ref":9007199254740993}`
	put(a, "configuration-items/types", manual)
	require.Equal(t, manual, client.CIType.GetX(ctx, id).AttributeSchema)
	svc := service.NewCIAttributeDefinitionService(client, logger)
	def, err := svc.CreateCIAttributeDefinition(ctx, &dto.CreateCIAttributeDefinitionRequest{CiTypeID: id, Name: "zone", DisplayName: "区域", Type: "enum", EnumValues: []string{"east", "west"}, Required: true}, a.tenantID)
	require.NoError(t, err)
	expected := client.CIType.GetX(ctx, id).AttributeSchema
	put(b, "cmdb/ci-types", "")
	require.Equal(t, expected, client.CIType.GetX(ctx, id).AttributeSchema)
	for _, path := range []string{"configuration-items/types", "cmdb/ci-types"} {
		env := put(a, path, `{"layout":"wide","ref":9007199254740993,"fields":[{"key":"zone","type":"string"},{"key":"rack","type":"string"}]}`)
		var result struct {
			Schema string `json:"attributeSchema"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &result))
		require.Contains(t, result.Schema, "9007199254740993")
		require.JSONEq(t, expected, result.Schema)
		require.JSONEq(t, expected, client.CIType.GetX(ctx, id).AttributeSchema)
	}
	kind, label, defaultValue := "integer", "分区编号", "7"
	_, err = svc.UpdateCIAttributeDefinition(ctx, def.ID, a.tenantID, &dto.UpdateCIAttributeDefinitionRequest{
		Type: &kind, EnumValues: &[]string{}, DisplayName: &label, DefaultValue: &defaultValue,
	})
	require.NoError(t, err)
	put(a, "cmdb/ci-types", "")
	require.JSONEq(t, `{"fields":[{"key":"zone","type":"number","label":"分区编号","required":true}]}`,
		client.CIType.GetX(ctx, id).AttributeSchema)
	attrs, err := service.NewCIAttributeValidator(client).NormalizeAttributes(ctx, a.tenantID, id, nil, 0)
	require.NoError(t, err)
	require.EqualValues(t, 7, attrs["zone"])
	require.Equal(t, ci.Attributes, client.ConfigurationItem.GetX(ctx, ciID).Attributes)
}
