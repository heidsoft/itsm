package service_request

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
)

// TestEffectiveRolesRowScope 验证服务请求的读面可见性与履约写面资格使用
// **全部生效角色**（主角色 + m2m 附加角色），与待受理队列的权限码判定同口径。
//
// 真实业务场景：租户通过 CreateUser(role=end_user, roleIds=[agent/admin]) 给
// 一线坐席/管理员叠加 m2m 附加角色。修复前，队列列表用 GetContextRoles 判定
// service_request:provision 能发现未受理单，但详情 / 受理 / 分派 / 交付只读取
// 主角色 end_user → 详情 404、受理 403，一线坐席「看得见、接不了」。
//
// 边界不变量：
//   - 读面 DataScopeAll 与写面履约资格分开判定：manager 附加角色只读全租户，
//     不得因此获得受理 / 分派 / 交付资格；
//   - 普通服务台附加角色仍不得抢单（已归属他人的单据 403）；
//   - 跨租户与无任何履约角色的普通员工仍被拒绝且零写入。
func TestEffectiveRolesRowScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "effective-roles.db")+"?_fk=1")
	defer client.Close()
	checkEffectiveRolesRowScope(t, client)
}

func TestPostgresEffectiveRolesRowScope(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkEffectiveRolesRowScope(t, client)
}

func checkEffectiveRolesRowScope(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(
		NewEntRepository(client),
		service_catalog.NewEntRepository(client),
		cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil))

	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	seedTenant := func(name string) int {
		code := name + "-" + runID
		return client.Tenant.Create().SetName(code).SetCode(code).SetDomain(code + ".test").
			SetStatus("active").SaveX(ctx).ID
	}
	t1 := seedTenant("EffRolesT1")
	t2 := seedTenant("EffRolesT2")
	seedUser := func(tenantID int, suffix, role string) int {
		name := "eff-" + suffix + "-" + runID
		return client.User.Create().
			SetTenantID(tenantID).SetUsername(name).SetEmail(name + "@example.com").
			SetName(suffix).SetPasswordHash("hash").SetRole(entuser.Role(role)).
			SetDepartment("IT").SetActive(true).SaveX(ctx).ID
	}
	requester := seedUser(t1, "requester", "end_user")
	processor := seedUser(t1, "processor", "technician")
	exec2 := seedUser(t1, "exec2", "technician")
	extraAgent := seedUser(t1, "extra-agent", "end_user")     // m2m agent
	extraAdmin := seedUser(t1, "extra-admin", "end_user")     // m2m admin
	extraManager := seedUser(t1, "extra-manager", "end_user") // m2m manager
	plainUser := seedUser(t1, "plain", "end_user")
	foreignAgent := seedUser(t2, "foreign-agent", "end_user") // m2m agent, 异租户

	cat := client.ServiceCatalog.Create().SetTenantID(t1).SetName("EffRolesVPN").
		SetStatus("enabled").SetServiceType("custom").SetDeliveryTime(1).
		SetApprovalLevel(1).SetRequiresApproval(false).SetPrice(0).SetUnit("次").SaveX(ctx)

	mkSR := func(tenantID, proc int, status string) int {
		c := client.ServiceRequest.Create().SetTenantID(tenantID).SetCatalogID(cat.ID).
			SetRequesterID(requester).SetStatus(status).SetComplianceAck(true).
			SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
			SetTitle("附加角色判别")
		if proc > 0 {
			c.SetProcessorID(proc)
		}
		return c.SaveX(ctx).ID
	}
	unclaimed := mkSR(t1, 0, SRStatusSecurityApproved)
	assigned := mkSR(t1, processor, SRStatusProvisioning)
	foreign := mkSR(t2, 0, SRStatusSecurityApproved)

	newRouter := func(tenantID, actorID int, role string, roles []string) *gin.Engine {
		r := gin.New()
		r.Use(srQueueAuth(tenantID, actorID, role, roles, client))
		r.GET("/api/v1/service-requests", h.List)
		r.GET("/api/v1/service-requests/:id", h.Get)
		r.GET("/api/v1/service-requests/:id/sla", h.GetServiceRequestSLA)
		r.PUT("/api/v1/service-requests/:id/status", h.UpdateStatus)
		r.POST("/api/v1/service-requests/:id/assign", h.Assign)
		return r
	}
	do := func(r *gin.Engine, method, path string, body interface{}) (int, *common.Response) {
		return srDoHTTPReq(t, r, method, path, body)
	}
	processorOf := func(srID int) int {
		t.Helper()
		cur, err := client.ServiceRequest.Get(ctx, srID)
		require.NoError(t, err)
		return cur.ProcessorID
	}

	// T01: m2m agent 附加角色——队列可见 / 详情可见 / 可受理 / 详情页有手工交付目标。
	t.Run("m2m agent discovers detail and claims", func(t *testing.T) {
		r := newRouter(t1, extraAgent, "end_user", []string{"end_user", "agent"})
		st, resp := do(r, http.MethodGet, "/api/v1/service-requests?scope=queue&page=1&pageSize=50", nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))
		assert.Contains(t, srQueueIDs(srQueueItems(t, resp)), unclaimed)
		assert.NotContains(t, srQueueIDs(srQueueItems(t, resp)), foreign)

		st, resp = do(r, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", unclaimed), nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))
		assert.EqualValues(t, common.SuccessCode, resp.Code)

		st, resp = do(r, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", unclaimed), nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))

		st, resp = do(r, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", unclaimed),
			map[string]string{"status": SRStatusProvisioning, "comment": "m2m agent 受理"})
		require.Equal(t, http.StatusOK, st, srStr(resp))
		assert.Equal(t, extraAgent, processorOf(unclaimed))
	})

	// T02: m2m admin 附加角色——可读全租户详情、可见默认全量列表、可管理他人已分派单据。
	t.Run("m2m admin manages assigned request", func(t *testing.T) {
		r := newRouter(t1, extraAdmin, "end_user", []string{"end_user", "admin"})
		st, resp := do(r, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", assigned), nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))

		st, resp = do(r, http.MethodGet, "/api/v1/service-requests?page=1&pageSize=50", nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))
		ids := srQueueIDs(srQueueItems(t, resp))
		assert.Contains(t, ids, assigned)
		assert.NotContains(t, ids, foreign)

		st, resp = do(r, http.MethodPost, fmt.Sprintf("/api/v1/service-requests/%d/assign", assigned),
			map[string]int{"assigneeId": exec2})
		require.Equal(t, http.StatusOK, st, srStr(resp))
		assert.Equal(t, exec2, processorOf(assigned))

		st, resp = do(r, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", assigned),
			map[string]string{"status": SRStatusDelivered, "comment": "m2m admin 交付"})
		require.Equal(t, http.StatusOK, st, srStr(resp))
	})

	// T03: manager 附加角色只读全租户，绝不因 DataScopeAll 获得履约写权限。
	t.Run("m2m manager read all but cannot operate", func(t *testing.T) {
		r := newRouter(t1, extraManager, "end_user", []string{"end_user", "manager"})
		st, resp := do(r, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", unclaimed), nil)
		require.Equal(t, http.StatusOK, st, srStr(resp))

		st, resp = do(r, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", unclaimed),
			map[string]string{"status": SRStatusProvisioning})
		assert.Equal(t, http.StatusForbidden, st, srStr(resp))
		assert.EqualValues(t, common.ForbiddenCode, resp.Code)

		st, resp = do(r, http.MethodPost, fmt.Sprintf("/api/v1/service-requests/%d/assign", assigned),
			map[string]int{"assigneeId": extraManager})
		assert.Equal(t, http.StatusForbidden, st, srStr(resp))
	})

	// T04: 普通服务台附加角色仍不可抢单；普通员工与跨租户附加角色零可见、零写入。
	t.Run("negative controls", func(t *testing.T) {
		assignedOther := mkSR(t1, processor, SRStatusProvisioning)
		rAgent := newRouter(t1, extraAgent, "end_user", []string{"end_user", "agent"})
		st, resp := do(rAgent, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", assignedOther),
			map[string]string{"status": SRStatusDelivered})
		// 已归属他人的单据，普通服务台仍不得抢单。
		assert.Equal(t, http.StatusForbidden, st, srStr(resp))
		assert.Equal(t, processor, processorOf(assignedOther))

		plain := newRouter(t1, plainUser, "end_user", []string{"end_user"})
		st, resp = do(plain, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", unclaimed), nil)
		assert.Equal(t, http.StatusNotFound, st, srStr(resp))
		st, resp = do(plain, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", unclaimed),
			map[string]string{"status": SRStatusProvisioning})
		assert.Equal(t, http.StatusForbidden, st, srStr(resp))

		foreign := newRouter(t2, foreignAgent, "end_user", []string{"end_user", "agent"})
		st, resp = do(foreign, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", unclaimed), nil)
		assert.Equal(t, http.StatusNotFound, st, srStr(resp))
		st, resp = do(foreign, http.MethodPut, fmt.Sprintf("/api/v1/service-requests/%d/status", unclaimed),
			map[string]string{"status": SRStatusProvisioning})
		assert.Equal(t, http.StatusNotFound, st, srStr(resp))
		assert.Equal(t, exec2, processorOf(assigned))
	})
}
