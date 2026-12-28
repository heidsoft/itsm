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
	"itsm-backend/ent/sladefinition"
	slaHandler "itsm-backend/handlers/sla"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// QA-0451 的真实 Router 入口回归：SLA 定义的 priority 直接决定工单绑定哪条时限，
// 但生产路由 POST/PUT /api/v1/sla/definitions 此前对任意字符串都返回 200，
// 坏值落库后只在匹配引擎里静默失效（精确匹配查不到、兜底又只认 NULL）。
// 这里必须经 SetupRoutes（含认证、租户上下文与 RequirePermission 链路），
// 只测未接线的 service 无法证明线上入口拦得住。

type slaDefEnvelope struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func TestSLADefinitionPriorityRouteContract(t *testing.T) {
	dsn := fmt.Sprintf("file:router_sla_priority_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { client.Close() })

	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()
	uid := fmt.Sprintf("%d", time.Now().UnixNano())

	tenantA := client.Tenant.Create().SetName("SLA 词表 A").SetCode("sla-vocab-a-" + uid).
		SetDomain("a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("SLA 词表 B").SetCode("sla-vocab-b-" + uid).
		SetDomain("b.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().SetUsername("sla-vocab-a-" + uid).SetEmail("a-" + uid + "@example.com").
		SetName("A").SetPasswordHash("hash").SetRole("super_admin").SetActive(true).
		SetTenantID(tenantA.ID).SaveX(ctx)
	userB := client.User.Create().SetUsername("sla-vocab-b-" + uid).SetEmail("b-" + uid + "@example.com").
		SetName("B").SetPasswordHash("hash").SetRole("super_admin").SetActive(true).
		SetTenantID(tenantB.ID).SaveX(ctx)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	// 密钥只在本测试内自签自验，派生自测试名以免仓库出现凭据形态的字面量。
	signingKey := t.Name()
	SetupRoutes(r, &RouterConfig{
		JWTSecret:  signingKey,
		Logger:     logger,
		Client:     client,
		SLAHandler: slaHandler.NewHandler(slaHandler.NewService(slaHandler.NewEntRepository(client), logger)),
	})

	do := func(t *testing.T, method, path string, user *ent.User, body string) (int, slaDefEnvelope) {
		t.Helper()
		token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, signingKey, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var env slaDefEnvelope
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "status=%d body=%s", w.Code, w.Body.String())
		return w.Code, env
	}

	createBody := func(name, priority string) string {
		return fmt.Sprintf(`{"name":%q,"serviceType":"incident","priority":%q,`+
			`"responseTime":30,"resolutionTime":240,"isActive":true}`, name, priority)
	}

	var createdID int

	t.Run("合法档位经真实路由可建并落库", func(t *testing.T) {
		status, env := do(t, http.MethodPost, "/api/v1/sla/definitions", userA, createBody("路由 urgent", "urgent"))
		require.Equal(t, http.StatusOK, status, "body=%+v", env)
		require.Equal(t, 0, env.Code, "body=%+v", env)
		require.Contains(t, env.Data, "id", "响应必须回吐主键，body=%+v", env)

		createdID = int(env.Data["id"].(float64))
		fresh, err := client.SLADefinition.Get(ctx, createdID)
		require.NoError(t, err)
		assert.Equal(t, "urgent", fresh.Priority)
		assert.Equal(t, tenantA.ID, fresh.TenantID, "租户必须由认证上下文写入")
	})

	t.Run("词表外档位真实路由返回 400/4000 且零写入", func(t *testing.T) {
		before, err := client.SLADefinition.Query().Where(sladefinition.TenantID(tenantA.ID)).Count(ctx)
		require.NoError(t, err)

		status, env := do(t, http.MethodPost, "/api/v1/sla/definitions", userA, createBody("路由坏值", "critcial"))
		require.Equal(t, http.StatusBadRequest, status, "body=%+v", env)
		require.Equal(t, 4000, env.Code, "业务码必须是 4000，body=%+v", env)
		assert.Contains(t, env.Message, "low", "拒绝文案必须给出可用档位：body=%+v", env)

		after, err := client.SLADefinition.Query().Where(sladefinition.TenantID(tenantA.ID)).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, before, after, "被拒定义不得落库")
	})

	t.Run("空优先级落 NULL 以便兜底命中", func(t *testing.T) {
		status, env := do(t, http.MethodPost, "/api/v1/sla/definitions", userA, createBody("路由通用", ""))
		require.Equal(t, http.StatusOK, status, "body=%+v", env)
		id := int(env.Data["id"].(float64))

		// 实体字段是非指针 string，读回 '' 无法区分 NULL 与空串，
		// 必须用 PriorityIsNil() 谓词断言存储层真的是 NULL。
		isNil, err := client.SLADefinition.Query().
			Where(sladefinition.ID(id), sladefinition.TenantID(tenantA.ID), sladefinition.PriorityIsNil()).
			Exist(ctx)
		require.NoError(t, err)
		require.True(t, isNil, "空优先级必须落 NULL，否则兜底查询同样查不到，body=%+v", env)
	})

	// 控制项（基线即绿，不判别本缺陷）：跨租户改档仍被拒，
	// 说明新增词表校验没有把存在性判定放宽成「按 ID 盲写」。
	t.Run("跨租户更新仍不得生效", func(t *testing.T) {
		require.NotZero(t, createdID, "依赖前序用例创建的定义")
		status, env := do(t, http.MethodPut, fmt.Sprintf("/api/v1/sla/definitions/%d", createdID),
			userB, `{"priority":"critical"}`)
		require.NotEqual(t, http.StatusOK, status, "跨租更新不得成功，body=%+v", env)

		fresh, err := client.SLADefinition.Get(ctx, createdID)
		require.NoError(t, err)
		assert.Equal(t, "urgent", fresh.Priority, "跨租更新不得改动 A 租定义")
	})
}
