// Package provisioning_test — 交付任务列表读面的对象级授权回归。
//
// GET /api/v1/service-requests/:id/provisioning-tasks 只挂 service_request:read，
// 而 end_user 持有该权限码。若读面只校验 tenant_id，则同租户内任意登录用户
// 只要猜到他人服务申请 ID，就能读走该申请下的交付任务（Payload/Result/
// ResolutionNote 等敏感字段）——这是「详情页看不到、子读面却读得到」的
// 聚合读面越权（与 control-plane recentDenial 同构）。
//
// 本文件钉住的契约：
//   - 普通角色读他人 SR 的交付任务 → 404/4004，与资源不存在同形态（不泄漏存在性）；
//   - 普通角色读本人 SR、管理角色读任意 SR → 200 且能拿到任务；
//   - 跨租户读 → 404/4004（与详情同源，租户谓词在 GetForActor 内生效）；
//   - 未装配访问判定器（checker=nil）→ fail-closed 拒绝，不静默放行。
package provisioning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	provisioningHandler "itsm-backend/handlers/provisioning"
	serviceRequestHandler "itsm-backend/handlers/service_request"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/router"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// readScopeFixture 自建引擎，装配真实 srService.GetForActor 作为访问判定器。
type readScopeFixture struct {
	engine    *gin.Engine
	client    *ent.Client
	jwtKey    string
	tenantA   *ent.Tenant
	tenantB   *ent.Tenant
	admin     *ent.User   // tenant A super_admin
	stranger  *ent.User   // tenant B super_admin
	owner     *ent.User   // 服务申请人（end_user）
	outsider  *ent.User   // 同租户另一个 end_user
	noChecker *gin.Engine // 未装配判定器的引擎（fail-closed 对照）
}

func newReadScopeFixture(t *testing.T) *readScopeFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:prov_readscope_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenantA := client.Tenant.Create().SetName("RS A").SetCode("rs-a").SetDomain("rs-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("RS B").SetCode("rs-b").SetDomain("rs-b.example.com").SetStatus("active").SaveX(ctx)
	mkUser := func(name string, role user.Role, tenant *ent.Tenant) *ent.User {
		return client.User.Create().SetUsername(name).SetEmail(name + "@example.com").SetName(name).
			SetPasswordHash("hash").SetRole(role).SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	}
	admin := mkUser("rs-admin", user.RoleSuperAdmin, tenantA)
	stranger := mkUser("rs-stranger", user.RoleSuperAdmin, tenantB)
	owner := mkUser("rs-owner", user.RoleEndUser, tenantA)
	outsider := mkUser("rs-outsider", user.RoleEndUser, tenantA)

	const jwtKey = "provisioning-readscope-signing-key"
	buildEngine := func(provHandler *provisioningHandler.Handler) *gin.Engine {
		srService := serviceRequestHandler.NewService(
			serviceRequestHandler.NewEntRepository(client), nil, nil, client, logger, nil)
		srHandler := serviceRequestHandler.NewHandler(srService)
		gin.SetMode(gin.TestMode)
		engine := gin.New()
		router.SetupRoutes(engine, &router.RouterConfig{
			JWTSecret:             jwtKey,
			Logger:                logger,
			Client:                client,
			ServiceRequestHandler: srHandler,
			ProvisioningHandler:   provHandler,
		})
		return engine
	}

	provSvc := service.NewProvisioningService(client, logger)
	// 装配真实判定器：与生产组合根同构（srService.AssertReadable）。
	srServiceForCheck := serviceRequestHandler.NewService(
		serviceRequestHandler.NewEntRepository(client), nil, nil, client, logger, nil)
	engine := buildEngine(provisioningHandler.NewHandler(provSvc, logger, srServiceForCheck.AssertReadable))
	// 对照组：不传判定器 → 列表读面应 fail-closed。
	noChecker := buildEngine(provisioningHandler.NewHandler(provSvc, logger))

	return &readScopeFixture{
		engine: engine, noChecker: noChecker, client: client, jwtKey: jwtKey,
		tenantA: tenantA, tenantB: tenantB, admin: admin, stranger: stranger,
		owner: owner, outsider: outsider,
	}
}

// newSRForOwner 在 tenant A 下给 owner 建一条带交付任务的服务申请。
func (f *readScopeFixture) newSRForOwner(t *testing.T) *ent.ServiceRequest {
	t.Helper()
	ctx := context.Background()
	catalog := f.client.ServiceCatalog.Create().SetName("rs-catalog").SetServiceType("vm").
		SetStatus("active").SetTenantID(f.tenantA.ID).SaveX(ctx)
	sr := f.client.ServiceRequest.Create().SetTitle("私有交付申请").
		SetStatus(domainServiceRequest.StatusProvisioning).SetCatalogID(catalog.ID).
		SetRequesterID(f.owner.ID).SetTenantID(f.tenantA.ID).SaveX(ctx)
	f.client.ProvisioningTask.Create().SetTenantID(f.tenantA.ID).SetServiceRequestID(sr.ID).
		SetProvider("alicloud").SetResourceType("ecs").
		SetPayload(map[string]any{"resource_type": "ecs", "secret_note": "private"}).
		SetResult(map[string]any{"instance_id": "i-private"}).SetStatus("succeeded").SaveX(ctx)
	return sr
}

func (f *readScopeFixture) doAsOn(t *testing.T, engine *gin.Engine, method, path string, user *ent.User) *httptest.ResponseRecorder {
	t.Helper()
	token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, f.jwtKey, time.Hour)
	require.NoError(t, err)
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func rsEnvelopeItems(t *testing.T, w *httptest.ResponseRecorder) []any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body=%s", w.Body.String())
	data, _ := out["data"].([]any)
	return data
}

func TestProvisioningTasks_ReadScope(t *testing.T) {
	f := newReadScopeFixture(t)
	sr := f.newSRForOwner(t)
	path := fmt.Sprintf("/api/v1/service-requests/%d/provisioning-tasks", sr.ID)

	t.Run("ordinary_role_cannot_read_others_tasks", func(t *testing.T) {
		w := f.doAsOn(t, f.engine, http.MethodGet, path, f.outsider)
		assert.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		assert.Contains(t, w.Body.String(), fmt.Sprintf(`"code":%d`, 4004))
		assert.NotContains(t, w.Body.String(), "secret_note", "越权响应不得泄漏任务 payload")
		assert.NotContains(t, w.Body.String(), "i-private", "越权响应不得泄漏任务 result")
	})

	t.Run("ordinary_role_can_read_own_tasks", func(t *testing.T) {
		w := f.doAsOn(t, f.engine, http.MethodGet, path, f.owner)
		assert.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		assert.Len(t, rsEnvelopeItems(t, w), 1)
	})

	t.Run("admin_role_can_read_any_tasks", func(t *testing.T) {
		w := f.doAsOn(t, f.engine, http.MethodGet, path, f.admin)
		assert.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		assert.Len(t, rsEnvelopeItems(t, w), 1)
	})

	t.Run("cross_tenant_read_is_not_found", func(t *testing.T) {
		w := f.doAsOn(t, f.engine, http.MethodGet, path, f.stranger)
		assert.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		assert.Contains(t, w.Body.String(), fmt.Sprintf(`"code":%d`, 4004))
		assert.NotContains(t, w.Body.String(), "i-private", "跨租户响应不得泄漏任务 result")
	})

	t.Run("unwired_checker_fails_closed", func(t *testing.T) {
		w := f.doAsOn(t, f.noChecker, http.MethodGet, path, f.admin)
		assert.Equal(t, http.StatusNotFound, w.Code, "判定器未装配时必须 fail-closed，不得静默放行")
	})
}
