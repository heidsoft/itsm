package ai_test

// AI 工具审批队列的读面收口（2026-12-08，对应多租户实测 #10）。
//
// 被锁的缺陷：`GET /api/v1/agent/tools/invocations` 的路由闸是 ai:read，
// 而 end_user 持有该码。原实现只按 tenant_id 查库，于是**未见习的普通用户
// 能读到整个租户的待批调用**——工具名、风险等级、以及服务端解包后的真实
// 调用参数。参数里可能带着凭据、内网地址、他人单据内容。
//
// 关键区分（这是本测试的存在理由）：
//   - 「能看见」与「能审批」是两个层次的权限，不能共用一个码；
//   - 审批动作早已受 ai:approve 门控（既有多租户实测确认动作被正确拒绝），
//     所以「动作安全」不等于「读面安全」——数据已经被看走了。
//
// 本测试用**真实 ent + 真实 RBAC 真源**（AuthorizeResource 读 role_permissions），
// 不用内存 mock 判定权限：mock 能返回 true 但生产 RBAC 未必，那样测出来的
// 「收口生效」是假的。
//
// 三条断言：
//  1. 持 ai:approve 的角色：scope=tenant，能看到他人发起的调用（原行为不变）；
//  2. 不持 ai:approve 的角色：scope=own，**只看得到自己发起的**，他人那条不可见；
//  3. 无 entClient（判定不可读）：fail-closed 收窄到 own，不得退化成租户全量。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/ai"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	_ "github.com/mattn/go-sqlite3"
)

// visibilityFixture 是一次读面收口测试的装配结果。
type visibilityFixture struct {
	srv      *gin.Engine
	repo     *ai.EntRepository
	tenantID int
	approver int // 持 ai:approve
	plain    int // 只持 ai:read（模拟 end_user）
}

func newVisibilityFixture(t *testing.T) visibilityFixture {
	t.Helper()

	client := enttest.Open(t, "sqlite3", "file:ai_tool_visibility?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("读面收口租户").SetCode("vis-guard").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	approver, err := client.User.Create().SetUsername("approver").SetName("审批人").
		SetEmail("approver@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("plain").SetName("普通用户").
		SetEmail("plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	// 两个角色都建真实角色行 + 真实权限码行：授权判定走 AuthorizeResource
	// 的 DB 路径，与生产同源。DBOnly 语义下「角色行存在即以此为准」，
	// 所以这里必须显式授予 ai:read；ai:approve 只给审批人。
	roles := map[string][]string{
		"vis_approver": {"ai:read", "ai:approve"},
		"vis_plain":    {"ai:read"},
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
	// 权限缓存是按 (role,tenant) 键的进程级缓存，建好行后必须失效一次。
	middleware.InvalidateAllPermissionCaches()

	repo := ai.NewEntRepository(client)

	// 两条待批调用：一条 plain 发起（本人），一条 approver 发起（他人）。
	for _, tc := range []struct {
		name   string
		userID int
		args   string
	}{
		{"plain 发起：工时填报", plain.ID, `{"ticket_id":1}`},
		{"approver 发起：含内网地址的写操作", approver.ID, `{"endpoint":"http://10.0.0.7:8080"}`},
	} {
		_, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
			TenantID:      tenant.ID,
			ToolName:      "write_note",
			Arguments:     tc.args,
			Status:        "pending",
			NeedsApproval: true,
			ApprovalState: "pending",
			UserID:        tc.userID,
			RunID:         "vis-" + tc.name,
		})
		require.NoError(t, cerr, "建夹具失败：%s", tc.name)
	}

	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	withCtx := func(userID int, role string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set("tenant_id", tenant.ID)
			c.Set("user_id", userID)
			c.Set("role", role)
			c.Next()
		}
	}
	r.GET("/approver", withCtx(approver.ID, "vis_approver"), h.ListToolInvocations)
	r.GET("/plain", withCtx(plain.ID, "vis_plain"), h.ListToolInvocations)

	return visibilityFixture{srv: r, repo: repo, tenantID: tenant.ID, approver: approver.ID, plain: plain.ID}
}

// splitPermCode 把 "ai:read" 拆成 resource/action。拆不开直接失败，
// 避免拼错的码把测试变成「授权恒假」的假绿。
func splitPermCode(t *testing.T, code string) (string, string) {
	t.Helper()
	for i := 0; i < len(code); i++ {
		if code[i] == ':' {
			require.NotEmpty(t, code[:i], "权限码 resource 为空：%s", code)
			require.NotEmpty(t, code[i+1:], "权限码 action 为空：%s", code)
			return code[:i], code[i+1:]
		}
	}
	t.Fatalf("权限码没有分隔符，无法拆分：%s", code)
	return "", ""
}

func (f visibilityFixture) list(t *testing.T, path string) (items []any, scope string) {
	t.Helper()
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, w.Code, "响应非 200：%s", w.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, ok := body["data"].(map[string]any)
	require.True(t, ok, "响应缺少 data：%s", w.Body.String())

	raw, ok := data["items"].([]any)
	require.True(t, ok, "响应缺少 items：%s", w.Body.String())
	s, _ := data["scope"].(string)
	return raw, s
}

// TestToolInvocationListApproverSeesTenantScope 锁原行为不被收口误伤：
// 有 ai:approve 的审批人必须继续看到租户内全部待批调用。
func TestToolInvocationListApproverSeesTenantScope(t *testing.T) {
	f := newVisibilityFixture(t)
	items, scope := f.list(t, "/approver")

	require.Equal(t, "tenant", scope, "审批人视角应标注 scope=tenant")
	require.Len(t, items, 2, "审批人必须看到两条待批（本人与他人各一）")

	// 他人发起那条（含内网地址）必须在审批人视图里，否则审批链断裂。
	var sawOther bool
	for _, it := range items {
		m := it.(map[string]any)
		if uid, _ := m["userId"].(float64); int(uid) == f.approver {
			sawOther = true
		}
	}
	require.True(t, sawOther, "审批人看不到他人发起的调用，审批链断裂")
}

// TestToolInvocationListPlainUserSeesOwnScope 是本轮修复的核心断言：
// 无 ai:approve 的普通用户只能看到本人发起的调用，他人那条（含参数）不可见。
func TestToolInvocationListPlainUserSeesOwnScope(t *testing.T) {
	f := newVisibilityFixture(t)
	items, scope := f.list(t, "/plain")

	require.Equal(t, "own", scope, "无 ai:approve 必须标注 scope=own")
	require.Len(t, items, 1, "普通用户看得到他人待批调用：读面未收口")

	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, f.plain, int(uid), "返回的不是本人发起的调用")

	// 反向断言：他人那条的内部地址绝不能出现在响应里——不只是「没有那一行」，
	// 而是「那一行的内容没有以任何形式泄漏」。
	args, _ := m["arguments"].(string)
	require.NotContains(t, args, "10.0.0.7", "他人调用的内网地址泄漏进了普通用户读面")
}

// TestToolInvocationListFailsClosedWithoutEntClient 锁判定不可读时的方向：
// entClient 为 nil（RBAC 真源不可用）必须收窄到 own，而不是退化成租户全量。
//
// 这条针对的是一类经典错法：把 `entClient != nil && 有权限` 写成
// `entClient != nil || 有权限`，或干脆在 nil 时跳过判定直接查全租户。
// 权限系统读不出来时，「看得更多」永远是错的那一侧。
//
// 装配方式：同一个真实 repository（库里有两条待批），只把 service 的
// entClient 摘掉——判定必然不可读，此时普通用户仍应只看到自己那条。
func TestToolInvocationListFailsClosedWithoutEntClient(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ai_tool_visibility_nil?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("判定不可读租户").SetCode("vis-nil").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("nil-plain").SetName("普通用户").
		SetEmail("nil-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	other, err := client.User.Create().SetUsername("nil-other").SetName("他人").
		SetEmail("nil-other@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	repo := ai.NewEntRepository(client)
	for _, uid := range []int{plain.ID, other.ID} {
		_, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
			TenantID: tenant.ID, ToolName: "write_note", Arguments: `{"n":1}`,
			Status: "pending", NeedsApproval: true, ApprovalState: "pending", UserID: uid,
		})
		require.NoError(t, cerr)
	}

	// 关键：不调用 SetEntClient —— entClient 保持 nil。
	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", plain.ID)
		c.Set("role", "vis_plain")
		h.ListToolInvocations(c)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	require.Equal(t, http.StatusOK, w.Code, "响应非 200：%s", w.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, _ := body["data"].(map[string]any)
	items, _ := data["items"].([]any)

	require.Equal(t, "own", data["scope"], "判定不可读时必须降级到 own")
	require.Len(t, items, 1, "判定不可读时返回了他人调用：fail-closed 方向错了")
	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, plain.ID, int(uid))
}

// TestListToolInvocationsRepositoryRejectsInvalidFilter 锁 repository 层的
// fail-closed 参数校验：收窄但没给 ownerUserID 必须报错，不得静默不过滤。
func TestListToolInvocationsRepositoryRejectsInvalidFilter(t *testing.T) {
	f := newVisibilityFixture(t)
	ctx := context.Background()

	// 收窄但 ownerUserID=0：这是「上下文缺失」，绝不能翻成「看全租户」。
	_, err := f.repo.ListToolInvocations(ctx, ai.ToolInvocationListFilter{
		TenantID:      f.tenantID,
		State:         "pending",
		FilterByOwner: true,
		OwnerUserID:   0,
	})
	require.Error(t, err, "按发起人收窄但未给用户 ID 时必须报错")

	// 租户缺失：同样是 fail-closed。
	_, err = f.repo.ListToolInvocations(ctx, ai.ToolInvocationListFilter{
		TenantID: 0,
		State:    "pending",
	})
	require.Error(t, err, "租户缺失时必须报错")
}
