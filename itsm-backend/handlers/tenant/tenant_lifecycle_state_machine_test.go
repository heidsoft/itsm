package tenant

// V13.1 P0-B1 租户生命周期状态机红绿测试（2026-12-26）。
//
// 复现证据（真实 PG + HTTP，itsm-v13-mainline 栈，修复前）：
//   A. 有真实用户的租户经普通 PUT {"status":"deleted"} 直接软删除（HTTP 200），
//      绕过 DELETE 端点「仍有用户拒绝删除」守卫；租户管理员对自身租户同样可触发；
//   B. deleted 租户经普通 PUT 或专用 status 接口 {"status":"active"} 均可非法恢复（HTTP 200），
//      终态语义缺失；
//   C. 普通更新入口接受任意字符串状态（如 "bogus"）直写 tenants.status；
//   D. CreateTenantRequest.Status 允许 "deleted" 创建即删除。
// 专用 status 接口白名单与 DELETE 守卫、系统默认租户保护为既有防线（控制组保护）。
//
// 本文件按「修复后行为」断言：统一状态机收口所有写入口，deleted 为终态。

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	enttenant "itsm-backend/ent/tenant"
	"itsm-backend/internal/services"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type lifecycleFixture struct {
	r      *gin.Engine
	client *ent.Client
}

func newLifecycleFixture(t *testing.T) *lifecycleFixture {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "tenant_lifecycle_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	logger := zaptest.NewLogger(t).Sugar()
	svc := service.NewTenantService(client, logger)
	h := NewHandler(svc, nil, logger)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		// 平台超管上下文（跨租户管理面）；跨租户 scope 守卫由既有测试覆盖。
		c.Set("user_id", 1)
		c.Set("role", "super_admin")
		c.Set("tenant_id", 1)
		c.Next()
	})
	r.POST("/api/v1/tenants", h.CreateTenant)
	r.PUT("/api/v1/tenants/:id", h.UpdateTenant)
	r.PUT("/api/v1/tenants/:id/status", h.UpdateTenantStatus)
	r.DELETE("/api/v1/tenants/:id", h.DeleteTenant)
	return &lifecycleFixture{r: r, client: client}
}

func (f *lifecycleFixture) seedTenant(t *testing.T, code, status string) *ent.Tenant {
	t.Helper()
	tenant, err := f.client.Tenant.Create().
		SetName("Tenant " + code).
		SetCode(code).
		SetType("standard").
		SetStatus(status).
		Save(context.Background())
	require.NoError(t, err)
	return tenant
}

func (f *lifecycleFixture) seedRealUser(t *testing.T, tenantID int, username string) *ent.User {
	t.Helper()
	u, err := f.client.User.Create().
		SetUsername(username).
		SetEmail(username + "@lifecycle.test").
		SetName(username).
		SetPasswordHash("hash").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return u
}

func (f *lifecycleFixture) do(method, path, body string) *httptest.ResponseRecorder {
	t := httptest.NewRecorder()
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, path, reader)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	f.r.ServeHTTP(t, req)
	return t
}

func lifecycleTenantStatus(t *testing.T, client *ent.Client, tenantID int) string {
	t.Helper()
	tenant, err := client.Tenant.Get(context.Background(), tenantID)
	require.NoError(t, err)
	return tenant.Status
}

// A. 有真实用户的租户不得经普通更新入口置 deleted（绕过删除守卫）。
func TestUpdateTenant_RejectsDeletedStatusOnTenantWithRealUsers(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-active", "active")
	f.seedRealUser(t, tenant.ID, "lc-real-user")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d", tenant.ID), `{"status":"deleted"}`)

	assert.Equal(t, http.StatusConflict, w.Code,
		"普通更新入口不得绕过「仍有用户拒绝删除」守卫；body=%s", w.Body.String())
	assert.Equal(t, "active", lifecycleTenantStatus(t, f.client, tenant.ID),
		"拒绝时必须零副作用，租户状态不得被改写")
}

// B1. deleted 是终态：不得经普通更新入口非法恢复。
func TestUpdateTenant_RejectsRevivingDeletedTenant(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-deleted", "deleted")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d", tenant.ID), `{"status":"active"}`)

	assert.Equal(t, http.StatusConflict, w.Code,
		"已删除租户不得经普通更新入口恢复；body=%s", w.Body.String())
	assert.Equal(t, "deleted", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// B2. deleted 是终态：不得经专用 status 接口非法恢复。
func TestUpdateTenantStatus_RejectsRevivingDeletedTenant(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-deleted2", "deleted")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d/status", tenant.ID), `{"status":"active"}`)

	assert.Equal(t, http.StatusConflict, w.Code,
		"已删除租户不得经专用状态接口恢复；body=%s", w.Body.String())
	assert.Equal(t, "deleted", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// C. 普通更新入口不得接受任意字符串状态直写。
// 语义：垃圾值是纯参数错误 → 400（DTO binding oneof 先拦，service 状态机纵深防御）；
// 与 target=deleted 的 409（走错门的删除）区分开。
func TestUpdateTenant_RejectsInvalidStatusValue(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-bogus", "active")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d", tenant.ID), `{"status":"bogus"}`)

	assert.Equal(t, http.StatusBadRequest, w.Code,
		"任意字符串状态不得直写 tenants.status；body=%s", w.Body.String())
	assert.Equal(t, "active", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// D. 创建即删除（status=deleted 建租户）必须拒绝。
func TestCreateTenant_RejectsDeletedStatusAtCreate(t *testing.T) {
	f := newLifecycleFixture(t)

	w := f.do(http.MethodPost, "/api/v1/tenants",
		`{"name":"Born Deleted","code":"lc-born-deleted","type":"standard","status":"deleted"}`)

	assert.NotEqual(t, http.StatusOK, w.Code,
		"不得创建即删除租户；body=%s", w.Body.String())
	n, err := f.client.Tenant.Query().Where(enttenant.CodeEQ("lc-born-deleted")).Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "被拒绝的创建不得落库")
}

// E. 重复删除已删除租户必须幂等拒绝（不得二次成功刷审计）。
func TestDeleteTenant_RejectsAlreadyDeletedTenant(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-already-deleted", "deleted")

	w := f.do(http.MethodDelete, fmt.Sprintf("/api/v1/tenants/%d", tenant.ID), "")

	assert.Equal(t, http.StatusConflict, w.Code,
		"已删除租户的重复删除必须拒绝；body=%s", w.Body.String())
	assert.Equal(t, "deleted", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// 控制组 1：suspended → active 合法恢复必须保留（租户暂停/恢复能力不受影响）。
func TestUpdateTenantStatus_AllowsSuspendedToActiveRecovery(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-suspended", "suspended")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d/status", tenant.ID), `{"status":"active"}`)

	assert.Equal(t, http.StatusOK, w.Code, "合法暂停→恢复不得被状态机误伤；body=%s", w.Body.String())
	assert.Equal(t, "active", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// 控制组 2：无真实用户的空租户合法删除必须保留（system-baseline-* 不阻止删除）。
func TestDeleteTenant_AllowsEmptyTenantDeletion(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-empty", "active")

	w := f.do(http.MethodDelete, fmt.Sprintf("/api/v1/tenants/%d", tenant.ID), "")

	assert.Equal(t, http.StatusOK, w.Code, "空租户合法删除不得被状态机误伤；body=%s", w.Body.String())
	assert.Equal(t, "deleted", lifecycleTenantStatus(t, f.client, tenant.ID))
}

// 控制组 3：active → suspended 合法暂停必须保留。
func TestUpdateTenantStatus_AllowsActiveToSuspended(t *testing.T) {
	f := newLifecycleFixture(t)
	tenant := f.seedTenant(t, "lc-pause", "active")

	w := f.do(http.MethodPut, fmt.Sprintf("/api/v1/tenants/%d/status", tenant.ID), `{"status":"suspended"}`)

	assert.Equal(t, http.StatusOK, w.Code, "合法暂停不得被状态机误伤；body=%s", w.Body.String())
	assert.Equal(t, "suspended", lifecycleTenantStatus(t, f.client, tenant.ID))
}
