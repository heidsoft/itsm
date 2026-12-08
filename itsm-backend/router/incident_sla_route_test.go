package router

// 事件域 SLA 读端点契约（GET /api/v1/incidents/:id/sla，2026-12-08）。
//
// 事件域此前只有 pause/resume 两个写端点，值班人在事件详情里看不到剩余
// 响应/解决时间。工单与问题域都有读端点，能力在同一套 SLA 引擎上断掉。
//
// 与问题域同一红线：bound=false 是「没配 SLA」的如实回答，绝不能返回
// status=active 之类的伪数据让调用方把「能力没接」读成「SLA 正常且未超时」。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	incidentHandler "itsm-backend/handlers/incident"
	services "itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type incidentSLAEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func TestIncidentSLARouteContract(t *testing.T) {
	dsn := fmt.Sprintf("file:router_incident_sla_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { client.Close() })

	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenantA := client.Tenant.Create().SetName("Inc A").SetCode("inc-a").
		SetDomain("inc-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("Inc B").SetCode("inc-b").
		SetDomain("inc-b.example.com").SetStatus("active").SaveX(ctx)

	userA := client.User.Create().SetUsername("inc-a-admin").SetEmail("inc-a@example.com").SetName("A").
		SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	userB := client.User.Create().SetUsername("inc-b-admin").SetEmail("inc-b@example.com").SetName("B").
		SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	// 租户 A 配了 incident 类型、high 优先级的 SLA 定义。
	client.SLADefinition.Create().SetName("事件 SLA").
		SetServiceType("incident").SetPriority("high").
		SetResponseTime(30).SetResolutionTime(240).
		SetIsActive(true).SetTenantID(tenantA.ID).SaveX(ctx)

	repo := incidentHandler.NewEntRepository(client)
	// slaMonitor 传 nil：这条用例专门验证「未接入 SLA 计时服务」时也必须如实
	// 报 bound=false，而不是编造 deadline / status=active。
	svc := incidentHandler.NewService(repo, client, nil, nil, nil, nil, nil, logger)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	const secret = "incident-sla-secret"
	// 走完整 SetupRoutes：RequirePermission 需要从 ctx 取 client（直接挂子路由组
	// 会因缺少 Client 注入而一律 500，测不到真正的语义）。
	SetupRoutes(r, &RouterConfig{
		JWTSecret:       secret,
		Logger:          logger,
		Client:          client,
		IncidentHandler: incidentHandler.NewHandler(svc),
	})

	do := func(t *testing.T, path string, user *ent.User) (int, incidentSLAEnvelope) {
		t.Helper()
		token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, secret, time.Hour)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		var env incidentSLAEnvelope
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
		return w.Code, env
	}

	seedIncident := func(t *testing.T, tenantID int, priority string) int {
		t.Helper()
		inc, err := client.Incident.Create().
			SetTitle("SLA 读面验证").
			SetIncidentNumber(fmt.Sprintf("INC-%d", time.Now().UnixNano())).
			SetPriority(priority).
			SetStatus("new").
			SetTenantID(tenantID).
			SetReporterID(userA.ID).
			Save(ctx)
		require.NoError(t, err)
		return inc.ID
	}

	t.Run("未接入 SLA 计时服务时如实 bound=false/unbound", func(t *testing.T) {
		id := seedIncident(t, tenantA.ID, "high")
		w, env := do(t, fmt.Sprintf("/api/v1/incidents/%d/sla", id), userA)

		assert.Equal(t, http.StatusOK, w, "body=%s", string(env.Data))
		var sla struct {
			Bound              bool   `json:"bound"`
			Status             string `json:"status"`
			IncidentID         int    `json:"incidentId"`
			IncidentNumber     string `json:"incidentNumber"`
			Priority           string `json:"priority"`
			ResponseDeadline   string `json:"responseDeadline"`
			ResolutionDeadline string `json:"resolutionDeadline"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &sla))
		assert.False(t, sla.Bound, "没配 SLA 必须如实 bound=false，不得伪造成 active")
		assert.Equal(t, "unbound", sla.Status)
		assert.Empty(t, sla.ResponseDeadline, "未绑定不得编造截止时间")
		assert.Empty(t, sla.ResolutionDeadline)
		// 基本信息仍要回显，否则前端无法判断「这条是谁的单」
		assert.Equal(t, id, sla.IncidentID)
		assert.NotEmpty(t, sla.IncidentNumber)
		assert.Equal(t, "high", sla.Priority)
	})

	t.Run("不存在的事件是 404/4004", func(t *testing.T) {
		w, env := do(t, "/api/v1/incidents/987654/sla", userA)
		assert.Equal(t, http.StatusNotFound, w, "body=%s", string(env.Data))
		assert.Equal(t, 4004, env.Code)
	})

	t.Run("跨租户探测统一 404，不暴露他租事件是否存在", func(t *testing.T) {
		id := seedIncident(t, tenantA.ID, "high")
		w, env := do(t, fmt.Sprintf("/api/v1/incidents/%d/sla", id), userB)
		assert.Equal(t, http.StatusNotFound, w, "跨租户不得探到他租事件: body=%s", string(env.Data))
		assert.Equal(t, 4004, env.Code)
	})

	t.Run("非数字 ID 是 400/1001", func(t *testing.T) {
		w, env := do(t, "/api/v1/incidents/abc/sla", userA)
		assert.Equal(t, http.StatusBadRequest, w, "body=%s", string(env.Data))
		assert.Equal(t, 1001, env.Code)
	})

	t.Run("未认证是 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/incidents/1/sla", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "body=%s", w.Body.String())
	})

	t.Run("静态段 /sla 不被 /:id 抢走（读面与写面路径不冲突）", func(t *testing.T) {
		// /incidents/:id/sla 与 /incidents/:id 共存：GET /incidents/1/sla 必须命中
		// SLA handler，而不是被 :id 把 "1/sla" 当路径吃掉。
		id := seedIncident(t, tenantA.ID, "low")
		w, env := do(t, fmt.Sprintf("/api/v1/incidents/%d/sla", id), userA)
		assert.Equal(t, http.StatusOK, w, "body=%s", string(env.Data))
		assert.NotContains(t, string(env.Data), "\"title\"", "不得返回事件详情（说明命中了 :id 而非 :id/sla）")
	})

	t.Run("接上 SLA 计时服务后 bound=true 且返回真实截止时间", func(t *testing.T) {
		// 换一套装配：注入真实 SLAMonitorService（读 sla_states 表），
		// 验证读面在有状态行时确实给出 deadline，而不是恒报 unbound。
		monitor := services.NewSLAMonitorService(client, logger)
		svcWithSLA := incidentHandler.NewService(repo, client, nil, nil, nil, nil, monitor, logger)
		r2 := gin.New()
		SetupRoutes(r2, &RouterConfig{
			JWTSecret:       secret,
			Logger:          logger,
			Client:          client,
			IncidentHandler: incidentHandler.NewHandler(svcWithSLA),
		})

		id := seedIncident(t, tenantA.ID, "high")
		// 直接种一条 sla_states 行（有定义 + 两个截止时间）。
		now := time.Now()
		_, err := client.SLAState.Create().
			SetTenantID(tenantA.ID).
			SetAggregateType("incident").
			SetAggregateID(id).
			SetStatus("active").
			SetResponseDeadline(now.Add(30 * time.Minute)).
			SetResolutionDeadline(now.Add(4 * time.Hour)).
			Save(ctx)
		require.NoError(t, err)

		token, err := middleware.GenerateAccessToken(userA.ID, userA.Username, string(userA.Role), userA.TenantID, secret, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/incidents/%d/sla", id), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r2.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())

		var env incidentSLAEnvelope
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
		var sla struct {
			Bound                bool   `json:"bound"`
			Status               string `json:"status"`
			ResponseDeadline     string `json:"responseDeadline"`
			ResolutionDeadline   string `json:"resolutionDeadline"`
			ResponseTimeLeft     int    `json:"responseTimeLeftMinutes"`
			ResolutionTimeLeft   int    `json:"resolutionTimeLeftMinutes"`
			IsResponseBreached   bool   `json:"isResponseBreached"`
			IsResolutionBreached bool   `json:"isResolutionBreached"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &sla), "body=%s", string(env.Data))
		assert.True(t, sla.Bound, "有 sla_states 行必须 bound=true")
		assert.NotEmpty(t, sla.ResponseDeadline)
		assert.NotEmpty(t, sla.ResolutionDeadline)
		// 30 分钟响应窗：剩余应落在 29~30 分钟，违约标记为 false。
		assert.GreaterOrEqual(t, sla.ResponseTimeLeft, 29)
		assert.LessOrEqual(t, sla.ResponseTimeLeft, 30)
		assert.False(t, sla.IsResponseBreached)
		assert.False(t, sla.IsResolutionBreached)
		assert.Contains(t, []string{"active", "warning"}, sla.Status, "body=%s", string(env.Data))
	})
}
