package service_request

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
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

func TestAssignProcessor(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "assign.db")+"?_fk=1")
	defer client.Close()
	checkAssignProcessor(t, client)
}

func TestPostgresAssignProcessor(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkAssignProcessor(t, client)
}

// checkAssignProcessor 覆盖服务请求级分派/转派的判别性不变量：
//   - 授权服务台把已受理请求分派给执行人后，执行人成为 processor 并可读详情/交付；
//   - 当前经办人可转派；非经办人不可抢单；无 provision 权限码不可分派；
//   - 目标必须同租户、活跃、具备履约角色；跨租户/停用/普通员工/不存在一律拒绝且零写入；
//   - 未受理单据不可分派（避免服务台自锁）；版本 CAS 下并发分派唯一赢家。
func checkAssignProcessor(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(
		NewEntRepository(client),
		service_catalog.NewEntRepository(client),
		cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil))

	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	seedTenant := func(name string) int {
		code := name + "-" + runID
		return client.Tenant.Create().SetName(code).SetCode(code).SetDomain(code + ".test").SetStatus("active").SaveX(ctx).ID
	}
	t1 := seedTenant("AssignT1")
	t2 := seedTenant("AssignT2")
	seedUser := func(tenantID int, suffix, role string, active bool) int {
		name := "assign-" + suffix + "-" + runID
		return client.User.Create().
			SetTenantID(tenantID).SetUsername(name).SetEmail(name + "@example.com").
			SetName(suffix).SetPasswordHash("hash").SetRole(entuser.Role(role)).SetDepartment("IT").
			SetActive(active).SaveX(ctx).ID
	}
	desk := seedUser(t1, "desk", "agent", true)
	exec := seedUser(t1, "exec", "technician", true)
	exec2 := seedUser(t1, "exec2", "technician", true)
	endUser := seedUser(t1, "enduser", "end_user", true)
	inactive := seedUser(t1, "inactive", "technician", false)
	manager := seedUser(t1, "manager", "manager", true)
	foreignExec := seedUser(t2, "foreign", "technician", true)

	cat := client.ServiceCatalog.Create().SetTenantID(t1).SetName("AssignVPN").
		SetStatus("enabled").SetServiceType("network").SetDeliveryTime(1).
		SetApprovalLevel(1).SetRequiresApproval(true).SetPrice(0).SetUnit("次").SaveX(ctx)

	mkSR := func(tenantID int, status string, processor int) *ent.ServiceRequest {
		c := client.ServiceRequest.Create().SetTenantID(tenantID).SetCatalogID(cat.ID).
			SetRequesterID(endUser).SetStatus(status).SetComplianceAck(true).
			SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
			SetTitle("分派用例")
		if processor > 0 {
			c.SetProcessorID(processor)
		}
		return c.SaveX(ctx)
	}

	newRouter := func(tenantID, actorID int, role string, roles []string) *gin.Engine {
		r := gin.New()
		r.Use(srQueueAuth(tenantID, actorID, role, roles, client))
		r.POST("/api/v1/service-requests/:id/assign", h.Assign)
		r.GET("/api/v1/service-requests/:id", h.Get)
		r.PUT("/api/v1/service-requests/:id/status", h.UpdateStatus)
		return r
	}
	doAssign := func(r *gin.Engine, srID, assigneeID int) (int, *common.Response) {
		return srDoHTTPReq(t, r, http.MethodPost,
			fmt.Sprintf("/api/v1/service-requests/%d/assign", srID),
			map[string]int{"assigneeId": assigneeID})
	}
	assertProcessor := func(srID, want int, wantVersion int) {
		t.Helper()
		cur, err := client.ServiceRequest.Get(ctx, srID)
		require.NoError(t, err)
		assert.Equal(t, want, cur.ProcessorID)
		assert.Equal(t, wantVersion, cur.Version)
	}

	// 1. 正向：服务台把已受理请求分派给执行人；执行人成为 processor 并可读详情。
	sr := mkSR(t1, SRStatusProvisioning, desk)
	status, resp := doAssign(newRouter(t1, desk, "agent", []string{"agent"}), sr.ID, exec)
	require.Equal(t, http.StatusOK, status, srStr(resp))
	assert.EqualValues(t, common.SuccessCode, resp.Code)
	assertProcessor(sr.ID, exec, 2)
	estatus, eresp := srDoHTTPReq(t, newRouter(t1, exec, "technician", []string{"technician"}),
		http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", sr.ID), nil)
	require.Equal(t, http.StatusOK, estatus, srStr(eresp))

	// 2. 转派：当前经办人本人可将责任转给另一执行人。
	status, resp = doAssign(newRouter(t1, exec, "technician", []string{"technician"}), sr.ID, exec2)
	require.Equal(t, http.StatusOK, status, srStr(resp))
	assertProcessor(sr.ID, exec2, 3)

	// 3. 幂等：分派给当前经办人不推进版本。
	status, resp = doAssign(newRouter(t1, exec2, "technician", []string{"technician"}), sr.ID, exec2)
	require.Equal(t, http.StatusOK, status, srStr(resp))
	assertProcessor(sr.ID, exec2, 3)

	// 4. 归属边界：原服务台不可抢单转派他人已接手的请求；拒绝零写入。
	status, resp = doAssign(newRouter(t1, desk, "agent", []string{"agent"}), sr.ID, exec)
	require.Equal(t, http.StatusForbidden, status, srStr(resp))
	assertProcessor(sr.ID, exec2, 3)

	// 5. 权限码：无 provision 权限的角色不可分派，拒绝零写入。
	for _, tc := range []struct {
		actor int
		role  string
	}{{endUser, "end_user"}, {manager, "manager"}} {
		status, resp = doAssign(newRouter(t1, tc.actor, tc.role, []string{tc.role}), sr.ID, exec)
		require.Equal(t, http.StatusForbidden, status, srStr(resp))
		assertProcessor(sr.ID, exec2, 3)
	}

	// 6. 目标资格：跨租户 / 停用 / 普通员工 / 不存在用户一律 400，拒绝零写入。
	for _, target := range []int{foreignExec, inactive, endUser, 999999} {
		status, resp = doAssign(newRouter(t1, exec2, "technician", []string{"technician"}), sr.ID, target)
		require.Equal(t, http.StatusBadRequest, status, "target=%d resp=%s", target, srStr(resp))
		assertProcessor(sr.ID, exec2, 3)
	}

	// 7. 状态栅栏：未受理（security_approved）不可分派，避免服务台受理自锁。
	unaccepted := mkSR(t1, SRStatusSecurityApproved, 0)
	status, resp = doAssign(newRouter(t1, desk, "agent", []string{"agent"}), unaccepted.ID, exec)
	require.Equal(t, http.StatusConflict, status, srStr(resp))
	cur, err := client.ServiceRequest.Get(ctx, unaccepted.ID)
	require.NoError(t, err)
	assert.Zero(t, cur.ProcessorID)

	// 8. 跨租户请求：404 且零写入。
	foreignSR := mkSR(t2, SRStatusProvisioning, foreignExec)
	status, resp = doAssign(newRouter(t1, desk, "agent", []string{"agent"}), foreignSR.ID, exec)
	require.Equal(t, http.StatusNotFound, status, srStr(resp))
	assertProcessor(foreignSR.ID, foreignExec, 1)

	// 9. 真实并发：两名授权人员以同一版本并发分派，只有一个 CAS 赢家。
	race := mkSR(t1, SRStatusProvisioning, desk)
	var wg sync.WaitGroup
	results := make([]int, 2)
	for i, target := range []int{exec, exec2} {
		wg.Add(1)
		go func(idx, to int) {
			defer wg.Done()
			st, _ := doAssign(newRouter(t1, desk, "agent", []string{"agent"}), race.ID, to)
			results[idx] = st
		}(i, target)
	}
	wg.Wait()
	// 两个并发调用必须恰好一个成功；另一个按读/写交错时序可能是 409（同版本 CAS 冲突）
	// 或 403（读到已转派后的新归属，被归属守卫拒绝）——两者都保证唯一责任人、零双写。
	successes := 0
	for _, code := range results {
		switch code {
		case http.StatusOK:
			successes++
		case http.StatusConflict, http.StatusForbidden:
		default:
			t.Fatalf("并发分派出现未预期状态: %v", results)
		}
	}
	assert.Equal(t, 1, successes, "并发分派应恰好 1 个赢家，实际 %v", results)
	cur, err = client.ServiceRequest.Get(ctx, race.ID)
	require.NoError(t, err)
	assert.Contains(t, []int{exec, exec2}, cur.ProcessorID)
	assert.Equal(t, 2, cur.Version)

	// 10. 管理角色接管：管理员/超级管理员可按已确认语义管理已分派单据，
	// 将履约责任改派给其他合格执行人；普通服务台仍受步骤 4 的归属边界约束。
	admin := seedUser(t1, "admin", "admin", true)
	managed := mkSR(t1, SRStatusProvisioning, exec)
	status, resp = doAssign(newRouter(t1, desk, "agent", []string{"agent"}), managed.ID, exec2)
	require.Equal(t, http.StatusForbidden, status, srStr(resp))
	assertProcessor(managed.ID, exec, 1)
	status, resp = doAssign(newRouter(t1, admin, "super_admin", []string{"super_admin"}), managed.ID, exec2)
	require.Equal(t, http.StatusOK, status, srStr(resp))
	assertProcessor(managed.ID, exec2, 2)
}
