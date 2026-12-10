package ai_test

// AI 分析历史读面（GET /api/v1/ai/analysis-results 列表 + :id 详情）的越权收口（V4.0 r40）。
//
// 被锁的缺陷（与 r18/r27/r36/r38/r39 同族：同一域另一条读面漏了）：
//
//	GET /api/v1/ai/analysis-results         （列表）
//	GET /api/v1/ai/analysis-results/:id     （详情）
//
// 这两条端点的路由闸只有 ai:read（end_user 持有），而仓储层
// ListAIAnalysisResults / GetAIAnalysisResult 只按 tenant_id 过滤。
// AIAnalysisResult 表带 user_id（分析发起人）字段，于是普通用户一次列表
// 就能捞走**整个租户**所有人的分析结果：request_prompt（用户原始提问正文，
// 可能含工单内容/内网信息/凭据片段）与 result_json（完整分析结论）。
// 详情端点按 id 精确寻址，知道（或枚举）一个 id 即可读走他人的分析正文。
//
// 关键区分（与 r36 同源判据）：
//   - 「能看见」与「能分析」是两个层次的权限，不能共用一个 ai:read；
//   - 分段口径与 AI 域其余读面（工具调用列表/详情/轮次）一致：
//     持 ai:approve → 租户全量（审批/审计链不破）；
//     不持       → 仅本人发起；
//     entClient 为 nil（RBAC 真源不可读）→ fail-closed 收窄到本人；
//     缺 user_id → 401，不得静默按租户全量。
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

// analysisScopeFixture 是分析历史读面收口测试的装配结果。
type analysisScopeFixture struct {
	srv      *gin.Engine
	repo     *ai.EntRepository
	tenantID int
	approver int // 持 ai:approve
	plain    int // 只持 ai:read（模拟 end_user）
	// 他人发起的分析记录（普通用户不得读到其 prompt/result）
	otherResultID int
	ownResultID   int
}

func newAnalysisScopeFixture(t *testing.T) analysisScopeFixture {
	t.Helper()

	client := enttest.Open(t, "sqlite3", "file:ai_analysis_scope?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("分析读面收口租户").SetCode("an-guard").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	approver, err := client.User.Create().SetUsername("an-approver").SetName("审批人").
		SetEmail("an-approver@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("an-plain").SetName("普通用户").
		SetEmail("an-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	// 真实角色行 + 真实权限码行：判定走 AuthorizeResource 的 DB 路径，与生产同源。
	// ai:approve 只给审批人；普通用户只持 ai:read（模拟 end_user）。
	roles := map[string][]string{
		"an_approver": {"ai:read", "ai:approve"},
		"an_plain":    {"ai:read"},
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

	// 两条分析记录：plain 发起（本人）与 approver 发起（他人，含敏感 canary）。
	const canaryPrompt = "PREMPTION-CANARY 内网 10.0.0.7 的敏感字段值 SENSITIVE-VALUE-X"
	const canaryResult = `{"conclusion":"RESULT-CANARY 生产库敏感字段 CREDENTIAL-VALUE-Y"}`
	own, cerr := repo.SaveAIAnalysisResult(ctx, &ai.AIAnalysisResult{
		TenantID:      tenant.ID,
		UserID:        plain.ID,
		AnalysisType:  "triage",
		RequestPrompt: "我的工单为什么慢",
		ResultJSON:    `{"conclusion":"mine"}`,
	})
	require.NoError(t, cerr, "建夹具失败：本人发起")
	other, cerr := repo.SaveAIAnalysisResult(ctx, &ai.AIAnalysisResult{
		TenantID:      tenant.ID,
		UserID:        approver.ID,
		AnalysisType:  "triage",
		RequestPrompt: canaryPrompt,
		ResultJSON:    canaryResult,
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
	r.GET("/approver/list", withCtx(approver.ID, "an_approver"), h.ListAIAnalysisResults)
	r.GET("/plain/list", withCtx(plain.ID, "an_plain"), h.ListAIAnalysisResults)
	r.GET("/approver/detail/:id", withCtx(approver.ID, "an_approver"), h.GetAIAnalysisResult)
	r.GET("/plain/detail/:id", withCtx(plain.ID, "an_plain"), h.GetAIAnalysisResult)

	return analysisScopeFixture{
		srv: r, repo: repo, tenantID: tenant.ID,
		approver: approver.ID, plain: plain.ID,
		ownResultID: own.ID, otherResultID: other.ID,
	}
}

// getJSON 取一个端点的响应体与原始文本。
func (f analysisScopeFixture) getJSON(t *testing.T, path string) (int, map[string]any, string) {
	t.Helper()
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	raw := w.Body.String()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &body), "响应不是合法 JSON: %s", raw)
	data, _ := body["data"].(map[string]any)
	return w.Code, data, raw
}

// TestAnalysisListPlainUserSeesOnlyOwn 是本轮核心断言之一：
// 无 ai:approve 的普通用户读分析历史列表，只能看到自己发起的那条，
// 他人的 request_prompt / result_json 不得越 DB 边界进进程。
func TestAnalysisListPlainUserSeesOnlyOwn(t *testing.T) {
	f := newAnalysisScopeFixture(t)
	code, data, raw := f.getJSON(t, "/plain/list")

	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, data, "响应缺少 data")
	items, ok := data["items"].([]any)
	require.True(t, ok, "响应缺少 items")
	require.Len(t, items, 1, "列表返回了他人发起的分析记录：未收口")
	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, float64(f.plain), uid, "返回的不是本人发起的分析记录")
	require.NotContains(t, raw, "PREMPTION-CANARY", "他人提问正文泄漏进列表读面")
	require.NotContains(t, raw, "RESULT-CANARY", "他人分析结论泄漏进列表读面")
}

// TestAnalysisDetailPlainUserCannotReadOthers 是本轮核心断言之二：
// 无 ai:approve 的用户按 id 读他人分析详情必须被拒，且不得泄漏正文。
// 用 404 与「不存在」同码，避免通过错误差异暴露「这个 id 是否存在」。
func TestAnalysisDetailPlainUserCannotReadOthers(t *testing.T) {
	f := newAnalysisScopeFixture(t)
	code, data, raw := f.getJSON(t, "/plain/detail/"+strconv.Itoa(f.otherResultID))

	require.NotEqual(t, http.StatusOK, code,
		"普通用户读到了他人分析详情：详情读面未收口")
	require.Nil(t, data, "被拒响应里不得带出数据体")
	require.NotContains(t, raw, "PREMPTION-CANARY", "他人提问正文泄漏进详情读面")
	require.NotContains(t, raw, "RESULT-CANARY", "他人分析结论泄漏进详情读面")
}

// TestAnalysisListApproverSeesAll 锁原行为不被收口误伤：
// 持 ai:approve 的审批人/审计角色必须继续能看到租户全量分析历史。
func TestAnalysisListApproverSeesAll(t *testing.T) {
	f := newAnalysisScopeFixture(t)
	code, data, _ := f.getJSON(t, "/approver/list")

	require.Equal(t, http.StatusOK, code)
	items, ok := data["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 2, "审批人看不到全量分析历史：收口过宽，审计链断裂")
}

// TestAnalysisDetailApproverSeesOthers 锁详情反保护：
// 审批人必须能按 id 读到他人的分析详情。
func TestAnalysisDetailApproverSeesOthers(t *testing.T) {
	f := newAnalysisScopeFixture(t)
	code, data, _ := f.getJSON(t, "/approver/detail/"+strconv.Itoa(f.otherResultID))

	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, data)
	uid, _ := data["userId"].(float64)
	require.Equal(t, float64(f.approver), uid, "审批人读不到他人分析详情")
}

// TestAnalysisDetailPlainUserCanReadOwn 锁反向保护：
// 收窄不得把「查自己的」也一起挡掉——那是可用性回退，不是安全。
func TestAnalysisDetailPlainUserCanReadOwn(t *testing.T) {
	f := newAnalysisScopeFixture(t)
	code, data, _ := f.getJSON(t, "/plain/detail/"+strconv.Itoa(f.ownResultID))

	require.Equal(t, http.StatusOK, code, "普通用户连自己的分析详情都读不到：收口过宽")
	uid, _ := data["userId"].(float64)
	require.Equal(t, float64(f.plain), uid)
}

// TestAnalysisReadScopeFailsClosedWithoutEntClient 锁判定不可读时的方向：
// entClient 为 nil（RBAC 真源不可用）必须收窄到本人，不得退化成租户全量。
func TestAnalysisReadScopeFailsClosedWithoutEntClient(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ai_analysis_scope_nil?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("判定不可读租户").SetCode("an-nil").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	plain, err := client.User.Create().SetUsername("an-nil-plain").SetName("普通用户").
		SetEmail("an-nil-plain@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	other, err := client.User.Create().SetUsername("an-nil-other").SetName("他人").
		SetEmail("an-nil-other@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	repo := ai.NewEntRepository(client)
	_, cerr := repo.SaveAIAnalysisResult(ctx, &ai.AIAnalysisResult{
		TenantID: tenant.ID, UserID: plain.ID, AnalysisType: "triage",
		RequestPrompt: "mine", ResultJSON: `{"x":1}`,
	})
	require.NoError(t, cerr)
	otherRes, cerr := repo.SaveAIAnalysisResult(ctx, &ai.AIAnalysisResult{
		TenantID: tenant.ID, UserID: other.ID, AnalysisType: "triage",
		RequestPrompt: "PREMPTION-CANARY", ResultJSON: "RESULT-CANARY",
	})
	require.NoError(t, cerr)

	// 关键：不调用 SetEntClient —— entClient 保持 nil，判定必然不可读。
	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	inject := func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", plain.ID)
		c.Set("role", "an_plain")
	}
	r.GET("/list", inject, h.ListAIAnalysisResults)
	r.GET("/detail/:id", inject, h.GetAIAnalysisResult)

	// 列表读面：判定不可读时只能看到自己那条。
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/list", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, _ := body["data"].(map[string]any)
	items, _ := data["items"].([]any)
	require.Len(t, items, 1, "判定不可读时返回了他人分析：fail-closed 方向错了")
	require.NotContains(t, w.Body.String(), "PREMPTION-CANARY")

	// 详情读面：判定不可读时读他人记录必须被拒。
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/detail/"+strconv.Itoa(otherRes.ID), nil))
	require.NotEqual(t, http.StatusOK, w2.Code,
		"判定不可读时读到了他人分析详情：fail-closed 方向错了")
	require.NotContains(t, w2.Body.String(), "PREMPTION-CANARY")
}

// TestAnalysisDetailMissingUserIDIsRejected 锁缺 user_id 的方向：
// 上下文缺 user_id 必须 401，不得静默按租户全量放行。
func TestAnalysisDetailMissingUserIDIsRejected(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ai_analysis_scope_nouid?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("缺身份租户").SetCode("an-nouid").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	repo := ai.NewEntRepository(client)
	res, cerr := repo.SaveAIAnalysisResult(ctx, &ai.AIAnalysisResult{
		TenantID: tenant.ID, UserID: 7, AnalysisType: "triage",
		RequestPrompt: "PREMPTION-CANARY", ResultJSON: "RESULT-CANARY",
	})
	require.NoError(t, cerr)

	svc := ai.NewService(repo, zap.NewNop().Sugar(), nil,
		service.NewToolRegistry(nil, nil, nil, nil), nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	// 只设 tenant_id 与 role，故意不设 user_id。
	r.GET("/detail/:id", func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set("role", "an_approver")
		h.GetAIAnalysisResult(c)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/detail/"+strconv.Itoa(res.ID), nil))
	require.NotEqual(t, http.StatusOK, w.Code,
		"缺 user_id 仍读到分析详情：未 fail-closed")
	require.NotContains(t, w.Body.String(), "PREMPTION-CANARY")
}
