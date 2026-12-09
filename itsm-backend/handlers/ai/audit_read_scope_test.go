package ai_test

// AI 审计日志读面收口（2026-12-09，V4.0 r27）。
//
// 被锁缺陷：GET /api/v1/ai/audit-logs 的路由闸是 ai:read，end_user 默认持有
// 该码；AITelemetryService.ListAuditLogs 只按 tenant_id 过滤，DTO 含
// suggestionBody / decidedBy / notes / promptVersion 等敏感字段。于是普通用户
// 能读到整个租户的 AI 提示词与决策记录——与 r18 已修的 tool invocations 是
// 完全同类的「动作安全 ≠ 读面安全」缺陷。
//
// 修复口径（与 PATCH /ai/audit-logs/:id 决策端点同源 = ai:write）：
//   - 持 ai:write（管理员/知识管理员）→ 全租户，原行为不变；
//   - 不持 → 只返回本人 user_id 的审计行；
//   - entClient 为 nil（RBAC 真源不可读）→ fail-closed 收窄到 own；
//   - 缺 user_id → 401，不得静默按租户全量。
//
// 测试走真实 raw SQL（ai_feedbacks）+ 真实 ent RBAC（role_permissions），
// 不用内存 mock 判定权限：mock 返回 true 不能证明生产 RBAC 也放行。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

const auditOtherSecret = "INTERNAL_SECRET_10.0.0.7"

type auditScopeFixture struct {
	srv       *gin.Engine
	tenantID  int
	plainID   int // 只持 ai:read（模拟 end_user）
	auditorID int // 持 ai:read + ai:write（管理员）
}

func newAuditScopeFixture(t *testing.T) auditScopeFixture {
	t.Helper()

	// 审计底账走真实 raw SQL 表（与生产 AITelemetryService 同构）。
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS ai_feedbacks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			tenant_id INT NOT NULL,
			user_id INT NOT NULL,
			request_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			query TEXT,
			item_type TEXT,
			item_id INT,
			useful BOOLEAN NOT NULL,
			score INT,
			notes TEXT,
			accepted BOOLEAN,
			decided_by INT,
			decided_at TIMESTAMP,
			suggestion_body TEXT,
			suggestion_fingerprint VARCHAR(64)
		);`)
	require.NoError(t, err)

	const plainID, auditorID = 42, 99
	// 两条审计行：plain 本人一条（无害），auditor 一条（含他人敏感正文）。
	for _, row := range []struct {
		userID int
		reqID  string
		body   string
		notes  string
	}{
		{plainID, "req-plain", `{"category":"network"}`, `{"promptVersion":"v1","model":"m"}`},
		{auditorID, "req-auditor", auditOtherSecret, `{"promptVersion":"v1","model":"m"}`},
	} {
		_, ierr := db.Exec(`INSERT INTO ai_feedbacks
			(tenant_id, user_id, request_id, kind, query, item_type, useful, score, notes, suggestion_body)
			VALUES (1, ?, ?, 'triage', 'q', 'ai_audit', 1, 82, ?, ?)`,
			row.userID, row.reqID, row.notes, row.body)
		require.NoError(t, ierr)
	}

	// 权限判定走真实 ent RBAC 真源（与生产 AuthorizeResource 同源）。
	client := enttest.Open(t, "sqlite3", "file:"+t.Name()+"_rbac?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	tenant, err := client.Tenant.Create().SetName("审计读面租户").SetCode("audit-scope").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	roles := map[string][]string{
		"audit_auditor": {"ai:read", "ai:write"},
		"audit_plain":   {"ai:read"},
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

	telemetry := service.NewAITelemetryService(db)
	svc := ai.NewService(nil, zap.NewNop().Sugar(), nil, nil, nil, nil, nil, nil, nil, telemetry)
	svc.SetEntClient(client)
	h := ai.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	withCtx := func(userID int, role string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
			c.Set("tenant_id", tenant.ID)
			c.Set("user_id", userID)
			c.Set("role", role)
			c.Next()
		}
	}
	r.GET("/auditor", withCtx(auditorID, "audit_auditor"), h.GetAuditLogs)
	r.GET("/plain", withCtx(plainID, "audit_plain"), h.GetAuditLogs)
	r.GET("/nouser", func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("tenant_id", tenant.ID)
		c.Set("role", "audit_plain")
		c.Next()
	}, h.GetAuditLogs)

	return auditScopeFixture{srv: r, tenantID: tenant.ID, plainID: plainID, auditorID: auditorID}
}

func (f auditScopeFixture) list(t *testing.T, path string) (code int, items []any, raw string) {
	t.Helper()
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	raw = w.Body.String()
	code = w.Code
	if code != http.StatusOK {
		return
	}
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, ok := body["data"].(map[string]any)
	require.True(t, ok, "响应缺少 data：%s", raw)
	// 信封必须是平台标准五键，不得因读面收口擅自加键（破坏统一契约）。
	require.ElementsMatch(t, []string{"items", "total", "page", "pageSize", "totalPages"}, mapKeys(data))
	items, _ = data["items"].([]any)
	return
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// TestAuditLogsAuditorSeesTenantScope 锁既有行为不被收口误伤：
// 持 ai:write 的管理员必须继续看到租户内全部审计记录（含他人那条）。
func TestAuditLogsAuditorSeesTenantScope(t *testing.T) {
	f := newAuditScopeFixture(t)
	code, items, raw := f.list(t, "/auditor")
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 2, "管理员必须看到两条审计（本人与他人各一），收口误伤了管理视图：%s", raw)
	require.Contains(t, raw, auditOtherSecret, "管理员应看到完整审计正文")
}

// TestAuditLogsPlainUserSeesOwnScope 是本轮核心断言：
// 只持 ai:read 的普通用户只能看到本人审计行，他人敏感正文不得以任何形式泄漏。
func TestAuditLogsPlainUserSeesOwnScope(t *testing.T) {
	f := newAuditScopeFixture(t)
	code, items, raw := f.list(t, "/plain")
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 1, "普通用户看得到他人审计记录：读面未收口：%s", raw)

	m := items[0].(map[string]any)
	uid, _ := m["userId"].(float64)
	require.Equal(t, f.plainID, int(uid), "返回的不是本人审计行")
	require.NotContains(t, raw, auditOtherSecret, "他人审计正文泄漏进普通用户读面")
}

// TestAuditLogsFailsClosedWithoutEntClient 锁判定不可读时的方向：
// entClient 为 nil（RBAC 真源不可用）必须收窄到 own，绝不退化成租户全量。
func TestAuditLogsFailsClosedWithoutEntClient(t *testing.T) {
	db, err := sql.Open("sqlite3", "file:"+t.Name()+"?mode=memory&cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE ai_feedbacks (
		id INTEGER PRIMARY KEY AUTOINCREMENT, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		tenant_id INT NOT NULL, user_id INT NOT NULL, request_id TEXT NOT NULL, kind TEXT NOT NULL,
		query TEXT, item_type TEXT, item_id INT, useful BOOLEAN NOT NULL, score INT, notes TEXT,
		accepted BOOLEAN, decided_by INT, decided_at TIMESTAMP, suggestion_body TEXT, suggestion_fingerprint VARCHAR(64));`)
	require.NoError(t, err)
	for _, row := range []struct {
		uid  int
		body string
	}{
		{42, `{"category":"network"}`}, // 本人：无害正文
		{99, auditOtherSecret},         // 他人：敏感正文，fail-closed 下绝不可见
	} {
		_, ierr := db.Exec(`INSERT INTO ai_feedbacks (tenant_id, user_id, request_id, kind, item_type, useful, score, suggestion_body)
			VALUES (1, ?, ?, 'triage', 'ai_audit', 1, 82, ?)`, row.uid, fmt.Sprintf("req-%d", row.uid), row.body)
		require.NoError(t, ierr)
	}
	telemetry := service.NewAITelemetryService(db)
	// 关键：不调用 SetEntClient —— 判定必然不可读。
	svc := ai.NewService(nil, zap.NewNop().Sugar(), nil, nil, nil, nil, nil, nil, nil, telemetry)
	h := ai.NewHandler(svc)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: 1})
		c.Set("tenant_id", 1)
		c.Set("user_id", 42)
		c.Set("role", "audit_plain")
		h.GetAuditLogs(c)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	data, _ := body["data"].(map[string]any)
	items, _ := data["items"].([]any)
	require.Len(t, items, 1, "判定不可读时返回了他人审计：fail-closed 方向错了")
	require.NotContains(t, w.Body.String(), auditOtherSecret, "判定不可读时他人正文仍泄漏")
}

// TestAuditLogsRequiresUserID 锁身份缺失时的 fail-closed：
// 缺 user_id 必须 401 且零数据，不得静默按租户全量返回。
func TestAuditLogsRequiresUserID(t *testing.T) {
	f := newAuditScopeFixture(t)
	code, _, raw := f.list(t, "/nouser")
	require.Equal(t, http.StatusUnauthorized, code, "缺 user_id 必须 401：%s", raw)
	require.NotContains(t, raw, auditOtherSecret, "缺身份时仍泄漏了审计正文")
}
