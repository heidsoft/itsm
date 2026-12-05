package router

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
	"itsm-backend/handlers/ai"
	assetHandler "itsm-backend/handlers/asset"
	cmdbHandler "itsm-backend/handlers/cmdb"
	domainCommon "itsm-backend/handlers/common"
	groupHandler "itsm-backend/handlers/group"
	notificationHandler "itsm-backend/handlers/notification"
	releaseHandler "itsm-backend/handlers/release"
	systemConfigHandler "itsm-backend/handlers/systemconfig"
	userHandler "itsm-backend/handlers/user"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/migration"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestSetupRoutes_IncidentAIAnalysis_ProductionRouteTenantScopeAndContract(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_incident_ai?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenantA := client.Tenant.Create().SetName("NOC A").SetCode("noc-a").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("NOC B").SetCode("noc-b").SetStatus("active").SaveX(ctx)
	adminA := client.User.Create().SetUsername("noc-a-admin").SetEmail("noc-a-admin@test.com").SetName("NOC A Admin").SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	adminB := client.User.Create().SetUsername("noc-b-admin").SetEmail("noc-b-admin@test.com").SetName("NOC B Admin").SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)
	reporter := client.User.Create().SetUsername("noc-b-user").SetEmail("noc-b@test.com").SetName("NOC B").SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)
	incident := client.Incident.Create().SetIncidentNumber("INC-NOC-001").SetTitle("核心网络中断").SetDescription("核心交换机不可达").SetCategory("network").SetPriority("critical").SetSeverity("critical").SetStatus("new").SetReporterID(reporter.ID).SetTenantID(tenantB.ID).SetDetectedAt(time.Now()).SaveX(ctx)

	logger := zaptest.NewLogger(t).Sugar()
	rca := service.NewRootCauseService(client, logger)
	aiService := ai.NewService(nil, logger, nil, nil, nil, nil, nil, nil, rca, nil)
	aiHandler := ai.NewHandler(aiService)
	const secret = "incident-ai-route-secret"
	r := gin.New()
	SetupRoutes(r, &RouterConfig{JWTSecret: secret, Logger: logger, Client: client, AIHandler: aiHandler})

	request := func(userID, tenantID int) *httptest.ResponseRecorder {
		token, err := middleware.GenerateAccessToken(userID, "noc-admin", "super_admin", tenantID, secret, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/incidents/"+fmt.Sprint(incident.ID)+"/analyze", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	denied := request(adminA.ID, tenantA.ID)
	require.Equal(t, http.StatusNotFound, denied.Code)
	var deniedBody map[string]any
	require.NoError(t, json.Unmarshal(denied.Body.Bytes(), &deniedBody))
	assert.Equal(t, float64(4004), deniedBody["code"])
	assert.NotContains(t, denied.Body.String(), "核心网络中断")

	success := request(adminB.ID, tenantB.ID)
	require.Equal(t, http.StatusOK, success.Code)
	var body struct {
		Code int `json:"code"`
		Data struct {
			IncidentID     int    `json:"incidentId"`
			IncidentNumber string `json:"incidentNumber"`
			AnalysisMethod string `json:"analysisMethod"`
			PromptVersion  string `json:"promptVersion"`
			Degraded       bool   `json:"degraded"`
			DegradedReason string `json:"degradedReason"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(success.Body.Bytes(), &body))
	assert.Zero(t, body.Code)
	assert.Equal(t, incident.ID, body.Data.IncidentID)
	assert.Equal(t, "INC-NOC-001", body.Data.IncidentNumber)
	assert.Equal(t, "heuristic", body.Data.AnalysisMethod)
	assert.Equal(t, "incident-rca-v1", body.Data.PromptVersion)
	assert.True(t, body.Data.Degraded)
	assert.Equal(t, "llm_unavailable_or_invalid", body.Data.DegradedReason)
}

// =====================================================================
// Test Fixtures
// =====================================================================

func setupTestEngine(t *testing.T) (*gin.Engine, *ent.Client) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:router_test?mode=memory&cache=shared&_fk=1")
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret: "test-secret",
		Logger:    logger,
		Client:    client,
		// All controllers nil — only public routes and health should register
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, cfg)
	return r, client
}

// =====================================================================
// Smoke Tests
// =====================================================================

func TestSetupRoutes_NoPanic(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_nopanic?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret: "test-secret",
		Logger:    logger,
		Client:    client,
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() {
		SetupRoutes(r, cfg)
	}, "SetupRoutes should not panic with nil controllers")
}

// TestSetupRoutes_RequestIDMiddlewareAssembled 装配守卫：RequestIDMiddleware
// 曾长期只存在定义、从未挂上全局链，导致 audit/request 归因拿到的 request_id
// 恒为空。任何请求经过真实路由都必须带回 X-Request-Id。
func TestSetupRoutes_RequestIDMiddlewareAssembled(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_reqid?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	require.NotPanics(t, func() {
		SetupRoutes(r, &RouterConfig{JWTSecret: "test-secret", Logger: logger, Client: client})
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/health", nil)
	r.ServeHTTP(rec, req)

	assert.NotEmpty(t, rec.Header().Get("X-Request-Id"), "全局链必须装配 RequestIDMiddleware")

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/api/v1/health", nil)
	req2.Header.Set("X-Request-Id", "assembled-guard-id")
	r.ServeHTTP(rec2, req2)
	assert.Equal(t, "assembled-guard-id", rec2.Header().Get("X-Request-Id"), "调用方自带的 request id 必须原样透传，用于把一次请求的多次 LLM 调用串起来")
}

func TestSetupRoutes_AllControllersNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_allnil?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret: "test-secret",
		Logger:    logger,
		Client:    client,
		// All controller fields nil by default
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() {
		SetupRoutes(r, cfg)
	})

	// Verify public routes registered
	routes := r.Routes()
	routeMap := make(map[string]bool)
	for _, r := range routes {
		routeMap[r.Method+" "+r.Path] = true
	}

	assert.True(t, routeMap["GET /api/v1/health"], "health should be registered")
	assert.True(t, routeMap["GET /api/v1/version"], "version should be registered")
}

// =====================================================================
// Public Endpoint Tests
// =====================================================================

func TestSetupRoutes_HealthEndpoint(t *testing.T) {
	r, client := setupTestEngine(t)
	defer client.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "status")
}

func TestSetupRoutes_ReadinessFailsClosedWithoutInitializationLedger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, &RouterConfig{Logger: zaptest.NewLogger(t).Sugar()})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/readyz", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), `"ready":false`)
}

func TestInitializationReadinessRequiresLatestRegisteredMigration(t *testing.T) {
	readiness := checkInitializationReadiness(context.Background(), nil)
	require.NotEmpty(t, migration.RegisteredMigrations)
	assert.Equal(t, migration.RegisteredMigrations[len(migration.RegisteredMigrations)-1].Version, readiness.RequiredSchemaVersion)
}

func TestSetupRoutes_VersionEndpoint(t *testing.T) {
	r, client := setupTestEngine(t)
	defer client.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/version", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "version")
}

func TestSetupRoutes_GAReadinessEndpoint(t *testing.T) {
	r, client := setupTestEngine(t)
	defer client.Close()

	// Create minimal required data for the readiness check
	ctx := context.Background()
	_, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 端点已移到 auth 组，未认证请求必须返回 401
	req := httptest.NewRequest(http.MethodGet, "/api/v1/readiness/ga", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// =====================================================================
// Nil Controller Guard Tests
// =====================================================================

func TestSetupRoutes_MSPControllerNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_mspnil?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:  "test-secret",
		Logger:     logger,
		Client:     client,
		MSPHandler: nil,
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() { SetupRoutes(r, cfg) })

	routes := r.Routes()
	for _, route := range routes {
		assert.NotEqual(t, "/api/v1/msp/status", route.Path,
			"MSP routes should not be registered when MSPController is nil")
	}
}

func TestSetupRoutes_DashboardHandlerNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_dashnil?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:        "test-secret",
		Logger:           logger,
		Client:           client,
		DashboardHandler: nil,
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() { SetupRoutes(r, cfg) })
}

// 云发现人工补全入口的两条路由必须经真实 SetupRoutes 注册（组级 cmdb:read +
// 写动作 cmdb:write），前端契约与 docs-gate 都以这里注册的 URL 为唯一事实源。
func TestSetupRoutes_CMDBDiscoveryManualCompletionRegistered(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_cmdb_manual_completion?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:   "test-secret",
		Logger:      logger,
		Client:      client,
		CMDBHandler: cmdbHandler.NewHandler(nil),
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, cfg)

	registered := make(map[string]bool)
	for _, route := range r.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/v1/cmdb/discovery/pending-resources",
		"POST /api/v1/cmdb/discovery/pending-resources/:id/register",
	} {
		assert.True(t, registered[want], "%s 应注册", want)
	}
}

func TestSetupRoutes_CMDBControllerNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_cmdbnil?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:   "test-secret",
		Logger:      logger,
		Client:      client,
		CMDBHandler: nil,
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() { SetupRoutes(r, cfg) })
}

func TestSetupRoutes_IncidentHandlerNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_incidentnil?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:       "test-secret",
		Logger:          logger,
		Client:          client,
		IncidentHandler: nil,
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()

	assert.NotPanics(t, func() { SetupRoutes(r, cfg) })
}

func TestSetupRoutes_P1DomainHandlersRegistered(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_p1_handlers?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:           "test-secret",
		Logger:              logger,
		Client:              client,
		CommonHandler:       domainCommon.NewHandler(nil),
		AssetHandler:        assetHandler.NewHandler(assetHandler.NewAssetService(client, logger), assetHandler.NewAssetLicenseService(client, logger), logger),
		GroupHandler:        groupHandler.NewHandler(groupHandler.NewGroupService(client), logger),
		NotificationHandler: notificationHandler.NewHandler(service.NewNotificationService(client), notificationHandler.NewPreferenceService(client, logger), logger),
		UserHandler:         userHandler.NewHandler(service.NewUserService(client, logger), logger),
		ReleaseHandler:      releaseHandler.NewHandler(logger, service.NewReleaseService(client, logger)),
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, cfg)

	want := map[string]bool{
		"GET /api/v1/assets":                   false,
		"GET /api/v1/licenses":                 false,
		"GET /api/v1/groups":                   false,
		"GET /api/v1/users":                    false,
		"GET /api/v1/notifications":            false,
		"GET /api/v1/notification-preferences": false,
		"GET /api/v1/releases":                 false,
	}
	for _, route := range r.Routes() {
		key := route.Method + " " + route.Path
		if _, ok := want[key]; ok {
			want[key] = true
		}
	}
	for route, registered := range want {
		assert.True(t, registered, "%s should be registered through its domain handler", route)
	}
}

// GET /system-configs/init 与 /configs/init 曾按 system_config:read 守卫却整表写入
// 默认安全策略；end_user 持该读权限，一次 GET 即可把 passwordMinLength=8、
// enable2FA=false 落进租户配置。默认配置已由 ListConfigs 懒初始化，路由必须保持缺席。
func TestSetupRoutes_SystemConfigInitWriteSurfaceIsAbsent(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:router_sc_init_removed?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret: "test-secret",
		Logger:    logger,
		Client:    client,
		SystemConfigHandler: systemConfigHandler.NewHandler(
			systemConfigHandler.NewSystemConfigService(client, logger), logger),
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, cfg)

	registered := make(map[string]bool)
	for _, route := range r.Routes() {
		registered[route.Method+" "+route.Path] = true
	}

	for _, gone := range []string{
		"GET /api/v1/system-configs/init",
		"GET /api/v1/configs/init",
	} {
		assert.False(t, registered[gone], "%s 不应注册：GET 不得写配置", gone)
	}

	// 只读与写语义各自归位，确认不是把整组路由一起删掉。
	for _, kept := range []string{
		"GET /api/v1/system-configs",
		"PUT /api/v1/system-configs/:id",
	} {
		assert.True(t, registered[kept], "%s 应仍然注册", kept)
	}
}

func TestSetupRoutes_AuthMiddleware_HealthUnauthenticated(t *testing.T) {
	// Health should be accessible without JWT
	r, client := setupTestEngine(t)
	defer client.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// Should NOT return 401/403 (no auth required for health)
	assert.NotEqual(t, http.StatusUnauthorized, w.Code)
	assert.NotEqual(t, http.StatusForbidden, w.Code)
}

// =====================================================================
// WebSocket Ticket Store
// =====================================================================

func TestWSTicketStore_GenerateAndRedeem(t *testing.T) {
	store := NewWSTicketStore(DefaultWSTicketTTL)
	require.NotNil(t, store)

	ticketStr, err := store.Generate(1, 100)
	require.NoError(t, err)
	require.NotEmpty(t, ticketStr)

	userID, tenantID, ok := store.Redeem(ticketStr)
	assert.True(t, ok, "valid ticket should redeem successfully")
	assert.Equal(t, 1, userID)
	assert.Equal(t, 100, tenantID)

	// One-time use
	_, _, ok = store.Redeem(ticketStr)
	assert.False(t, ok, "ticket should be invalidated after first redemption")

	// Invalid ticket
	_, _, ok = store.Redeem("invalid-ticket")
	assert.False(t, ok, "invalid ticket should fail redemption")
}

func TestWSTicketStore_DifferentUsers(t *testing.T) {
	store := NewWSTicketStore(DefaultWSTicketTTL)

	ticket1, _ := store.Generate(1, 100)
	ticket2, _ := store.Generate(2, 100)

	assert.NotEqual(t, ticket1, ticket2, "different users should get different tickets")

	uid1, _, _ := store.Redeem(ticket1)
	assert.Equal(t, 1, uid1)

	uid2, _, _ := store.Redeem(ticket2)
	assert.Equal(t, 2, uid2)
}

func TestWSTicketStore_ConcurrentGenerate(t *testing.T) {
	store := NewWSTicketStore(DefaultWSTicketTTL)

	done := make(chan string, 10)
	for i := 0; i < 10; i++ {
		go func(userID int) {
			ticket, _ := store.Generate(userID, 1)
			done <- ticket
		}(i)
	}

	tickets := make([]string, 10)
	for i := 0; i < 10; i++ {
		tickets[i] = <-done
	}

	seen := make(map[string]bool)
	for _, ticket := range tickets {
		assert.False(t, seen[ticket], "tickets should be unique")
		seen[ticket] = true
	}
}

func TestWSTicketStore_NilTTL(t *testing.T) {
	// Zero TTL should still work
	store := NewWSTicketStore(0)
	ticket, err := store.Generate(1, 1)
	require.NoError(t, err)
	assert.NotEmpty(t, ticket)
}

// =====================================================================
// RateLimiter Interface
// =====================================================================

func TestRateLimiterInterface(t *testing.T) {
	// Verify RateLimiterInterface can be satisfied by a simple implementation
	var _ RateLimiterInterface = &noopRateLimiter{}
}

type noopRateLimiter struct{}

func (n *noopRateLimiter) Allow(ctx context.Context, clientIP string) (bool, error) {
	return true, nil
}

// =====================================================================
// RouterConfig Zero Value
// =====================================================================

func TestRouterConfig_ZeroValue(t *testing.T) {
	// Verify RouterConfig can be created with zero values
	cfg := &RouterConfig{}

	assert.Empty(t, cfg.JWTSecret)
	assert.Nil(t, cfg.Logger)
	assert.Nil(t, cfg.Client)
	assert.Nil(t, cfg.CMDBHandler)
	assert.Nil(t, cfg.DashboardHandler)
}

// =====================================================================
// Routes exist for legacy compatibility stubs
// =====================================================================

func TestSetupRoutes_LegacyStubs(t *testing.T) {
	// Legacy stubs should return BadRequestCode (400-ish), not 500
	client := enttest.Open(t, "sqlite3", "file:router_legacy?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	logger := zaptest.NewLogger(t).Sugar()

	cfg := &RouterConfig{
		JWTSecret:     "test-secret",
		Logger:        logger,
		Client:        client,
		TenantHandler: nil, // triggers legacy stubs
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, cfg)

	// These paths have stub handlers in the router
	stubPaths := []string{
		"/api/v1/workflows",
		"/api/v1/ticket-types",
		"/api/v1/services",
		"/api/v1/slas",
		"/api/v1/knowledge",
	}

	for _, path := range stubPaths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		// Add auth header to pass through middleware
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		// Should not panic or 500
		assert.NotEqual(t, http.StatusInternalServerError, w.Code, "path %s should not 500", path)
	}
}

func TestSystemConfigStatusEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("APP_VERSION", "contract-test")
	r := gin.New()
	group := r.Group("/api/v1", func(c *gin.Context) {
		c.Set("role", "super_admin")
		c.Set("tenant_id", 1)
		c.Set("client", (*ent.Client)(nil))
	})
	SetupSystemConfigRoutes(group, &systemConfigHandler.Handler{}, nil, nil, nil)

	w := doReq(r, http.MethodGet, "/api/v1/system/config", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Len(t, response, 3)
	require.JSONEq(t, "0", string(response["code"]))
	var data struct {
		Status    string    `json:"status"`
		Version   string    `json:"version"`
		Timestamp time.Time `json:"timestamp"`
	}
	require.NoError(t, json.Unmarshal(response["data"], &data))
	assert.Equal(t, "ok", data.Status)
	assert.Equal(t, "contract-test", data.Version)
	assert.False(t, data.Timestamp.IsZero())
}
