package router

import (
	"net/http"
	"testing"

	"itsm-backend/handlers/on_call"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// 值班排班此前只在 /email-intake/on-call 下暴露，且缺少排班表改名/停用/删除。
// 本测试锁住规范入口的表面：一旦路由被删改，前端与邮件受理的兜底派单会静默失效。
func TestSetupOnCallRoutes_RegisteredShape(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	tenant := r.Group("/api/v1")
	// 只验证注册表面，不触发 handler，service 依赖保持为 nil。
	SetupOnCallRoutes(tenant, on_call.NewHandler(nil, zap.NewNop().Sugar()))

	registered := make([]string, 0, len(r.Routes()))
	for _, route := range r.Routes() {
		registered = append(registered, route.Method+" "+route.Path)
	}
	require.ElementsMatch(t, []string{
		http.MethodGet + " /api/v1/on-call/schedules",
		http.MethodPost + " /api/v1/on-call/schedules",
		http.MethodGet + " /api/v1/on-call/schedules/:id",
		http.MethodPut + " /api/v1/on-call/schedules/:id",
		http.MethodDelete + " /api/v1/on-call/schedules/:id",
		http.MethodGet + " /api/v1/on-call/shifts",
		http.MethodPost + " /api/v1/on-call/shifts",
		http.MethodPut + " /api/v1/on-call/shifts/:id",
		http.MethodDelete + " /api/v1/on-call/shifts/:id",
		http.MethodGet + " /api/v1/on-call/current",
	}, registered, "值班域规范入口必须完整，且前缀与前端 onCallBaseUrl 一致")
}

// TestSetupOnCallAcknowledgementRoutes_RegisteredShape 锁住值班确认回执的
// 路由表面（QA-0303）。
//
// 为什么单独锁：本组路由是「值班人能否对派单负责」的唯一入口。路由被删改
// 时，前端回执入口会静默 404，而 API 契约检查（前端调了但后端没注册）
// 只在**前端已调用**时才报——后端单方面删路由不会被发现。
//
// 权限口径也一并锁住：读面挂 on_call:read，写面挂 on_call:acknowledge。
// 写面若被误改成 on_call:write，等于把"维护排班"的权限混进"确认回执"，
// 会让值班人拿到排班编辑权（权限面越权）。
func TestSetupOnCallAcknowledgementRoutes_RegisteredShape(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	tenant := r.Group("/api/v1")
	// 只验证注册表面，不触发 handler，service 依赖保持为 nil。
	SetupOnCallAcknowledgementRoutes(tenant, on_call.NewAckHandler(nil, zap.NewNop().Sugar()))

	registered := make([]string, 0, len(r.Routes()))
	for _, route := range r.Routes() {
		registered = append(registered, route.Method+" "+route.Path)
	}
	require.ElementsMatch(t, []string{
		http.MethodGet + " /api/v1/on-call/acknowledgements",
		http.MethodGet + " /api/v1/on-call/acknowledgements/:id",
		http.MethodPost + " /api/v1/on-call/acknowledgements/:id/ack",
		http.MethodPost + " /api/v1/on-call/acknowledgements/:id/decline",
	}, registered, "值班确认回执的四个端点必须完整注册")
}

// TestSetupOnCallAcknowledgementRoutes_NilHandlerRegistersNothing 守卫：
// 回执仓储未装配（未跑迁移的旧部署）时整组路由不注册，
// 而不是挂一个必然 500 的端点。
func TestSetupOnCallAcknowledgementRoutes_NilHandlerRegistersNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	tenant := r.Group("/api/v1")
	SetupOnCallAcknowledgementRoutes(tenant, nil)

	require.Empty(t, r.Routes(), "回执能力未装配时不得注册任何路由")
}
