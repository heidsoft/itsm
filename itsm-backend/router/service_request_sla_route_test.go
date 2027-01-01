package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/slastate"
	cmdbHandler "itsm-backend/handlers/cmdb"
	scHandler "itsm-backend/handlers/service_catalog"
	srHandler "itsm-backend/handlers/service_request"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/service/sla"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// GET /api/v1/service-requests/:id/sla 的真实契约（2026-10-21 统一绑定落地）：
// 服务请求创建即按 service_type="service_request" 绑定 sla_states
// （与工单/事件/问题同一引擎、同一多态表），端点返回 200 真实契约。
//
// 契约红线：bound=false 是「没配 SLA」的如实回答，不返回伪数据；
// 服务请求无 priority 字段，定义按 service_type 匹配（不带优先级）。
// 跨租户 404，未认证 401。

func TestServiceRequestSLARouteContract(t *testing.T) {
	ctx := context.Background()
	dsn := fmt.Sprintf("file:router_sr_sla_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	driver := "sqlite3"
	if os.Getenv("ITSM_V202_PG") == "1" {
		driver = "postgres"
		dsn = "postgres://postgres@127.0.0.1:5432/itsm_init_test_v202_sr_sla?sslmode=disable"
	}
	client := enttest.Open(t, driver, dsn)
	t.Logf("SLA route database=%s", driver)
	t.Cleanup(func() { client.Close() })

	logger := zaptest.NewLogger(t).Sugar()
	scRepo := scHandler.NewEntRepository(client)
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))

	svc := srHandler.NewService(
		srHandler.NewEntRepository(client),
		scRepo,
		cmdbHandler.NewEntRepository(client),
		client,
		logger,
		nil,
	)
	svc.SetSLAService(slaSvc)
	handler := srHandler.NewHandler(svc)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	const secret = "sr-sla-secret"
	SetupRoutes(r, &RouterConfig{
		JWTSecret:             secret,
		Logger:                logger,
		Client:                client,
		ServiceRequestHandler: handler,
	})

	// tenant A：不配 SLA 定义 → 请求应如实 bound=false。
	tenantA := client.Tenant.Create().SetName("SR SLA A").SetCode("sr-sla-a").SetDomain("sr-sla-a.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().SetUsername("sr-sla-a-admin").SetEmail("sr-sla-a@example.com").SetName("A").
		SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	catA := client.ServiceCatalog.Create().SetName("VPN 开通").SetDescription("d").SetStatus("enabled").SetTenantID(tenantA.ID).SaveX(ctx)

	// tenant B：配了 service_request 类型定义（不带优先级）→ 创建即绑定。
	tenantB := client.Tenant.Create().SetName("SR SLA B").SetCode("sr-sla-b").SetDomain("sr-sla-b.example.com").SetStatus("active").SaveX(ctx)
	userB := client.User.Create().SetUsername("sr-sla-b-admin").SetEmail("sr-sla-b@example.com").SetName("B").
		SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)
	catB := client.ServiceCatalog.Create().SetName("云主机开通").SetDescription("d").SetStatus("enabled").SetTenantID(tenantB.ID).SaveX(ctx)
	client.SLADefinition.Create().SetName("服务请求 SLA").
		SetServiceType("service_request").
		SetResponseTime(60).SetResolutionTime(480).
		SetIsActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	do := func(t *testing.T, method, path, body string, user *ent.User) (int, srSLAEnvelope) {
		t.Helper()
		token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, secret, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var env srSLAEnvelope
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
		return w.Code, env
	}

	createRequest := func(t *testing.T, user *ent.User, catalogID int) int {
		t.Helper()
		body := fmt.Sprintf(`{"catalogId":%d,"title":"开通验证","reason":"SLA 绑定契约测试","dataClassification":"internal","complianceAck":true,"expireAt":"%s"}`,
			catalogID, time.Now().AddDate(0, 1, 0).Format(time.RFC3339))
		code, env := do(t, http.MethodPost, "/api/v1/service-requests", body, user)
		require.Equal(t, http.StatusOK, code, "create body=%s", string(env.Data))
		var created struct {
			ID int `json:"id"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &created), "data=%s", string(env.Data))
		return created.ID
	}

	t.Run("未配 service_request 定义时 bound=false/unbound，不伪造数据", func(t *testing.T) {
		id := createRequest(t, userA, catA.ID)
		w, env := do(t, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), "", userA)
		assert.Equal(t, http.StatusOK, w, "body=%s", string(env.Data))
		var slaResp struct {
			Bound     bool   `json:"bound"`
			SLAStatus string `json:"slaStatus"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &slaResp))
		assert.False(t, slaResp.Bound, "未配定义必须如实 bound=false")
		assert.Equal(t, "unbound", slaResp.SLAStatus)
	})

	t.Run("配了定义时创建即绑定，有截止时间", func(t *testing.T) {
		id := createRequest(t, userB, catB.ID)
		w, env := do(t, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), "", userB)
		assert.Equal(t, http.StatusOK, w, "body=%s", string(env.Data))
		var slaResp struct {
			Bound              bool   `json:"bound"`
			SLAStatus          string `json:"slaStatus"`
			SLADefinitionID    int    `json:"slaDefinitionId"`
			ResponseDeadline   string `json:"responseDeadline"`
			ResolutionDeadline string `json:"resolutionDeadline"`
		}
		require.NoError(t, json.Unmarshal(env.Data, &slaResp))
		assert.True(t, slaResp.Bound, "有匹配定义时创建即绑定: body=%s", string(env.Data))
		assert.NotZero(t, slaResp.SLADefinitionID)
		assert.Contains(t, []string{"active", "warning"}, slaResp.SLAStatus,
			"响应窗口在 30 分钟预警语义内两者皆合法: body=%s", string(env.Data))
		assert.NotEmpty(t, slaResp.ResponseDeadline)
		assert.NotEmpty(t, slaResp.ResolutionDeadline)
	})

	t.Run("跨租户 404，未认证 401，非数字 ID 400", func(t *testing.T) {
		id := createRequest(t, userA, catA.ID)

		// service_request 域的 not-found 契约（UPGRADE §1.67 收正后）：
		// HTTP 404 + 业务码 4004（此前把 HTTP 状态 404 当业务码传入，信封兜底成 HTTP 200）。
		// 跨租户探不到他租请求，响应无 data（不暴露存在性）。
		w, env := do(t, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), "", userB)
		assert.Equal(t, http.StatusNotFound, w, "跨租户必须返回 HTTP 404: body=%s", string(env.Data))
		assert.Equal(t, common.NotFoundErrorCode, env.Code, "跨租户不得探到他租请求: body=%s", string(env.Data))
		assert.Empty(t, string(env.Data), "not-found 响应不得携带 data")

		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), nil)
		wUnauth := httptest.NewRecorder()
		r.ServeHTTP(wUnauth, req)
		assert.Equal(t, http.StatusUnauthorized, wUnauth.Code)

		w, env = do(t, http.MethodGet, "/api/v1/service-requests/abc/sla", "", userA)
		assert.Equal(t, http.StatusBadRequest, w, "body=%s", string(env.Data))
	})
	t.Run("继承策略无定义时持久化时限且不影响其他租户", func(t *testing.T) {
		slaSvc.SetConfigResolver(service.NewConfigInheritanceService(client, logger))
		client.DomainConfig.Create().
			SetConfigType(service.SLAConfigType).SetConfigKey("service_request").
			SetConfigValue(map[string]interface{}{"response_time": 37, "resolution_time": 345, "business_hours": map[string]interface{}{"is_24_7": true}}).
			SetInheritMode(dto.InheritModeOverride).SetTenantID(tenantA.ID).
			SetDepartmentID(0).SetTeamID(0).SetIsActive(true).SaveX(ctx)
		start := time.Now()
		id := createRequest(t, userA, catA.ID)
		end := time.Now()
		w, e := do(t, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), "", userA)
		require.Equal(t, http.StatusOK, w)
		require.Zero(t, e.Code)
		var info dto.ServiceRequestSLAResponse
		require.NoError(t, json.Unmarshal(e.Data, &info))
		assert.True(t, info.Bound, string(e.Data))
		assert.NotContains(t, string(e.Data), "slaDefinitionId")
		state, err := client.SLAState.Query().Where(slastate.TenantID(tenantA.ID), slastate.AggregateType("service_request"), slastate.AggregateID(id), slastate.SLADefinitionIDIsNil()).Only(ctx)
		require.NoError(t, err)
		require.NotNil(t, info.ResponseDeadline)
		require.NotNil(t, info.ResolutionDeadline)
		assert.True(t, state.ResponseDeadline.Equal(*info.ResponseDeadline))
		assert.True(t, state.ResolutionDeadline.Equal(*info.ResolutionDeadline))
		assert.WithinRange(t, state.ResponseDeadline, start.Add(37*time.Minute), end.Add(37*time.Minute))
		assert.WithinRange(t, state.ResolutionDeadline, start.Add(345*time.Minute), end.Add(345*time.Minute))
		other := createRequest(t, userB, catB.ID)
		b, err := slaSvc.SLAStore().GetState(ctx, tenantB.ID, "service_request", other)
		require.NoError(t, err)
		assert.Positive(t, b.SLADefinitionID)
		t.Logf("request=%d definition=NULL response=%s resolution=%s HTTP=%d data=%s", id, state.ResponseDeadline, state.ResolutionDeadline, w, e.Data)
	})
	t.Run("读取策略出错时兜底时限不能形成绑定", func(t *testing.T) {
		slaSvc.SetConfigResolver(srUnavailablePolicy{})
		id := createRequest(t, userA, catA.ID)
		_, err := slaSvc.SLAStore().GetState(ctx, tenantA.ID, "service_request", id)
		require.True(t, ent.IsNotFound(err))
		w, e := do(t, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d/sla", id), "", userA)
		require.Equal(t, http.StatusOK, w)
		require.Zero(t, e.Code)
		assert.Contains(t, string(e.Data), `"bound":false`)
	})
	t.Run("状态读取失败返回500且恢复后仍可查询绑定", func(t *testing.T) {
		slaSvc.SetConfigResolver(service.NewConfigInheritanceService(client, logger))
		id := createRequest(t, userB, catB.ID)
		path := fmt.Sprintf("/api/v1/service-requests/%d/sla", id)
		state, err := slaSvc.SLAStore().GetState(ctx, tenantB.ID, "service_request", id)
		require.NoError(t, err)
		require.Positive(t, state.SLADefinitionID)
		// 仅中断本次 SLA 查询，保留请求鉴权、数据库记录和下一次真实读取。
		injected := false
		client.SLAState.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
			return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
				if !injected {
					injected = true
					return nil, fmt.Errorf("private-sla-storage-error")
				}
				return next.Query(ctx, q)
			})
		}))
		status, body := do(t, http.MethodGet, path, "", userB)
		require.True(t, injected)
		assert.Equal(t, http.StatusInternalServerError, status)
		assert.Equal(t, common.InternalErrorCode, body.Code)
		assert.NotContains(t, body.Message, "private-sla-storage-error")
		assert.Empty(t, string(body.Data))
		status, body = do(t, http.MethodGet, path, "", userB)
		require.Equal(t, http.StatusOK, status)
		require.Zero(t, body.Code)
		var recovered dto.ServiceRequestSLAResponse
		require.NoError(t, json.Unmarshal(body.Data, &recovered))
		require.True(t, recovered.Bound)
		assert.Equal(t, state.SLADefinitionID, recovered.SLADefinitionID)
	})
}

// srSLAEnvelope 是 { code, message, data } 的解析目标。
type srSLAEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type srUnavailablePolicy struct{}

func (srUnavailablePolicy) GetEffectiveConfig(context.Context, int, int, int, string, string) (*dto.ResolvedConfig, error) {
	return nil, fmt.Errorf("policy unavailable")
}
