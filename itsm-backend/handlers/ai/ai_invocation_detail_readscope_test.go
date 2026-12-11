package ai_test

// AI 工具调用「详情」与「按运行轮次」两个读面的越权收口（V4.0 r36）。
//
// 被锁的缺陷（与 r18 已修的列表读面同族，但 r18 只覆盖了列表一处）：
//
//   - GET /api/v1/agent/tools/:id
//   - GET /api/v1/agent/runs/:runId/invocations
//
// 这两个端点的路由闸只有 ai:read（end_user 持有），而仓储层
// GetToolInvocation / ListToolInvocationsByRun 只按 tenant_id 过滤。
// 于是普通用户只要知道（或枚举）一个 invocation id / run_id，就能读到
// 整个租户内他人的工具调用：工具名、风险等级、**服务端解包后的真实参数**
// （可能带凭据、内网地址、他人单据内容）、执行结果、审批态、策略版本。
//
// 关键区分（与 r18 同源判据）：
//   - 「能看见」与「能审批」是两个层次的权限，不能共用一个码；
//   - r18 已把列表收口成「无 ai:approve 只看本人发起」，但详情与轮次两条
//     读面漏了——列表安全而详情可越权，是最容易被误判为「已收口」的状态。
//
// 分段口径与列表一致（避免三处读面口径分叉）：
//   - 持 ai:approve → 租户全量（审批链不破）；
//   - 不持       → 仅本人发起；
//   - entClient 为 nil（RBAC 真源不可读）→ fail-closed 收窄到本人；
//   - 缺 user_id → 401，不得静默按租户全量。
//
// 本测试用**真实 ent + 真实 RBAC 真源**（AuthorizeResource 读 role_permissions），
// 不用内存 mock 判定权限：mock 能返回 true 但生产 RBAC 未必，那样测出来的
// 「收口生效」是假的。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// detailScopeFixture 是详情/轮次读面收口测试的装配结果。
type detailScopeFixture struct {
	srv      *gin.Engine
	repo     *ai.EntRepository
	tenantID int
	approver int // 持 ai:approve
	plain    int // 只持 ai:read（模拟 end_user）
	// 他人发起的调用 ID（普通用户不得读到其内容）
	otherInvocationID int
	ownInvocationID   int
	runID             string
}

func newDetailScopeFixture(t *testing.T) detailScopeFixture {
	t.Helper()

	client := enttest.Open(t, "sqlite3", "file:ai_detail_scope?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("详情读面收口租户").SetCode("det-guard").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	approver, err := client.User.Create().SetUsername("det-approver").SetName("审批人").
		SetEmail("det-approver@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("det-plain").SetName("普通用户").
		SetEmail("det-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	// 真实角色行 + 真实权限码行：授权判定走 AuthorizeResource 的 DB 路径，
	// 与生产同源。ai:approve 只给审批人。
	roles := map[string][]string{
		"det_approver": {"ai:read", "ai:approve"},
		"det_plain":    {"ai:read"},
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

	repo := ai.NewEntRepository(client)

	// 两条调用：plain 发起（本人）与 approver 发起（他人，含内网地址）。
	// 两条都落在同一个 run_id 下——这样「详情」与「轮次」两条读面
	// 各自都能验证收窄，且轮次读面必须只返回本人那一条。
	const runID = "det-run-shared"
	own, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
		TenantID:      tenant.ID,
		ToolName:      "write_note",
		Arguments:     `{"ticket_id":1}`,
		Status:        "pending",
		NeedsApproval: true,
		ApprovalState: "pending",
		UserID:        plain.ID,
		RunID:         runID,
	})
	require.NoError(t, cerr, "建夹具失败：本人发起")
	other, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
		TenantID:      tenant.ID,
		ToolName:      "write_note",
		Arguments:     `{"endpoint":"http://10.0.0.7:8080"}`,
		Status:        "pending",
		NeedsApproval: true,
		ApprovalState: "pending",
		UserID:        approver.ID,
		RunID:         runID,
	})
	require.NoError(t, cerr, "建夹具失败：他人发起")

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
	r.GET("/approver/detail/:id", withCtx(approver.ID, "det_approver"), h.GetToolInvocation)
	r.GET("/plain/detail/:id", withCtx(plain.ID, "det_plain"), h.GetToolInvocation)
	r.GET("/approver/runs/:runId/invocations", withCtx(approver.ID, "det_approver"), h.ListRunInvocations)
	r.GET("/plain/runs/:runId/invocations", withCtx(plain.ID, "det_plain"), h.ListRunInvocations)

	return detailScopeFixture{
		srv: r, repo: repo, tenantID: tenant.ID,
		approver: approver.ID, plain: plain.ID,
		ownInvocationID: own.ID, otherInvocationID: other.ID,
		runID: runID,
	}
}

// getJSON 取一个端点的响应体与原始文本。
func (f detailScopeFixture) getJSON(t *testing.T, path string) (int, map[string]any, string) {
	t.Helper()
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	raw := w.Body.String()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &body), "响应不是合法 JSON: %s", raw)
	data, _ := body["data"].(map[string]any)
	return w.Code, data, raw
}

// TestToolInvocationDetailApproverSeesOthers 锁原行为不被收口误伤：
// 有 ai:approve 的审批人必须继续能读到他人的调用详情（审批链需要参数）。
func TestToolInvocationDetailApproverSeesOthers(t *testing.T) {
	f := newDetailScopeFixture(t)
	code, data, _ := f.getJSON(t, "/approver/detail/"+strconv.Itoa(f.otherInvocationID))

	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, data, "响应缺少 data")
	uid, _ := data["userId"].(float64)
	require.Equal(t, float64(f.approver), uid, "审批人读不到他人调用详情，审批链断裂")
}

// TestToolInvocationDetailPlainUserCannotReadOthers 是本轮核心断言：
// 无 ai:approve 的普通用户读他人调用详情必须被拒绝，且不得泄漏其参数。
//
// 断言用「状态码」而非「过滤后返回空」：详情端点是按 id 精确寻址，
// 收窄的正确语义是「这条不属于你 → 不可见」，而不是「返回一条空记录」。
// 用 404 与「不存在」同码，避免通过错误差异暴露「这个 id 是否存在」。
func TestToolInvocationDetailPlainUserCannotReadOthers(t *testing.T) {
	f := newDetailScopeFixture(t)
	code, data, raw := f.getJSON(t, "/plain/detail/"+strconv.Itoa(f.otherInvocationID))

	require.NotEqual(t, http.StatusOK, code,
		"普通用户读到了他人调用详情：详情读面未收口")
	// 内容不得以任何形式泄漏（不只是「没有那一行」）。
	require.Nil(t, data, "被拒响应里不得带出数据体")
	require.NotContains(t, raw, "10.0.0.7", "他人调用的内网地址泄漏进了普通用户读面")
}

// TestToolInvocationDetailPlainUserCanReadOwn 锁反向保护：
// 收窄不得把「查自己的」也一起挡掉——那是可用性回退，不是安全。
func TestToolInvocationDetailPlainUserCanReadOwn(t *testing.T) {
	f := newDetailScopeFixture(t)
	code, data, _ := f.getJSON(t, "/plain/detail/"+strconv.Itoa(f.ownInvocationID))

	require.Equal(t, http.StatusOK, code, "普通用户连自己发起的调用都读不到：收口过宽")
	uid, _ := data["userId"].(float64)
	require.Equal(t, float64(f.plain), uid)
}

// TestRunInvocationsPlainUserSeesOnlyOwn 是轮次读面的核心断言：
// 无 ai:approve 的用户展开某轮证据链时，只能看到自己发起的那条。
func TestRunInvocationsPlainUserSeesOnlyOwn(t *testing.T) {
	f := newDetailScopeFixture(t)
	code, data, _ := f.getJSON(t, "/plain/runs/"+f.runID+"/invocations")

	require.Equal(t, http.StatusOK, code)
	items, ok := data["items"].([]any)
	require.True(t, ok, "响应缺少 items")
	require.Len(t, items, 1, "轮次读面返回了他人发起的调用：未收口")

	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, float64(f.plain), uid, "返回的不是本人发起的调用")

	args, _ := m["arguments"].(string)
	require.NotContains(t, args, "10.0.0.7", "他人调用的内网地址泄漏进了轮次读面")
}

// TestRunInvocationsApproverSeesWholeRun 锁反向保护：
// 审批人必须看到整轮证据链（前后因果），否则审批链断裂。
func TestRunInvocationsApproverSeesWholeRun(t *testing.T) {
	f := newDetailScopeFixture(t)
	code, data, _ := f.getJSON(t, "/approver/runs/"+f.runID+"/invocations")

	require.Equal(t, http.StatusOK, code)
	items, ok := data["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 2, "审批人看不到整轮证据链")
}

// TestDetailReadScopeFailsClosedWithoutEntClient 锁判定不可读时的方向：
// entClient 为 nil（RBAC 真源不可用）必须收窄到本人，不得退化成租户全量。
func TestDetailReadScopeFailsClosedWithoutEntClient(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ai_detail_scope_nil?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("判定不可读租户").SetCode("det-nil").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("det-nil-plain").SetName("普通用户").
		SetEmail("det-nil-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	other, err := client.User.Create().SetUsername("det-nil-other").SetName("他人").
		SetEmail("det-nil-other@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	repo := ai.NewEntRepository(client)
	const runID = "det-nil-run"
	_, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
		TenantID: tenant.ID, ToolName: "write_note", Arguments: `{"n":1}`,
		Status: "pending", NeedsApproval: true, ApprovalState: "pending", UserID: plain.ID,
		RunID: runID,
	})
	require.NoError(t, cerr)
	otherInv, cerr := repo.CreateToolInvocation(ctx, &ai.ToolInvocation{
		TenantID: tenant.ID, ToolName: "write_note", Arguments: `{"endpoint":"http://10.0.0.7"}`,
		Status: "pending", NeedsApproval: true, ApprovalState: "pending", UserID: other.ID,
		RunID: runID,
	})
	require.NoError(t, cerr)

	// 关键：不调用 SetEntClient —— entClient 保持 nil，判定必然不可读。
	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/detail/:id", func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", plain.ID)
		c.Set("role", "det_plain")
		h.GetToolInvocation(c)
	})
	r.GET("/runs/:runId/invocations", func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", plain.ID)
		c.Set("role", "det_plain")
		h.ListRunInvocations(c)
	})

	// 轮次读面：判定不可读时只能看到自己那条。
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/runs/"+runID+"/invocations", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, _ := body["data"].(map[string]any)
	items, _ := data["items"].([]any)
	require.Len(t, items, 1, "判定不可读时返回了他人调用：fail-closed 方向错了")
	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, float64(plain.ID), uid)

	// 详情读面：判定不可读时读他人记录必须被拒。
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/detail/"+strconv.Itoa(otherInv.ID), nil))
	require.NotEqual(t, http.StatusOK, w2.Code,
		"判定不可读时读到了他人调用详情：fail-closed 方向错了")
	require.NotContains(t, w2.Body.String(), "10.0.0.7",
		"判定不可读时他人调用参数泄漏")
}
