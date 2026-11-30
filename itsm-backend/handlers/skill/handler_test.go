package skill_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/handlers/skill"
	"itsm-backend/middleware"
)

// doRequest 构造 HTTP 请求并返回 recorder。
func doRequest(t *testing.T, r *gin.Engine, method, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		buf = bytes.NewBuffer(raw)
	} else {
		buf = bytes.NewBuffer(nil)
	}
	req := httptest.NewRequest(method, path, buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// responseEnvelope 解析 standard {code, message, data} 响应。
type responseEnvelope struct {
	Code    int                    `json:"code"`
	Message string                 `json:"message"`
	Data    map[string]interface{} `json:"data"`
}

// parseData 解析响应包络并返回 data 字段。
func parseData(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var env responseEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
	return env.Data
}

// setupRouter 构造一个最小可用的 Gin 路由，把 SkillHandler 挂到 /api/v1 前缀。
// 同时关闭 RBAC 中间件（测试只关心 handler 行为；权限边界由 RequirePermission 在生产
// 路径中验证）。
func setupRouter(reg *skill.SkillRegistry) *gin.Engine {
	gin.SetMode(gin.TestMode)
	// Invoke 会校验 skill 声明的 RequiredPermissions，权限判定走 middleware 单一真源。
	// 默认 Mode=0（DBOnly）在 client=nil 时 fail-closed，会让所有角色零权限，
	// 因此显式切到 HardcodeOnly，按 internal/authz 的默认权限集判定。
	middleware.PermissionConfig.Mode = middleware.PermissionConfigModeHardcodeOnly
	r := gin.New()
	r.Use(gin.Recovery())
	h := skill.NewHandler(reg, zap.NewNop().Sugar(), nil)
	return setupRoutes(r, h)
}

// setupRoutesWithAudit 同 setupRouter，但由测试自建 Handler 并注入决策底账写口。
func setupRoutesWithAudit(reg *skill.SkillRegistry, audits skill.DecisionAuditWriter) *gin.Engine {
	gin.SetMode(gin.TestMode)
	middleware.PermissionConfig.Mode = middleware.PermissionConfigModeHardcodeOnly
	r := gin.New()
	r.Use(gin.Recovery())
	h := skill.NewHandler(reg, zap.NewNop().Sugar(), nil)
	h.SetDecisionAuditWriter(audits)
	return setupRoutes(r, h)
}

// setupRoutes 把 handler 的真实路由挂到 /api/v1 前缀（跳过 RBAC 中间件，
// 模拟认证上下文 tenant_id=1 / user_id=42 / role=admin）。
func setupRoutes(r *gin.Engine, h *skill.Handler) *gin.Engine {
	v1 := r.Group("/api/v1")
	// 跳过 RequirePermission 中间件，专注于 handler 行为。
	v1.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: 1})
		c.Set("tenant_id", 1)
		c.Set("user_id", 42)
		c.Set("role", "admin")
		c.Next()
	})
	// 用专用 group 跳过 RBAC（auth 路径），直接挂 handler 的真实路由。
	markets := v1.Group("/skills")
	{
		markets.GET("", h.List)
		markets.GET("/:code", h.Get)
	}
	admin := v1.Group("/admin/skills")
	{
		admin.GET("", h.List)
		admin.GET("/:code", h.Get)
		admin.POST("", h.Create)
		admin.PUT("/:code", h.Update)
		admin.POST("/:code/promote", h.Promote)
		admin.DELETE("/:code", h.Delete)
		admin.POST("/:code/invoke", h.Invoke)
	}
	return r
}

// 1. 列出空注册表 → 200 + items: []
func TestList_EmptyRegistry(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	w := doRequest(t, r, http.MethodGet, "/api/v1/skills", nil)
	assert.Equal(t, http.StatusOK, w.Code)

	data := parseData(t, w)
	assert.EqualValues(t, 0, data["total"])
}

// 2. 注册一个自定义 Skill → 200
func TestCreate_AndList(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	body := skill.SkillUpsertRequest{
		Code:                "user.demo",
		Version:             "v1",
		Title:               "Demo Skill",
		Description:         "用于测试",
		Category:            "pilot",
		Tags:                []string{"custom", "demo"},
		RequiredPermissions: []string{"marketplace:read"},
		Capabilities:        []string{"custom.demo"},
		Executor: map[string]interface{}{
			"target": "echo",
		},
	}

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	data := parseData(t, w)
	assert.Equal(t, "user.demo", data["code"])

	// 列表应包含该项
	w2 := doRequest(t, r, http.MethodGet, "/api/v1/skills", nil)
	assert.Equal(t, http.StatusOK, w2.Code)
	data2 := parseData(t, w2)
	assert.EqualValues(t, 1, data2["total"])
}

// 3. 重复注册 → 409 Conflict
func TestCreate_DuplicateReturns409(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	body := skill.SkillUpsertRequest{
		Code:                "user.duplicate",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
	}

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
	assert.Equal(t, http.StatusConflict, w2.Code)
}

// 4. 缺的必填字段 → 400
func TestCreate_RequiresVersion(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	body := skill.SkillUpsertRequest{
		Code:                "user.noversion",
		RequiredPermissions: []string{"marketplace:read"},
		// 故意把 Version 留空
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// 5. 缺的 requiredPermissions → 400
func TestCreate_RequiresPermissions(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	body := skill.SkillUpsertRequest{
		Code:    "user.noperms",
		Version: "v1",
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// 6. Get 详情 → 200 + manifest
func TestGet_AfterCreate(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.detail",
		Version:             "v1",
		Title:               "详情",
		RequiredPermissions: []string{"marketplace:read"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodGet, "/api/v1/skills/user.detail", nil)
	assert.Equal(t, http.StatusOK, w2.Code)
	data := parseData(t, w2)
	assert.Equal(t, "user.detail", data["code"])
}

// 7. 不存在的 Skill → 404
func TestGet_NotFound(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	w := doRequest(t, r, http.MethodGet, "/api/v1/skills/does.not.exist", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// 8. 升级：pilot → ga
func TestPromote_PilotToGa(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.promote",
		Version:             "v1",
		Category:            "pilot",
		RequiredPermissions: []string{"marketplace:read"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.promote/promote", nil)
	assert.Equal(t, http.StatusOK, w2.Code)

	// 重新拉取，应为 ga
	w3 := doRequest(t, r, http.MethodGet, "/api/v1/skills/user.promote", nil)
	data := parseData(t, w3)
	assert.Equal(t, "ga", data["category"])
}

// 9. 禁用（DELETE）
func TestDelete_DisablesSkill(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.todelete",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodDelete, "/api/v1/admin/skills/user.todelete", nil)
	assert.Equal(t, http.StatusOK, w2.Code)

	w3 := doRequest(t, r, http.MethodGet, "/api/v1/skills/user.todelete", nil)
	assert.Equal(t, http.StatusNotFound, w3.Code)
}

// 10. Invoke 成功
func TestInvoke_EchoSkill(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.echo",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
		Executor: map[string]interface{}{
			"target": "echo",
		},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.echo/invoke",
		skill.SkillInvokeRequest{Input: map[string]interface{}{"hello": "world"}})
	assert.Equal(t, http.StatusOK, w2.Code, w2.Body.String())

	data := parseData(t, w2)
	assert.Equal(t, "user.echo", data["code"])
	// output != nil
	assert.NotNil(t, data["output"])
}

func TestInvoke_UnavailableCustomExecutor(t *testing.T) {
	for name, executor := range map[string]map[string]interface{}{
		"missing":                  nil,
		"static_without_constants": {"target": "static"},
	} {
		t.Run(name, func(t *testing.T) {
			reg := skill.NewSkillRegistry()
			previousMode := middleware.PermissionConfig.Mode
			middleware.PermissionConfig.Mode = middleware.PermissionConfigModeHardcodeOnly
			t.Cleanup(func() { middleware.PermissionConfig.Mode = previousMode })
			r := gin.New()
			api := r.Group("/api/v1", func(c *gin.Context) {
				c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: 1})
				c.Set("tenant_id", 1)
				c.Set("user_id", 42)
				c.Set("role", "admin")
				c.Set("client", (*ent.Client)(nil))
			})
			skill.NewHandler(reg, zap.NewNop().Sugar(), nil).RegisterRoutes(api)
			create := skill.SkillUpsertRequest{
				Code: "user.unavailable", Version: "v1",
				RequiredPermissions: []string{"marketplace:read"},
				Executor:            executor,
			}
			w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			w = doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.unavailable/invoke",
				skill.SkillInvokeRequest{Input: map[string]interface{}{"private": "test-value"}})
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			var result responseEnvelope
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, common.ServiceUnavailableCode, result.Code)
			require.Nil(t, result.Data)
			require.NotContains(t, w.Body.String(), "test-value")
		})
	}
}

// 11. Invoke 不存在的 Skill → 404
func TestInvoke_NotFound(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/missing/invoke", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// 11.5 Invoke 身份只能来自认证上下文：请求体伪造 tenantId/userId/role 必须被覆盖
func TestInvoke_IdentityFromContextOverridesBody(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.echo",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
		Executor:            map[string]interface{}{"target": "echo"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	w2 := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.echo/invoke",
		skill.SkillInvokeRequest{Input: map[string]interface{}{
			"hello":    "world",
			"tenantId": 2,
			"userId":   999,
			"role":     "super_admin",
		}})
	require.Equal(t, http.StatusOK, w2.Code, w2.Body.String())

	output, ok := parseData(t, w2)["output"].(map[string]interface{})
	require.True(t, ok, "output should be an object")
	echoed, ok := output["echoed"].(map[string]interface{})
	require.True(t, ok, "echoed should be an object")
	// setupRouter 模拟认证上下文 tenant_id=1 / user_id=42 / role=admin，
	// 伪造值必须被无条件覆盖，防止跨租户访问与 Gate 2（工具级 RBAC）提权。
	assert.Equal(t, float64(1), echoed["tenantId"])
	assert.Equal(t, float64(42), echoed["userId"])
	assert.Equal(t, "admin", echoed["role"])
}

// 12. Update 路径
func TestUpdate_VersionBump(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.bump",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	update := skill.SkillUpsertRequest{
		Code:                "user.bump",
		Version:             "v2",
		RequiredPermissions: []string{"marketplace:read"},
	}
	w2 := doRequest(t, r, http.MethodPut, "/api/v1/admin/skills/user.bump", update)
	assert.Equal(t, http.StatusOK, w2.Code)

	w3 := doRequest(t, r, http.MethodGet, "/api/v1/skills/user.bump", nil)
	data := parseData(t, w3)
	assert.Equal(t, "v2", data["version"])
}

// 13. 模糊搜索
func TestList_FilterByQuery(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	for _, code := range []string{"user.alpha", "user.beta"} {
		body := skill.SkillUpsertRequest{
			Code:                code,
			Version:             "v1",
			RequiredPermissions: []string{"marketplace:read"},
			Description:         code,
		}
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
		require.Equal(t, http.StatusOK, w.Code)
	}

	w := doRequest(t, r, http.MethodGet, "/api/v1/skills?q=alpha", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	data := parseData(t, w)
	assert.EqualValues(t, 1, data["total"])
}

// 14. GET /api/v1/admin/skills 必须存在，返回 200 +
// items/total/page/pageSize/totalPages 完整列表。
func TestAdminList_ReturnsAllSkills(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	// 准备：先注册一个自定义 skill
	create := skill.SkillUpsertRequest{
		Code:                "user.admin_list",
		Version:             "v1",
		Title:               "Admin List Test",
		Category:            "pilot",
		RequiredPermissions: []string{"marketplace:read"},
		Capabilities:        []string{"custom.admin_list"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// 调用 admin 列表
	w2 := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills", nil)
	assert.Equal(t, http.StatusOK, w2.Code, w2.Body.String())

	data := parseData(t, w2)
	// 契约：{ items, total, page, pageSize, totalPages }
	assert.Contains(t, data, "items", "admin list response must include items")
	assert.Contains(t, data, "total")
	assert.Contains(t, data, "page")
	assert.Contains(t, data, "pageSize")
	assert.Contains(t, data, "totalPages")

	items, ok := data["items"].([]interface{})
	require.True(t, ok, "items must be an array")
	assert.GreaterOrEqual(t, len(items), 1, "admin list must include the registered skill")
}

// 15. Admin 详情：覆盖 bug #1 — GET /api/v1/admin/skills/:code 必须存在
func TestAdminGet_ReturnsFullEntry(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	create := skill.SkillUpsertRequest{
		Code:                "user.admin_detail",
		Version:             "v1",
		Title:               "Admin Detail",
		Category:            "pilot",
		RequiredPermissions: []string{"marketplace:read"},
		Capabilities:        []string{"custom.admin_detail"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code)

	// GET /api/v1/admin/skills/:code 返回完整 entry
	w2 := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills/user.admin_detail", nil)
	assert.Equal(t, http.StatusOK, w2.Code, w2.Body.String())

	data := parseData(t, w2)
	assert.Equal(t, "user.admin_detail", data["code"])
	assert.Equal(t, "v1", data["version"])
}

// 16. Admin 列表支持 page/pageSize 分页
func TestAdminList_Pagination(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	// 注册 3 个 skill
	for i := 0; i < 3; i++ {
		body := skill.SkillUpsertRequest{
			Code:                fmt.Sprintf("user.page_%d", i),
			Version:             "v1",
			RequiredPermissions: []string{"marketplace:read"},
			Capabilities:        []string{"custom.pagination"},
		}
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
		require.Equal(t, http.StatusOK, w.Code)
	}

	// pageSize=2
	w := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills?page=1&pageSize=2", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	data := parseData(t, w)
	assert.EqualValues(t, 2, data["pageSize"])
	assert.EqualValues(t, 1, data["page"])
	items, _ := data["items"].([]interface{})
	assert.Len(t, items, 2)
	assert.EqualValues(t, 3, data["total"])
	assert.EqualValues(t, 2, data["totalPages"])
}

// 17. Admin 详情找不到 → 404
func TestAdminGet_NotFound(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	w := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills/does.not.exist", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// 18. 页长单一所有者：越界/非数字/零负页长回落平台缺省 20，
// 不再由 handler 私有实现把 >100 截断成 100（那是 MaxPageSize 之外的第二套界）；
// size 别名继续不被接受，避免同一接口双轨分页契约。
func TestAdminList_PageSizeFallsBackToPlatformDefault(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)

	for i := 0; i < 3; i++ {
		body := skill.SkillUpsertRequest{
			Code:                fmt.Sprintf("user.pgfall_%d", i),
			Version:             "v1",
			RequiredPermissions: []string{"marketplace:read"},
			Capabilities:        []string{"custom.pagination"},
		}
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", body)
		require.Equal(t, http.StatusOK, w.Code)
	}

	for _, query := range []string{"pageSize=500", "pageSize=150", "pageSize=abc", "pageSize=0", "pageSize=-1", "size=2"} {
		w := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills?"+query, nil)
		require.Equal(t, http.StatusOK, w.Code, "%s: body=%s", query, w.Body.String())
		data := parseData(t, w)
		assert.EqualValues(t, 1, data["page"], query)
		assert.EqualValues(t, 20, data["pageSize"], query)
		assert.EqualValues(t, 1, data["totalPages"], query)
		items, ok := data["items"].([]interface{})
		require.True(t, ok, "%s: items 必须是数组", query)
		assert.Len(t, items, 3, query)
	}

	// 非正页码回落 1，不得算出负 offset。
	w := doRequest(t, r, http.MethodGet, "/api/v1/admin/skills?page=-3&pageSize=2", nil)
	require.Equal(t, http.StatusOK, w.Code)
	data := parseData(t, w)
	assert.EqualValues(t, 1, data["page"])
	assert.EqualValues(t, 2, data["pageSize"])
	assert.EqualValues(t, 2, data["totalPages"])
	items, _ := data["items"].([]interface{})
	assert.Len(t, items, 2)
}

// TestInvoke_EnforcesRequiredPermissions 锁定 skill manifest 声明的
// RequiredPermissions 在执行前被逐条校验。
//
// 背景：该字段此前只存不验——manifests 里声明 ticket:write 之类的 skill，
// 任何持 ai:read（invoke 路由级权限）的角色都能调用，声明等于装饰，
// skill 成为绕过路由级权限的后门。现由 Invoke 在执行前校验。
func TestInvoke_EnforcesRequiredPermissions(t *testing.T) {
	// admin 持有 marketplace:read，不持有 msp:write（见 internal/authz/roles.go）
	newSkill := func(code string, perms []string) skill.SkillUpsertRequest {
		return skill.SkillUpsertRequest{
			Code:                code,
			Version:             "1.0.0",
			Title:               "Perm Skill",
			Description:         "权限校验测试",
			Category:            "pilot",
			Tags:                []string{"custom", "perm"},
			RequiredPermissions: perms,
			Capabilities:        []string{"custom.perm"},
			Executor:            map[string]interface{}{"target": "echo"},
		}
	}

	t.Run("held permission passes", func(t *testing.T) {
		reg := skill.NewSkillRegistry()
		r := setupRouter(reg)
		create := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", newSkill("perm.ok", []string{"marketplace:read"}))
		require.Equal(t, http.StatusOK, create.Code, create.Body.String())
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/perm.ok/invoke", nil)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})

	t.Run("missing permission is denied before execution", func(t *testing.T) {
		reg := skill.NewSkillRegistry()
		r := setupRouter(reg)
		create := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", newSkill("perm.denied", []string{"msp:write"}))
		require.Equal(t, http.StatusOK, create.Code, create.Body.String())
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/perm.denied/invoke", nil)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "msp:write")
	})

	t.Run("one missing permission denies the whole call", func(t *testing.T) {
		reg := skill.NewSkillRegistry()
		r := setupRouter(reg)
		create := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", newSkill("perm.partial", []string{"marketplace:read", "msp:write"}))
		require.Equal(t, http.StatusOK, create.Code, create.Body.String())
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/perm.partial/invoke", nil)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	})

	// 自定义 skill 的 RequiredPermissions 由 Create 强制至少声明一项
	// （handlers/skill/handler.go Create 分支），因此「空列表放行」分支
	// 只可能来自不经 Create 的内置 skill——那里由 RegisterBuiltinSkills
	// 直接注册，不声明权限即不校验，保持内置能力可用。
	t.Run("create rejects empty requiredPermissions", func(t *testing.T) {
		reg := skill.NewSkillRegistry()
		r := setupRouter(reg)
		create := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", newSkill("perm.empty", nil))
		assert.Equal(t, http.StatusBadRequest, create.Code, create.Body.String())
		assert.Contains(t, create.Body.String(), "requiredPermissions")
	})

	t.Run("malformed permission code is denied fail-closed", func(t *testing.T) {
		reg := skill.NewSkillRegistry()
		r := setupRouter(reg)
		create := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", newSkill("perm.malformed", []string{"no-colon-here"}))
		require.Equal(t, http.StatusOK, create.Code, create.Body.String())
		w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/perm.malformed/invoke", nil)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	})
}

// ----------------------------------------------------------------------------
// Skill 调用决策底账（scenario="skill:<code>"，成功/失败都留痕）
// ----------------------------------------------------------------------------

// recordingAuditWriter 记录 RecordDecisionAudit 的全部调用参数；err 非空时模拟写失败。
type recordingAuditWriter struct {
	err   error
	calls []struct {
		tenantID, userID int
		reqID            string
		scenario         string
		inputRef         string
		promptVersion    string
		model            string
		confidence       float64
		suggestion       map[string]interface{}
	}
}

func (r *recordingAuditWriter) RecordDecisionAudit(_ context.Context, tenantID, userID int, reqID, scenario, inputRef, promptVersion, model string, confidence float64, suggestion map[string]interface{}) (int64, error) {
	r.calls = append(r.calls, struct {
		tenantID, userID int
		reqID            string
		scenario         string
		inputRef         string
		promptVersion    string
		model            string
		confidence       float64
		suggestion       map[string]interface{}
	}{tenantID, userID, reqID, scenario, inputRef, promptVersion, model, confidence, suggestion})
	if r.err != nil {
		return 0, r.err
	}
	return int64(len(r.calls)), nil
}

func registerEchoSkillForAudit(t *testing.T, r *gin.Engine) {
	t.Helper()
	create := skill.SkillUpsertRequest{
		Code:                "user.echo",
		Version:             "v1",
		RequiredPermissions: []string{"marketplace:read"},
		Executor:            map[string]interface{}{"target": "echo"},
	}
	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills", create)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// 成功调用必须落一条 skill:<code> 底账：身份取认证上下文、promptVersion=技能版本、
// suggestion 只带最小事实（skill/ok/latencyMs），confidence 恒 0（合法值）。
func TestInvoke_AuditWrittenOnSuccess(t *testing.T) {
	reg := skill.NewSkillRegistry()
	writer := &recordingAuditWriter{}
	r := setupRoutesWithAudit(reg, writer)
	registerEchoSkillForAudit(t, r)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.echo/invoke",
		skill.SkillInvokeRequest{Input: map[string]interface{}{"hello": "world"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Len(t, writer.calls, 1, "成功调用必须恰好落一条底账")
	c := writer.calls[0]
	assert.Equal(t, 1, c.tenantID)
	assert.Equal(t, 42, c.userID)
	assert.Equal(t, "skill:user.echo", c.scenario)
	assert.Equal(t, "skill:user.echo", c.inputRef)
	assert.Equal(t, "v1", c.promptVersion)
	assert.Empty(t, c.model, "skill 调用无模型语义")
	assert.InDelta(t, 0, c.confidence, 1e-9)
	assert.NotEmpty(t, c.reqID, "request ID 必须存在（随机兜底，不含时间戳）")
	assert.False(t, strings.Contains(c.reqID, "skill:user.echo_0"), "request ID 不得退化为零值拼接")
	assert.Equal(t, "user.echo", c.suggestion["skill"])
	assert.Equal(t, true, c.suggestion["ok"])
	latency, isInt64 := c.suggestion["latencyMs"].(int64)
	assert.True(t, isInt64, "latencyMs 必须是 int64")
	assert.GreaterOrEqual(t, latency, int64(0))
	_, hasErrClass := c.suggestion["errorClass"]
	assert.False(t, hasErrClass, "成功调用的底账不得携带 errorClass")
}

// 失败调用同样留痕：目标不存在时 errorClass=not_found，HTTP 语义不变（404）。
func TestInvoke_AuditWrittenOnFailure(t *testing.T) {
	reg := skill.NewSkillRegistry()
	writer := &recordingAuditWriter{}
	r := setupRoutesWithAudit(reg, writer)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/missing/invoke", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	require.Len(t, writer.calls, 1, "失败调用也必须落底账")
	c := writer.calls[0]
	assert.Equal(t, "skill:missing", c.scenario)
	assert.Equal(t, false, c.suggestion["ok"])
	assert.Equal(t, "not_found", c.suggestion["errorClass"])
	// 失败底账不得携带错误原文
	for k := range c.suggestion {
		assert.NotEqual(t, "error", k, "底账不得携带错误原文")
	}
}

// 底账写失败是 best-effort：不影响调用结果返回（响应仍 200）。
func TestInvoke_AuditWriteFailureIsBestEffort(t *testing.T) {
	reg := skill.NewSkillRegistry()
	writer := &recordingAuditWriter{err: fmt.Errorf("db down")}
	r := setupRoutesWithAudit(reg, writer)
	registerEchoSkillForAudit(t, r)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.echo/invoke",
		skill.SkillInvokeRequest{Input: map[string]interface{}{"hello": "world"}})
	require.Equal(t, http.StatusOK, w.Code, "审计写失败不得改变响应语义: "+w.Body.String())
	require.Len(t, writer.calls, 1, "写失败前调用已发生，必须被记录")
}

// 未注入写口（nil）时行为与旧版完全一致：正常执行、无 panic（向后兼容基线）。
func TestInvoke_NilAuditWriterIsNoop(t *testing.T) {
	reg := skill.NewSkillRegistry()
	r := setupRouter(reg)
	registerEchoSkillForAudit(t, r)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/user.echo/invoke",
		skill.SkillInvokeRequest{Input: map[string]interface{}{"hello": "world"}})
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// ----------------------------------------------------------------------------
// 工具策略拒绝的错误语义（403/2003，而不是 500/5001）
// ----------------------------------------------------------------------------

// deniedToolSkill 让 Execute 返回被策略拒绝的哨兵错误，模拟 ai.agent_tool
// 在 Gate 2.5 被拒时的行为。
type deniedToolSkill struct{}

func (s *deniedToolSkill) Code() string   { return "tool.denied" }
func (s *deniedToolSkill) Name() string   { return "工具拒绝探针" }
func (s *deniedToolSkill) Tags() []string { return nil }
func (s *deniedToolSkill) Manifest() dto.SkillManifest {
	return dto.SkillManifest{
		Name: "tool.denied", Version: "v1", Category: "pilot",
		RequiredPermissions: []string{"ai:read"},
	}
}
func (s *deniedToolSkill) GetMetrics() dto.SkillMetrics { return dto.SkillMetrics{} }
func (s *deniedToolSkill) Validate(_ interface{}) error { return nil }
func (s *deniedToolSkill) Execute(_ context.Context, _ interface{}) (interface{}, error) {
	return nil, fmt.Errorf("%w: principal agent 未获授权 cmdb:write", dto.ErrToolPermissionDenied)
}

// 契约：策略拒绝是判定结果，必须 403/2003；500/5001 会让操作者
// 把「无授权」误判成「服务异常」。
func TestInvoke_ToolPermissionDenied_MapsForbidden(t *testing.T) {
	reg := skill.NewSkillRegistry()
	require.NoError(t, reg.Register(&deniedToolSkill{}))
	r := setupRouter(reg)

	w := doRequest(t, r, http.MethodPost, "/api/v1/admin/skills/tool.denied/invoke", nil)

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	var env responseEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	assert.EqualValues(t, 2003, env.Code)
	assert.Contains(t, env.Message, "无权执行")
}
