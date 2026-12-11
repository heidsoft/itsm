package ai_test

// 控制面聚合读面 recentDenial 的行级归属收口（V4.0 r50）。
//
// 被锁的缺陷（与 r18/r27/r36/r38/r39/r40 同族，但这是 AI 域最后一条
// 未分段的主读面）：
//
//	GET /api/v1/agent/control-plane
//
// 该端点的路由闸只有 ai:read（end_user 持有），而 control_plane.go 的
// recentDenials 只按 tenant_id 过滤，把整个租户最近 10 条「被拒调用」的
// 工具名 / 拒绝理由 / 角色快照 / 策略版本 / 发起者 userId 全部投影出来。
// 于是普通用户只要能打开控制面页面，就能读到他人被拒调用的工具名与理由
// ——这些理由常含内网地址、他人单据内容等敏感信息。
//
// 分段口径必须与 AI 域其余读面（列表 / 详情 / 轮次 / 分析历史）完全一致，
// 复用同一个 invocationReadScope 判定，避免写出第四份会漂移的判定：
//   - 持 ai:approve（主角色或附加角色）→ 租户全量（审批/审计链不破）；
//   - 不持       → 仅本人发起的拒绝记录；
//   - RBAC 真源不可读（entClient=nil）→ fail-closed 收窄到本人；
//   - 缺 user_id → 401，不得静默按租户全量返回。
//
// 本测试用真实 ent + 真实 RBAC 真源（AuthorizeResource 读 role_permissions），
// 走真实 HTTP handler，不用内存 mock 判定权限——mock 能返回 true 但生产
// RBAC 未必，那样测出来的「收口生效」是假的。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/ai"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	_ "github.com/mattn/go-sqlite3"
)

// cpScopeFixture 装配真实 ent + 真实 RBAC + 真实 HTTP handler。
type cpScopeFixture struct {
	srv         *gin.Engine
	tenantID    int
	approver    int // 持 ai:approve
	plain       int // 只持 ai:read
	otherTenant int
	// canary 常量：普通用户不该在响应里看到他人发起的这些标记。
	approverCanary    string
	plainCanary       string
	otherTenantCanary string
}

func newCPScopeFixture(t *testing.T) cpScopeFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:cp_readscope?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("控制面读面收口").SetCode("cp-guard").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	otherTenant, err := client.Tenant.Create().
		SetName("他人租户").SetCode("cp-other").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	approver, err := client.User.Create().SetUsername("cp-approver").SetName("审批人").
		SetEmail("cp-approver@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("cp-plain").SetName("普通用户").
		SetEmail("cp-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	// 真实角色 + 真实权限码 + 关联：ai:approve 只给审批人。
	roles := map[string][]string{
		"cp_approver": {"ai:read", "ai:approve"},
		"cp_plain":    {"ai:read"},
	}
	for code, permCodes := range roles {
		role, rerr := client.Role.Create().SetCode(code).SetName(code).
			SetTenantID(tenant.ID).SetIsActive(true).Save(ctx)
		require.NoError(t, rerr)
		for _, pc := range permCodes {
			res, act := splitPermCode(t, pc)
			perm, perr := client.Permission.Create().SetCode(pc).SetName(pc).
				SetResource(res).SetAction(act).SetTenantID(tenant.ID).Save(ctx)
			require.NoError(t, perr)
			_, perr = client.RolePermission.Create().
				SetRoleID(role.ID).SetPermissionID(perm.ID).SetTenantID(tenant.ID).Save(ctx)
			require.NoError(t, perr)
		}
	}
	middleware.InvalidateAllPermissionCaches()

	approverCanary := "APPROVER-CANARY-internal-10.0.0.7"
	plainCanary := "PLAIN-CANARY-own-reason"
	otherTenantCanary := "OTHER-TENANT-CANARY"

	// 三条真实拒绝记录（非预演）：审批人发起、普通用户发起、他人租户发起。
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	seed := func(tid, uid int, reason string, offset time.Duration) {
		_, cerr := client.ToolInvocation.Create().
			SetTenantID(tid).SetUserID(uid).
			SetToolName("delete_ticket").SetArguments(`{}`).
			SetStatus("denied").SetPermissionCheck("denied").
			SetPermissionReason(reason).SetDryRun(false).
			SetCreatedAt(base.Add(offset)).Save(ctx)
		require.NoError(t, cerr)
	}
	seed(tenant.ID, approver.ID, approverCanary, 3*time.Second)
	seed(tenant.ID, plain.ID, plainCanary, 2*time.Second)
	seed(otherTenant.ID, approver.ID, otherTenantCanary, 1*time.Second)

	repo := ai.NewEntRepository(client)
	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	withCtx := func(userID int, role string, extra ...string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set("tenant_id", tenant.ID)
			c.Set("user_id", userID)
			c.Set("role", role)
			if len(extra) > 0 {
				c.Set("roles", extra)
			}
			c.Next()
		}
	}
	r.GET("/approver/cp", withCtx(approver.ID, "cp_approver"), h.ControlPlaneOverview)
	r.GET("/plain/cp", withCtx(plain.ID, "cp_plain"), h.ControlPlaneOverview)
	// 附加角色授予 ai:approve：应与主角色同一口径。
	r.GET("/extra/cp", withCtx(plain.ID, "cp_plain", "cp_approver"), h.ControlPlaneOverview)
	// 缺 user_id：不得静默按租户全量。
	r.GET("/noid/cp", func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("role", "cp_plain")
		c.Next()
	}, h.ControlPlaneOverview)

	return cpScopeFixture{
		srv: r, tenantID: tenant.ID, approver: approver.ID, plain: plain.ID,
		otherTenant:    otherTenant.ID,
		approverCanary: approverCanary, plainCanary: plainCanary,
		otherTenantCanary: otherTenantCanary,
	}
}

func (f cpScopeFixture) denialReasons(t *testing.T, path string) string {
	t.Helper()
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, w.Code, "读面应成功: %s", w.Body.String())
	var body struct {
		Code int `json:"code"`
		Data struct {
			RecentDenial []struct {
				Reason string `json:"reason"`
			} `json:"recentDenial"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), "响应非合法 JSON: %s", w.Body.String())
	require.Zero(t, body.Code, "业务码应为成功: %s", w.Body.String())
	var reasons []string
	for _, d := range body.Data.RecentDenial {
		reasons = append(reasons, d.Reason)
	}
	return strings.Join(reasons, " | ")
}

// ① 核心越权断言：只持 ai:read 的普通用户，recentDenial 不得含他人发起的
// 拒绝理由（工具名/理由/角色快照同属一条记录的投影，理由带 canary 足以证明）。
// 修复前：recentDenials 只按 tenant 过滤 → 含 approverCanary → 本用例红。
func TestControlPlane_RecentDenialPlainUserSeesOnlyOwn(t *testing.T) {
	f := newCPScopeFixture(t)
	got := f.denialReasons(t, "/plain/cp")

	require.NotContains(t, got, f.approverCanary,
		"普通用户不得读到他人发起的拒绝理由（含内网地址等敏感信息）")
	require.Contains(t, got, f.plainCanary,
		"本人发起的拒绝记录仍须可见——收窄不是清空")
}

// ② 反向保护：持 ai:approve 的审批人必须仍看得到租户全量（审批/审计链不破）。
// 修复前后都应绿；若实现过度收窄（连审批人也按 user_id 过滤）此例即红。
func TestControlPlane_RecentDenialApproverSeesFullTenant(t *testing.T) {
	f := newCPScopeFixture(t)
	got := f.denialReasons(t, "/approver/cp")

	require.Contains(t, got, f.approverCanary, "审批人应看到自己发起的")
	require.Contains(t, got, f.plainCanary, "审批人应看到他人发起的（全量视角）")
}

// ③ 附加角色授予 ai:approve 与主角色同口径（多角色判定，不是单角色主角色）。
// 与 r36/r40 同源：只读主角色会让「附加角色授予的 ai:approve」失效。
func TestControlPlane_RecentDenialExtraRoleApproverSeesFullTenant(t *testing.T) {
	f := newCPScopeFixture(t)
	got := f.denialReasons(t, "/extra/cp")

	require.Contains(t, got, f.plainCanary,
		"附加角色授予 ai:approve 后应看到全量，不能只看主角色")
}

// ④ 租户隔离：收窄按 user_id 后，跨租户记录仍不得进入（user_id 可能重用）。
func TestControlPlane_RecentDenialTenantStillIsolated(t *testing.T) {
	f := newCPScopeFixture(t)
	got := f.denialReasons(t, "/approver/cp")

	require.NotContains(t, got, f.otherTenantCanary,
		"他人租户的拒绝记录不得进入本租户响应，即使 user_id 相同")
}

// ⑤ 缺 user_id → 401：不得用零值 userID 静默走租户全量（fail-closed）。
// 修复前：handler 不读 user_id，直接按 tenant 全量返回 200 → 本用例红。
func TestControlPlane_RecentDenialMissingUserIDIsUnauthorized(t *testing.T) {
	f := newCPScopeFixture(t)
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/noid/cp", nil))

	require.Equal(t, http.StatusUnauthorized, w.Code,
		"缺 user_id 必须 401，不得静默按租户全量返回: %s", w.Body.String())
}
