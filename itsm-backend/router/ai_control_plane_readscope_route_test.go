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

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/handlers/ai"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	_ "github.com/mattn/go-sqlite3"
)

// TestAIControlPlaneRouteRecentDenialReadScope 打在真实 SetupRoutes 上，锁
// 控制面「最近拒绝」读面的整条链路：JWT 中间件 → RBACMiddleware（物化角色）
// → RequirePermission(ai,read) → handler 的 ai:approve 分段判定
// → SQL 层 user_id 谓词。
//
// 为什么除 handler 层用例外还要这一条（V4.0 r43）：
// handler 层用例（handlers/ai/control_plane_readscope_test.go）直接往
// gin.Context 写身份，证明不了「路由闸到底放谁进来」。本缺陷的前提正是
// 路由闸只要求 ai:read（end_user 持有）——只有经真实路由栈打一遍，才能同时
// 锁住「普通用户确实进得来」与「进来后读不到他人拒绝」这两件事。
// 若日后有人把路由闸改成 ai:approve，本用例的普通用户分支会 403 而失败，
// 那是一次需要被看见的契约变更，而不是静默改动。
//
// 与 r50 的分工：r50 已修好 handler/service 层的分段收口（ownerUserID 语义），
// 本用例守的是**路由闸这一段**——它证明「修复在真实链路里生效」，而不是
// 「在人工构造的 gin.Context 里生效」。
func TestAIControlPlaneRouteRecentDenialReadScope(t *testing.T) {
	ctx := context.Background()
	dsn := fmt.Sprintf("file:router_ai_cp_readscope_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })

	tenant, err := client.Tenant.Create().SetName("CP 路由读面租户").SetCode("cp-route").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	// 两个自定义角色，避免 super_admin 的通配放行掩盖分段判定。
	seedUser := func(name string) *ent.User {
		u, err := client.User.Create().SetUsername(name).SetEmail(name + "@example.com").
			SetName(name).SetPasswordHash("hash").SetRole(user.RoleEndUser).
			SetActive(true).SetTenantID(tenant.ID).Save(ctx)
		require.NoError(t, err)
		return u
	}
	plain, approver := seedUser("plain"), seedUser("approver")

	// 真源 RBAC：plain 只有 ai:read（与 end_user 同位）；approver 另持 ai:approve。
	for role, codes := range map[string][]string{
		"cp_route_plain":    {"ai:read"},
		"cp_route_approver": {"ai:read", "ai:approve"},
	} {
		r, err := client.Role.Create().SetCode(role).SetName(role).SetTenantID(tenant.ID).SetIsActive(true).Save(ctx)
		require.NoError(t, err)
		for _, pc := range codes {
			res, act, _ := strings.Cut(pc, ":")
			require.NotEmpty(t, act, "权限码必须是 resource:action：%s", pc)
			p, err := client.Permission.Create().SetCode(pc).SetName(pc).
				SetResource(res).SetAction(act).SetTenantID(tenant.ID).Save(ctx)
			require.NoError(t, err)
			_, err = client.RolePermission.Create().SetRoleID(r.ID).SetPermissionID(p.ID).
				SetTenantID(tenant.ID).Save(ctx)
			require.NoError(t, err)
		}
	}
	middleware.InvalidateAllPermissionCaches()

	// 两条真实拒绝：approver 那条带 canary 理由，普通用户不得读到。
	const otherCanary = "ROUTE-OTHER-USER-DENIAL-CANARY"
	for _, row := range []struct {
		user   int
		tool   string
		reason string
	}{
		{plain.ID, "create_ticket", "own denial"},
		{approver.ID, "delete_ticket", otherCanary},
	} {
		_, err := client.ToolInvocation.Create().
			SetTenantID(tenant.ID).SetUserID(row.user).
			SetToolName(row.tool).SetArguments(`{}`).
			SetStatus("denied").SetPermissionCheck("denied").
			SetPermissionReason(row.reason).SetDryRun(false).Save(ctx)
		require.NoError(t, err)
	}

	// handler 要求 tool catalog 非 nil（否则 503）；控制面只读工具定义，不执行。
	svc := ai.NewService(ai.NewEntRepository(client), zaptest.NewLogger(t).Sugar(), nil,
		cpRouteToolCatalog{}, nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)

	logger := zaptest.NewLogger(t).Sugar()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, &RouterConfig{
		JWTSecret: cmdbListSecret,
		Logger:    logger,
		Client:    client,
		AIHandler: ai.NewHandler(svc),
	})

	call := func(t *testing.T, u *ent.User) (int, string, []any) {
		t.Helper()
		// 权限由 JWT 角色声明 + role_permissions 真源判定（与既有路由测试同范式），
		// 刻意不用 super_admin：它的通配放行会掩盖 ai:approve 分段判定。
		token, err := middleware.GenerateAccessToken(u.ID, u.Username, "cp_route_"+u.Username, tenant.ID, cmdbListSecret, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agent/control-plane", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		raw := w.Body.String()
		if w.Code != http.StatusOK {
			return w.Code, raw, nil
		}
		var body struct {
			Code int `json:"code"`
			Data struct {
				RecentDenial []json.RawMessage `json:"recentDenial"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), "body=%s", raw)
		require.Equal(t, 0, body.Code, "body=%s", raw)
		items := make([]any, len(body.Data.RecentDenial))
		for i := range body.Data.RecentDenial {
			items[i] = body.Data.RecentDenial[i]
		}
		return w.Code, raw, items
	}

	t.Run("只持 ai:read 的普通用户进得来且只看到本人拒绝", func(t *testing.T) {
		code, raw, denials := call(t, plain)
		require.Equal(t, http.StatusOK, code, "路由闸是 ai:read，普通用户必须能进入：%s", raw)
		require.Len(t, denials, 1, "普通用户只能看到本人拒绝：%s", raw)
		assert.Contains(t, raw, "create_ticket")
		assert.NotContains(t, raw, otherCanary, "他人拒绝理由经真实路由栈泄漏给普通用户")
		assert.NotContains(t, raw, "delete_ticket", "他人被拒的工具名同样不得出现")
	})

	t.Run("持 ai:approve 的审批人看租户全量拒绝", func(t *testing.T) {
		code, raw, denials := call(t, approver)
		require.Equal(t, http.StatusOK, code, raw)
		require.Len(t, denials, 2, "审批人应看租户全部拒绝：%s", raw)
		assert.Contains(t, raw, otherCanary)
	})
}

// cpRouteToolCatalog 是控制面聚合读面所需的最小 ToolCatalog：只提供工具定义。
// 聚合读面不执行工具，Execute 不应被调用。
type cpRouteToolCatalog struct{}

func (cpRouteToolCatalog) Execute(context.Context, int, string, map[string]interface{}) (interface{}, error) {
	return nil, fmt.Errorf("控制面读面不应执行工具")
}

func (cpRouteToolCatalog) GetTool(string) *dto.ToolDefinition { return nil }

func (cpRouteToolCatalog) ListTools() []dto.ToolDefinition { return nil }

func (cpRouteToolCatalog) ListToolsForTenant(context.Context, int) []dto.ToolDefinition { return nil }
