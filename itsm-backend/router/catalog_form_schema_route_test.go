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

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent/enttest"
	cmdbHandler "itsm-backend/handlers/cmdb"
	scHandler "itsm-backend/handlers/service_catalog"
	srHandler "itsm-backend/handlers/service_request"
	"itsm-backend/middleware"
)

// TestCatalogFormSchemaEndToEndRoute 打在真实 SetupRoutes 上：
// 目录 formSchema 的保存校验 + 服务请求创建时按 schema 校验 formData。
// 修复前：非法 schema 与缺失必填/非法选项的 formData 均返回 200 落库。
func TestCatalogFormSchemaEndToEndRoute(t *testing.T) {
	ctx := context.Background()
	dsn := fmt.Sprintf("file:router_catalog_form_schema_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { client.Close() })

	logger := zaptest.NewLogger(t).Sugar()
	tenant, err := client.Tenant.Create().
		SetName("Form Schema Tenant").
		SetCode("form-schema").
		SetDomain("form-schema.example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	admin, err := client.User.Create().
		SetUsername("form-schema-admin").
		SetEmail("form-schema-admin@example.com").
		SetName("Form Schema Admin").
		SetPasswordHash("hash").
		SetRole("super_admin").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	employee, err := client.User.Create().
		SetUsername("form-schema-user").
		SetEmail("form-schema-user@example.com").
		SetName("Form Schema User").
		SetPasswordHash("hash").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	scSvc := scHandler.NewService(scHandler.NewEntRepository(client), logger)
	scH := scHandler.NewHandler(scSvc)
	srSvc := srHandler.NewService(
		srHandler.NewEntRepository(client),
		scHandler.NewEntRepository(client),
		cmdbHandler.NewEntRepository(client),
		client,
		logger,
		nil,
	)
	srH := srHandler.NewHandler(srSvc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	secret := "catalog-form-schema-secret"
	SetupRoutes(r, &RouterConfig{
		JWTSecret:             secret,
		Logger:                logger,
		Client:                client,
		ServiceCatalogHandler: scH,
		ServiceRequestHandler: srH,
	})

	adminToken, err := middleware.GenerateAccessToken(admin.ID, admin.Username, "super_admin", tenant.ID, secret, time.Hour)
	require.NoError(t, err)
	employeeToken, err := middleware.GenerateAccessToken(employee.ID, employee.Username, "end_user", tenant.ID, secret, time.Hour)
	require.NoError(t, err)

	do := func(t *testing.T, token, method, path string, body map[string]interface{}) (int, map[string]interface{}) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var env map[string]interface{}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
		return w.Code, env
	}
	expireAt := time.Now().Add(24 * time.Hour).Format(time.RFC3339)
	newSRBody := func(catalogID int, title string, formData map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{
			"catalogId": catalogID, "title": title, "reason": "Golden form schema",
			"complianceAck": true, "dataClassification": "internal", "expireAt": expireAt,
			"formData": formData,
		}
	}
	dataOf := func(env map[string]interface{}) map[string]interface{} {
		d, _ := env["data"].(map[string]interface{})
		return d
	}

	// 1) 非法 schema（不支持版本 + 占用通用合规字段 title）必须 400 拒绝，禁止静默落库。
	status, env := do(t, adminToken, http.MethodPost, "/api/v1/service-catalogs", map[string]interface{}{
		"name": "P1A-Invalid-Schema", "category": "P1A验收", "description": "非法 schema",
		"deliveryTime": "1", "status": "enabled", "requiresApproval": false,
		"formSchema": map[string]interface{}{
			"version": 2,
			"fields":  []interface{}{map[string]interface{}{"key": "title", "label": "标题", "type": "text"}},
		},
	})
	assert.Equal(t, http.StatusBadRequest, status, "env=%v", env)
	assert.Equal(t, float64(1001), env["code"])
	assert.Contains(t, fmt.Sprint(env["message"]), "不支持的表单 schema 版本")

	vpnSchema := map[string]interface{}{
		"version": 1,
		"fields": []interface{}{
			map[string]interface{}{"key": "vpnAccount", "label": "VPN 账号", "type": "text", "required": true},
			map[string]interface{}{
				"key": "accessScope", "label": "访问网段", "type": "select", "required": true,
				"options": []interface{}{"研发网", "测试网"},
			},
			map[string]interface{}{"key": "durationDays", "label": "申请时长（天）", "type": "number", "min": 1, "max": 90},
			map[string]interface{}{"key": "effectiveDate", "label": "生效日期", "type": "date"},
			map[string]interface{}{"key": "reasonDetail", "label": "访问用途说明", "type": "textarea", "maxLength": 500},
		},
	}

	// 2) 合法 schema 落库并可回读。
	status, env = do(t, adminToken, http.MethodPost, "/api/v1/service-catalogs", map[string]interface{}{
		"name": "P1A-VPN", "category": "P1A验收", "description": "VPN 权限申请",
		"deliveryTime": "1", "status": "enabled", "requiresApproval": false,
		"formSchema": vpnSchema,
	})
	require.Equal(t, http.StatusOK, status, "env=%v", env)
	catalogID := int(dataOf(env)["id"].(float64))
	require.Positive(t, catalogID)
	status, env = do(t, adminToken, http.MethodGet, fmt.Sprintf("/api/v1/service-catalogs/%d", catalogID), nil)
	require.Equal(t, http.StatusOK, status, "env=%v", env)
	wantJSON, _ := json.Marshal(vpnSchema)
	var wantSchema interface{}
	require.NoError(t, json.Unmarshal(wantJSON, &wantSchema))
	assert.Equal(t, wantSchema, dataOf(env)["formSchema"])

	// 3) 缺失必填 + 非法选项 + 超上限数字必须 400 拒绝，不落服务请求。
	status, env = do(t, employeeToken, http.MethodPost, "/api/v1/service-requests",
		newSRBody(catalogID, "P1A 负向", map[string]interface{}{"accessScope": "未授权网段", "durationDays": 999}))
	assert.Equal(t, http.StatusBadRequest, status, "env=%v", env)
	assert.Equal(t, float64(1001), env["code"])
	assert.Contains(t, fmt.Sprint(env["message"]), "VPN 账号")
	assert.Contains(t, fmt.Sprint(env["message"]), "不在允许选项中")
	assert.Contains(t, fmt.Sprint(env["message"]), "不能大于")

	// 4) 合法 formData 与通用合规字段共存，正常创建。
	status, env = do(t, employeeToken, http.MethodPost, "/api/v1/service-requests",
		newSRBody(catalogID, "P1A 正向", map[string]interface{}{
			"vpnAccount": "zhangsan", "accessScope": "研发网", "durationDays": 30,
			"effectiveDate": "2026-12-30", "reasonDetail": "远程研发访问",
		}))
	require.Equal(t, http.StatusOK, status, "env=%v", env)
	assert.Positive(t, int(dataOf(env)["id"].(float64)))

	// 5) 旧目录（formSchema 为空）保持原通用字段链路，向后兼容。
	status, env = do(t, adminToken, http.MethodPost, "/api/v1/service-catalogs", map[string]interface{}{
		"name": "P1A-Legacy", "category": "P1A验收", "description": "旧目录",
		"deliveryTime": "1", "status": "enabled", "requiresApproval": false,
	})
	require.Equal(t, http.StatusOK, status, "env=%v", env)
	legacyID := int(dataOf(env)["id"].(float64))
	status, env = do(t, employeeToken, http.MethodPost, "/api/v1/service-requests",
		newSRBody(legacyID, "旧目录申请", nil))
	assert.Equal(t, http.StatusOK, status, "env=%v", env)
}
