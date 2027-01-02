package cmdb

// 回归：PUT /api/v1/cmdb/relationships/:id 接受 relationshipType 字段，
// 服务层也调用了 validateRelationshipType，但更新 builder 从未写入该字段，
// 导致请求返回 200 + 旧关系类型，数据库状态静默不变。
//
// 在 HTTP 边界锁住契约：合法类型变更必须落库并原样回显；非法类型 400 且不改库；
// 撞唯一键时 409 且不改库。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type relationshipTypeUpdateFixture struct {
	router   *gin.Engine
	client   *ent.Client
	tenantID int
	sourceID int
	targetID int
}

func newRelationshipTypeUpdateFixture(t *testing.T) relationshipTypeUpdateFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	client := enttest.Open(t, "sqlite3", "file:cmdb_rel_update_type_contract?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("CMDB 关系类型更新契约").
		SetCode("cmdb-rel-update-type").
		SetDomain("cmdb-rel-update-type.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	ciType, err := client.CIType.Create().SetName("Server").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	mkCI := func(name string) *ent.ConfigurationItem {
		ci, err := client.ConfigurationItem.Create().
			SetName(name).
			SetCiTypeID(ciType.ID).
			SetCiType("Server").
			SetStatus("active").
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, err)
		return ci
	}
	source, target := mkCI("type-update-source"), mkCI("type-update-target")

	logger := zaptest.NewLogger(t).Sugar()
	relSvc := service.NewCIRelationshipService(client, logger)
	production := NewProductionService(logger, nil, nil, nil, relSvc, nil, nil, nil, nil)
	h := NewHandler(NewService(nil, production, logger))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Next()
	})
	r.POST("/api/v1/cmdb/relationships", h.CreateCIRelationship)
	r.PUT("/api/v1/cmdb/relationships/:id", h.UpdateCIRelationship)

	return relationshipTypeUpdateFixture{
		router: r, client: client, tenantID: tenant.ID, sourceID: source.ID, targetID: target.ID,
	}
}

func (f relationshipTypeUpdateFixture) doJSON(t *testing.T, method, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	f.router.ServeHTTP(w, req)
	return w
}

func (f relationshipTypeUpdateFixture) createRelationship(t *testing.T, relType, strength string) int {
	t.Helper()
	w := f.doJSON(t, http.MethodPost, "/api/v1/cmdb/relationships", map[string]interface{}{
		"sourceCiId":       f.sourceID,
		"targetCiId":       f.targetID,
		"relationshipType": relType,
		"strength":         strength,
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var created struct {
		Code int `json:"code"`
		Data struct {
			ID int `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.Equal(t, 0, created.Code)
	require.NotZero(t, created.Data.ID)
	return created.Data.ID
}

func TestUpdateCIRelationship_PersistsRelationshipType(t *testing.T) {
	f := newRelationshipTypeUpdateFixture(t)
	id := f.createRelationship(t, string(dto.DependsOn), string(dto.StrengthCritical))

	w := f.doJSON(t, http.MethodPut, "/api/v1/cmdb/relationships/"+strconv.Itoa(id), map[string]interface{}{
		"relationshipType": string(dto.Hosts),
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var body struct {
		Code int `json:"code"`
		Data struct {
			RelationshipType     string `json:"relationshipType"`
			RelationshipTypeName string `json:"relationshipTypeName"`
			Strength             string `json:"strength"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, 0, body.Code)
	assert.Equal(t, string(dto.Hosts), body.Data.RelationshipType, "PUT relationshipType 必须生效，不得 200 返回旧值")
	assert.NotEmpty(t, body.Data.RelationshipTypeName)
	assert.Equal(t, string(dto.StrengthCritical), body.Data.Strength, "仅更新类型时不得覆盖其他字段")

	rel, err := f.client.CIRelationship.Get(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, string(dto.Hosts), rel.RelationshipType, "数据库里的关系类型必须已更新")
}

func TestUpdateCIRelationship_InvalidTypeRejected(t *testing.T) {
	f := newRelationshipTypeUpdateFixture(t)
	id := f.createRelationship(t, string(dto.DependsOn), string(dto.StrengthMedium))

	w := f.doJSON(t, http.MethodPut, "/api/v1/cmdb/relationships/"+strconv.Itoa(id), map[string]interface{}{
		"relationshipType": "not_a_relationship_type",
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, common.ParamErrorCode, body.Code)
	assert.NotEmpty(t, body.Msg)

	rel, err := f.client.CIRelationship.Get(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, string(dto.DependsOn), rel.RelationshipType, "非法类型不得改写已存关系类型")
}

func TestUpdateCIRelationship_TypeChangeToDuplicateIsConflict(t *testing.T) {
	f := newRelationshipTypeUpdateFixture(t)
	id := f.createRelationship(t, string(dto.DependsOn), string(dto.StrengthMedium))
	_ = f.createRelationship(t, string(dto.Hosts), string(dto.StrengthMedium))

	w := f.doJSON(t, http.MethodPut, "/api/v1/cmdb/relationships/"+strconv.Itoa(id), map[string]interface{}{
		"relationshipType": string(dto.Hosts),
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	var body struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, common.ConflictCode, body.Code)

	rel, err := f.client.CIRelationship.Get(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, string(dto.DependsOn), rel.RelationshipType, "冲突更新不得改写已存关系类型")
}
