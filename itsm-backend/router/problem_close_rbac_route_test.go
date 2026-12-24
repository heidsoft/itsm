package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	problemHandler "itsm-backend/handlers/problem"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// POST /api/v1/problems/:id/close 的 RBAC 路由闸复核（RC 收敛「问题关闭 403」项）：
//  1. 持 problem:write 的普通授权账号必须能关闭（不得被路由闸误拦成 403）；
//  2. 只持 problem:read 的越权账号必须 403（权限收窄不得放宽）。
//
// 走真实 SetupRoutes + RouterConfig.Client + JWT 中间件 + rbac precheck，
// 断言的是路由级权限行为，不是 service 层单测。
func TestProblemCloseRBACRoute(t *testing.T) {
	dsn := fmt.Sprintf("file:router_problem_close_rbac_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { client.Close() })

	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant := client.Tenant.Create().SetName("ProbClose").SetCode("prob-close").
		SetDomain("prob-close.example.com").SetStatus("active").SaveX(ctx)

	// 权限码与 rbac_precheck_gen.go 对齐：/api/v1/problems/*/close → problem:write。
	// Role 按 code 复用：同 code 多行会让 lookupEffectiveRole 报 not singular
	// → DBOnly 判定 fail-closed（unavailable）→ 全量 403。
	roleByCode := map[string]*ent.Role{}
	seedPermission := func(code, roleName string) {
		t.Helper()
		res, act, _ := strings.Cut(code, ":")
		p, err := client.Permission.Create().SetCode(code).SetName(code).
			SetResource(res).SetAction(act).SetTenantID(tenant.ID).Save(ctx)
		require.NoError(t, err)
		r, ok := roleByCode[roleName]
		if !ok {
			r, err = client.Role.Create().SetName(roleName).SetCode(roleName).
				SetTenantID(tenant.ID).SetIsActive(true).Save(ctx)
			require.NoError(t, err)
			roleByCode[roleName] = r
		}
		_, err = client.RolePermission.Create().SetRoleID(r.ID).SetPermissionID(p.ID).
			SetTenantID(tenant.ID).Save(ctx)
		require.NoError(t, err)
	}
	seedPermission("problem:read", "prob_close_writer_role")
	seedPermission("problem:write", "prob_close_writer_role")
	seedPermission("problem:read", "prob_close_reader_role")

	// 排查用角色：同时出现在用户行与 JWT role，precheck 按角色查 RolePermission。
	writer := client.User.Create().SetUsername("prob-close-writer").
		SetEmail("writer@example.com").SetName("Writer").
		SetPasswordHash("hash").SetRole("agent").
		SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	reader := client.User.Create().SetUsername("prob-close-reader").
		SetEmail("reader@example.com").SetName("Reader").
		SetPasswordHash("hash").SetRole("end_user").
		SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)

	middleware.InvalidateAllPermissionCaches()

	repo := problemHandler.NewEntRepository(client)
	probSvc := problemHandler.NewService(repo, client, service.NewTicketServiceForTest(client, logger), logger)

	// 造一条可关闭的问题：investigating（带根因/解决方案）→ resolved → close。
	p, err := probSvc.Create(ctx, tenant.ID, &problemHandler.Problem{
		Title: "RBAC close 复核", Description: "路由闸复核夹具",
		Priority: "medium", CreatedBy: writer.ID,
	})
	require.NoError(t, err)
	_, err = probSvc.Update(ctx, tenant.ID, p.ID, &problemHandler.Problem{
		Status: "investigating", RootCause: "端口故障", Resolution: "更换端口",
	}, writer.ID, "agent")
	require.NoError(t, err)
	_, err = probSvc.Update(ctx, tenant.ID, p.ID,
		&problemHandler.Problem{Status: "resolved"}, writer.ID, "agent")
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	const testJWTKey = "problem-close-rbac-jwt-test-key"
	SetupRoutes(r, &RouterConfig{
		JWTSecret:      testJWTKey,
		Logger:         logger,
		Client:         client,
		ProblemHandler: problemHandler.NewHandler(probSvc),
	})

	// JWT role 必须是 Role 表角色名（precheck 按 roles.code 查权限），不是 User.role enum。
	doClose := func(t *testing.T, u *ent.User, roleName string) (int, string) {
		t.Helper()
		token, err := middleware.GenerateAccessToken(u.ID, u.Username, roleName, u.TenantID, testJWTKey, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost,
			fmt.Sprintf("/api/v1/problems/%d/close", p.ID),
			strings.NewReader(`{"resolution":"路由闸复核关闭"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	t.Run("普通授权账号持 problem:write 可以关闭", func(t *testing.T) {
		code, raw := doClose(t, writer, "prob_close_writer_role")
		require.Equal(t, http.StatusOK, code, "授权账号关闭必须 200：%s", raw)
		var env struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &env))
		require.Zero(t, env.Code, "业务码必须为 0：%s", raw)

		closed, err := client.Problem.Get(ctx, p.ID)
		require.NoError(t, err)
		require.Equal(t, "closed", closed.Status, "关闭动作必须真实生效")
	})

	t.Run("越权账号仅持 problem:read 时关闭必须 403", func(t *testing.T) {
		before, err := client.Problem.Get(ctx, p.ID)
		require.NoError(t, err)

		code, raw := doClose(t, reader, "prob_close_reader_role")
		require.Equal(t, http.StatusForbidden, code, "越权关闭必须 403：%s", raw)

		after, err := client.Problem.Get(ctx, p.ID)
		require.NoError(t, err)
		require.Equal(t, before.Status, after.Status, "403 拒绝不应改动数据")
	})
}
