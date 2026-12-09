package contract

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent/enttest"
	aidomain "itsm-backend/handlers/ai"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// V3.0 §10 决策绑定的 HTTP 契约测试。
//
// 本文件锁住的是「决策到底有没有落到具体的人身上」，不是「列存不存在」：
// 所有断言都读真实落库行的 decided_by / decided_at，以及读面回显。
//
// 反例（这正是本轮修复前的形态）：PATCH 只 SET accepted 一列，
// handler 根本不取 user_id —— 审计行看起来完成了治理闭环，
// 但「谁批的」在整条链路上无处可查。

// newDecisionBindingRouter 复现 router/ai_routes.go 的注册与 bootstrap 装配。
// withUserID=0 用于构造「认证上下文缺决策者身份」的边界。
func newDecisionBindingRouter(t *testing.T, db *sql.DB, tenantID, userID int) *gin.Engine {
	t.Helper()

	telemetry := service.NewAITelemetryService(db)
	svc := aidomain.NewService(nil, zap.NewNop().Sugar(), nil, nil, nil, nil, nil, nil, nil, telemetry)

	// V4.0 r27：GET /ai/audit-logs 读面按 ai:write 分段。这些用例测的是决策绑定
	// 落库与回显（不是读面收口），router 必须复现「admin 管理视图」这一真实前提：
	// 注入带 ai:write 的 RBAC 真源，否则 handler 会因无 entClient 而 fail-closed
	// 降级到「只看本人」，而本夹具的 userID 是决策者（!= seed 行作者 1），读面自然
	// 为空——那测的就不是决策绑定了。补真源不改变任何断言，只是让夹具语义自洽。
	entClient := enttest.Open(t, "sqlite3", "file:"+t.Name()+"_db_rbac?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = entClient.Close() })
	ctx := context.Background()
	role, rerr := entClient.Role.Create().SetCode("admin").SetName("admin").
		SetTenantID(tenantID).SetIsActive(true).Save(ctx)
	require.NoError(t, rerr)
	perm, perr := entClient.Permission.Create().SetCode("ai:write").SetName("ai:write").
		SetResource("ai").SetAction("write").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, perr)
	_, perr = entClient.RolePermission.Create().SetRoleID(role.ID).SetPermissionID(perm.ID).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, perr)
	middleware.InvalidateAllPermissionCaches()
	svc.SetEntClient(entClient)
	h := aidomain.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		if userID > 0 {
			c.Set("user_id", userID)
		}
		// GetContextRoles 读 c.GetString("role")；admin 角色持 ai:write → 管理视图全量。
		c.Set("role", "admin")
		c.Next()
	})
	r.GET("/api/v1/ai/audit-logs", h.GetAuditLogs)
	r.PATCH("/api/v1/ai/audit-logs/:id", h.UpdateAuditAccepted)
	return r
}

// patchAuditDecision 发一次真实的 PATCH 请求并返回响应记录。
func patchAuditDecision(t *testing.T, r *gin.Engine, id int, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/ai/audit-logs/%d", id), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// readDecisionBinding 直接读库里的决策绑定列（绕过读面，验证落库事实）。
func readDecisionBinding(t *testing.T, db *sql.DB, id int) (accepted sql.NullBool, decidedBy sql.NullInt64, decidedAt sql.NullTime) {
	t.Helper()
	require.NoError(t, db.QueryRow(
		"SELECT accepted, decided_by, decided_at FROM ai_feedbacks WHERE id = ?", id,
	).Scan(&accepted, &decidedBy, &decidedAt))
	return accepted, decidedBy, decidedAt
}

// TestAIDecisionBinding_PersistsWhoDecidedAndWhen 是本轮主断言：
// 翻转 accepted 必须同时落 decided_by（决策者身份）与 decided_at（决策时间）。
//
// 修复前：PATCH 只 SET accepted 一列，这两列永远为 NULL ——
// 「谁批的」无据可查。
func TestAIDecisionBinding_PersistsWhoDecidedAndWhen(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "bind", 1)

	const decisionMaker = 4242
	r := newDecisionBindingRouter(t, db, 1, decisionMaker)

	w := patchAuditDecision(t, r, 1, `{"accepted":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	accepted, decidedBy, decidedAt := readDecisionBinding(t, db, 1)
	assert.True(t, accepted.Valid, "accepted 必须已落库")
	assert.True(t, accepted.Bool)
	assert.True(t, decidedBy.Valid, "决策者身份必须落库：accepted 翻了但没人「批」过，审计行是空心的")
	assert.Equal(t, int64(decisionMaker), decidedBy.Int64,
		"决策者必须是发起 PATCH 的认证用户，不能是底账行作者")
	assert.True(t, decidedAt.Valid, "决策时间必须落库")
	assert.WithinDuration(t, time.Now().UTC(), decidedAt.Time, 2*time.Minute)
}

// TestAIDecisionBinding_ResponseEchoesDecisionMaker 校验响应回显决策者，
// 前端据此能把「谁批的」显示给操作者看。
func TestAIDecisionBinding_ResponseEchoesDecisionMaker(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "echo", 1)

	const decisionMaker = 77
	r := newDecisionBindingRouter(t, db, 1, decisionMaker)

	w := patchAuditDecision(t, r, 1, `{"accepted":false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var envelope map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Equal(t, float64(0), envelope["code"], w.Body.String())
	data, ok := envelope["data"].(map[string]interface{})
	require.True(t, ok, "data 必须是对象，实际 %v", envelope)
	assert.Equal(t, float64(1), data["id"])
	assert.Equal(t, false, data["accepted"])
	assert.Equal(t, float64(decisionMaker), data["decidedBy"],
		"响应必须回显决策者，否则前端无从展示「谁批的」")
}

// TestAIDecisionBinding_MissingIdentityIsRejectedAndWritesNothing 校验：
// 认证上下文缺决策者身份时直接拒绝，且**零写入**。
//
// 这条是 fail-closed 的关键：宁可这次决策失败，也不能落一条
// 「不知道谁批的」审计行——那比没有这行更糟，它看起来闭环而证据链是断的。
func TestAIDecisionBinding_MissingIdentityIsRejectedAndWritesNothing(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "noident", 1)

	r := newDecisionBindingRouter(t, db, 1, 0)

	w := patchAuditDecision(t, r, 1, `{"accepted":true}`)
	require.NotEqual(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	accepted, decidedBy, decidedAt := readDecisionBinding(t, db, 1)
	assert.False(t, accepted.Valid, "缺决策者身份时 accepted 也不得被写入")
	assert.False(t, decidedBy.Valid)
	assert.False(t, decidedAt.Valid)
}

// TestAIDecisionBinding_ListReadFaceEchoesBinding 校验读面回显：
// GET /audit-logs 的每一项都必须带上 decidedBy/decidedAt，
// 否则「决策绑定」只存在于写库那一刻，审计界面仍然看不到。
func TestAIDecisionBinding_ListReadFaceEchoesBinding(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "list", 2)

	const decisionMaker = 31337
	r := newDecisionBindingRouter(t, db, 1, decisionMaker)

	// 先只决策第 1 行，第 2 行保持未决——读面必须能区分两种状态。
	require.Equal(t, http.StatusOK, patchAuditDecision(t, r, 1, `{"accepted":true}`).Code)

	data := decodeAuditEnvelope(t, doAuditLogs(t, r, "pageSize=100"))
	items := data["items"].([]interface{})
	require.Len(t, items, 2)

	var decided, undecided map[string]interface{}
	for _, raw := range items {
		item := raw.(map[string]interface{})
		switch item["id"] {
		case float64(1):
			decided = item
		case float64(2):
			undecided = item
		}
	}
	require.NotNil(t, decided, "未找到已决策行")
	require.NotNil(t, undecided, "未找到未决策行")

	assert.Equal(t, float64(decisionMaker), decided["decidedBy"], "已决策行必须回显决策者")
	assert.NotEmpty(t, decided["decidedAt"], "已决策行必须回显决策时间")

	// 未决策行不得出现这两个键：omitempty 语义——「没有决策者」与
	// 「决策者是 0」是两种不同的语义，前者必须缺失而不是填 0。
	assert.NotContains(t, undecided, "decidedBy", "未决策行不得回显决策者")
	assert.NotContains(t, undecided, "decidedAt", "未决策行不得回显决策时间")
	assert.Nil(t, undecided["accepted"], "未决策行 accepted 必须为 null")
}

// TestAIDecisionBinding_RejectDecisionAlsoBinds 校验拒绝票同样绑定决策者：
// 「拒绝」也是一次需要留痕的人工决策，只绑成功票等于放过一半。
func TestAIDecisionBinding_RejectDecisionAlsoBinds(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "reject", 1)

	const decisionMaker = 900
	r := newDecisionBindingRouter(t, db, 1, decisionMaker)

	require.Equal(t, http.StatusOK, patchAuditDecision(t, r, 1, `{"accepted":false}`).Code)

	accepted, decidedBy, decidedAt := readDecisionBinding(t, db, 1)
	assert.True(t, accepted.Valid)
	assert.False(t, accepted.Bool)
	assert.True(t, decidedBy.Valid, "拒绝票也必须绑定决策者")
	assert.Equal(t, int64(decisionMaker), decidedBy.Int64)
	assert.True(t, decidedAt.Valid)
}

// TestAIDecisionBinding_FlipAgainKeepsLatestDecisionMaker 校验决策翻转时
// 绑定的是**最后一次**决策者：同一行被不同人先后决策时，
// 落库必须反映最后一次，不能是第一次。
func TestAIDecisionBinding_FlipAgainKeepsLatestDecisionMaker(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "flip", 1)

	first := newDecisionBindingRouter(t, db, 1, 111)
	require.Equal(t, http.StatusOK, patchAuditDecision(t, first, 1, `{"accepted":true}`).Code)

	second := newDecisionBindingRouter(t, db, 1, 222)
	require.Equal(t, http.StatusOK, patchAuditDecision(t, second, 1, `{"accepted":false}`).Code)

	accepted, decidedBy, _ := readDecisionBinding(t, db, 1)
	assert.True(t, accepted.Valid)
	assert.False(t, accepted.Bool)
	assert.True(t, decidedBy.Valid)
	assert.Equal(t, int64(222), decidedBy.Int64, "决策者必须是最后一次翻转的人")
}

// TestAIDecisionBinding_CrossTenantDecisionStillRejected 校验租户隔离未被
// 本轮改动削弱：决策绑定是新增字段，不能顺带把跨租户可写打开。
func TestAIDecisionBinding_CrossTenantDecisionStillRejected(t *testing.T) {
	db := newAuditLogsTestDB(t)
	seedAuditFeedbacks(t, db, 1, "own", 1)
	seedAuditFeedbacks(t, db, 2, "other", 1)

	r := newDecisionBindingRouter(t, db, 1, 555)

	// 租户 2 的行 ID 是 2（第 1 租户先插）；租户 1 不得改它。
	w := patchAuditDecision(t, r, 2, `{"accepted":true}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	accepted, decidedBy, _ := readDecisionBinding(t, db, 2)
	assert.False(t, accepted.Valid, "跨租户决策必须零写入")
	assert.False(t, decidedBy.Valid)
}
