package common

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
)

// infraDownLoginContext 打开内存库、建好租户与用户后关闭底层 DB，模拟
// 「数据库连接断开」这类基础设施故障。此时 ent 查询返回的是驱动层错误
// （如 sql: database is closed），而非 ent.NotFoundError —— 这正是 QA-0360
// 必须与「用户不存在」严格区分的场景。
func infraDownLoginContext(t *testing.T) (*ent.Client, int) {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		"file:login-infra-"+t.Name()+"?mode=memory&cache=shared&_fk=1")
	ctx := context.Background()
	tenant := newLoginTenant(t, client, ctx, "infra")
	newLoginUser(t, client, ctx, tenant.ID, "admin", "pw")
	require.NoError(t, client.Close())
	return client, tenant.ID
}

// TestLoginDBDownReturns503 锁定 QA-0360：数据库断连时 Login 必须返回
// 503（基础设施故障），而不是 401「用户名或密码错误」。把基础设施故障
// 伪装成凭证错误会让运维在真正故障时误判为撞库，掩盖根因。
func TestLoginDBDownReturns503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client, tenantID := infraDownLoginContext(t)

	h := NewHandler(loginService(client))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"username":"admin","password":"pw","tenantId":` + strconv.Itoa(tenantID) + `}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")

	h.Login(c)

	require.Equal(t, http.StatusServiceUnavailable, w.Code,
		"DB 断连必须返回 503 而非伪装成 401 凭证错误，body=%s", w.Body.String())
	require.Contains(t, w.Body.String(), strconv.Itoa(common.ServiceUnavailableCode),
		"业务码必须是 5003（服务不可用）")
	require.NotContains(t, w.Body.String(), "database is closed",
		"原始驱动错误只能进日志，不得透出响应")
}

// TestLoginDBDownTenantCodeReturns503 覆盖 tenantCode 解析路径：多租户登录时
// 先按 tenantCode 定位租户，该查询断开同样不能伪装成凭证错误。
func TestLoginDBDownTenantCodeReturns503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client, _ := infraDownLoginContext(t)

	h := NewHandler(loginService(client))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"username":"admin","password":"pw","tenantCode":"infra"}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")

	h.Login(c)

	require.Equal(t, http.StatusServiceUnavailable, w.Code,
		"tenantCode 解析阶段 DB 断连必须返回 503，body=%s", w.Body.String())
	require.NotContains(t, w.Body.String(), "database is closed")
}

// TestLoginUnknownUserStill401 是负控制：DB 正常但用户确实不存在时，必须
// 继续返回 401「用户名或密码错误」。修复基础设施故障不得放宽用户枚举防护。
func TestLoginUnknownUserStill401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3",
		"file:login-unknown-still401?mode=memory&cache=shared&_fk=1")
	ctx := context.Background()
	tenant := newLoginTenant(t, client, ctx, "unknown")

	h := NewHandler(loginService(client))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"username":"ghost","password":"pw","tenantId":` + strconv.Itoa(tenant.ID) + `}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")

	h.Login(c)

	require.Equal(t, http.StatusUnauthorized, w.Code,
		"用户不存在仍须 401，防止用户枚举，body=%s", w.Body.String())
}
