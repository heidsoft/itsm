package router

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/handlers/on_call"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	_ "github.com/lib/pq"
)

// QA-0303 值班确认回执的 HTTP 端到端守卫（真实 PostgreSQL + 真实路由栈）。
//
// 为什么要在真实路由上再打一遍：handler 层用例直接往 gin.Context 写身份，
// 证明不了「路由闸到底放谁进来」。本域的授权链有三段：
//
//	JWT 中间件 → RBACMiddleware（物化角色）→ RequirePermission(on_call,acknowledge)
//	  → handler 取 actor → 服务层边级隔离（必须是 assignee）
//
// 只测服务层会漏掉「路由闸用错权限码」这一类缺陷——比如把写面挂成
// on_call:write（等于让值班人拿到排班编辑权），或让 on_call:read 的只读岗
// 也能确认回执。
//
// DSN 未设置时跳过；CI 的 pg-integration-guard.yml 接了真实 PG 并统计 SKIP，
// 出现跳过即 job 变红（零静默跳过哨兵）。
const ackRouteTestDBPrefix = "itsm_init_test_on_call_ack"

// ackRouteDSN 返回真实 PG DSN，未设置则跳过。
func ackRouteDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_ON_CALL_ACK_DSN")
	if dsn == "" {
		t.Skip("ITSM_ON_CALL_ACK_DSN not set; skipping real PostgreSQL on-call acknowledgement route test")
	}
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	if !strings.HasPrefix(name, ackRouteTestDBPrefix) {
		t.Fatalf("this regression requires a database named %s...（拒绝连接：守卫会建表写入）", ackRouteTestDBPrefix)
	}
	return dsn
}

// ackRouteApplyMigration 建回执表（与迁移 SQL 等价，幂等）。
func ackRouteApplyMigration(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS on_call_acknowledgements (
		id                BIGSERIAL PRIMARY KEY,
		tenant_id         BIGINT      NOT NULL,
		target_type       VARCHAR(32) NOT NULL,
		target_id         BIGINT      NOT NULL,
		assignee_id       BIGINT      NOT NULL,
		status            VARCHAR(24) NOT NULL DEFAULT 'pending',
		version           INTEGER     NOT NULL DEFAULT 1,
		reason            TEXT,
		decided_at        TIMESTAMPTZ,
		policy_version    VARCHAR(64),
		trace_id          VARCHAR(128),
		escalated_to      BIGINT,
		created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS on_call_ack_tenant_target_unique
		ON on_call_acknowledgements (tenant_id, target_type, target_id)`)
	require.NoError(t, err)
}

// TestOnCallAcknowledgementRoute_EndToEnd 打通「派单 → 值班人确认」整条链路。
func TestOnCallAcknowledgementRoute_EndToEnd(t *testing.T) {
	dsn := ackRouteDSN(t)
	ctx := context.Background()

	// ent 侧：租户 / 用户 / 角色 / 权限（RBAC 真源）。
	enttest.Open(t, "postgres", dsn)
	drv, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = drv.Close() })
	ackRouteApplyMigration(t, drv)
	_, err = drv.Exec(`TRUNCATE TABLE on_call_acknowledgements RESTART IDENTITY`)
	require.NoError(t, err)

	// ent 客户端：复用同一个 DSN 建表（RBAC 相关表由 ent schema 建）。
	client := enttest.Open(t, "postgres", dsn)
	t.Cleanup(func() { _ = client.Close() })

	tenantA, err := client.Tenant.Create().SetName("回执租户 A").SetCode("ack-route-a").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("回执租户 B").SetCode("ack-route-b").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	seedUser := func(name string, tenantID int, roleCode string, codes []string) *ent.User {
		u, err := client.User.Create().SetUsername(name).SetEmail(name + "@example.com").
			SetName(name).SetPasswordHash("hash").SetRole(user.RoleEndUser).
			SetActive(true).SetTenantID(tenantID).Save(ctx)
		require.NoError(t, err)
		r, err := client.Role.Create().SetCode(roleCode).SetName(roleCode).
			SetTenantID(tenantID).SetIsActive(true).Save(ctx)
		require.NoError(t, err)
		for _, pc := range codes {
			res, act, _ := strings.Cut(pc, ":")
			p, err := client.Permission.Create().SetCode(pc).SetName(pc).
				SetResource(res).SetAction(act).SetTenantID(tenantID).Save(ctx)
			require.NoError(t, err)
			_, err = client.RolePermission.Create().SetRoleID(r.ID).SetPermissionID(p.ID).
				SetTenantID(tenantID).Save(ctx)
			require.NoError(t, err)
		}
		return u
	}

	// 值班人：持 on_call:read + on_call:acknowledge。
	onCallUser := seedUser("ack-oncall", tenantA.ID, "ack_role_oncall",
		[]string{"on_call:read", "on_call:acknowledge"})
	// 同租户但不是被指派人的另一个值班人：权限相同，但边级隔离必须拦住他。
	otherOnCall := seedUser("ack-other", tenantA.ID, "ack_role_other",
		[]string{"on_call:read", "on_call:acknowledge"})
	// 只读岗：持 on_call:read 但无 acknowledge → 路由闸必须 403。
	readerOnly := seedUser("ack-reader", tenantA.ID, "ack_role_reader",
		[]string{"on_call:read"})
	// 跨租户用户：持同样的码，但在租户 B。
	crossTenant := seedUser("ack-cross", tenantB.ID, "ack_role_cross",
		[]string{"on_call:read", "on_call:acknowledge"})

	middleware.InvalidateAllPermissionCaches()

	logger := zaptest.NewLogger(t).Sugar()
	gin.SetMode(gin.TestMode)
	r := gin.New()

	ackSvc := on_call.NewAckService(
		on_call.NewAcknowledgementRepository(drv),
		on_call.NewEntAckAuditSink(client),
	)
	require.True(t, ackSvc.Enabled())

	const testJWTKey = "test-key-for-ack-route"

	SetupRoutes(r, &RouterConfig{
		JWTSecret:                    testJWTKey,
		Logger:                       logger,
		Client:                       client,
		OnCallAcknowledgementHandler: on_call.NewAckHandler(ackSvc, logger),
	})

	doRequest := func(t *testing.T, u *ent.User, tenantID int, role string, method, path string, body string) (int, string) {
		t.Helper()
		token, err := middleware.GenerateAccessToken(u.ID, u.Username, role, tenantID, testJWTKey, time.Hour)
		require.NoError(t, err)
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	// 造一条派给 onCallUser 的 pending 回执。
	ackRepo := on_call.NewAcknowledgementRepository(drv)
	require.NotNil(t, ackRepo)
	ack, err := ackRepo.CreatePending(ctx, on_call.AckInput{
		TenantID: tenantA.ID, TargetType: on_call.AckTargetIncident, TargetID: 9901,
		AssigneeID: onCallUser.ID, PolicyVersion: "v1", TraceID: "route-trace",
	})
	require.NoError(t, err)

	t.Run("只读岗持 on_call:read 但无 acknowledge 时写面被路由闸拒绝", func(t *testing.T) {
		code, raw := doRequest(t, readerOnly, tenantA.ID, "ack_role_reader",
			http.MethodPost, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d/ack", ack.ID),
			fmt.Sprintf(`{"expectedVersion":%d}`, ack.Version))
		require.Equal(t, http.StatusForbidden, code, "只读岗不得确认回执：%s", raw)
	})

	t.Run("非被指派人确认被拒（边级隔离）", func(t *testing.T) {
		code, raw := doRequest(t, otherOnCall, tenantA.ID, "ack_role_other",
			http.MethodPost, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d/ack", ack.ID),
			fmt.Sprintf(`{"expectedVersion":%d}`, ack.Version))
		require.Equal(t, http.StatusConflict, code, "非 assignee 不得确认：%s", raw)
		require.NotContains(t, raw, "ack-oncall", "响应不得泄漏被指派人信息")
	})

	t.Run("跨租户读取与不存在同形态", func(t *testing.T) {
		code, raw := doRequest(t, crossTenant, tenantB.ID, "ack_role_cross",
			http.MethodGet, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d", ack.ID), "")
		require.Equal(t, http.StatusNotFound, code, "跨租户读取必须与不存在同形态：%s", raw)
	})

	t.Run("被指派人确认成功且状态落库", func(t *testing.T) {
		code, raw := doRequest(t, onCallUser, tenantA.ID, "ack_role_oncall",
			http.MethodPost, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d/ack", ack.ID),
			fmt.Sprintf(`{"expectedVersion":%d}`, ack.Version))
		require.Equal(t, http.StatusOK, code, raw)
		require.Contains(t, raw, "acknowledged")

		current, err := ackRepo.Get(ctx, tenantA.ID, ack.ID)
		require.NoError(t, err)
		require.Equal(t, on_call.AckStatusAcknowledged, current.Status)
		require.Equal(t, 2, current.Version)
	})

	t.Run("重复确认返回 409（终态不可改写）", func(t *testing.T) {
		code, raw := doRequest(t, onCallUser, tenantA.ID, "ack_role_oncall",
			http.MethodPost, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d/ack", ack.ID),
			fmt.Sprintf(`{"expectedVersion":%d}`, ack.Version))
		require.Equal(t, http.StatusConflict, code, "终态回执不得重复确认：%s", raw)
	})

	t.Run("列表读面按租户隔离", func(t *testing.T) {
		code, raw := doRequest(t, onCallUser, tenantA.ID, "ack_role_oncall",
			http.MethodGet, "/api/v1/on-call/acknowledgements", "")
		require.Equal(t, http.StatusOK, code, raw)
		require.Contains(t, raw, "9901")

		code, raw = doRequest(t, crossTenant, tenantB.ID, "ack_role_cross",
			http.MethodGet, "/api/v1/on-call/acknowledgements", "")
		require.Equal(t, http.StatusOK, code, raw)
		require.NotContains(t, raw, "9901", "他租户回执不得出现在本租户列表")
	})

	t.Run("拒绝缺 reason 返回 400", func(t *testing.T) {
		ack2, err := ackRepo.CreatePending(ctx, on_call.AckInput{
			TenantID: tenantA.ID, TargetType: on_call.AckTargetIncident, TargetID: 9902,
			AssigneeID: onCallUser.ID,
		})
		require.NoError(t, err)
		code, raw := doRequest(t, onCallUser, tenantA.ID, "ack_role_oncall",
			http.MethodPost, fmt.Sprintf("/api/v1/on-call/acknowledgements/%d/decline", ack2.ID),
			fmt.Sprintf(`{"expectedVersion":%d}`, ack2.Version))
		require.Equal(t, http.StatusBadRequest, code, "拒绝缺原因必须 400：%s", raw)
	})

	t.Run("确认动作留下审计记录", func(t *testing.T) {
		count, err := client.AuditLog.Query().Count(ctx)
		require.NoError(t, err)
		require.GreaterOrEqual(t, count, 1, "确认必须留下审计（责任凭证链）")
	})
}
