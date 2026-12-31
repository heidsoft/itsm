package router

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/connector"
	connectorAlert "itsm-backend/connector/alert"
	"itsm-backend/ent"
	a2uiHandler "itsm-backend/handlers/a2ui"
	accountHandler "itsm-backend/handlers/account"
	"itsm-backend/handlers/ai"
	analyticsHandler "itsm-backend/handlers/analytics"
	applicationHandler "itsm-backend/handlers/application"
	approvalHandler "itsm-backend/handlers/approval"
	approvalChainHandler "itsm-backend/handlers/approval_chain"
	assetHandler "itsm-backend/handlers/asset"
	assignmentSmartHandler "itsm-backend/handlers/assignment_smart"
	auditlogHandler "itsm-backend/handlers/auditlog"
	authHandler "itsm-backend/handlers/auth"
	automationRuleHandler "itsm-backend/handlers/automation_rule"
	bpmnHandler "itsm-backend/handlers/bpmn"
	"itsm-backend/handlers/capability"
	"itsm-backend/handlers/change"
	"itsm-backend/handlers/change_review"
	"itsm-backend/handlers/cloudsignal"
	"itsm-backend/handlers/cmdb"
	domainCommon "itsm-backend/handlers/common"
	connectorHandler "itsm-backend/handlers/connector"
	dashboardHandler "itsm-backend/handlers/dashboard"
	dingtalkHandler "itsm-backend/handlers/dingtalk"
	"itsm-backend/handlers/email_intake"
	escalationMatrixHandler "itsm-backend/handlers/escalation_matrix"
	feishuHandler "itsm-backend/handlers/feishu"
	globalSearchHandler "itsm-backend/handlers/global_search"
	groupHandler "itsm-backend/handlers/group"
	incidentHandler "itsm-backend/handlers/incident"
	"itsm-backend/handlers/knowledge"
	"itsm-backend/handlers/known_error"
	"itsm-backend/handlers/learning"
	marketplaceHandler "itsm-backend/handlers/marketplace"
	mspHandler "itsm-backend/handlers/msp"
	notificationHandler "itsm-backend/handlers/notification"
	onCallHandler "itsm-backend/handlers/on_call"
	"itsm-backend/handlers/operations"
	predictionHandler "itsm-backend/handlers/prediction"
	"itsm-backend/handlers/problem"
	"itsm-backend/handlers/problem_investigation"
	projectHandler "itsm-backend/handlers/project"
	provisioningHandler "itsm-backend/handlers/provisioning"
	rbacHandler "itsm-backend/handlers/rbac"
	releaseHandler "itsm-backend/handlers/release"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/handlers/service_request"
	"itsm-backend/handlers/skill"

	"itsm-backend/handlers/mcp"
	"itsm-backend/handlers/sla"
	slaTemplateHandler "itsm-backend/handlers/sla_template"
	"itsm-backend/handlers/standard_change"
	surveyHandler "itsm-backend/handlers/survey"
	systemConfigHandler "itsm-backend/handlers/systemconfig"
	tenantHandler "itsm-backend/handlers/tenant"
	ticketHandler "itsm-backend/handlers/ticket"
	ticketAttachmentHandler "itsm-backend/handlers/ticket_attachment"
	ticketCategoryHandler "itsm-backend/handlers/ticket_category"
	ticketCommentHandler "itsm-backend/handlers/ticket_comment"
	ticketDependencyHandler "itsm-backend/handlers/ticket_dependency"
	ticketNotificationHandler "itsm-backend/handlers/ticket_notification"
	ticketRatingHandler "itsm-backend/handlers/ticket_rating"
	ticketTagHandler "itsm-backend/handlers/ticket_tag"
	ticketTypeHandler "itsm-backend/handlers/ticket_type"
	ticketViewHandler "itsm-backend/handlers/ticket_view"
	ticketWorkflowHandler "itsm-backend/handlers/ticket_workflow"
	timerHandler "itsm-backend/handlers/timer"
	usersHandler "itsm-backend/handlers/user"
	vectorStoreHandler "itsm-backend/handlers/vector_store"
	vendorHandler "itsm-backend/handlers/vendor"
	wecomHandler "itsm-backend/handlers/wecom"
	workbenchHandler "itsm-backend/handlers/workbench"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.uber.org/zap"
)

// RateLimiterInterface 限流器接口（支持 Redis 和内存实现）
type RateLimiterInterface interface {
	Allow(ctx context.Context, clientIP string) (bool, error)
}

func withIncidentIDParam(handler gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			common.Fail(c, common.ParamErrorCode, "invalid request body")
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewBuffer(body))

		var req struct {
			IncidentID int `json:"incidentId"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			common.Fail(c, common.ParamErrorCode, "invalid request body")
			return
		}
		incidentID := req.IncidentID
		if incidentID == 0 {
			common.Fail(c, common.ParamErrorCode, "incidentId is required")
			return
		}

		c.Params = append(c.Params, gin.Param{Key: "id", Value: strconv.Itoa(incidentID)})
		handler(c)
	}
}

// defaultAppVersion 是未注入 APP_VERSION 时的兜底版本。
//
// Keep in sync with itsm-frontend/package.json、main.go 的 swagger @version、
// handlers/mcp/adapters.go 的 defaultVersion、router/ga_readiness.go 的 GA 版本、
// .env.prod.example、docs/documentation-governance.md、UPGRADE.md 以及 release tag。
// 任何对外暴露版本的端点（/version、/system/config）都必须走 appVersion()，不要
// 各自再写一份字面量 —— 历史上 /system/config 硬编码 "1.6.8"、/version 为 "1.6.9"，
// 2026-11-24 对账时这些字面量已统一到 v1.6.61。
// 守卫：node scripts/check-version-consistency.js --canonical=v1.6.61 --strict
const defaultAppVersion = "1.6.74"

// appVersion 返回当前应用版本：优先取注入的 APP_VERSION，回落到 defaultAppVersion。
func appVersion() string {
	if v := strings.TrimSpace(os.Getenv("APP_VERSION")); v != "" {
		return v
	}
	return defaultAppVersion
}

// RouterConfig 路由配置
type RouterConfig struct {
	JWTSecret string
	Logger    *zap.SugaredLogger
	Client    *ent.Client
	RawDB     *sql.DB
	// ConnectorManager 供能力矩阵做连接器健康探测；为 nil 时跳过该维度，
	// 不会伪造「健康」。
	ConnectorManager *connector.Manager

	// CSRF configuration
	CSRFEnabled bool

	// Redis rate limiter (optional - uses memory fallback if nil)
	RedisRateLimiter RateLimiterInterface

	// Controllers
	ProblemInvestigationHandler  *problem_investigation.Handler
	TicketHandler                *ticketHandler.Handler
	TicketDependencyHandler      *ticketDependencyHandler.Handler
	TicketCommentHandler         *ticketCommentHandler.Handler
	TicketAttachmentHandler      *ticketAttachmentHandler.Handler
	TicketNotificationHandler    *ticketNotificationHandler.Handler
	TicketRatingHandler          *ticketRatingHandler.Handler
	TicketAssignmentSmartHandler *assignmentSmartHandler.Handler
	TicketViewHandler            *ticketViewHandler.Handler
	TicketWorkflowHandler        *ticketWorkflowHandler.Handler
	TicketAutomationRuleHandler  *automationRuleHandler.Handler
	IncidentHandler              *incidentHandler.IncidentHandler
	ApprovalHandler              *approvalHandler.Handler
	BPMNHandler                  *bpmnHandler.Handler

	A2UIHandler      *a2uiHandler.Handler
	DashboardHandler *dashboardHandler.DashboardHandler
	// DashboardConfigStore 承载仪表盘个性化配置（布局/部件/配置）的持久化。
	// nil 表示未装配 —— 此时配置类端点回落内置默认值且写面显式 503。
	DashboardConfigStore DashboardConfigStore

	// Organization & Application
	ApplicationHandler *applicationHandler.Handler
	ProjectHandler     *projectHandler.Handler

	// Ticket related controllers
	TicketCategoryHandler *ticketCategoryHandler.Handler
	TicketTypeHandler     *ticketTypeHandler.Handler

	// CMDB Controllers
	TicketTagHandler *ticketTagHandler.Handler

	// User Handler
	UserHandler *usersHandler.UserHandler

	// Group Handler
	GroupHandler *groupHandler.Handler

	// RBAC and tenant domain handlers
	RBACHandler             *rbacHandler.Handler
	TenantHandler           *tenantHandler.Handler
	MSPHandler              *mspHandler.Handler
	SystemConfigHandler     *systemConfigHandler.Handler
	ApprovalChainHandler    *approvalChainHandler.Handler
	EscalationMatrixHandler *escalationMatrixHandler.Handler
	AuditLogHandler         *auditlogHandler.Handler
	NotificationHandler     *notificationHandler.Handler
	// NotificationDeliveryHandler 暴露通知投递审计读面（失败排查 + 人工重试）。
	// 为 nil 时对应路由不注册，兼容未装配命令总线的测试环境。
	NotificationDeliveryHandler *notificationHandler.DeliveryHandler
	// NotificationChannelHandler 暴露通知渠道诊断（渠道是否装配 / 健康 / 用户目标是否就绪）。
	NotificationChannelHandler *notificationHandler.ChannelHandler
	// OnCallHandler 暴露值班排班管理（此前只有表与权限，没有 HTTP 面）。
	OnCallHandler *onCallHandler.Handler
	// OnCallAcknowledgementHandler 暴露值班确认回执（QA-0303）。
	// 为 nil 时对应路由不注册（回执仓储未装配的部署形态行为不变）。
	OnCallAcknowledgementHandler *onCallHandler.AckHandler

	// Additional domain controllers
	ProvisioningHandler *provisioningHandler.Handler
	AnalyticsHandler    *analyticsHandler.Handler
	PredictionHandler   *predictionHandler.Handler
	ReleaseHandler      *releaseHandler.ReleaseHandler
	AssetHandler        *assetHandler.Handler
	VendorHandler       *vendorHandler.Handler
	SurveyHandler       *surveyHandler.Handler

	// Domain Handlers
	ServiceCatalogHandler *service_catalog.Handler
	ServiceRequestHandler *service_request.Handler
	CMDBHandler           *cmdb.Handler
	// CloudSignalHandler 暴露云监控告警与安全漏洞的读面/本地状态流转/同步健康。
	CloudSignalHandler *cloudsignal.Handler

	ProblemHandler      *problem.Handler
	ChangeHandler       *change.Handler
	ChangeReviewHandler *change_review.Handler
	KnowledgeHandler    *knowledge.Handler
	SLAHandler          *sla.Handler
	SLATemplateHandler  *slaTemplateHandler.Handler
	AIHandler           *ai.Handler
	EmailIntakeHandler  *email_intake.Handler
	// VectorStoreController 提供向量存储（RAG 检索底座）状态查看与连通性测试，
	// 注册 /api/v1/system/vector-store*；为 nil 时路由不注册。
	VectorStoreHandler *vectorStoreHandler.Handler
	CommonHandler      *domainCommon.Handler
	AuthHandler        *authHandler.Handler
	// AccountHandler 提供登录用户对自身账号的自助操作（当前：自助改密）。
	// 与用户管理面分离：管理面由管理员重置他人密码，不校验旧密码。
	AccountHandler *accountHandler.Handler

	// Skill Registry v1
	SkillHandler *skill.Handler

	// Agent Learning Plane（学习控制面：技能版本/数据集/训练任务/候选/评价）。
	// 为 nil 时路由不注册，未启用学习的部署形态行为不变。
	LearningHandler *learning.Handler

	// MCP Handler —— 对外暴露 ITSM 能力的 Model Context Protocol 服务端。
	// 协议面：POST /api/v1/mcp（JSON-RPC 2.0，方法级 dispatch）。
	MCPHandler *mcp.Handler

	// WebSocket Service
	WebSocketService *service.WebSocketService

	// WSNotifyHealth 报告跨进程实时通知通道（Redis 扇出）的状态快照，供
	// /health 与 /healthz 的 wsNotify 字段暴露（QA-0492）。为 nil 时不输出该
	// 字段：未装配扇出的部署与测试夹具保持原有响应形状。
	WSNotifyHealth func() any

	// Global Search
	GlobalSearchHandler *globalSearchHandler.Handler

	// Workbench (统一工作台)
	WorkbenchHandler *workbenchHandler.Handler

	// Standard Change Handler (标准变更模板库)
	StandardChangeHandler *standard_change.Handler

	// Known Error Handler (KEDB)
	KnownErrorHandler *known_error.Handler

	// Connector Controller (连接器/插件/技能市场)
	ConnectorHandler   *connectorHandler.Handler
	AlertHandler       *connectorAlert.Handler
	FeishuHandler      *feishuHandler.Handler
	DingTalkHandler    *dingtalkHandler.Handler
	WeComHandler       *wecomHandler.Handler
	MarketplaceHandler *marketplaceHandler.Handler

	// Ticket Association Service (工单关联服务)
	TicketAssociationService *service.TicketAssociationService
}

// SetupRoutes 设置路由
func SetupRoutes(r *gin.Engine, config *RouterConfig) {
	// Swagger UI：默认关闭，开发环境设 ENABLE_SWAGGER=true 开启（见 .env.dev.example）。
	// 生产环境不应暴露 API 文档，故不在此无条件注册。
	if os.Getenv("ENABLE_SWAGGER") == "true" {
		r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
	}
	// 全局中间件。
	// Logger/Recovery 只在这里装配一次——调用方必须传 gin.New() 的引擎
	// （bootstrap 曾用 gin.Default()，与这里的 Use 叠加导致每个请求记两行日志）。
	r.Use(gin.Logger())
	r.Use(gin.Recovery())
	// Request ID 必须在全局链装配：recovery.go/audit.go 一直在读 "request_id"，
	// 但本注册从未发生，审计行与 LLM 调用归因拿到的一直是空串。
	r.Use(middleware.RequestIDMiddleware())
	r.Use(middleware.CORSMiddleware())
	r.Use(middleware.PrometheusMetricsMiddleware())

	// 未匹配路径/方法的兜底响应。
	// gin 默认对未匹配路径返回 text/plain "404 page not found"，与全站
	// {code,message,data} 信封不一致：前端 httpClient、itsm-cli、MCP 客户端按
	// JSON 解析时会走进"响应结构变更"分支，把「接口不存在」误报成解析失败
	// （与 CHANGELOG 里飞书 doJSON 不判状态码、把 401 报成 decode 失败同类）。
	// 开启 HandleMethodNotAllowed 后，路径存在但动词用错返回 405，而不是
	// 同样伪装成「资源不存在」。
	r.HandleMethodNotAllowed = true
	r.NoRoute(func(c *gin.Context) {
		common.Fail(c, common.NotFoundCode, "接口不存在")
	})
	r.NoMethod(func(c *gin.Context) {
		common.Fail(c, common.MethodNotAllowedCode, "请求方法不被允许")
	})

	// 安全中间件
	// 速率限制：优先使用 Redis 限流器（分布式环境），否则使用内存限流器
	if config.RedisRateLimiter != nil {
		// 使用 Redis 限流器（分布式环境）
		config.Logger.Info("Using Redis-based distributed rate limiter")
		// Redis 故障时使用更严格的本地限制，禁止故障放行（fail-closed）。
		fallbackLimiter := middleware.NewRateLimiter(middleware.DefaultRedisFallbackRateLimitPerMinute, middleware.RateLimitWindow)
		r.Use(middleware.RedisRateLimitMiddlewareWithFallback(
			config.RedisRateLimiter,
			fallbackLimiter,
			config.Logger.Warnw,
		))
	} else {
		// 使用内存限流器（单机环境）
		config.Logger.Warn("Redis rate limiter not configured, using in-memory rate limiter (not suitable for distributed deployment)")
		rateLimit, err := middleware.RateLimitFromEnv(middleware.RateLimitEnv, middleware.DefaultGlobalRateLimitPerMinute)
		if err != nil {
			// 非法限流配置在启动期直接失败，禁止静默回落（fail-fast）。
			config.Logger.Errorw("Invalid rate limit configuration, refusing to start", "error", err)
			panic(err)
		}
		rateLimiter := middleware.NewRateLimiter(rateLimit, middleware.RateLimitWindow)
		r.Use(middleware.RateLimitMiddleware(rateLimiter))
	}

	r.Use(middleware.SecurityHeadersMiddleware())
	r.Use(middleware.SQLInjectionProtectionMiddleware())
	r.Use(middleware.XSSProtectionMiddleware())
	r.Use(middleware.RequestSizeMiddleware(10 * 1024 * 1024)) // 10MB限制

	// 公共路由（无需认证）
	public := r.Group("/api/v1")
	{
		registerBootstrapRoutes(public, config)
		if config.CommonHandler != nil {
			public.POST("/auth/login", middleware.LoginRateLimiter(), config.CommonHandler.Login)
			public.POST("/refresh-token", config.CommonHandler.RefreshToken)
			public.POST("/auth/refresh", config.CommonHandler.RefreshToken)
		}

		// 无需认证的账号自助端点（注册/密码找回/重置）
		if config.AuthHandler != nil {
			public.POST("/auth/register", middleware.LoginRateLimiter(), config.AuthHandler.Register)
			public.POST("/auth/forgot-password", middleware.LoginRateLimiter(), config.AuthHandler.ForgotPassword)
			public.POST("/auth/reset-password", middleware.LoginRateLimiter(), config.AuthHandler.ResetPassword)
			public.POST("/auth/validate-reset-token", middleware.LoginRateLimiter(), config.AuthHandler.ValidateResetToken)
		}

		// CSRF token 获取端点（无需认证）
		if config.CSRFEnabled {
			public.GET("/csrf-token", middleware.CSRFTokenEndpoint(middleware.DefaultCSRFConfig()))
		}

		// 系统状态
		healthPayload := func(c *gin.Context) {
			body := gin.H{"status": "ok", "timestamp": time.Now()}
			// 实时通知通道状态是附加诊断字段（disabled/unavailable/ready/recovering），
			// 不改变 liveness 语义：通道降级不影响 HTTP 服务本身的存活判定。
			if config.WSNotifyHealth != nil {
				body["wsNotify"] = config.WSNotifyHealth()
			}
			c.JSON(200, body)
		}
		public.GET("/health", healthPayload)
		// /healthz 别名，兼容 K8s / 常见探针路径
		public.GET("/healthz", healthPayload)
		public.GET("/readyz", func(c *gin.Context) {
			readiness := checkInitializationReadiness(c.Request.Context(), config.RawDB)
			status := 200
			if !readiness.Ready {
				status = 503
			}
			c.JSON(status, readiness)
		})
		public.GET("/version", func(c *gin.Context) {
			// 统一响应信封 {code,message,data}，前端 httpClient 按 data 解包。
			common.Success(c, gin.H{"version": appVersion(), "build": "release"})
		})

		// Prometheus metrics endpoint.
		//
		// The backend publishes no host port in docker-compose.prod.yml (nginx is
		// the only entrypoint), so /metrics is not reachable from outside the
		// container network. It stays authenticated by default so that adding a
		// port mapping later cannot silently expose metrics.
		//
		// To let Prometheus scrape it, set METRICS_REQUIRE_AUTH=false AND keep the
		// backend unpublished to untrusted networks.
		metricsAuth := r.Group("")
		if os.Getenv("METRICS_REQUIRE_AUTH") == "false" {
			zap.S().Warn("METRICS_REQUIRE_AUTH=false: /metrics is unauthenticated; " +
				"only safe while the backend port is not published to untrusted networks")
		} else {
			metricsAuth.Use(middleware.AuthMiddleware(config.JWTSecret))
		}
		metricsAuth.GET("/metrics", gin.WrapH(promhttp.Handler()))
	}

	// 认证路由（需要JWT）
	auth := r.Group("/api/v1")
	// L3：审计必须是鉴权链的第一道。
	//
	// 旧链序是 Auth → RBAC → CSRF → Tenant → Audit → RequirePermission，
	// 前三道与 TenantMiddleware 都会 c.Abort()：401（令牌失效/爆破）、
	// 403（RBAC 拒绝）、跨租户试探在到达 Audit 之前就结束了，audit_logs
	// 里一条都没有 —— 恰好是最需要留痕的探测行为全部不可追溯。
	// 把 Audit 提到 auth 组首位后，c.Next() 之后的收尾代码在任何 Abort
	// 路径上都会执行；它用 context.Background() 写库，也不依赖请求上下文。
	// tenant 子组继承本组中间件，故不再重复挂载（重复挂载会一笔写两行）。
	auth.Use(middleware.AuditMiddleware(config.Client))
	auth.Use(middleware.AuthMiddleware(config.JWTSecret))
	// RBAC 权限控制中间件：保护所有已认证路由
	auth.Use(middleware.RBACMiddleware(config.Client))
	// CSRF 保护中间件（仅对状态变更请求生效）
	if config.CSRFEnabled {
		csrfConfig := middleware.DefaultCSRFConfig()
		auth.Use(middleware.CSRFProtectionMiddleware(csrfConfig))
	}
	prober := capability.NewProber(config.RawDB, config.Client, config.ConnectorManager, config.Logger)
	// LLM 配置探测：只读配置不拨号（健康检查不应产生 token 费用），未配置时
	// ai 能力的 health 如实降级——深度 AI 在降级路径上跑，矩阵不得照报健康。
	prober.SetLLMConfigured(func() bool {
		cfg := service.LoadLLMConfig()
		// local provider 以本地模型端点为凭据，无需 API Key；其余 provider 必须
		// 配置真实密钥（占位符与空值一律视为未配置），避免 /capabilities 谎报健康。
		if strings.EqualFold(strings.TrimSpace(cfg.Provider), "local") {
			return strings.TrimSpace(cfg.Endpoint) != ""
		}
		return !common.IsPlaceholderSecret(cfg.APIKey)
	})
	auth.GET("/capabilities", capability.NewHandler(prober))
	// GA 就绪检查：跨租户系统级统计，需认证 + system:read 权限。
	auth.GET("/readiness/ga", middleware.RequirePermission("system", "read"), func(c *gin.Context) {
		common.Success(c, buildGAReadiness(c.Request.Context(), config.Client))
	})
	if config.Client != nil {
		operationHandler := operations.NewHandler(operations.NewService(config.Client, service.RecoverInterruptedToolInvocationTx))
		operationRoutes := auth.Group("/admin/operations/commands")
		operationRoutes.Use(middleware.TenantMiddleware(config.Client))
		operationRoutes.Use(middleware.RequirePermission("system", "write"))
		operationRoutes.GET("", operationHandler.List)
		operationRoutes.GET("/:id", operationHandler.Get)
		operationRoutes.POST("/:id/replay", operationHandler.Replay)
		operationRoutes.POST("/:id/cancel", operationHandler.Cancel)
		operationRoutes.POST("/bulk-replay", operationHandler.BulkReplay)
		operationRoutes.POST("/bulk-cancel", operationHandler.BulkCancel)
	}

	if config.Client != nil {
		timerStore := service.NewDBTimerStore(config.Client, zap.S())
		timerSvc := timerHandler.NewService(timerStore)
		timerH := timerHandler.NewHandler(timerSvc)
		timerRoutes := auth.Group("/timers")
		timerRoutes.Use(middleware.TenantMiddleware(config.Client))
		timerRoutes.Use(middleware.RequirePermission("system", "read"))
		timerRoutes.GET("", timerH.List)
		timerRoutes.GET("/stats", timerH.Stats)
		timerRoutes.GET("/:id", timerH.Get)
		// 死信/滞留定时器的运维重驱入口：写操作，且必须独立校验 system:write。
		timerRoutes.POST("/:id/replay", middleware.RequirePermission("system", "write"), timerH.Replay)
	}

	// WebSocket 路由（使用短期票据替代JWT query参数，避免token泄露）
	// 票据流程:
	//   1. 客户端 POST /api/v1/ws/ticket (携带 Authorization header) 获取短期票据
	//   2. 客户端使用 ?ticket=<ticket> 建立 WebSocket 连接
	//   3. 票据验证后立即销毁（一次性使用）
	var wsTicketStore *WSTicketStore
	if config.WebSocketService != nil {
		wsTicketStore = NewWSTicketStore(DefaultWSTicketTTL)

		// 票据颁发端点（需要JWT认证）
		auth.POST("/ws/ticket", func(c *gin.Context) {
			userID, _ := c.Get("user_id")
			tenantID, _ := c.Get("tenant_id")

			ticketStr, err := wsTicketStore.Generate(userID.(int), tenantID.(int))
			if err != nil {
				common.Fail(c, common.InternalErrorCode, "生成票据失败")
				return
			}

			common.Success(c, gin.H{"ticket": ticketStr})
		})

		// WebSocket 连接端点（使用短期票据认证）
		wsGroup := r.Group("/api/v1")
		wsGroup.GET("/ws/notifications", func(c *gin.Context) {
			ticketStr := c.Query("ticket")
			if ticketStr == "" {
				common.Fail(c, common.AuthFailedCode, "缺少认证票据")
				c.Abort()
				return
			}

			userID, tenantID, ok := wsTicketStore.Redeem(ticketStr)
			if !ok {
				common.Fail(c, common.AuthFailedCode, "票据无效或已过期")
				c.Abort()
				return
			}

			config.WebSocketService.HandleWebSocket(c.Writer, c.Request, userID, tenantID)
		})
	}

	// MSP Routes (跨租户，不需要租户中间件)
	SetupMSPRoutes(r, config)

	{
		// 租户中间件。审计已上移到 auth 组首位（见本文件认证路由段），
		// tenant 子组继承该中间件，此处若再挂一次会让每笔写操作落两条审计。
		tenant := auth.Use(middleware.TenantMiddleware(config.Client))

		// ==================== Ticket Categories & Tags ====================
		if config.TicketCategoryHandler != nil {
			SetupTicketCategoryRoutes(tenant.(*gin.RouterGroup), config.TicketCategoryHandler)
		}

		if config.TicketTagHandler != nil {
			SetupTicketTagRoutes(tenant.(*gin.RouterGroup), config.TicketTagHandler)
		}

		// ==================== Tickets ====================
		SetupTicketRoutes(tenant.(*gin.RouterGroup), config)

		// ==================== System Configs ====================
		if config.SystemConfigHandler != nil {
			SetupSystemConfigRoutes(tenant.(*gin.RouterGroup), config.SystemConfigHandler, config.TenantHandler, config.VectorStoreHandler, config.DashboardHandler)
		}

		// ==================== Approval Chains ====================
		if config.ApprovalChainHandler != nil {
			SetupApprovalChainRoutes(tenant.(*gin.RouterGroup), config.ApprovalChainHandler, config.EscalationMatrixHandler)
		}

		// ==================== Incidents ====================
		if config.IncidentHandler != nil {
			SetupIncidentRoutes(tenant.(*gin.RouterGroup), config.IncidentHandler)
		}
		if config.CMDBHandler != nil {
			tenant.GET("/incidents/configuration-items", middleware.RequirePermission("cmdb", "read"), config.CMDBHandler.ListCIs)
		}

		// ==================== Service Catalog & Requests (DDD) ====================
		if config.ServiceCatalogHandler != nil {
			SetupServiceCatalogRoutes(tenant.(*gin.RouterGroup), config.ServiceCatalogHandler)
		}

		if config.ServiceRequestHandler != nil {
			SetupServiceRequestRoutes(tenant.(*gin.RouterGroup), config.ServiceRequestHandler, config.ProvisioningHandler, config.Client)
		}

		// ==================== Problems (DDD) ====================
		if config.ProblemHandler != nil {
			SetupProblemRoutes(tenant.(*gin.RouterGroup), config.ProblemHandler)
		}

		// ==================== Changes (DDD) ====================
		if config.ChangeHandler != nil {
			SetupChangeRoutes(tenant.(*gin.RouterGroup), config.ChangeHandler)
		}

		// ==================== Change Review (变更评审组) ====================
		// 名册管理走 change 权限（评审组属变更管理范畴，变更管理员/管理员已持该权限）。
		// 评审审批流转由审批链引擎（review:REVIEW / review:EREVIEW 解析器）统一驱动，不在此暴露。
		if config.ChangeReviewHandler != nil {
			SetupChangeReviewRoutes(tenant.(*gin.RouterGroup), config.ChangeReviewHandler)
		}

		// ==================== Releases ====================
		if config.ReleaseHandler != nil {
			SetupReleaseRoutes(tenant.(*gin.RouterGroup), config.ReleaseHandler)
		}

		// ==================== Assets ====================
		if config.AssetHandler != nil {
			assetHandler.SetupRoutes(tenant.(*gin.RouterGroup), config.AssetHandler)
		}
		// ==================== CMDB ====================
		if config.CMDBHandler != nil {
			SetupCMDBRoutes(tenant.(*gin.RouterGroup), config)
		}

		// ==================== Cloud Signals (云监控告警 / 安全漏洞) ====================
		if config.CloudSignalHandler != nil {
			SetupCloudSignalRoutes(tenant.(*gin.RouterGroup), config.CloudSignalHandler)
		}

		// ==================== Asset Licenses ====================
		// Licenses are served by the same AssetHandler
		// (no separate handler — routes registered above via SetupRoutes)

		// ==================== Vendors ====================
		if config.VendorHandler != nil {
			SetupVendorRoutes(tenant.(*gin.RouterGroup), config.VendorHandler)
		}

		// ==================== Knowledge Base (DDD) ====================
		if config.KnowledgeHandler != nil {
			SetupKnowledgeRoutes(tenant.(*gin.RouterGroup), config.KnowledgeHandler)
		}

		if config.SLAHandler != nil {
			SetupSLARoutes(tenant.(*gin.RouterGroup), config.SLAHandler)
			// SLA 模板（开箱即用预置模板）
			if config.SLATemplateHandler != nil {
				SetupSLATemplateRoutes(tenant.(*gin.RouterGroup), config.SLATemplateHandler)
			}
		}

		// ==================== AI & Analytics (DDD) ====================
		if config.AIHandler != nil {
			SetupAIRoutes(tenant.(*gin.RouterGroup), config.AIHandler)
		}

		// ==================== Skill Registry v1 ====================
		// 技能管理与调用入口。
		// 路径：
		//   GET    /api/v1/skills                  列表（市场发现）
		//   GET    /api/v1/skills/:code            详情
		//   GET    /api/v1/admin/skills            管理端列表（与市场发现共享 List 实现 + 分页契约）
		//   GET    /api/v1/admin/skills/:code      管理端详情
		//   POST   /api/v1/admin/skills            注册（custom）
		//   PUT    /api/v1/admin/skills/:code      更新
		//   POST   /api/v1/admin/skills/:code/promote  pilot → ga
		//   DELETE /api/v1/admin/skills/:code      禁用
		//   POST   /api/v1/admin/skills/:code/invoke   统一调用入口（ai:read）
		if config.SkillHandler != nil {
			config.SkillHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}
		// ==================== Agent Learning Plane ====================
		// 路径：/api/v1/learning/{skill-versions,datasets,jobs,candidates}
		// 权限：读 ai:read / 写 ai:write / 审批 ai:approve。
		if config.LearningHandler != nil {
			config.LearningHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}
		// ==================== MCP 服务端 ====================
		// 对外暴露 ITSM 能力的 Model Context Protocol 端点。
		// 路径：POST /api/v1/mcp（JSON-RPC 2.0；initialize / tools/list / tools/call）
		// 权限：mcp:read（通道准入）；调用面 mcp:invoke 由服务层按 principal 判定。
		if config.MCPHandler != nil {
			config.MCPHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}
		if config.EmailIntakeHandler != nil {
			config.EmailIntakeHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		// ==================== Common & System (DDD) ====================
		// Audit Logs：审计读面必须始终装配（P2 装配健壮性）。此前注册嵌套在
		// `CommonHandler != nil` 的两层级守卫内（router.go 调用点 + 函数体），
		// 只装配 AuditLogHandler 时路由会静默 404，违反「能力不得静默下线」。
		// SetupAuditLogRoutes 自带 nil 守卫与回退（AuditLogHandler 优先，
		// CommonHandler 兜底），并可安全处理两者全 nil。
		SetupAuditLogRoutes(tenant.(*gin.RouterGroup), config.AuditLogHandler, config.CommonHandler)
		if config.CommonHandler != nil {
			SetupCommonSystemRoutes(r, tenant.(*gin.RouterGroup), config)
		}

		// 自助账号操作（当前：自助改密，校验旧密码）。
		// 此前前端 profile 页调用的 PUT /users/:id/reset-password 后端从未注册，
		// 且那是管理员重置语义（不校验旧密码），不能直接拿来用。
		//
		// 独立于 CommonHandler 装配：能力不得静默下线。此前它嵌在
		// `CommonHandler != nil` 守卫里，只装配 AccountHandler 时改密路由
		// 会静默 404（与审计读面踩过的坑同型）。SetupAccountRoutes 自带 nil 守卫。
		SetupAccountRoutes(r, config.JWTSecret, config.AccountHandler, config.Client)

		// ==================== Problem Investigation ====================
		// 权限说明：investigation/step/root_cause/solution 等资源未在 seeder 中定义，
		// 统一复用已 seeded 且已赋权运营角色的 problem 权限，避免注册后全员 403。
		if config.ProblemInvestigationHandler != nil {
			SetupProblemInvestigationRoutes(tenant.(*gin.RouterGroup), config.ProblemInvestigationHandler)
		}

		// ==================== BPMN ====================
		if config.BPMNHandler != nil {
			config.BPMNHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		// A2UI Ticket Controller (AI-driven UI表单)
		if config.A2UIHandler != nil {
			config.A2UIHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		// Global Search Controller (全局搜索)
		if config.GlobalSearchHandler != nil {
			config.GlobalSearchHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		// ==================== Workbench (统一工作台) ====================
		if config.WorkbenchHandler != nil {
			SetupWorkbenchRoutes(tenant.(*gin.RouterGroup), config.WorkbenchHandler)
		}

		// Standard Change Handler (标准变更模板库)
		if config.StandardChangeHandler != nil {
			config.StandardChangeHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		// Known Error Handler (KEDB)
		if config.KnownErrorHandler != nil {
			config.KnownErrorHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
		}

		if config.MarketplaceHandler != nil {
			config.MarketplaceHandler.RegisterRoutes(tenant.(*gin.RouterGroup))
			// 目录管理（平台上架/下架）走独立权限码 marketplace_catalog:*：
			// marketplace_items 是全局表，租户管理员不能写（详见 internal/authz/catalog.go）。
			config.MarketplaceHandler.RegisterCatalogRoutes(tenant.(*gin.RouterGroup))
		}

		// Connector Controller (连接器/插件/技能市场)
		if config.ConnectorHandler != nil {
			SetupConnectorRoutes(tenant.(*gin.RouterGroup), config.ConnectorHandler)
		}

		if config.AlertHandler != nil {
			SetupAlertRoutes(tenant.(*gin.RouterGroup), config.AlertHandler)
		}

		if config.DashboardHandler != nil {
			SetupDashboardRoutes(tenant.(*gin.RouterGroup), config.DashboardHandler, config.TicketHandler, config.DashboardConfigStore)
		}

		// ==================== Reports 报表 ====================
		if config.DashboardHandler != nil {
			SetupReportsRoutes(tenant.(*gin.RouterGroup), config.DashboardHandler, config.ProblemHandler, config.ChangeHandler, config.CMDBHandler, config.ServiceCatalogHandler)
		}

		// ==================== Surveys 客户满意度调查 ====================
		if config.SurveyHandler != nil {
			SetupSurveyRoutes(tenant.(*gin.RouterGroup), config.SurveyHandler)
		}

		// ==================== On-call 值班排班 ====================
		if config.OnCallHandler != nil {
			SetupOnCallRoutes(tenant.(*gin.RouterGroup), config.OnCallHandler)
		}

		// ==================== On-call 值班确认回执（QA-0303）====================
		if config.OnCallAcknowledgementHandler != nil {
			SetupOnCallAcknowledgementRoutes(tenant.(*gin.RouterGroup), config.OnCallAcknowledgementHandler)
		}

		if config.TicketTypeHandler != nil {
			SetupTicketTypeRoutes(tenant.(*gin.RouterGroup), config.TicketTypeHandler)
		}

		// SSO（OIDC）路由：公开组发起/回调 + r 层自助绑定 + 租户内提供方管理。
		SetupSSORoutes(r, auth, public, tenant.(*gin.RouterGroup), config)
	}

	// 飞书相关路由
	if config.FeishuHandler != nil {
		SetupFeishuRoutes(auth, public, config.FeishuHandler)
	}
	if config.DingTalkHandler != nil {
		config.DingTalkHandler.RegisterRoutes(public)
	}
	if config.WeComHandler != nil {
		config.WeComHandler.RegisterRoutes(public)
	}
}
