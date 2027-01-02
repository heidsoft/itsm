package bootstrap

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/config"
	"itsm-backend/connector"
	connectorAlert "itsm-backend/connector/alert"
	_ "itsm-backend/connector/builtin/console"
	_ "itsm-backend/connector/builtin/dingtalk"
	_ "itsm-backend/connector/builtin/email"
	_ "itsm-backend/connector/builtin/feishu"
	_ "itsm-backend/connector/builtin/webhook"
	_ "itsm-backend/connector/builtin/wecom"
	"itsm-backend/connector/marketplace"
	connectorVector "itsm-backend/connector/vector"
	connectorHandler "itsm-backend/handlers/connector"
	marketplaceHandler "itsm-backend/handlers/marketplace"
	"itsm-backend/pkg/eventbus"
	marketplaceService "itsm-backend/service/marketplace"

	"itsm-backend/database"
	"itsm-backend/ent"
	"itsm-backend/ent/tenant"
	"itsm-backend/ent/user"
	a2uiHandler "itsm-backend/handlers/a2ui"
	accountHandler "itsm-backend/handlers/account"
	"itsm-backend/handlers/ai"
	analyticsHandler "itsm-backend/handlers/analytics"
	applicationHandler "itsm-backend/handlers/application"
	"itsm-backend/handlers/approval"
	approvalChainHandler "itsm-backend/handlers/approval_chain"
	assetHandler "itsm-backend/handlers/asset"
	assignmentSmartHandler "itsm-backend/handlers/assignment_smart"
	auditlogHandler "itsm-backend/handlers/auditlog"
	authHandler "itsm-backend/handlers/auth"
	automationRuleHandler "itsm-backend/handlers/automation_rule"
	bpmnHandler "itsm-backend/handlers/bpmn"
	"itsm-backend/handlers/change"
	"itsm-backend/handlers/change_review"
	"itsm-backend/handlers/cmdb"
	domainCommon "itsm-backend/handlers/common"
	dingtalkHandler "itsm-backend/handlers/dingtalk"
	"itsm-backend/handlers/email_intake"
	escalationMatrixHandler "itsm-backend/handlers/escalation_matrix"
	feishuHandler "itsm-backend/handlers/feishu"
	globalSearchHandler "itsm-backend/handlers/global_search"
	groupHandler "itsm-backend/handlers/group"
	"itsm-backend/handlers/incident"
	"itsm-backend/handlers/knowledge"
	"itsm-backend/handlers/known_error"
	"itsm-backend/handlers/learning"
	mspHandler "itsm-backend/handlers/msp"
	notificationHandler "itsm-backend/handlers/notification"
	"itsm-backend/handlers/on_call"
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
	"itsm-backend/handlers/sla"
	slaTemplateHandler "itsm-backend/handlers/sla_template"
	"itsm-backend/handlers/standard_change"
	surveyHandler "itsm-backend/handlers/survey"
	systemconfig "itsm-backend/handlers/systemconfig"
	tenantHandler "itsm-backend/handlers/tenant"
	"itsm-backend/handlers/ticket"
	ticketAttachmentHandler "itsm-backend/handlers/ticket_attachment"
	ticketCategoryHandler "itsm-backend/handlers/ticket_category"
	ticketCommentHandler "itsm-backend/handlers/ticket_comment"
	ticketDependencyHandler "itsm-backend/handlers/ticket_dependency"
	ticketNotificationHandler "itsm-backend/handlers/ticket_notification"
	ticketRatingHandler "itsm-backend/handlers/ticket_rating"
	ticketTagHandler "itsm-backend/handlers/ticket_tag"
	ticketTypeHandler "itsm-backend/handlers/ticket_type"
	ticketViewHandler "itsm-backend/handlers/ticket_view"
	"itsm-backend/handlers/ticket_workflow"
	userHandler "itsm-backend/handlers/user"
	vectorStoreHandler "itsm-backend/handlers/vector_store"
	vendorHandler "itsm-backend/handlers/vendor"
	wecomHandler "itsm-backend/handlers/wecom"
	workbenchHandler "itsm-backend/handlers/workbench"
	cloudAlicloud "itsm-backend/infrastructure/cloud/alicloud"
	"itsm-backend/internal/authz"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/knowledgeaccess"
	"itsm-backend/internal/schema"
	"itsm-backend/internal/services"
	"itsm-backend/internal/workerhealth"
	"itsm-backend/internal/wsnotify"
	"itsm-backend/middleware"
	"itsm-backend/migration"
	"itsm-backend/pkg/seeder"
	repository_ticket "itsm-backend/repository/ticket"
	"itsm-backend/router"
	cloudruntime "itsm-backend/service/cloud"
	cloudadapters "itsm-backend/service/cloud/adapters"
	slaEngine "itsm-backend/service/sla"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	// 顶层 handlers 包：聚合 dashboard_handler.go 等遗留 controller 风格 handler
	dashboardpkg "itsm-backend/handlers/dashboard"
)

type Application struct {
	Cfg               *config.Config
	Logger            *zap.SugaredLogger
	DBClient          *ent.Client
	Router            *gin.Engine
	Embedder          service.Embedder
	VectorStore       connectorVector.VectorStore
	LegacyVectorStore *service.VectorStore
	CommandWorker     *commandbus.Worker
	SkillRegistry     *skill.SkillRegistry

	// workerHealth 记录后台任务与关键依赖的真实状态，供 worker 模式健康端点
	// （/healthz、/readyz、/healthz/dependencies）读取；workerHealthRedis 仅用于
	// 依赖探测（Ping），不参与业务读写。
	workerHealth      *workerhealth.Tracker
	workerHealthRedis *redis.Client
	// WSFanout 把 WebSocket 推送经 Redis 扇出到持有客户端连接的进程（QA-0491）。
	// worker 进程投递 in_app 通知时本进程无客户端，必须由 api 进程订阅后再推给连接。
	WSFanout       *wsnotify.Fanout
	ProcessEngine  *service.CustomProcessEngine
	TimerScheduler *service.TimerScheduler

	// ServiceRequestRepo 服务请求仓储（供后台审批链自愈任务使用；路由侧另有独立构造）。
	ServiceRequestRepo service_request.Repository

	// SLAMonitorService / EscalationService 是已完成依赖注入的唯一实例，
	// 同时服务 HTTP 路由与后台定时扫描。后台任务必须复用它们：自行 new 私有副本
	// 会缺少 slaStore（CheckSLAViolations 每轮 fail closed 返回 503）、
	// alertService（预警/告警计数恒 0）和 notificationSvc（升级不发通知）。
	SLAMonitorService *service.SLAMonitorService
	EscalationService *escalationMatrixHandler.EscalationService

	// DiscoveryScheduler 消费 discovery_sources.schedule，为到期来源排上发现任务。
	// 与 HTTP 路由共用同一个 cmdb.Service，调度不会产出「有 job 无命令」的任务。
	DiscoveryScheduler   *cmdb.DiscoveryScheduler
	CertificationService *cmdb.CICertificationService

	// CloudSignal 云监控告警 / 安全漏洞的后台同步与自动建单桥。
	CloudSignal *cloudSignalRuntime

	// MarketplaceService 提供 auto_upgrade 的执行者。此前 auto_upgrade 只有写入路径
	// （安装时落库、界面可勾），没有任何代码读取它，是个假开关；
	// 后台升级 pass 是它唯一的消费者，必须复用路由侧同一个实例（共享连接器/技能运行态注入）。
	MarketplaceService *marketplaceService.Service

	// OnCallAckDispatcher 是值班确认回执的派单接线与超时升级入口。
	// 后台 worker 必须复用路由侧这个实例（同一仓储 / 审计 sink）——
	// 自行 new 私有副本会让"确认"与"超时升级"各写一套状态机。
	OnCallAckDispatcher *on_call.AckDispatcher

	// backgroundWG 跟踪由 startBackgroundTasks 启动的所有后台 goroutine。
	// 在 Stop() 中等待它们退出，避免应用关闭时强制杀死进行中的任务。
	backgroundWG sync.WaitGroup
}

// makeSequenceDBSyncFn 构造 Redis 序列的 DB 播种函数。
// 支持 key 格式：
//   - sequence:ticket:<tenantID>:<YYYYMM>   -> 当月最大 ticket_number 按租户
//   - sequence:incident:<YYYYMM>            -> 当月最大 incident_number 全局（唯一约束不含租户）
//
// 必须使用原生 SQL：
//  1. Ent 全局软删拦截器 (database/softdelete.go) 会给所有 Query 附加
//     DeletedAtIsNil()，但已软删记录的编号仍占用物理唯一约束，播种若忽略
//     它们会撞号；
//  2. 原生 SQL 与唯一约束视角完全一致（含软删记录）。
//
// 返回 DB 当前最大尾号；SequenceService 用 SETNX 播种该值后首次 INCR 即 max+1。
func makeSequenceDBSyncFn(db *sql.DB, logger *zap.SugaredLogger) func(key string) (int64, error) {
	// 尾号解析：取末段 "-" 之后的数字
	parseSeq := func(number string) int64 {
		if idx := strings.LastIndex(number, "-"); idx >= 0 && idx+1 < len(number) {
			var seq int64
			if _, err := fmt.Sscanf(number[idx+1:], "%d", &seq); err == nil {
				return seq
			}
		}
		return 0
	}

	queryMax := func(query string, args ...interface{}) (int64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var maxNum string
		err := db.QueryRowContext(ctx, query, args...).Scan(&maxNum)
		if err != nil {
			if sql.ErrNoRows == err {
				return 0, nil
			}
			return 0, err
		}
		if maxNum == "" {
			return 0, nil
		}
		return parseSeq(maxNum), nil
	}

	return func(key string) (int64, error) {
		// 注意：fmt.Sscanf 不支持 %04d 宽度语义（%d 会贪婪吞掉整个 202608），
		// 必须按固定长度手动切分
		if strings.HasPrefix(key, "sequence:incident:") {
			ym := strings.TrimPrefix(key, "sequence:incident:")
			if len(ym) != 6 {
				return 0, fmt.Errorf("invalid incident sequence key: %s", key)
			}
			year, month := ym[:4], ym[4:]
			prefix := fmt.Sprintf("INC-%s%s-", year, month)
			// incident_number 为全局唯一约束，跨租户取最大；原生 SQL 含软删记录
			return queryMax(
				`SELECT incident_number FROM incidents `+
					`WHERE incident_number LIKE $1 AND incident_number IS NOT NULL AND incident_number != '' `+
					`ORDER BY incident_number DESC LIMIT 1`,
				prefix+"%",
			)
		}

		// sequence:ticket:<tenantID>:<YYYYMM>
		if parts := strings.Split(key, ":"); len(parts) == 4 && parts[0] == "sequence" && parts[1] == "ticket" {
			tenantID, ym := parts[2], parts[3]
			if len(ym) != 6 {
				return 0, fmt.Errorf("invalid ticket sequence key: %s", key)
			}
			prefix := fmt.Sprintf("TKT-%s%s-", ym[:4], ym[4:])
			tid, err := strconv.Atoi(tenantID)
			if err != nil {
				return 0, fmt.Errorf("invalid tenant id in sequence key: %s", key)
			}
			return queryMax(
				`SELECT ticket_number FROM tickets `+
					`WHERE tenant_id = $1 AND ticket_number LIKE $2 AND ticket_number IS NOT NULL AND ticket_number != '' `+
					`ORDER BY ticket_number DESC LIMIT 1`,
				tid, prefix+"%",
			)
		}

		// sequence:ci:<YYYYMM> —— ci_number 是全局唯一约束（不含 tenant_id），
		// 跨租户取最大；原生 SQL 绕过 Ent 拦截器，把已退役（scrapped）的 CI 也算进去，
		// 否则 Redis 重置后会从 1 重新发号，撞上存量编号
		if parts := strings.Split(key, ":"); len(parts) == 3 && parts[0] == "sequence" && parts[1] == "ci" {
			ym := parts[2]
			if len(ym) != 6 {
				return 0, fmt.Errorf("invalid ci sequence key: %s", key)
			}
			prefix := fmt.Sprintf("CI-%s%s-", ym[:4], ym[4:])
			return queryMax(
				`SELECT ci_number FROM configuration_items `+
					`WHERE ci_number LIKE $1 AND ci_number IS NOT NULL AND ci_number != '' `+
					`ORDER BY ci_number DESC LIMIT 1`,
				prefix+"%",
			)
		}

		logger.Warnw("Unsupported sequence key, skip DB sync", "key", key)
		return 0, fmt.Errorf("unsupported sequence key: %s", key)
	}
}

// prepareRolePermissionTenantMigration upgrades installations created before
// role_permissions became tenant-scoped. Ent cannot add a required column to a
// populated table directly, so the compatibility step adds it as nullable and
// derives each value from the authoritative roles table first. Ent then applies
// the final NOT NULL contract in Schema.Create.
func prepareRolePermissionTenantMigration(
	ctx context.Context,
	db *sql.DB,
	logger *zap.SugaredLogger,
) error {
	if db == nil {
		return nil
	}

	var tableExists bool
	if err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.tables
			WHERE table_schema = current_schema()
			  AND table_name = 'role_permissions'
		)
	`).Scan(&tableExists); err != nil {
		return fmt.Errorf("inspect role_permissions table: %w", err)
	}
	if !tableExists {
		return nil
	}

	var columnExists bool
	if err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'role_permissions'
			  AND column_name = 'tenant_id'
		)
	`).Scan(&columnExists); err != nil {
		return fmt.Errorf("inspect role_permissions.tenant_id: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin role_permissions tenant migration: %w", err)
	}
	defer tx.Rollback()

	if !columnExists {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE role_permissions ADD COLUMN tenant_id BIGINT`); err != nil {
			return fmt.Errorf("add role_permissions.tenant_id: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE role_permissions AS rp
		SET tenant_id = r.tenant_id
		FROM roles AS r
		WHERE rp.role_id = r.id
		  AND rp.tenant_id IS NULL
	`); err != nil {
		return fmt.Errorf("backfill role_permissions.tenant_id: %w", err)
	}

	var unresolved int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM role_permissions WHERE tenant_id IS NULL`,
	).Scan(&unresolved); err != nil {
		return fmt.Errorf("verify role_permissions.tenant_id: %w", err)
	}
	if unresolved > 0 {
		return fmt.Errorf(
			"cannot enforce role_permissions.tenant_id: %d rows have no matching tenant-scoped role",
			unresolved,
		)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit role_permissions tenant migration: %w", err)
	}
	logger.Infow("role permission tenant migration prepared", "column_existed", columnExists)
	return nil
}

func NewApplication() *Application {
	// 1. 初始化配置
	cfg, err := config.LoadConfig()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// 2. 初始化日志系统
	logger := initLogger(&cfg.Log)
	// zap.S() 全局日志器默认 no-op；auth/rbac/tenant 等安全拒绝路径直接用 zap.S()，必须接线才落盘。
	zap.ReplaceGlobals(logger)
	sugar := logger.Sugar()
	middleware.SetLogger(sugar)
	LogDefaultCredentialRisks(
		GuardRuntimeCredentials(cfg.Deployment.Mode, cfg.JWT.Secret, cfg.Database.Password),
		sugar,
	)

	// 3. 生产权限必须以数据库为唯一事实来源并在缺失时 fail closed。
	// 只有显式 development/test/local 环境允许使用开发期硬编码回退。
	configurePermissionMode(resolveEnvironment())

	if err := ValidateWebStartupConfig(cfg); err != nil {
		log.Fatalf("Unsafe web startup configuration: %v", err)
	}

	// 3. 初始化数据库连接（带 RLS 装饰器，默认 off 模式=透明）
	client, err := database.InitDatabaseWithRLS(&cfg.Database, &cfg.RLS, sugar)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}

	// Web 运行时读面：软删过滤显式注册一次（11 个 deleted_at 实体 + CI 的 scrapped）。
	// 清单只在 database/softdelete.go 维护，由 softdelete_test.go 校验覆盖度与单点装配；
	// init/seed/provision/migrate 不经过这里，保持全量可见。
	database.RegisterSoftDeleteInterceptors(client)

	// 6. 初始化服务层 & 控制器
	// 这部分代码量较大，为了简化，我们先在这里进行组装，后续可以进一步拆分为 wires / container

	// 初始化业务服务层
	ticketSLAService := service.NewTicketSLAService(client, sugar)
	// SLA 统一引擎 + 持久化 store（双写阶段）
	unifiedSLAEngine := slaEngine.NewEngine(nil)
	slaStore := slaEngine.NewStore(client, unifiedSLAEngine)
	ticketSLAService.SetSLAStore(slaStore)
	auditLogService := auditlogHandler.NewAuditLogService(client, sugar)
	ticketTypeService := service.NewTicketTypeService(client, sugar)
	ticketTagService := service.NewTicketTagService(client)
	surveyService := surveyHandler.NewSurveyService(client, sugar)
	slaTemplateService := slaTemplateHandler.NewSLATemplateService(client, sugar)
	ticketDependencyService := ticketDependencyHandler.NewTicketDependencyService(client, sugar)
	ticketCommentService := ticketCommentHandler.NewTicketCommentService(client, sugar)
	ticketAttachmentService := ticketAttachmentHandler.NewTicketAttachmentService(client, sugar)
	ticketNotificationService := service.NewTicketNotificationService(client, sugar)
	ticketRatingService := ticketRatingHandler.NewTicketRatingService(client, sugar)
	ticketViewService := ticketViewHandler.NewTicketViewService(client, sugar)
	ticketAssignmentRuleService := service.NewTicketAssignmentRuleService(client, sugar)
	ticketAssignmentService := service.NewTicketAssignmentService(client, sugar)
	ticketAssignmentSmartService := service.NewTicketAssignmentSmartService(client, sugar, ticketAssignmentService, ticketAssignmentRuleService)
	incidentService := service.NewIncidentService(client, sugar, ticketSLAService)
	incidentMonitoringService := service.NewIncidentMonitoringService(client, sugar)
	incidentAlertingService := service.NewIncidentAlertingService(client, sugar)
	rootCauseAnalysisService := service.NewRootCauseAnalysisService(client)
	// handler 未在此注入时 router 的 nil 守卫会静默跳过整组路由
	applicationHTTPHandler := applicationHandler.NewHandler(applicationHandler.NewApplicationService(client))
	projectHTTPHandler := projectHandler.NewHandler(projectHandler.NewProjectService(client))
	incidentRepo := incident.NewEntRepository(client)
	// SLA 暂停/恢复的权威实现，供工单/事件 handler 域调用。
	slaMonitorService := service.NewSLAMonitorService(client, sugar)
	slaMonitorService.SetNotificationService(ticketNotificationService)
	slaMonitorService.SetSLAStore(slaStore)
	incidentHandlerService := incident.NewService(incidentRepo, client, incidentService, incidentMonitoringService, incidentAlertingService, rootCauseAnalysisService, slaMonitorService, sugar)
	incidentHandler := incident.NewHandler(incidentHandlerService)

	// 初始化 Redis 序列服务（用于工单编号生成）
	// 如果 Redis 不可用，使用数据库回退方案
	var sequenceService *service.SequenceService
	ss := service.NewSequenceService(
		cfg.Redis.Host,
		cfg.Redis.Port,
		cfg.Redis.Password,
		cfg.Redis.DB,
		sugar,
	)
	if ss != nil {
		sequenceService = ss
		// 注册 DB 同步函数：Redis 序列被清空（重启/淘汰）后从 DB 最大编号播种，
		// 避免从 1 重新计数撞上历史唯一编号。
		// 用独立 *sql.DB + 原生 SQL：需读取含软删记录的物理最大编号，与唯一
		// 约束视角一致，绕过 Ent 软删拦截器
		if seqDB, derr := database.InitDB(&cfg.Database); derr == nil {
			ss.SetDBQueryFunc(makeSequenceDBSyncFn(seqDB, sugar))
			sugar.Infow("Redis sequence service initialized successfully with DB sync")
		} else {
			sugar.Warnw("Sequence DB sync unavailable, will start from 1 on Redis reset", "error", derr)
		}
	} else {
		sugar.Warnw("Redis sequence service not available, will use database fallback for ticket number")
	}

	// 初始化 EventBus 事件总线
	eventBus, err := eventbus.NewWatermillEventBus(&cfg.Redis, sugar)
	if err != nil {
		sugar.Fatalw("Failed to initialize event bus", "error", err)
	}
	eventbus.SetGlobalEventBus(eventBus)
	sugar.Infow("Event bus initialized successfully")

	// BPMN 子服务（必须在 TicketService 之前创建）
	processBindingService := service.NewProcessBindingService(client)
	processEngine := service.NewCustomProcessEngine(client, sugar)
	processTriggerService := service.NewProcessTriggerService(client, processEngine)
	processResolver := service.NewProcessResolver(client, processBindingService)
	commandRegistry := commandbus.NewRegistry()
	if err := commandbus.ValidateStorage(context.Background(), client); err != nil {
		sugar.Fatalw("Operational command storage is not ready; run the bootstrap migration first", "error", err)
	}
	workflowCommandHandler := service.NewWorkflowStartCommandHandler(client, processTriggerService, processResolver, sugar)
	if err := commandRegistry.Register(commandbus.CommandStartBPMN, workflowCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register workflow command handler", "error", err)
	}
	customProcessEngine, ok := processEngine.(*service.CustomProcessEngine)
	if !ok {
		sugar.Fatal("Custom BPMN process engine is required for durable ServiceTask execution")
	}
	if err := commandRegistry.Register(commandbus.CommandExecuteBPMNServiceTask, customProcessEngine.HandleBPMNServiceTaskCommand); err != nil {
		sugar.Fatalw("Failed to register BPMN ServiceTask command handler", "error", err)
	}
	workerOwner, _ := os.Hostname()
	if workerOwner == "" {
		workerOwner = "itsm-api"
	}
	commandWorker := commandbus.NewWorker(client, commandRegistry, sugar, workerOwner)
	incidentService.EnableWorkflowOutbox()
	incidentService.EnableRulesOutbox()
	bpmnVersionService := service.NewBPMNVersionService(client, sugar)

	// 工单仓储层（V2 Repository 模式）
	ticketRepoImpl := repository_ticket.NewEntRepository(client, sugar)
	// 注入序列服务（用于 Redis 工单号生成）
	ticketRepoImpl.SetSequenceService(sequenceService)
	// 注入原生数据库连接（用于事务性编号生成）
	ticketRepoImpl.SetRawDB(database.GetRawDB())

	// Connector Manager / Registry / Market —— 连接器/插件/技能市场基础设施
	connectorManager := connector.NewManager(connector.Default(), sugar)
	alertRegistry := connectorAlert.Default()
	alertConfigPath := os.Getenv("ALERT_SOURCE_CONFIG")
	if alertConfigPath == "" {
		alertConfigPath = "etc/alert-sources/prometheus-alertmanager.yaml"
	}
	if alertConfig, loadErr := connectorAlert.LoadConfigFile(alertConfigPath); loadErr != nil {
		sugar.Warnw("Alert source config was not loaded", "path", alertConfigPath, "error", loadErr)
	} else if alertConfig.Enabled {
		if _, exists := alertRegistry.Get(alertConfig.Source); !exists {
			alertRegistry.Register(func() connectorAlert.AlertSource {
				return connectorAlert.NewWebhookAlertSource(alertConfig)
			})
		}
	}
	connectorMarket := marketplace.New()
	// 注入 ent client：Send/Test 需按 manifest 声明的 required_permissions 校验调用方，
	// 判定走 middleware.HasResourcePermission 单一真源（与 skill handler 同构）。
	connectorHandler := connectorHandler.NewHandler(connectorManager, connector.Default(), connectorMarket, sugar, client)
	connectorHandler.SetAuditRecorder(domainCommon.NewEntRepository(client))
	alertHandler := connectorAlert.NewHandler(alertRegistry, connectorManager, client, alertDevelopmentMode())
	connectorEncryptionKey := os.Getenv("CONNECTOR_CONFIG_ENCRYPTION_KEY")
	if connectorEncryptionKey == "" {
		if resolveEnvironment() == "production" || os.Getenv("GIN_MODE") == "release" {
			log.Fatal("CONNECTOR_CONFIG_ENCRYPTION_KEY is required in production")
		}
		connectorEncryptionKey = "development-connector-key-" + cfg.JWT.Secret
		sugar.Warn("CONNECTOR_CONFIG_ENCRYPTION_KEY is not set; development fallback uses JWT secret")
	}
	connectorStore, connectorStoreErr := connector.NewPersistentConfigStore(client, connectorEncryptionKey)
	if connectorStoreErr != nil {
		sugar.Fatalw("Failed to initialize connector config store", "error", connectorStoreErr)
	}
	// 持久化 store 必须注入到实际承接路由的 handler：注错到无路由挂载的对象时 h.store 为 nil，
	// Provision/Revoke 静默跳过落库，配置重启即丢。
	connectorHandler.SetPersistentStore(connectorStore)
	if persistedConfigs, loadErr := connectorStore.LoadAll(context.Background()); loadErr != nil {
		sugar.Warnw("Failed to reload persisted connector configs", "error", loadErr)
	} else {
		for _, persistedConfig := range persistedConfigs {
			if provisionErr := connectorManager.Provision(context.Background(), persistedConfig); provisionErr != nil {
				sugar.Errorw("Failed to rehydrate connector", "tenant", persistedConfig.TenantID, "name", persistedConfig.Name, "error", provisionErr)
			}
		}
	}
	emailOutboundCommandHandler := email_intake.NewOutboundCommandHandler(client, connectorManager)
	if err := commandRegistry.Register(commandbus.CommandSendIntakeEmail, emailOutboundCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register email intake outbound handler", "error", err)
	}

	// WS hub 必须先于通知投递 handler 装配：in_app 通知在事务提交后按
	// userID 单播推送，若此处不注入，前端虽能建连却永远收不到业务消息。
	wsService := service.NewWebSocketService(sugar)

	// 跨进程 WebSocket 通知扇出（QA-0491）：in_app 通知由 command-worker 在
	// worker 进程投递，而客户端连接只存在于 api 进程——两个进程的 hub 各自
	// 独立，直接推 worker 的本地 hub 客户端永远收不到。改用 wsFanout：配置了
	// Redis 时经频道广播由持有连接的进程订阅投递；未配置 Redis 时退化为仅
	// 本进程投递（单进程 all 部署与既有行为一致）。已配置但暂时不可达时不再
	// 永久降级：订阅与发布探测在后台按指数退避重建（QA-0492）。
	wsFanout := wsnotify.New(wsService.GetHub(), newWSFanoutRedisClient(cfg, sugar), sugar)

	// 通知 / 审批 / SLA / 自动化 / 序列服务（V2 子服务）
	notificationCommandHandler := service.NewNotificationDeliveryCommandHandler(client, connectorManager, sugar, wsFanout)
	if err := commandRegistry.Register(commandbus.CommandDeliverNotification, notificationCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register notification command handler", "error", err)
	}
	ticketNotificationService.EnableOutbox()
	// EnableTxOutbox 启用事务入箱：工单创建、SLA 违规/预警、变更审批的业务事务内
	// 调用 Notify*Tx 才能与主表「同生同死」。未启用时 Tx 方法 fail-closed，避免静默
	// 回退到 client 路径造成主表与通知行分离提交。
	ticketNotificationService.EnableTxOutbox()
	ticketAutomationRuleService := service.NewTicketAutomationRuleService(client, sugar)
	// 「智能分配」/「发送通知」两类自动化规则动作依赖注入后才生效：executeActions
	// 的 auto_assign / send_notification 分支都在 nil 检查之后执行，漏注入时规则保存
	// 成功、页面显示已启用，却既不分配也不通知且无任何日志（「测试注入 ≠ 生产装配」
	// 盲区，与 r97 SetEmailService 同构）。这里复用上方已构造的同一实例完成装配。
	ticketAutomationRuleService.SetAssignmentService(ticketAssignmentService)
	ticketAutomationRuleService.SetNotificationService(ticketNotificationService)
	ticketAutomationCommandHandler := service.NewTicketAutomationCommandHandler(ticketAutomationRuleService)
	if err := commandRegistry.Register(commandbus.CommandExecuteTicketRules, ticketAutomationCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register ticket automation command handler", "error", err)
	}
	ticketFeishuCommandHandler := service.NewTicketFeishuSyncCommandHandler(client, connectorManager, sugar)
	if err := commandRegistry.Register(commandbus.CommandSyncTicketFeishu, ticketFeishuCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register ticket feishu command handler", "error", err)
	}

	// Share the legacy configuration/history service; submission is retired.
	approvalService := service.NewApprovalService(client, sugar)
	// V2 工单服务（构造函数注入）
	ticketService := service.NewTicketService(&service.TicketServiceConfig{
		Repository:            ticketRepoImpl,
		Client:                client,
		Logger:                sugar,
		NotificationService:   ticketNotificationService,
		ApprovalService:       approvalService,
		AutomationRuleService: ticketAutomationRuleService,
		SLAService:            ticketSLAService,
		ProcessTriggerService: processTriggerService,
		ProcessResolver:       processResolver,
		ConnectorManager:      connectorManager,
	})
	ticketService.EnableWorkflowOutbox()
	ticketRepo := ticket.NewEntRepository(ticketRepoImpl, client)
	ticketHandlerService := ticket.NewService(ticketRepo, ticketService, slaMonitorService, sugar)
	ticketHandler := ticket.NewHandler(ticketHandlerService)
	// 显式注入 *sql.DB，让 dashboardRepository 内 AVG/FILTER/CTE 复杂聚合走真实连接；
	// 不再依赖全局 rawDB 兜底，便于测试隔离与多连接池演进。
	dashboardService := service.NewDashboardServiceWithDB(client, database.GetRawDB(), sugar)
	dashboardHandler := dashboardpkg.NewDashboardHandler(dashboardService, sugar)
	ticketService.EnableSideEffectOutbox()
	_ = sequenceService // V2 内部通过 Repository.GenerateTicketNumber 使用 sequence；保留为运行时上下文依赖

	// TicketAssociationService 工单关联服务
	ticketAssociationService := service.NewTicketAssociationService(client)

	// 为 IncidentService 注入原生数据库连接（incident_number_seq 单一号源发号）
	incidentService.SetRawDB(database.GetRawDB())

	// problemService and changeService removed - using Handlers with domain services instead

	// Release & Asset Management Services
	releaseService := service.NewReleaseService(client, sugar)
	releaseService.EnableWorkflowOutbox()
	assetService := assetHandler.NewAssetService(client, sugar)
	assetLicenseService := assetHandler.NewAssetLicenseService(client, sugar)
	// CMDB Services
	ciTypeService := service.NewCITypeService(client, sugar)
	// 注入原生连接：删除类型时要把**已退役**的 CI 也算作「外键占用」。
	// Ent 读拦截器会自动过滤 scrapped，只走 Ent 会让预检少算、随后撞 23503。
	ciTypeService.SetRawDB(database.GetRawDB())
	ciAttributeDefinitionService := service.NewCIAttributeDefinitionService(client, sugar)
	ciHistoryService := service.NewCIHistoryService(client, sugar)
	ciTagService := service.NewCITagService(client, sugar)
	configurationItemService := service.NewConfigurationItemService(client, sugar, ciHistoryService, ciTagService)
	ciRelationshipService := service.NewCIRelationshipService(client, sugar)
	importExportService := service.NewCMDBImportExportService(client, sugar, configurationItemService, ciTagService)
	if err := commandRegistry.Register(commandbus.CommandProcessCMDBImport, importExportService.HandleImportCommand); err != nil {
		sugar.Fatalw("Failed to register CMDB import command handler", "error", err)
	}
	if err := commandRegistry.Register(commandbus.CommandProcessCMDBExport, importExportService.HandleExportCommand); err != nil {
		sugar.Fatalw("Failed to register CMDB export command handler", "error", err)
	}
	savedViewService := cmdb.NewCMDBSavedViewService(client, sugar)
	// LLM/Embedding/VectorStore
	var embedder service.Embedder
	if cfg.LLM.Provider == "openai" || cfg.LLM.Provider == "" {
		embedder = service.NewOpenAIEmbedderWithConfig(cfg.LLM.APIKey, cfg.LLM.Endpoint, cfg.LLM.Model)
	} else {
		embedder = service.NewOpenAIEmbedder()
	}

	// Create LLM Gateway for AI services
	llmConfig := service.LoadLLMConfig()
	// LLM 属于可选增强能力：未配置或为占位符时核心 ITSM 照常启动，
	// AI 能力通过 /api/v1/capabilities 如实申报降级；真实密钥只输出 MaskSecret 脱敏值。
	if degraded, production := llmStartupDegraded(resolveEnvironment(), os.Getenv("GIN_MODE"), llmConfig.APIKey); degraded {
		if production {
			sugar.Errorw("LLM API Key 未配置或为占位符，AI 能力降级为禁用；核心 ITSM 正常启动",
				"provider", llmConfig.Provider, "api_key", common.MaskSecret(llmConfig.APIKey))
		} else {
			sugar.Warnw("LLM API Key 未配置或为占位符，AI 功能将降级为禁用",
				"provider", llmConfig.Provider, "api_key", common.MaskSecret(llmConfig.APIKey))
		}
	} else {
		sugar.Infow("LLM API Key 已配置",
			"provider", llmConfig.Provider, "api_key_masked", common.MaskSecret(llmConfig.APIKey))
	}
	llmProvider := service.NewProviderFromConfig(llmConfig)
	// Token limiter guards against runaway prompt cost. Default 4000 rune-tokens/request
	// (roughly matches most model context windows). Override via llm.token_cap.
	tokenCap := llmConfig.TokenCap
	if tokenCap <= 0 {
		tokenCap = 4000
	}
	llmLimiter := service.NewTokenCapLimiter(tokenCap)
	sugar.Infow("LLM token limiter wired", "capacity_runes_per_request", tokenCap)
	// 网关级可观测性：每次 LLM 调用（成功/限流/失败）都会写入 ai_llm_calls，
	// 供 /api/v1/ai/metrics 输出真实的 avg_response_time_seconds。
	llmObserver := service.NewLLMObserver(database.GetRawDB(), sugar)
	llmGateway := service.NewLLMGateway(llmProvider, llmLimiter, llmObserver, llmConfig.Provider)
	// 租户月度 token 配额（AIQuotaService）：数据源是既有 ai_llm_calls 计量，
	// 不新建表。配额/单价经环境变量配置（ITSM_AI_TOKEN_MONTHLY_QUOTA /
	// ITSM_AI_TOKEN_PRICE_PER_1K 等），未配置 = 不限制但 metrics 如实报
	// quotaConfigured=false。注入点有两个：网关（执行闸，超限拒绝）与遥测服务
	// （读面，metrics 携带用量/告警/成本）——同一个实例，读写一处配置。
	aiQuotaService := service.NewAIQuotaService(database.GetRawDB())
	llmGateway.SetAIQuotaService(aiQuotaService)
	if snap := aiQuotaService.Snapshot(); snap.MonthlyCap > 0 {
		sugar.Infow("AI tenant token quota wired",
			"monthly_cap", snap.MonthlyCap,
			"warn_ratio", snap.WarnRatio,
			"price_per_1k", snap.PricePer1K,
			"cost_configured", snap.CostConfigured)
	} else {
		sugar.Infow("AI tenant token quota NOT configured (unlimited); set ITSM_AI_TOKEN_MONTHLY_QUOTA to enable")
	}
	a2uiService := service.NewA2UITicketService(llmGateway)

	vectorStore := service.NewVectorStore(database.GetRawDB())
	ragService := service.NewRAGServiceWithAutoConfig(client, vectorStore, embedder, sugar)
	// 本体增强检索：识别 query 中的业务实体（TKT-/INC-/REL- 编号、CI 名称），
	// 沿 CMDB/工单关系做 1 跳扩展，注入 AI 回答的上下文与引用源。
	ontologyService := service.NewOntologyService(client, sugar)
	ragService.SetOntologyService(ontologyService)
	vectorCtx, vectorCancel := context.WithTimeout(context.Background(), 5*time.Second)
	pluggableVectorStore, vectorErr := connectorVector.NewFromEnvironment(vectorCtx)
	vectorCancel()
	if vectorErr != nil {
		sugar.Warnw("vector store initialization failed; RAG keeps database keyword fallback", "error", vectorErr)
	} else {
		ragService.SetVectorStore(pluggableVectorStore)
		sugar.Infow("pluggable vector store initialized")
	}
	aiTelemetryService := service.NewAITelemetryService(database.GetRawDB())
	// metrics 读面附带配额用量与成本口径（与网关共用同一配额实例）。
	aiTelemetryService.SetAIQuotaService(aiQuotaService)

	// 同步初始化：向量扩展检测与 vectors 表准备。
	// 使用带超时的 context，避免 pgvector 不可用时阻塞整个启动流程。
	// 初始化失败时仅记录告警并继续——RAG 功能会自动降级为关键字搜索。
	// 在 RAG 请求处理路径中，VectorStore 自身也会在首次查询时再次尝试初始化
	// 并缓存状态，因此这里阻塞启动是安全的。
	initCtx, initCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := vectorStore.EnsureExtension(initCtx); err != nil {
		sugar.Warnw("pgvector 扩展未就绪，RAG功能降级为关键字搜索", "error", err)
	} else {
		sugar.Infow("pgvector 存储已就绪")
	}
	initCancel()
	knowledgeVectorCommandHandler := knowledge.NewVectorIndexCommandHandler(client, ragService)
	if err := commandRegistry.Register(commandbus.CommandSyncKnowledgeVector, knowledgeVectorCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register knowledge vector sync command handler", "error", err)
	}

	// 向量存储管理台：只读状态视图 + 连通性测试（配置本身仍由 VECTOR_STORE_CONFIG 部署级管理）

	// 控制器依赖
	// QA-0506：透传 ticketSLAService，规则引擎动作内构造的 IncidentService 才能同事务收口 SLA
	//（此前传 nil，规则驱动的取消/状态变更不落 sla_states）。
	incidentRuleEngine := service.NewIncidentRuleEngine(client, sugar, ticketSLAService)
	incidentService.SetRuleEngine(incidentRuleEngine)
	incidentRulesCommandHandler := service.NewIncidentRulesCommandHandler(client, incidentRuleEngine)
	if err := commandRegistry.Register(commandbus.CommandExecuteIncidentRules, incidentRulesCommandHandler.Handle); err != nil {
		sugar.Fatalw("Failed to register incident rules command handler", "error", err)
	}
	incidentAlertingService.SetConnectorManager(connectorManager)
	incidentAlertCommandHandler := service.NewIncidentAlertDeliveryCommandHandler(incidentAlertingService)
	if incidentAlertCommandHandler != nil {
		if err := commandRegistry.Register(commandbus.CommandDeliverIncidentAlert, incidentAlertCommandHandler.Handle); err != nil {
			sugar.Fatalw("Failed to register incident alert delivery command handler", "error", err)
		}
	}
	analyticsService := service.NewAnalyticsService(client, sugar)
	// 管理者统一服务质量视图聚合器（2026-10-23）：dashboard 概览 + analytics
	// 工单统计合成一次请求的管理视图；qualityReportService 自身可容忍 analytics
	// 缺省（块缺省显式可见），dashboard 在上方恒已装配。
	qualityReportService := service.NewServiceQualityReportService(dashboardService, analyticsService)
	dashboardHandler.SetServiceQualityService(qualityReportService)
	predictionService := service.NewPredictionService(client, sugar)
	slaForecastSkill := sla.NewSLAForecastSkill(client, llmGateway, sugar)
	// 市场服务
	marketplaceSvc := marketplaceService.NewService(client, sugar)
	marketplaceSvc.SetConnectorManager(connectorManager)
	marketplaceHTTPHandler := marketplaceHandler.NewHandler(marketplaceSvc)

	// Guidance sidecar for constrained JSON generation
	guidanceURL := os.Getenv("GUIDANCE_URL")
	if guidanceURL == "" {
		guidanceURL = "http://localhost:8091"
	}
	guidanceClient := service.NewGuidanceClient(guidanceURL, sugar)

	triageService := service.NewTriageServiceWithGuidanceAndSugaredLogger(llmGateway, guidanceClient, sugar)

	rootCauseService := service.NewRootCauseService(client, sugar)
	// RCA 依赖 gateway：未注入时 AnalyzeTicket / SummarizeTicket 静默走 canned 模板而不是 LLM。
	rootCauseService.SetGateway(llmGateway)
	// LLM/Embedding/VectorStore

	// AI Tools
	toolRegistry := service.NewToolRegistry(ragService, incidentService, configurationItemService, client)
	// 审批通过的写工具走 durable command 执行：进程退出或队列拥塞不再丢失调用。
	toolExecutor := service.NewToolExecutor(client, toolRegistry, sugar)
	if err := commandRegistry.Register(commandbus.CommandExecuteAITool, toolExecutor.HandleCommand); err != nil {
		sugar.Fatalw("Failed to register AI tool execution command handler", "error", err)
	}
	// 写工具（create_ticket/update_ticket/create_ticket_type）需要领域服务支撑；ticketService 已就绪，此处注入。
	toolRegistry.SetTicketService(ticketService)
	// CMDB 关系类工具（get_ci/get_ci_relationships/create_ci_relationship/delete_ci_relationship/get_ci_impact）需要 CIRelationshipService
	toolRegistry.SetCIRelationshipService(ciRelationshipService)
	// 影响分析 AI 解释服务（可选注入；LLM/Redis 任意缺失 → fail-open 不影响主流程）
	impactExplainer := service.NewImpactExplanationService(llmGateway, llmConfig.Model, nil, sugar)
	toolRegistry.SetImpactExplainer(impactExplainer)

	// General Notification Service & Controller
	notificationService := service.NewNotificationService(client)
	// Notification and preference services share the notification domain handler.
	notificationPreferenceService := notificationHandler.NewPreferenceService(client, sugar)
	notificationHTTPHandler := notificationHandler.NewHandler(notificationService, notificationPreferenceService, sugar)
	// 投递审计读面：直接读 notification_deliveries（由 commandbus 投递处理器写入），
	// 并提供失败重试入队。没有它，运维无法回答「为什么这条通知没发出去」。
	notificationDeliveryHandler := notificationHandler.NewDeliveryHandler(client, sugar)
	// 渠道诊断：把「渠道是否装配 / 是否健康 / 用户目标是否就绪」合成一次只读查询。
	// 与投递审计配合，覆盖「没收到通知」的两类根因（发失败 vs 发不出去）。
	notificationChannelHandler := notificationHandler.NewChannelHandler(client, connectorManager, sugar)

	// Ticket Workflow Service & Handler
	ticketWorkflowService := service.NewTicketWorkflowService(client, sugar)
	ticketWorkflowService.SetConnectorManager(connectorManager)
	// SLA 收口接线：详情页 /tickets/workflow/resolve 必须与列表页
	// /tickets/:id/resolve 一样在同一事务内把 sla_states 收口到 resolved，
	// 否则两条入口水位不齐（sla_states 永久停留 active，违约判定与解决率失真）。
	ticketWorkflowService.SetSLARecorder(service.NewTicketWorkflowServiceSLARecorder(slaMonitorService))
	ticketWorkflowHandler := ticket_workflow.NewHandler(ticketWorkflowService, database.GetRawDB(), sugar)

	// 终态流程收口接线：handlers/ticket 的关闭路径（列表页 POST /tickets/:id/close、
	// PUT /tickets/:id/status）必须与详情页 /tickets/workflow/close 一样终止关联
	// BPMN 实例。不接线时它只会 Warnw 并退回「只改状态」，正是 F1 的分叉；
	// 这里在 ticketWorkflowService 构造之后补上，两者创建顺序本就如此。
	ticketHandlerService.SetWorkflowTerminator(ticketWorkflowService)

	// Ticket Automation Rule Controller (service 已于 131 行预创建并注入 V2)
	// Set notification service dependencies
	ticketService.SetNotificationService(ticketNotificationService)
	ticketCommentService.SetNotificationService(ticketNotificationService)
	ticketRatingService.SetNotificationService(ticketNotificationService)

	rootCauseAnalysisService.SetGateway(llmGateway)
	rootCauseAnalysisService.SetLogger(sugar)
	// 事件转问题必须绑 SLA：漏这一行时 slaSvc 恒为 nil，绑定被静默跳过，
	// 「问题管理页新建问题」有 sla_states 行而「事件详情页转问题」没有，
	// GET /problems/:id/sla 对后者恒 bound=false —— 同一实体两套事实。
	// 与 problemServiceDomain.SetSLAService（下文）共用同一个 ticketSLAService 实例，
	// 保证两条创建路径走同一份定义匹配与同一份计时口径。
	rootCauseAnalysisService.SetSLAService(ticketSLAService)
	approvalHandler := approval.NewHandler(approvalService)

	// ProblemController and ChangeController removed - using Handlers instead
	// CMDB ProductionService（原 controller.CMDBController，已迁入 handlers/cmdb）
	cmdbProductionService := cmdb.NewProductionService(sugar, ciTypeService, ciAttributeDefinitionService, configurationItemService, ciRelationshipService, ciHistoryService, ciTagService, importExportService, savedViewService)
	// AI-Native：本体自描述端点（/cmdb/ontology）暴露 AI 工具面（含按租户动态 ci_type 枚举）
	cmdbProductionService.SetToolRegistry(toolRegistry)
	// ci_number 发号器：优先 Redis 序列（与事件编号同机制），无 Redis 时 DB 兜底
	configurationItemService.SetSequenceService(sequenceService)
	configurationItemService.SetRawDB(database.GetRawDB())

	// Release & Asset Management Handlers
	releaseHTTPHandler := releaseHandler.NewHandler(sugar, releaseService)
	assetHTTPHandler := assetHandler.NewHandler(assetService, assetLicenseService, sugar)

	bpmnWorkflowHandler := bpmnHandler.NewWorkflowHandler(processEngine, bpmnVersionService)
	bpmnTemplateService := service.NewBPMNTemplateService(client, logger)

	// BPMN Process Trigger Handler (processBindingService/processTriggerService 已于 119-122 行预创建并注入 V2)
	configInheritanceService := service.NewConfigInheritanceService(client, sugar)
	// 审批策略在工单创建触发的 TriggerApproval 中消费统一域配置服务
	// （configType=approval_workflow / configKey=工单类型 / approval_required）。
	approvalService.SetConfigResolver(configInheritanceService)
	// SLA 策略同样消费统一域配置服务（configType=sla_policy / configKey=工单类型），
	// 继承链与审批共用单一 ConfigInheritanceService，不建平行 SLA 配置引擎。
	ticketSLAService.SetConfigResolver(configInheritanceService)
	bpmnProcessTriggerHandler := bpmnHandler.NewProcessTriggerHandler(processTriggerService, processBindingService, configInheritanceService)

	// BPMN Dashboard Handler (监控仪表盘)
	bpmnMetricsService := service.NewBPMNMetricsService(client, sugar)
	bpmnAuditService := service.NewBPMNAuditService(client, sugar)
	bpmnTenantService := service.NewBPMNTenantService(client, sugar)
	bpmnSlaService := service.NewBPMNSLAService(client, sugar)
	bpmnDashboardHandler := bpmnHandler.NewDashboardHandler(bpmnMetricsService, bpmnAuditService, bpmnTenantService, bpmnSlaService)

	// BPMN Monitoring Service & Handler（监控 + 完整执行轨迹时间线）
	bpmnMonitoringService := service.NewBPMNMonitoringService(client, bpmnAuditService, sugar)
	bpmnMonitoringHandler := bpmnHandler.NewMonitoringHandler(bpmnMonitoringService)
	// BPMN AI Generator Service & Handler (AI驱动的流程生成)
	// Timer Store 必须在部署服务之前创建：流程部署时注册 Timer Start Event 依赖它。
	timerStore := newRuntimeTimerStore(client, sugar)
	bpmnDeploymentService := service.NewBPMNDeploymentServiceWithTimerStore(client, timerStore, sugar)
	// 版本激活/回滚同样必须同步 start timer 时间表（P1⑤）。
	bpmnVersionService.SetTimerStore(timerStore)
	bpmnAIGeneratorService := service.NewBPMNAIGeneratorService(llmGateway, bpmnDeploymentService, bpmnTemplateService)
	bpmnAIGeneratorHandler := bpmnHandler.NewAIGeneratorHandler(bpmnAIGeneratorService)
	bpmnTemplateCatalog := service.NewBPMNWorkflowTemplateCatalog(database.GetRawDB())
	bpmnAIGeneratorService.SetTemplateCatalog(bpmnTemplateCatalog)
	bpmnTemplateHandler := bpmnHandler.NewWorkflowTemplateHandler(bpmnTemplateCatalog)

	// BPMN Lint Handler（流程校验真源：设计器校验按钮与 AI 生成后自动 Lint 共用）
	bpmnLintHandler := bpmnHandler.NewLintHandler(service.NewBPMNLintService())
	// BPMN Inventory Handler（存量待办盘点：管理面只读，不含自动迁移）
	bpmnInventoryHandler := bpmnHandler.NewInventoryHandler(client, service.BuildPendingWorkflowInventory)
	bpmnHTTPHandler := bpmnHandler.NewHandler(
		bpmnWorkflowHandler,
		bpmnProcessTriggerHandler,
		bpmnDashboardHandler,
		bpmnMonitoringHandler,
		bpmnAIGeneratorHandler,
		bpmnTemplateHandler,
		bpmnLintHandler,
		bpmnInventoryHandler,
	)

	// A2UI Ticket Controller (AI-driven UI表单)

	// Global Search Controller (全局搜索)

	// Standard Change Handler (标准变更模板库)

	// Known Error Handler (KEDB)
	knownErrorService := known_error.NewService(client)
	knownErrorHandler := known_error.NewHandler(knownErrorService, sugar)

	// Connector Manager / Registry / Market —— 连接器/插件/技能市场基础设施
	// Feishu 连接器控制器
	feishuSyncService := feishuHandler.NewFeishuSyncService(client, sugar)
	// 飞书侧删任务会关工单：必须与工单域一样终止关联 BPMN 实例，否则关了单
	// 实例还在 running，待办完成后沿 ticket_general_flow 的回环继续造新待办
	// （F1 在连接器域的同一条分叉）。
	feishuSyncService.SetWorkflowTerminator(ticketWorkflowService)
	// 入站建单后的分诊建议只写决策底账（accepted=NULL），由操作者经
	// PATCH /ai/audit-logs/:id 人工确认；绝不自动改工单字段。
	feishuSyncService.SetInboundAdvisors(triageService, aiTelemetryService)
	inboundDedup := connector.NewInboundDeduper(client, 5*time.Minute)
	feishuHTTPHandler := feishuHandler.NewHandler(connectorManager, feishuSyncService, marketplaceSvc, sugar)
	feishuHTTPHandler.SetInboundDedup(inboundDedup)
	feishuHTTPHandler.SetAuditRecorder(domainCommon.NewEntRepository(client))
	dingtalkHTTPHandler := dingtalkHandler.NewHandler(connectorManager, inboundDedup, sugar)
	dingtalkHTTPHandler.SetAuditRecorder(domainCommon.NewEntRepository(client))
	wecomHTTPHandler := wecomHandler.NewHandler(connectorManager, inboundDedup, sugar)
	wecomHTTPHandler.SetAuditRecorder(domainCommon.NewEntRepository(client))

	// Set process trigger service for workflow integration (after processTriggerService is declared)
	ticketService.SetProcessTriggerService(processTriggerService)
	incidentService.SetProcessTriggerService(processTriggerService)
	// release 域起流只走 outbox（EnableWorkflowOutbox 已启用），此处仍注入
	// trigger service：未启用 outbox 的组装（单测/灰度回退）才走兼容触发路径。
	releaseService.SetProcessTriggerService(processTriggerService)

	// 初始化模板并部署默认流程
	// 多租户语义:默认流程模板与流程绑定是每租户的基础设施,
	// 部署到所有 active 租户,而不是硬编码 tenant_id=1。
	common.GoSafe(func() {
		ctx := context.Background()
		tenants, err := client.Tenant.Query().
			Where(tenant.StatusEQ("active")).
			All(ctx)
		if err != nil {
			sugar.Errorw("Failed to query tenants for BPMN template deployment", "error", err)
			return
		}
		for _, t := range tenants {
			if _, err := bpmnTemplateService.LoadAndDeployTemplates(ctx, t.ID); err != nil {
				sugar.Warnw("Failed to deploy BPMN templates", "tenant_id", t.ID, "error", err)
			}
			if err := processBindingService.InitDefaultBindings(ctx, t.ID); err != nil {
				sugar.Warnw("Failed to init default process bindings", "tenant_id", t.ID, "error", err)
			}
		}
	}, common.GoSafeOptions{Logger: sugar, TaskName: "bpmn-template-bootstrap-deploy"})

	// Domain: Service Catalog (DDD)
	scRepo := service_catalog.NewEntRepository(client)
	scService := service_catalog.NewService(scRepo, sugar)
	scHandler := service_catalog.NewHandler(scService)

	// Domain: CMDB (DDD)
	cmdbRepo := cmdb.NewEntRepository(client)
	cloudAdapterRegistry := cloudruntime.NewRegistry()
	// 统一装配点：新增厂商适配器只改 service/cloud/adapters，不要把
	// Register 调用散落到启动流程里（散落之后「到底注册了谁」只能靠全局搜索，
	// 漏一个provider 的表现是所有发现任务静默失败）。
	cloudadapters.RegisterAll(cloudAdapterRegistry, sugar)
	tenantSecretResolver := cloudruntime.NewConfigTenantSecretResolver(cfg.CloudDiscovery.TenantSecrets)
	// Job 级发现执行器：消费 `cmdb.cloud_discovery.run` 出箱命令（payload 携带
	// discoveryJobId），按 discovery_jobs 状态机认领/推进/写结果。
	// 旧 Runner.RunAll（全账号直写 CI、绕过 jobs/results/CloudResource）不再是生产路径。
	// CI 回写走 service.ConfigurationItemService，保住发号、历史与属性校验。
	discoveryCIProjector := cmdb.NewDiscoveryCIProjector(cmdbRepo, configurationItemService, configurationItemService, sugar)
	discoveryJobExecutor := cmdb.NewDiscoveryJobExecutor(cmdbRepo, cloudAdapterRegistry, tenantSecretResolver, discoveryCIProjector, sugar)
	if err := commandRegistry.Register(commandbus.CommandRunCMDBCloudDiscovery, discoveryJobExecutor.Handle); err != nil {
		sugar.Fatalw("Failed to register CMDB cloud discovery worker", "error", err)
	}
	cmdbServiceDomain := cmdb.NewServiceWithDiscoveryRuntime(cmdbRepo, cmdbProductionService, sugar, cmdb.DiscoveryRuntime{
		Adapters:                cloudAdapterRegistry,
		CredentialResolverReady: tenantSecretResolver != nil,
		WorkerReady:             discoveryJobExecutor != nil,
		CIProjector:             discoveryCIProjector,
	})
	// 治理看板的属性级完整率需要「该 CI 类型要哪些必填属性」。注入
	// ConfigurationItemService（它转发的就是 CIAttributeValidator.RequiredAttributes，
	// 与 CreateCI/UpdateCI/上线门禁共用同一份查询）——不另写一份「哪些属性必填」。
	cmdbServiceDomain.WithCIRequirementReader(configurationItemService)
	cmdbHandler := cmdb.NewHandler(cmdbServiceDomain)
	// 数据认证任务（CMDB Health / Compliance）：谁在何时确认某 CI 仍准确。
	// 单次确认落一条 ci_certification_tasks 记录并可回滚（同事务同步 CI 冗余字段），
	// 治理看板的确认新鲜度读 CI 上的 last_confirmed_at。
	certificationService := cmdb.NewCICertificationService(client, sugar)
	cmdbHandler.SetCertificationHandler(cmdb.NewCICertificationHandler(
		certificationService, sugar,
	))
	// 云发现调度器：消费 discovery_sources.schedule。此前该字段全仓无消费者，
	// 运维填了 cron 既不生效也无任何反馈，云发现只能手动点。
	// 调度走 Service.CreateDiscoveryJob（job 落库与命令入队同事务），
	// 时区按 tenants.timezone 解释（cron 语义是租户本地时间）。
	discoveryLocationFor := func(ctx context.Context, tenantID int) *time.Location {
		return service.LoadTenantLocation(ctx, client, tenantID)
	}
	cmdbHandler.SetScheduleLocationResolver(discoveryLocationFor)
	discoveryScheduler := cmdb.NewDiscoveryScheduler(cmdbRepo, cmdbServiceDomain, sugar)
	discoveryScheduler.SetLocationResolver(discoveryLocationFor)

	// 云信号同步：告警/漏洞按租户轮询，P1/P2 告警自动建事件。
	// reporter 未配置时告警照常落库，只是不建单；能力状态在 sync-state 上可见，
	// 不用「0 条结果」冒充成功。
	cloudSignalRuntime := newCloudSignalRuntime(
		database.GetRawDB(),
		cmdbCloudAccountSource{repo: cmdbRepo},
		incidentService,
		cfg.CloudSignal.AutomationReporterID,
		tenantSecretResolver,
		sugar,
	)
	if cloudSignalRuntime != nil && cfg.CloudSignal.AutomationReporterID <= 0 {
		sugar.Warnw("cloud alert bridge disabled: CLOUD_SIGNAL_AUTOMATION_REPORTER_ID is not set")
	}

	wireAlertPromotion(cfg, alertHandler, client, incidentService, ticketService, ticketAssociationService, inboundDedup, sugar)

	// Approval Chain Service（供服务请求审批链求值引擎消费）
	approvalChainService := service.NewApprovalChainService(client, sugar)
	// 将审批链求值器注入 BPMN Service Task handler（配置与编排分离）
	customProcessEngine.SetApprovalChainResolver(service.NewApprovalChainResolverAdapter(client, sugar, approvalChainService))
	mspAllocationService := mspHandler.NewMSPAllocationService(client, sugar)
	// 升级矩阵落 system_configs（key=escalation.matrix）：纯内存态会导致
	// PUT /escalation-matrices 返回成功后重启即丢配置，多副本之间也不共享。
	escalationMatrixService := escalationMatrixHandler.NewEscalationMatrixServiceWithStore(
		sugar,
		escalationMatrixHandler.NewSystemConfigEscalationMatrixStore(client, sugar),
	)
	vendorService := vendorHandler.NewVendorService(client, sugar)
	provisioningService := service.NewProvisioningService(client, sugar)
	// 真实交付走租户云账号 + secret:// 引用（cloud_discovery.tenant_secrets）。
	// 未配置账号/凭据时任务 fail closed，不会静默退回 Stub 造假成功。
	provisioningService.SetProvider(cloudAlicloud.NewECSProvider(sugar))
	provisioningService.SetCloudRuntime(tenantSecretResolver)
	provisioningTaskCommandHandler := service.NewProvisioningTaskCommandHandler(provisioningService)
	if provisioningTaskCommandHandler != nil {
		if err := commandRegistry.Register(commandbus.CommandExecuteProvisioningTask, provisioningTaskCommandHandler.Handle); err != nil {
			sugar.Fatalw("Failed to register provisioning task command handler", "error", err)
		}
	}
	ticketCategoryService := ticketCategoryHandler.NewTicketCategoryService(client)

	// Domain: Service Request (DDD)
	srRepo := service_request.NewEntRepository(client)
	srService := service_request.NewService(srRepo, scRepo, cmdbRepo, client, sugar, approvalChainService, service_request.WithApprovalBridge(service.NewBPMNApprovalBridge(client, sugar)))
	srService.EnableWorkflowOutbox()
	// 交付后收口副作用（SLA 首响/解决、流程作业推进）失败时入队幂等补偿命令，
	// 由既有 Command Worker 重试并复用 handlers/operations 的 dead_letter 运营重放入口。
	if err := commandRegistry.Register(commandbus.CommandFinalizeServiceRequestDelivery, srService.HandleFinalizeDeliveryFollowups); err != nil {
		sugar.Fatalw("Failed to register service request delivery finalize command handler", "error", err)
	}
	// SLA 注入（2026-10-21 统一绑定落地）：服务请求创建即按 service_request 类型绑定
	// sla_states；装配缺失时降级为无 SLA 绑定，不阻断创建。
	srService.SetSLAService(ticketSLAService)
	srHandler := service_request.NewHandler(srService)

	// 交付完成后的联动：SR 承接 SLA 与流程作业收口，CMDB 承接配置项投影。
	// 两者都在交付事务提交后回调，失败只留痕，不回滚已发生的交付。
	provisioningService.SetDeliveryListener(srService)
	provisioningService.SetCIProjector(cmdb.NewProvisioningCIProjector(cmdbRepo, configurationItemService, sugar))

	// Domain: Incident (DDD)
	// IncidentHandler 在应用装配阶段注入（见本函数早段的 incident.NewService/NewHandler），
	// 路由由 router.SetupIncidentRoutes 注册（router/router.go）。

	// Domain: Problem (DDD)
	problemRepo := problem.NewEntRepository(client)
	problemServiceDomain := problem.NewService(problemRepo, client, ticketService, sugar, service.NewBPMNApprovalBridge(client, sugar)) // 受指人校验复用 ticketService.ValidateAssignee（同租户+在职），与 datascope 写权限互补
	// SLA 注入（2026-10-21 GA 阻断项落地）：问题创建即按 problem 服务类型绑定
	// sla_states，resolved/closed 时打解决时间戳。装配缺失时问题域降级为无 SLA
	// 绑定，不阻断创建。
	problemServiceDomain.SetSLAService(ticketSLAService)
	problemHandler := problem.NewHandler(problemServiceDomain)

	// Problem Investigation Service & Handler（问题调查/RCA/解决方案/知识沉淀）
	problemInvestigationService := service.NewProblemInvestigationService(database.GetRawDB(), client, sugar)
	problemInvestigationHandler := problem_investigation.NewHandler(sugar, problemInvestigationService)

	// Domain: Change (DDD)
	changeRepo := change.NewEntRepository(client, database.GetRawDB())
	changeServiceDomain := change.NewService(changeRepo, client, sugar, approvalChainService, change.WithApprovalBridge(service.NewBPMNApprovalBridge(client, sugar)), change.WithApprovalChainCloser(service.CloseChangeApprovalChains))
	stdChangeService := standard_change.NewService(client, changeServiceDomain)
	standardChangeHandler := standard_change.NewHandler(stdChangeService, sugar)
	changeHandler := change.NewHandler(changeServiceDomain)
	// 统一服务质量视图的问题/变更统计块：两域 service 此刻才可用（装配守卫见 quality_sources_test.go，缺失时响应块静默缺省）。
	wireQualityDomainStats(qualityReportService, problemServiceDomain, changeServiceDomain)

	// 变更评审组名册 handler（审批流转由审批链引擎 review: 解析器驱动，handler 仅管名册）
	changeReviewService := change_review.NewChangeReviewService(client, sugar)
	changeReviewHandler := change_review.NewHandler(changeReviewService, sugar)

	// Analytics & Prediction Controllers

	// Domain: Knowledge (DDD)
	knowledgeRepo := knowledge.NewEntRepository(client)
	// 问题→知识沉淀闭环（2026-10-22）：知识仓储同时注入问题域做沉淀目标。
	// 放在知识域装配之后是因为 knowledgeRepo 在此处才创建（声明顺序所限）。
	problemServiceDomain.SetKnowledgeRepository(knowledgeRepo)
	knowledgeServiceDomain := knowledge.NewService(knowledgeRepo, sugar)
	// 向量索引同步：发布→索引，取消发布/软删除→移除向量（RemoveArticle 真实删除）。
	knowledgeServiceDomain.SetRAG(ragService)
	// 知识分类可见性（L0 权限边界）：纳管能力 + AI 检索分类过滤共用同一守卫实例，
	// 保证纳管变更后缓存立即失效，不会出现「改了配置但检索仍放行」的窗口。
	knowledgeGuard := knowledgeaccess.NewGuard(client, sugar)
	knowledgeServiceDomain.SetEntClient(client)
	knowledgeServiceDomain.SetKnowledgeGuard(knowledgeGuard)
	ragService.SetKnowledgeGuard(knowledgeGuard)
	knowledgeHandler := knowledge.NewHandler(knowledgeServiceDomain)

	// Domain: SLA (DDD)
	slaRepo := sla.NewEntRepository(client)
	slaServiceDomain := sla.NewService(slaRepo, sugar)
	slaHandler := sla.NewHandler(slaServiceDomain)

	// SLA 模板服务（开箱即用）

	// 装配进程级共享权限注册表：必须在 AI 域装配前完成。
	// 否则 aiServiceDomain 会捕获 init() 创建的 nil-client 注册表，
	// 导致 AI 主体零信任判定永远 ErrCatalogUnavailable、所有 agent 工具被 fail-closed 拒绝。
	// 权限管理 API 的写入与 AI 执行链的读取必须用同一个实例，否则策略改完只清掉一方缓存。
	authz.ConfigureShared(client)

	// 启动期权限目录自检（codex 审计 P2-6）：ValidateBootstrap 此前只有定义、
	// 没有生产调用点，DB 缺码/三元组错误只能运行期暴露。
	// 默认 strict（用户拍板：全部立即 strict）；空库/未初始化租户自动跳过，
	// 避免打断「先迁移再播种」的全新安装链。
	authzValidationMode := ResolveAuthzStartupValidationMode(os.Getenv("ITSM_AUTHZ_BOOTSTRAP_VALIDATION"))
	if err := ValidateAuthzCatalogAtStartup(context.Background(), client, authz.Shared(), authzValidationMode); err != nil {
		if _, isDiag := err.(*AuthzStartupDiagnostic); isDiag {
			sugar.Warnw("authz bootstrap catalog diagnostic (report mode, startup continues)", "detail", err.Error())
		} else {
			sugar.Fatalw("Unsafe permission catalog; refusing to start", "detail", err.Error())
		}
	}

	// AI Domain
	aiRepo := ai.NewEntRepository(client)
	aiServiceDomain := ai.NewService(aiRepo, sugar, ragService, toolRegistry, analyticsService, predictionService, slaForecastSkill, triageService, rootCauseService, aiTelemetryService)
	aiServiceDomain.SetLLMGateway(llmGateway)
	// SummarizeService 通过 ai.summarize skill 被 SkillRegistry 消费（handlers/ai/skills.go），
	// 必须在这里显式装配，否则定义存在而生产路径无调用点。
	summarizeService := service.NewSummarizeService(llmGateway, zap.NewNop())
	aiServiceDomain.SetSummarizeService(summarizeService)
	// ent client 供 AI 工具 RBAC 校验复用 hasResourcePermission
	aiServiceDomain.SetEntClient(client)
	aiServiceDomain.SetIncidentLister(incidentHandlerService)
	// AI 主体零信任判定共享同一个注册表：权限策略改完，AI 执行链立即生效。
	aiServiceDomain.SetPermissionCatalog(authz.Shared())
	toolExecutor.SetApprovedToolGuard(aiServiceDomain)
	aiHandler := ai.NewHandler(aiServiceDomain)

	// Skill Registry：在 ai.Service 装配完成后注入内置 Skill。
	// 注册失败按"启动期 fail-fast"原则处理：以 skill.SkillRegistry 注入到 ai package 中，
	// 供后续 handlers/skill 管理 API 调用。
	skillRegistry := skill.NewSkillRegistry()
	if err := ai.RegisterBuiltinSkills(skillRegistry, aiServiceDomain, sugar); err != nil {
		sugar.Errorw("failed to register builtin AI skills; SkillRegistry will operate in partial mode",
			"error", err)
	}
	sugar.Infow("AI SkillRegistry ready", "total_skills", skillRegistry.Count())

	// 技能商品的交付校验：市场侧用 SkillRegistry 判断「版本行声明的技能码在本进程
	// 到底有没有实现」，装不出来的商品不能标 active；技能调用侧反过来用市场判定
	// 「该租户是否装上了交付这个技能的组件」。两个方向共用同一个实例，避免
	// marketplace 与 skill 各自维护一份技能词表而漂移。
	marketplaceSvc.SetSkillRuntime(skillRegistry)

	// Skills Management API：在 SkillRegistry 装配完成后创建 handler。
	// handler 只是 thin wrapper，所有业务逻辑在 SkillRegistry 内。
	// client 用于 Invoke 时校验 skill 声明的 RequiredPermissions。
	skillHandler := skill.NewHandler(skillRegistry, sugar, client)
	skillHandler.SetSkillEntitlements(marketplaceSvc)

	// Skill 调用写决策底账（scenario=skill:<code>，成功/失败都留痕）：
	// 与 AI 建议底账同表同写口，生产装配缺了它 skill 调用就不可追溯。
	skillHandler.SetDecisionAuditWriter(aiTelemetryService)

	// Agent Learning Plane 控制面：只依赖 ent client，算法执行在 Python Worker。
	// 装配失败不阻断进程——学习面是可选能力，核心 ITSM 流程不依赖它。
	learningHandler := learning.NewHandler(learning.NewService(client), sugar)

	// Skill 元数据持久化（批次 C）：内置技能按 checksum 幂等 seed 进
	// skill_definitions，租户自定义技能从库里恢复进运行时注册表——重启
	// 不丢自定义技能。DB 是持久化真源；启动期同步失败不阻断进程（注册表
	// 仍以内存形态可用），但必须留 error 级日志让装配缺口可诊断。
	definitionStore := skill.NewDBDefinitionStore(database.GetRawDB())
	skillHandler.SetDefinitionStore(definitionStore)
	{
		seedCtx, seedCancel := context.WithTimeout(context.Background(), 30*time.Second)
		synced, changed, err := skill.SyncBuiltinSkillsToStore(seedCtx, skillRegistry, definitionStore)
		if err != nil {
			sugar.Errorw("builtin skill seed failed (registry stays in-memory)", "error", err)
		} else {
			sugar.Infow("builtin skills seeded to skill_definitions", "synced", synced, "changed", changed)
		}
		restored, err := skill.RestoreCustomSkillsFromStore(seedCtx, skillRegistry, definitionStore)
		if err != nil {
			sugar.Errorw("custom skill restore failed", "error", err)
		} else if restored > 0 {
			sugar.Infow("custom skills restored from skill_definitions", "restored", restored)
		}
		seedCancel()
	}

	// ==================== MCP 服务端（对外协议出口） ====================
	// 把 ITSM 既有能力经 Model Context Protocol 暴露给外部 Agent 客户端
	// （Claude Desktop / Claude Code / 第三方 Agent 编排器）。
	//
	// 本装配刻意「不新增业务能力」：工具面来自既有 toolRegistry，执行链来自
	// 既有 aiServiceDomain.ExecuteTool（含 Gate 2 角色 RBAC、Gate 2.5 主体
	// 零信任、写工具审批流与审计落库），交付门禁来自既有 marketplaceSvc。
	// MCP 只是协议形状的转接层，因此这里不需要新的权限码体系。
	//
	// 主体放行说明：service 主体默认零信任（AllowedPrincipals 恒为 ["human"]），
	// 调用面的主体权限由执行链（ExecuteTool 的 Gate 2.5）按**工具自身的
	// resource:action** 逐个判定 —— service 主体须由管理员在权限策略中按工具码
	// 显式加入 service，符合「AI 主体零权限是核心防线」的既有设计。
	mcpHandler, mcpErr := BuildMCPHandler(Dependencies{
		VisibilityChecker: mcpVisibilityAdapter{client: client},
		ToolRegistry:      toolRegistry,
		AIService:         aiServiceDomain,
		Marketplace:       marketplaceSvc,
		Logger:            sugar,
	})
	if mcpErr != nil {
		// 装配失败属致命配置错误：MCP 通道必须 fail-closed，
		// 不能退化成「路由在但服务是空壳」。
		sugar.Fatalw("mcp service assembly failed", "error", mcpErr)
	}

	emailIntakeService := email_intake.NewService(client)
	emailIntakeHandler := email_intake.NewHandler(emailIntakeService)
	emailIntakeMode := email_intake.IntakeMode(os.Getenv("EMAIL_INTAKE_MODE"))
	automationReporterID, _ := strconv.Atoi(os.Getenv("EMAIL_INTAKE_AUTOMATION_REPORTER_ID"))
	assignmentGroupID, _ := strconv.Atoi(os.Getenv("EMAIL_INTAKE_DEFAULT_GROUP_ID"))
	var assignmentGroupIDPtr *int
	if assignmentGroupID > 0 {
		assignmentGroupIDPtr = &assignmentGroupID
	}
	emailExtractor := email_intake.NewEmailIntakeExtractor(llmGateway, llmConfig.Model)
	emailIntakeOrchestrator := email_intake.NewEmailIntakeOrchestrator(client, emailExtractor, incidentService, email_intake.OrchestratorConfig{
		Mode: emailIntakeMode, AutomationReporterUserID: automationReporterID, DefaultAssignmentGroupID: assignmentGroupIDPtr,
	})
	if err := commandRegistry.Register(commandbus.CommandProcessIntakeEmail, email_intake.NewIntakeProcessCommandHandler(emailIntakeOrchestrator).Handle); err != nil {
		sugar.Fatalw("Failed to register email intake process handler", "error", err)
	}
	emailIntakeHandler.SetOrchestrator(emailIntakeOrchestrator)
	wireEmailRepairTickets(emailIntakeOrchestrator, ticketService)
	// 值班排班：独立领域服务，同时被 /on-call/*（规范入口）与 /email-intake/on-call/*
	// （历史入口）消费。两处共用同一个实例，避免语义分叉。
	onCallService := on_call.NewService(client)
	onCallHTTPHandler := on_call.NewHandler(onCallService, sugar)
	// 值班确认回执（QA-0303）：走原生 SQL 仓储（表由版本化迁移建立，不进 ent
	// schema——本仓纪律是禁跑 ent codegen、新表一律 SQL 迁移）。仓储为 nil 时
	// 整组路由不注册（能力未启用的部署形态行为不变）。
	onCallAckService := on_call.NewAckService(
		on_call.NewAcknowledgementRepository(database.GetRawDB()),
		on_call.NewEntAckAuditSink(database.GetRawDB()),
	)
	onCallAckHTTPHandler := on_call.NewAckHandler(onCallAckService, sugar)
	// 派单接线（QA-0303 Slice C）：邮件派单成功后为被派单的值班人建立
	// pending 回执。未装配（仓储为 nil）时 dispatcher 为 nil，邮件派单照常
	// 成功、不建回执——能力缺席不该让派单失败。
	onCallAckDispatcher := on_call.NewAckDispatcher(onCallAckService)
	if onCallAckDispatcher != nil {
		onCallAckDispatcher.SetLogger(sugar)
		emailIntakeOrchestrator.SetAckDispatcher(onCallAckDispatcher)
	}
	// 回执路由只在仓储已装配时注册：未跑迁移的旧部署不应该挂一组必然 404
	// 的端点（挂上去只会把"能力未启用"伪装成"数据不存在"）。
	var onCallAckRouteHandler *on_call.AckHandler
	if onCallAckService.Enabled() {
		onCallAckRouteHandler = onCallAckHTTPHandler
	}
	connectorManager.SetInboundHandler("email", emailIntakeOrchestrator.IngestConnectorMessage)

	// Evaluator bySkill 维度：将 SkillRegistry 注入到 AI 评估服务。
	// 这样 /ai/evaluation 返回的 bySkill 字段会带上 Skill 的 Name/Category 元数据，
	// 同时 byScenario 项也会带 SkillName，便于前端"技能"与"场景"两个视角对齐。
	aiTelemetryService.SetSkillRegistry(skillRegistry)

	// Common Domain
	commonRepo := domainCommon.NewEntRepository(client)
	commonServiceDomain := domainCommon.NewService(commonRepo, cfg.JWT.Secret, sugar, client)
	// Token 吊销存储：默认进程内，配置 Redis 后改为跨实例共享。
	// 未共享时登出/改密只能吊销处理该请求的副本上的凭证，必须留下可观察告警。
	if cfg.Redis.Host != "" {
		commonRedis := redis.NewClient(&redis.Options{
			Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		})
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := commonRedis.Ping(pingCtx).Err(); err != nil {
			sugar.Warnw("token revocation store stays process-local because redis is unreachable; "+
				"logout/password-reset only invalidate tokens on the replica that handled the request", "error", err)
		} else {
			middleware.ConfigureTokenRevocationRedis(commonRedis)
			// 权限缓存失效跨实例广播（多副本一致性）。
			middleware.ConfigurePermissionCacheBroadcast(commonRedis)
			sugar.Info("token revocation shared across instances via redis")
		}
		pingCancel()
	} else {
		sugar.Warn("REDIS_HOST is empty: token revocation is process-local; " +
			"single-token logout/password-reset cannot propagate to other replicas")
	}
	commonHandler := domainCommon.NewHandler(commonServiceDomain)

	// Auth handler owns account self-service and tenant session switching.
	authService := authHandler.NewService(client, cfg.JWT.Secret, sugar)
	// 密码重置邮件的链接源站：NewService 默认硬编码 localhost:3000，只适用于本地
	// 二进制直跑。生产必须通过 PUBLIC_BASE_URL 注入对外可达的前端域名，否则用户
	// 收到的重置链接指向本机、点开即失败（QA-0339）。配置层已做默认回填/归一。
	authService.SetBaseURL(cfg.PublicBaseURL)
	// 密码找回邮件服务：前端 /forgot-password 与 /reset-password 已完整实现，
	// 后端 ForgotPassword 也有完整逻辑，但 emailService==nil 时恒返 503。
	// 仅在显式启用 SMTP 时注入生产实现；未启用保持 nil（既有 fail-closed 降级）。
	// config.yaml 默认 smtp.enabled=false，默认部署行为不变。
	// 漏掉这一步会让整套密码找回在生产静默失效（路由/服务测试因自注入 mock 而全绿）。
	if cfg.SMTP.Enabled {
		authService.SetEmailService(service.NewEmailService(passwordResetEmailConfig(cfg.SMTP), sugar))
	}
	authHTTPHandler := authHandler.NewHandler(authService)

	// SSO（OIDC）子系统装配。
	//
	// 路由组由 router.SetupSSORoutes 注册，但整组以「SSO 服务是否注入」为总开关：
	// SSOEnabled() == false 时一条都不注册。这里漏掉 SetSSOService 会让整套 SSO
	// 静默成为死代码——路由不注册、管理接口 404，而单测测不出来（测试自己注入）。
	//   - state 存 Redis 时跨副本共享；降级为进程内存储时单副本语义完整，多副本下
	//     「发起在 A 副本、回调落到 B 副本」必然失败，降级必须留告警。
	//   - client_secret 加密与 connector_configs 同口径（同一密钥来源，
	//     见上方 connector 装配段；生产缺密钥已在那里 fatal）。
	{
		ssoStates := authHandler.NewSSOStateStore(nil)
		if cfg.Redis.Host != "" {
			ssoRedis := redis.NewClient(&redis.Options{
				Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
				Password: cfg.Redis.Password,
				DB:       cfg.Redis.DB,
			})
			pingCtx, pingCancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := ssoRedis.Ping(pingCtx).Err(); err != nil {
				sugar.Warnw("sso state store falls back to process-local storage because redis is unreachable; "+
					"a login initiated on one replica may fail when its callback lands on another", "error", err)
			} else {
				ssoStates = authHandler.NewSSOStateStore(ssoRedis)
			}
			pingCancel()
		} else {
			sugar.Warn("REDIS_HOST is empty: sso state store is process-local; " +
				"a login initiated on one replica may fail when its callback lands on another")
		}
		authHTTPHandler.SetSSOService(authHandler.NewSSOService(
			client, cfg.JWT.Secret, sugar,
			middleware.NewEncryptionService(connectorEncryptionKey), ssoStates))
	}

	// User Handler
	userService := service.NewUserService(client, sugar)
	userHTTPHandler := userHandler.NewHandler(userService, sugar)

	// Group Handler
	groupService := groupHandler.NewGroupService(client)
	groupHTTPHandler := groupHandler.NewHandler(groupService, sugar)

	// 进程级共享权限注册表已在 AI 域装配前初始化（见 authz.ConfigureShared），
	// 此处不再重复调用，以免生成第二个实例让写入方与 AI 读取方缓存互相看不到。

	// RBAC handler (database-backed with tenant isolation)
	roleService := rbacHandler.NewRoleService(client, sugar)
	permissionService := rbacHandler.NewPermissionService(client, sugar)
	menuService := rbacHandler.NewMenuService(client, sugar)
	rbacHTTPHandler := rbacHandler.NewHandler(roleService, permissionService, menuService, sugar)

	// Audit Log Controller (支持过滤/分页的审计日志查询)

	// Tenant handler
	tenantService := service.NewTenantService(client, sugar)
	// 租户产品基线安装走事务型 outbox：worker 消费 tenant.bootstrap.install，
	// 复用与平台初始化同一套组件与校验，不复制第二份实现。
	productBaselineSeeder := seeder.NewSeeder(client, sugar, cfg)
	tenantInitializationService := tenantHandler.NewInitializationService(
		client,
		func(ctx context.Context, tenantID int) ([]tenantHandler.ComponentVerification, error) {
			results, err := productBaselineSeeder.VerifyTenantBaseline(ctx, tenantID)
			if err != nil {
				return nil, err
			}
			verifications := make([]tenantHandler.ComponentVerification, 0, len(results))
			for _, result := range results {
				verifications = append(verifications, tenantHandler.ComponentVerification{
					Component: result.Component,
					Verified:  result.Verified,
					Error:     result.Error,
				})
			}
			return verifications, nil
		},
		seeder.CurrentTenantTemplateVersion,
		sugar,
	)
	tenantHTTPHandler := tenantHandler.NewHandler(tenantService, tenantInitializationService, sugar)
	tenantBootstrapCommandHandler := tenantHandler.NewProvisioningCommandHandler(
		client, productBaselineSeeder, seeder.CurrentTenantTemplateVersion, sugar,
	)
	if err := commandRegistry.Register(commandbus.CommandTenantBootstrapInstall, tenantBootstrapCommandHandler.Handle); err != nil {
		log.Fatalf("Failed to register tenant bootstrap command handler: %v", err)
	}

	// System Config Handler
	systemConfigService := systemconfig.NewSystemConfigService(client, sugar)
	systemConfigHandler := systemconfig.NewHandler(systemConfigService, sugar)

	// Vendor Controller

	// Approval Chain Controller

	// SLA 告警与升级服务：与上方 slaMonitorService 是同一套实例，
	// 由 Application 暴露给后台定时任务复用。
	slaAlertService := service.NewSLAAlertService(client, sugar)
	escalationService := escalationMatrixHandler.NewEscalationService(client, sugar)

	// Wire up notification service
	slaAlertService.SetNotificationService(ticketNotificationService)
	escalationService.SetNotificationService(ticketNotificationService)
	// 升级矩阵必须与升级流程共用**同一个实例**：EscalationService 构造时会自建一个
	// 私有 EscalationMatrixService，不注入的话 PUT /escalation-matrices 改的是 A 实例，
	// 而定时升级判定读的是 B 实例的默认值 —— 管理员配的升级策略永远不生效。
	// 注入后同一实例也就意味着同一份持久化（system_configs key=escalation.matrix）。
	escalationService.SetMatrixService(escalationMatrixService)
	// 预警/告警触发依赖 alertService；缺失时 CheckSLAViolations 会跳过
	// TriggerSLAWarning 与 CheckAndTriggerAlerts，统计恒为 0。
	slaMonitorService.SetAlertService(slaAlertService)

	// Survey Service & Controller

	// Cloud Service & Controller
	// 工单类型服务就绪后注入工具注册表与审批队列，使 create_ticket_type 可经审批流执行。
	toolRegistry.SetTicketTypeService(ticketTypeService)

	// WebSocket Service 已在通知投递 handler 之前创建并注入 hub，此处复用同一实例

	// 7. 设置路由
	// 根据配置设置 Gin 运行模式
	if cfg.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	} else if cfg.Server.Mode == "test" {
		gin.SetMode(gin.TestMode)
	}
	// 配置 Trusted Proxies：
	// 1. 默认包含 localhost 与 RFC1918 私有 CIDR，避免 Docker bridge 网段（172.x）
	//    被识别成客户端 IP 而把 nginx 转发链上的容器内网（172.28.0.x）写入审计日志。
	// 2. 通过 TRUSTED_PROXIES 环境变量（逗号分隔 CIDR/IP）可追加额外代理网段，
	//    例如 k8s ingress / 企业 NAT 网关等。空值表示只使用默认值。
	defaultTrustedProxies := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.0/8",
		"172.16.0.0/12", // RFC1918 私有网段，覆盖 docker-compose 默认 bridge 与 k8s pod CIDR
		"192.168.0.0/16",
	}
	if extra := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")); extra != "" {
		for _, item := range strings.Split(extra, ",") {
			if cidr := strings.TrimSpace(item); cidr != "" {
				defaultTrustedProxies = append(defaultTrustedProxies, cidr)
			}
		}
	}
	// gin.New() 而非 gin.Default()：Logger/Recovery 由 router.SetupRoutes 统一装配。
	// 此前用 gin.Default() 已装一遍，SetupRoutes 里又 Use 了一遍，导致每个请求
	// 被记录两行访问日志（2026-10-24 生产栈实测），基于日志的 QPS/错误率统计
	// 也随之翻倍。中间件只保留一处来源。
	r := gin.New()
	if err := r.SetTrustedProxies(defaultTrustedProxies); err != nil {
		sugar.Warnw("failed to set trusted proxies, falling back to default", "error", err)
	}
	sugar.Infow("gin trusted proxies configured", "cidrs", defaultTrustedProxies)

	// 初始化 Redis 限流器（分布式环境使用）
	var redisRateLimiter router.RateLimiterInterface
	if cfg.Redis.Host != "" {
		redisClient := redis.NewClient(&redis.Options{
			Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		})
		// 测试 Redis 连接
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := redisClient.Ping(ctx).Err(); err != nil {
			sugar.Warnw("Redis connection failed, rate limiter will use in-memory fallback", "error", err)
			redisRateLimiter = nil
		} else {
			sugar.Info("Redis connection established, using distributed rate limiter")
			// 每分钟每 IP 全局限流:默认 500(与历史一致),RATE_LIMIT 可调;
			// 非法配置启动期直接失败(见 middleware.RateLimitFromEnv)。
			globalRateLimit, err := middleware.RateLimitFromEnv(middleware.RateLimitEnv, middleware.DefaultGlobalRateLimitPerMinute)
			if err != nil {
				sugar.Fatalw("Invalid rate limit configuration, refusing to start", "error", err)
			}
			redisRateLimiter = middleware.NewRedisRateLimiter(redisClient, globalRateLimit, middleware.RateLimitWindow)
			// 系统健康卡的缓存命中率数据源；未注入时接口返回 unconfigured 而不是 0%。
			dashboardService.SetRedisClient(redisClient)
		}
	} else {
		sugar.Warn("Redis not configured, rate limiter will use in-memory fallback (not suitable for distributed deployment)")
	}

	// /health、/healthz 暴露的跨进程实时通知通道状态快照（QA-0492）。
	wsNotifyHealth := func() any {
		return wsFanout.Status()
	}

	routerConfig := &router.RouterConfig{
		JWTSecret:                    cfg.JWT.Secret,
		Logger:                       sugar,
		Client:                       client,
		RawDB:                        database.GetRawDB(),
		ConnectorManager:             connectorManager,
		CSRFEnabled:                  cfg.Security.CSRFEnabled,
		RedisRateLimiter:             redisRateLimiter,
		WSNotifyHealth:               wsNotifyHealth,
		TicketHandler:                ticketHandler,
		TicketDependencyHandler:      ticketDependencyHandler.NewHandler(ticketDependencyService, sugar),
		TicketCommentHandler:         ticketCommentHandler.NewHandler(ticketCommentService, sugar),
		TicketAttachmentHandler:      ticketAttachmentHandler.NewHandler(ticketAttachmentService, sugar),
		TicketNotificationHandler:    ticketNotificationHandler.NewHandler(ticketNotificationService, sugar),
		NotificationHandler:          notificationHTTPHandler,
		NotificationDeliveryHandler:  notificationDeliveryHandler,
		NotificationChannelHandler:   notificationChannelHandler,
		TicketRatingHandler:          ticketRatingHandler.NewHandler(ticketRatingService, sugar),
		TicketAssignmentSmartHandler: assignmentSmartHandler.NewHandler(ticketAssignmentSmartService, ticketAssignmentRuleService, sugar),
		TicketViewHandler:            ticketViewHandler.NewHandler(ticketViewService, sugar),
		TicketWorkflowHandler:        ticketWorkflowHandler,
		TicketAutomationRuleHandler:  automationRuleHandler.NewHandler(ticketAutomationRuleService, sugar),
		IncidentHandler:              incidentHandler,
		ApprovalHandler:              approvalHandler,
		BPMNHandler:                  bpmnHTTPHandler,
		A2UIHandler:                  a2uiHandler.NewHandler(a2uiService, ticketHandlerService, sugar),
		CMDBHandler:                  cmdbHandler,
		CloudSignalHandler:           cloudSignalRuntime.HTTPHandler(),
		TicketCategoryHandler:        ticketCategoryHandler.NewHandler(ticketCategoryService, sugar),
		TicketTypeHandler:            ticketTypeHandler.NewHandler(ticketTypeService, sugar),
		TicketTagHandler:             ticketTagHandler.NewHandler(ticketTagService, sugar),
		EscalationMatrixHandler:      escalationMatrixHandler.NewHandler(sugar, escalationMatrixService),
		AuditLogHandler:              auditlogHandler.NewHandler(auditLogService, sugar),
		MSPHandler:                   mspHandler.NewHandler(mspAllocationService, ticketService, sugar),
		SystemConfigHandler:          systemConfigHandler,
		ApprovalChainHandler:         approvalChainHandler.NewHandler(approvalChainService, sugar),

		// Vendor Controller
		VendorHandler: vendorHandler.NewHandler(vendorService, sugar),

		// Additional controllers
		ProvisioningHandler: provisioningHandler.NewHandler(provisioningService, sugar, srService.AssertReadable),
		UserHandler:         userHTTPHandler,
		GroupHandler:        groupHTTPHandler,

		// RBAC and tenant handlers
		RBACHandler:       rbacHTTPHandler,
		TenantHandler:     tenantHTTPHandler,
		AnalyticsHandler:  analyticsHandler.NewHandler(analyticsService),
		PredictionHandler: predictionHandler.NewHandler(predictionService, sugar),
		ReleaseHandler:    releaseHTTPHandler,
		AssetHandler:      assetHTTPHandler,
		SurveyHandler:     surveyHandler.NewHandler(surveyService, sugar),

		// Domain Handlers
		DashboardHandler: dashboardHandler,
		// 仪表盘个性化配置落 system_configs（dashboard.config/layout/widgets 前缀 + user_id）。
		// 此前 /dashboard/config|layout|widgets 写面只回显请求体、无任何持久化，
		// 表现为"保存成功"实则重启即丢。
		DashboardConfigStore:         dashboardpkg.NewDashboardConfigStore(client, sugar),
		ServiceCatalogHandler:        scHandler,
		ServiceRequestHandler:        srHandler,
		ApplicationHandler:           applicationHTTPHandler,
		ProjectHandler:               projectHTTPHandler,
		ProblemHandler:               problemHandler,
		ProblemInvestigationHandler:  problemInvestigationHandler,
		ChangeHandler:                changeHandler,
		ChangeReviewHandler:          changeReviewHandler,
		KnowledgeHandler:             knowledgeHandler,
		SLAHandler:                   slaHandler,
		SLATemplateHandler:           slaTemplateHandler.NewHandler(slaTemplateService),
		VectorStoreHandler:           vectorStoreHandler.NewHandler(service.NewVectorStore(database.GetRawDB()), sugar),
		AIHandler:                    aiHandler, // Added AI domain handler
		EmailIntakeHandler:           emailIntakeHandler,
		OnCallHandler:                onCallHTTPHandler,
		OnCallAcknowledgementHandler: onCallAckRouteHandler,
		CommonHandler:                commonHandler,
		AuthHandler:                  authHTTPHandler,
		// 自助改密：复用 userService（与用户管理面同一 service 层，
		// 但 ChangeOwnPassword 强制校验旧密码，权限面独立）。
		AccountHandler: accountHandler.NewHandler(userService),

		SkillHandler:    skillHandler,
		LearningHandler: learningHandler,

		// MCP 服务端（对外协议出口）：复用既有工具面、执行链与交付门禁，
		// 不新增业务能力。装配失败已在上面 fail-fast，不会出现空壳路由。
		MCPHandler: mcpHandler,

		// Global Search
		// 注入共享的知识分类可见性守卫：全局搜索知识域与知识库/AI 检索用同一
		// 份判定与缓存，纳管变更后的 Invalidate 立即对搜索生效，不会出现
		// 「知识库里看不到但全局搜索仍能搜出正文」的读面漂移。
		GlobalSearchHandler: globalSearchHandler.NewHandler(globalSearchHandler.NewServiceWithGuard(client, knowledgeGuard)),

		// Workbench (统一工作台)
		// 注入 client：跨域聚合面的域级权限过滤需要读 role_permissions
		// （middleware.AuthorizeResource），未注入会退化成「只看仪表盘权限=
		// 能看全部域」，即 workbench 此前残留的跨域越权读。
		WorkbenchHandler: workbenchHandler.NewHandler(workbenchHandler.NewServiceWithClient(workbenchHandler.NewRepository(database.GetRawDB()), client)),

		// Standard Change Handler
		StandardChangeHandler: standardChangeHandler,

		// Known Error Handler (KEDB)
		KnownErrorHandler: knownErrorHandler,

		// Connector Handler
		ConnectorHandler: connectorHandler,
		AlertHandler:     alertHandler,
		FeishuHandler:    feishuHTTPHandler,
		DingTalkHandler:  dingtalkHTTPHandler,
		WeComHandler:     wecomHTTPHandler,

		MarketplaceHandler: marketplaceHTTPHandler,

		// WebSocket Service
		WebSocketService: wsService,

		// Ticket Association Service
		TicketAssociationService: ticketAssociationService,
	}
	router.SetupRoutes(r, routerConfig)

	// Timer Event scheduler: create early so it can be stored in Application
	timerEventHandler := service.NewTimerEventHandler(customProcessEngine, sugar)
	timerEventHandler.SetTimerStore(timerStore)
	timerScheduler := service.NewTimerScheduler(service.TimerSchedulerConfig{
		Client:   client,
		Store:    timerStore,
		Logger:   sugar,
		Callback: timerEventHandler.Callback(),
	})

	wireTimerRuntime(customProcessEngine, timerStore, timerScheduler)

	return &Application{
		Cfg:               cfg,
		Logger:            sugar,
		DBClient:          client,
		Router:            r,
		Embedder:          embedder,
		VectorStore:       pluggableVectorStore,
		LegacyVectorStore: vectorStore,
		CommandWorker:     commandWorker,
		SkillRegistry:     skillRegistry,
		WSFanout:          wsFanout,
		ProcessEngine:     customProcessEngine,
		TimerScheduler:    timerScheduler,

		// 存量 pending 请求审批链自愈任务的数据源
		ServiceRequestRepo: srRepo,

		// SLA 后台定时扫描复用这两个已注入实例，不再自建私有副本。
		SLAMonitorService: slaMonitorService,
		EscalationService: escalationService,

		// 云发现 cron 调度器（与 HTTP 路由共用同一 Service 实例）
		DiscoveryScheduler:   discoveryScheduler,
		CertificationService: certificationService,

		// 云监控告警 / 安全漏洞同步与建单桥
		CloudSignal: cloudSignalRuntime,

		// 市场 auto_upgrade 的后台执行者（与 HTTP 路由同一实例）
		MarketplaceService: marketplaceSvc,

		// 值班确认回执的派单接线与超时升级（与 HTTP 路由同一实例）
		OnCallAckDispatcher: onCallAckDispatcher,
	}
}

// resolveEnvironment 返回当前运行环境标识。SERVER_ENV 优先于 ENV，
// 避免部署侧两套环境变量并行时出现不一致（如 SERVER_ENV=production 但 ENV=development）。
func resolveEnvironment() string {
	if v := os.Getenv("SERVER_ENV"); v != "" {
		return strings.ToLower(strings.TrimSpace(v))
	}
	return strings.ToLower(strings.TrimSpace(os.Getenv("ENV")))
}

// llmStartupDegraded 判定启动期 LLM 是否处于未配置/占位符降级态，以及是否生产硬环境。
// 生产硬环境只影响日志级别与提示文案，不再终止核心 ITSM 启动；
// 降级事实由 /api/v1/capabilities 的 ai.health 如实对外申报。
func llmStartupDegraded(environment, ginMode, apiKey string) (degraded, production bool) {
	if !common.IsPlaceholderSecret(apiKey) {
		return false, false
	}
	return true, strings.EqualFold(strings.TrimSpace(environment), "production") ||
		strings.EqualFold(strings.TrimSpace(ginMode), "release")
}

func configurePermissionMode(environment string) {
	switch environment {
	case "development", "dev", "test", "local":
		middleware.PermissionConfig.Mode = middleware.PermissionConfigModeFallback
	default:
		middleware.PermissionConfig.Mode = middleware.PermissionConfigModeDBOnly
	}
}

func alertDevelopmentMode() bool {
	switch resolveEnvironment() {
	case "development", "dev", "test", "testing", "local":
		return true
	default:
		return false
	}
}

// ValidateWebStartupConfig prevents schema or seed mutations from running in
// the long-lived HTTP process. Deployments must execute them through the
// explicit ITSM_BOOTSTRAP_ONLY job before starting application instances.
func ValidateWebStartupConfig(cfg *config.Config) error {
	if cfg == nil {
		return fmt.Errorf("configuration is required")
	}
	if cfg.Deployment.AutoMigrate || cfg.Deployment.AutoSeed {
		return fmt.Errorf(
			"ITSM_AUTO_MIGRATE and ITSM_AUTO_SEED are bootstrap-job options; run with ITSM_BOOTSTRAP_ONLY=true",
		)
	}
	return nil
}

func InitializeStorage(cfg *config.Config, client *ent.Client, sugar *zap.SugaredLogger) error {
	// RLS：schema 创建 / seed / DDL 属于跨租户操作，必须显式声明 system bypass
	ctx := tenantctx.SystemContext(context.Background(), "bootstrap:initialize_storage",
		"schema migration and default seed at process boot")

	if cfg.Deployment.AutoMigrate {
		if err := prepareRolePermissionTenantMigration(ctx, database.GetRawDB(), sugar); err != nil {
			return fmt.Errorf("prepare role permission tenant migration: %w", err)
		}
		if err := prepareCMDBModelMigration(ctx, database.GetRawDB(), sugar); err != nil {
			return fmt.Errorf("prepare CMDB model migration: %w", err)
		}
		if err := prepareTicketFormFieldsMigration(ctx, database.GetRawDB(), sugar); err != nil {
			return fmt.Errorf("prepare ticket form fields migration: %w", err)
		}
		// workflow_templates.id 仍是 SERIAL 时，ent diff 会硬报
		// "expect IDENTITY"，必须在 Schema.Create 之前对齐。
		if err := prepareWorkflowTemplatesIdentityMigration(ctx, database.GetRawDB(), sugar); err != nil {
			return fmt.Errorf("prepare workflow_templates identity migration: %w", err)
		}
		// process_approval_decisions 的旧唯一索引 (tenant_id, process_task_id) 会
		// 让"委托后完成审批"必然撞唯一约束，须在 Schema.Create 前删除（审计事实表允许多行）。
		if err := prepareProcessApprovalDecisionIndexMigration(ctx, database.GetRawDB(), sugar); err != nil {
			return fmt.Errorf("prepare process_approval_decisions index migration: %w", err)
		}
		if err := client.Schema.Create(ctx); err != nil {
			return fmt.Errorf("create schema resources: %w", err)
		}
		migrator := &databasePostSchemaMigrator{
			Migrator: migration.NewMigrator(database.GetRawDB(), sugar),
			db:       database.GetRawDB(),
		}
		if err := runPostSchemaMigrations(ctx, migrator, sugar); err != nil {
			return fmt.Errorf("apply versioned post-schema migrations: %w", err)
		}
		sugar.Infow("database schema ensured", "deployment_mode", cfg.Deployment.Mode)
	}

	// Tenant 治理门禁：启动扫描缺 tenant_id 的表，按策略（prod fatal / dev warn）处置，
	// 避免"漏加"与"有意豁免"只靠散落的注释区分。
	if err := runTenantGuard(ctx, database.GetRawDB(), sugar); err != nil {
		return fmt.Errorf("tenant guard: %w", err)
	}

	if cfg.Deployment.AutoSeed {
		needsAdmin, err := needsBootstrapAdmin(ctx, client)
		if err != nil {
			return fmt.Errorf("check bootstrap administrator: %w", err)
		}
		if needsAdmin && os.Getenv("BOOTSTRAP_TOKEN_ENABLED") != "1" {
			for _, risk := range GuardBootstrapAdminCredentials(
				cfg.Deployment.Mode,
				os.Getenv("ADMIN_PASSWORD"),
			) {
				if risk.Severity == "fatal" {
					return fmt.Errorf("bootstrap credential rejected [%s]: %s", risk.Code, risk.Message)
				}
				sugar.Warnw("bootstrap credential risk detected", "code", risk.Code, "message", risk.Message)
			}
		}
		assembly, err := seeder.NewProductionAssembly(database.GetRawDB(), client, sugar, cfg)
		if err != nil {
			return err
		}
		request, err := seeder.PlatformRequest("bootstrap-job", os.Getenv("ITSM_RELEASE_VERSION"), true)
		if err != nil {
			return fmt.Errorf("prepare initialization request: %w", err)
		}
		runID, err := assembly.Engine.Apply(ctx, request)
		if err != nil {
			return fmt.Errorf("initialize production defaults (run %d): %w", runID, err)
		}
		sugar.Infow("seed completed", "deployment_mode", cfg.Deployment.Mode, "initialization_run_id", runID)
	}

	// 运营性索引/序列必须在 schema 与迁移之后创建：它们不属于 ent schema，
	// 但承担事件编号唯一、SLA 违规防重的正确性约束。挂在连接路径上时空库必然
	// 失败（表还不存在）且错误被吞掉，首装环境会永久缺这三个索引。
	if err := database.EnsureOperationalIndexes(ctx, database.GetRawDB()); err != nil {
		return fmt.Errorf("ensure operational indexes: %w", err)
	}
	sugar.Infow("operational indexes ensured")

	// 索引撞车收敛：必须在全部迁移（含 add_missing_indexes* 这类无日期脚本）之后。
	// 那些脚本按字符串排序落在所有 YYYYMMDD_* 之后，若把收敛写成日期化迁移，首装时
	// 会先于它们执行——幸存方还不存在、删掉的也会被重建，永远收敛不掉。
	droppedIndexes, err := database.EnsureIndexConvergence(ctx, database.GetRawDB())
	if err != nil {
		return fmt.Errorf("ensure index convergence: %w", err)
	}
	sugar.Infow("duplicate indexes converged", "dropped", droppedIndexes)

	return nil
}

type postSchemaMigrator interface {
	EnsureMigrationsTable(context.Context) error
	RunMigrations(context.Context, []migration.Migration) (int, error)
	FilesystemMigrations() ([]migration.Migration, error)
	RecordLegacyMigrationsApplied(context.Context, migrationLogger) error
	AdoptUnrecordedFilesystemMigrations(context.Context, []migration.Migration, migrationLogger) (int, error)
}

// databasePostSchemaMigrator keeps filesystem and ledger access behind the same
// boundary as execution, so bootstrap tests never need a process-global database.
type databasePostSchemaMigrator struct {
	*migration.Migrator
	db *sql.DB
}

func (m *databasePostSchemaMigrator) FilesystemMigrations() ([]migration.Migration, error) {
	return migration.FilesystemMigrations("")
}

func (m *databasePostSchemaMigrator) RecordLegacyMigrationsApplied(ctx context.Context, logger migrationLogger) error {
	return migration.RecordLegacyMigrationsApplied(ctx, m.db, logger)
}

func (m *databasePostSchemaMigrator) AdoptUnrecordedFilesystemMigrations(ctx context.Context, fs []migration.Migration, logger migrationLogger) (int, error) {
	return migration.AdoptUnrecordedFilesystemMigrations(ctx, m.db, fs, logger)
}

// migrationLogger 抽象日志接口，使 runPostSchemaMigrations 可单测且不依赖 zap 包。
type migrationLogger interface {
	Errorw(msg string, keysAndValues ...interface{})
	Infow(msg string, keysAndValues ...interface{})
}

func runPostSchemaMigrations(ctx context.Context, migrator postSchemaMigrator, logger migrationLogger) error {
	if migrator == nil {
		return fmt.Errorf("migration runner is required")
	}
	if logger == nil {
		logger = noopMigrationLogger{}
	}
	if err := migrator.EnsureMigrationsTable(ctx); err != nil {
		return fmt.Errorf("ensure migration ledger: %w", err)
	}
	if _, err := migrator.RunMigrations(ctx, migration.PostSchemaMigrations()); err != nil {
		return fmt.Errorf("run post-schema migrations: %w", err)
	}

	// 目录自发现迁移：以磁盘 migrations/*.sql 为真相补全迁移流。
	// 发现、账本调和或执行失败都必须返回，阻止后续初始化和 AutoSeed。
	fsMigs, err := migrator.FilesystemMigrations()
	if err != nil {
		return fmt.Errorf("discover filesystem migrations: %w", err)
	}
	// 账本调和（只登记不执行）：①legacy 001-006 无条件收养；②既有安装上
	// 发现机制上线前已生效的日期化磁盘迁移收养（全新安装照常执行）。
	// 未收养的迁移会被当 pending 重放并触发唯一键冲突。
	if err := migrator.RecordLegacyMigrationsApplied(ctx, logger); err != nil {
		return fmt.Errorf("backfill legacy migration ledger: %w", err)
	}
	if adopted, err := migrator.AdoptUnrecordedFilesystemMigrations(ctx, fsMigs, logger); err != nil {
		return fmt.Errorf("adopt filesystem migrations: %w", err)
	} else if adopted > 0 {
		logger.Infow("pre-discovery filesystem migrations adopted", "count", adopted)
	}
	merged := migration.MergeWithRegistered(fsMigs)
	logger.Infow("filesystem migration stream merged",
		"disk_only", len(fsMigs),
		"registered", len(migration.PostSchemaMigrations()),
		"merged_unique", len(merged))
	if _, err := migrator.RunMigrations(ctx, merged); err != nil {
		return fmt.Errorf("run filesystem migrations: %w", err)
	}
	return nil
}

type noopMigrationLogger struct{}

func (noopMigrationLogger) Errorw(string, ...interface{}) {}
func (noopMigrationLogger) Infow(string, ...interface{})  {}

// runTenantGuard 调用 schema.ApplyGuard 按策略处置租户治理告警。
// 拆为独立函数便于后续接入 cmd/cmdb、itsm-worker 等独立二进制启动路径。
func runTenantGuard(ctx context.Context, db *sql.DB, logger *zap.SugaredLogger) error {
	policy := schema.ResolvePolicy()
	_, err := schema.ApplyGuard(ctx, db, logger, policy)
	return err
}

func RunInitialization() {
	cfg, err := config.LoadConfig()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	logger := initLogger(&cfg.Log)
	defer func() {
		_ = logger.Sync()
	}()

	sugar := logger.Sugar()
	LogDefaultCredentialRisks(
		GuardRuntimeCredentials(cfg.Deployment.Mode, cfg.JWT.Secret, cfg.Database.Password),
		sugar,
	)
	client, err := database.InitDatabaseWithRLS(&cfg.Database, &cfg.RLS, sugar)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer client.Close()

	if err := InitializeStorage(cfg, client, sugar); err != nil {
		log.Fatalf("Initialization failed: %v", err)
	}
}

func needsBootstrapAdmin(ctx context.Context, client *ent.Client) (bool, error) {
	rootTenant, err := client.Tenant.Query().Where(tenant.CodeEQ("default")).Only(ctx)
	if ent.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}

	exists, err := client.User.Query().
		Where(user.UsernameEQ("admin"), user.TenantIDEQ(rootTenant.ID)).
		Exist(ctx)
	if err != nil {
		return false, err
	}
	return !exists, nil
}

func (app *Application) Run() {
	defer app.Logger.Sync()
	defer app.DBClient.Close()
	mode, err := ParseProcessMode(os.Getenv("ITSM_PROCESS_MODE"))
	if err != nil {
		app.Logger.Fatalw("invalid process mode", "error", err)
	}
	environment := resolveEnvironment()
	if err := ValidateProcessMode(mode, environment); err != nil {
		app.Logger.Fatalw("unsafe process mode", "error", err)
	}
	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Tenant 治理门禁（长驻进程同守门禁）：bootstrap job（itsm-init）已在
	// InitializeStorage 中跑过 guard；这里覆盖 worker/api/all 长驻模式的启动路径，
	// 使豁免漂移（新增未豁免的缺 tenant_id 表）在任何进程形态下都 fail closed。
	// 策略复用 ResolvePolicy（prod=fatal / dev=warn，可 ITSM_TENANT_GUARD_POLICY 覆盖）。
	if err := runTenantGuard(rootCtx, database.GetRawDB(), app.Logger); err != nil {
		app.Logger.Fatalw("tenant guard blocked startup", "error", err)
	}

	if mode == ProcessModeWorker || mode == ProcessModeAll {
		app.startWorkerHealthRuntime(rootCtx, mode)
		defer app.closeWorkerHealthRuntime()
		app.startBackgroundTasks(rootCtx)
		app.Logger.Infow("worker schedulers started", "process_mode", mode)
	}
	if mode == ProcessModeWorker {
		// Worker 不监听 Web API 端口：健康面由进程内只读端口（默认 8091）提供，
		// 启动失败直接 fail-fast（没有可观测的健康端口等同不可运维）。
		healthServer, healthErr := app.startWorkerHealthServer()
		if healthErr != nil {
			app.Logger.Fatalw("worker health endpoint failed to start", "error", healthErr)
		}
		// worker 只承担发布职责（不订阅频道）：发布侧探测把 Redis 可达性/恢复
		// 反映到扇出状态与指标里（QA-0492）。
		app.startWSFanoutPublisher(rootCtx)
		<-rootCtx.Done()
		// 取消信号只负责通知；不等待会让进程在 outbox worker 处理到一半时退出，
		// 命令只能等租约过期后才被重新领取。
		app.shutdownWorkerHealthServer(healthServer)
		app.StopBackgroundTasks()
		app.Logger.Info("worker shutdown completed")
		return
	}

	// api/all 进程承载 WebSocket 客户端连接：订阅跨进程通知扇出频道，
	// 把 worker 进程投递的 in_app 推送落入本进程的 hub（QA-0491）。
	app.startWSFanout(rootCtx)

	server := &http.Server{
		Addr:              apiListenAddress(app.Cfg.Server.Port),
		Handler:           app.Router,
		ReadHeaderTimeout: 10 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		app.Logger.Infow("API server starting", "port", app.Cfg.Server.Port, "process_mode", mode)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case <-rootCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			app.Logger.Errorw("API graceful shutdown failed", "error", err)
		}
		app.StopBackgroundTasks()
	case err := <-serverErrors:
		if err != nil && err != http.ErrServerClosed {
			app.Logger.Fatalw("API server failed", "error", err)
		}
	}
}

func (app *Application) startBackgroundTasks(ctx context.Context) {
	// safeGo 启动一个 panic-safe 的后台 goroutine：
	// - 任务 panic 会被 recover 并记录完整堆栈，goroutine 不再静默退出
	// - 自动通过 app.backgroundWG 跟踪生命周期，Stop() 中可等待优雅退出
	// - 同时登记到 worker 健康跟踪器：panic / 运行期意外退出会让 liveness
	//   失败，常驻任务参与 readiness（见 startBackgroundTask）
	safeGo := func(name string, fn func()) {
		app.startBackgroundTask(ctx, name, workerhealth.TaskOptions{}, fn)
	}
	// safeGoOneShot 启动一次性后台任务（启动自愈类）：正常完成记为 completed，
	// 不视为运行期意外退出。
	safeGoOneShot := func(name string, fn func()) {
		app.startBackgroundTask(ctx, name, workerhealth.TaskOptions{OneShot: true}, fn)
	}

	// Command worker: 依赖外部 Worker 自带清理逻辑，这里仅做 panic 防护。
	// 消费循环每轮迭代与每次租约续期回调 Touch，心跳超过 MaxSilence 未推进
	// 即视为消费循环卡死，readiness 失败。
	if app.CommandWorker != nil {
		commandTask := app.startBackgroundTask(ctx, "command-worker",
			workerhealth.TaskOptions{MaxSilence: workerCommandLoopMaxSilence},
			func() {
				app.CommandWorker.Run(ctx)
			})
		app.CommandWorker.SetHeartbeatHook(commandTask.Touch)
	}

	// 服务请求审批链自愈：对存量 pending 请求按当前解析逻辑重算审批人。启动时执行一次，幂等。
	if app.ServiceRequestRepo != nil {
		safeGoOneShot("service-request-approval-repair", func() {
			repairer := service_request.NewPendingApprovalRepairer(app.ServiceRequestRepo, app.Logger)
			sysCtx := tenantctx.SystemContext(ctx, "bootstrap:service-request-approval-repair",
				"repair pending service request approvals across all tenants")
			tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
			if err != nil {
				app.Logger.Warnw("service-request approval repair: query tenants failed", "error", err)
				return
			}
			for _, t := range tenants {
				tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
				repaired, err := repairer.RunOnce(tenantCtx, t.ID)
				if err != nil {
					app.Logger.Warnw("service-request approval repair failed", "tenant_id", t.ID, "error", err)
					continue
				}
				if repaired > 0 {
					app.Logger.Infow("service-request approval repair completed", "tenant_id", t.ID, "repaired", repaired)
				}
			}
		})
	}

	// Embedding pipeline 后台任务
	safeGo("embedding-pipeline", func() {
		pipeline := service.NewEmbeddingPipeline(app.DBClient, app.Embedder, app.Logger, app.LegacyVectorStore)
		// initial full-ish pass per tenant
		sysCtx := tenantctx.SystemContext(ctx, "bootstrap:embedding-pipeline",
			"initial embedding pass across all tenants")
		tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
		if err != nil {
			app.Logger.Warnw("embedding pipeline tenant scan failed", "error", err)
			return
		}
		for _, t := range tenants {
			tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
			if err := pipeline.RunOnce(tenantCtx, t.ID, 200); err != nil {
				app.Logger.Warnw("embedding pipeline failed", "error", err, "tenant_id", t.ID)
			}
		}
		// periodic incremental per tenant
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			sysCtx := tenantctx.SystemContext(ctx, "bootstrap:embedding-pipeline-periodic",
				"periodic incremental embedding across all tenants")
			tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
			if err != nil {
				app.Logger.Warnw("embedding pipeline periodic tenant scan failed", "error", err)
				continue
			}
			for _, t := range tenants {
				tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
				if err := pipeline.RunOnce(tenantCtx, t.ID, 50); err != nil {
					app.Logger.Warnw("embedding pipeline failed", "error", err, "tenant_id", t.ID)
				}
			}
		}
	})

	// SLA 违规检查与升级处理：复用 NewApplication 已注入依赖的服务实例。
	safeGo("sla-monitor-escalation", func() {
		// Run SLA check every 5 minutes
		slaTicker := time.NewTicker(5 * time.Minute)
		defer slaTicker.Stop()

		// Run escalation check every 15 minutes
		escalationTicker := time.NewTicker(15 * time.Minute)
		defer escalationTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-slaTicker.C:
				// CheckAllTenantsSLA 负责跨租户枚举与逐租户上下文收窄。
				if err := app.SLAMonitorService.CheckAllTenantsSLA(ctx); err != nil {
					app.Logger.Warnw("SLA violation scan failed", "error", err)
				}
			case <-escalationTicker.C:
				// 跨租户枚举是系统任务，逐租户处理必须收窄到该租户。
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:escalation-scan",
					"scan all tenants for escalation processing")
				tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
				if err != nil {
					app.Logger.Warnw("escalation tenant scan failed", "error", err)
					continue
				}
				for _, t := range tenants {
					tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
					if err := app.EscalationService.ProcessEscalations(tenantCtx, t.ID); err != nil {
						app.Logger.Warnw("escalation processing failed", "error", err, "tenant_id", t.ID)
					}
				}
			}
		}
	})

	// 值班确认回执超时升级（QA-0303 Slice C）：逐租户扫 pending 且超过 ack 时限
	// 的回执，走同一套 version CAS 升级为 escalated。未装配（仓储缺失/未跑迁移）
	// 时不启动；跨租户枚举在 SystemContext 下完成，逐租户沿用 EscalateOverdue
	// 自带的 tenant_id 谓词，不依赖调用方传上下文权限。
	if app.OnCallAckDispatcher != nil {
		safeGo("on-call-ack-escalation", func() {
			app.OnCallAckDispatcher.RunEscalationWorker(ctx, func(ctx context.Context) ([]int, error) {
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:on-call-ack-escalation",
					"scan all tenants for overdue on-call acknowledgements")
				return app.DBClient.Tenant.Query().IDs(sysCtx)
			}, 5*time.Minute, 15*time.Minute, 100)
		})
	}

	// 显式按租户开启。非法规则不执行，避免部分加载造成意外派单。
	if app.CertificationService != nil {
		scheduler, err := app.CertificationService.Scheduler(os.Getenv("ITSM_CMDB_CERTIFICATION_RULES"))
		if err != nil {
			app.Logger.Errorw("CMDB certification scheduler disabled", "error_class", "invalid_rules", "reason", err.Error())
		} else if scheduler != nil {
			safeGo("cmdb-certification-scheduler", func() { scheduler.Run(ctx) })
		}
	}

	// 云发现 cron 调度：每分钟为「配置了 schedule 且到期」的来源排上发现任务。
	//
	// 扫描按租户进行而不是一次跨租户查询：cron 要按 tenants.timezone 解释，
	// job 与命令也都带租户归属，逐租户收窄上下文才能保证不串租户。
	// 单租户失败只记日志，不影响其他租户（一个账户停用的来源不该让全平台停摆）。
	if app.DiscoveryScheduler != nil {
		safeGo("cmdb-discovery-scheduler", func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:cmdb-discovery-scheduler",
					"enqueue due cloud discovery jobs across all tenants")
				tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
				if err != nil {
					app.Logger.Warnw("discovery scheduler tenant scan failed", "error", err)
					continue
				}
				now := time.Now()
				for _, t := range tenants {
					tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
					result, err := app.DiscoveryScheduler.RunTenant(tenantCtx, t.ID, now)
					if err != nil {
						app.Logger.Warnw("discovery scheduling failed", "error", err, "tenant_id", t.ID)
						continue
					}
					if result.Created > 0 {
						app.Logger.Infow("discovery scheduling completed",
							"tenant_id", t.ID, "scanned", result.Scanned,
							"created", result.Created, "failed", result.Failed)
					}
				}
			}
		})
	}

	// 云信号同步：告警与建单桥每分钟一轮，漏洞全量扫描每 30 分钟一轮。
	// 逐租户收窄上下文；单租户失败只影响自己，不阻塞其他租户。
	if app.CloudSignal != nil {
		runForTenants := func(name string, run func(context.Context, int)) {
			sysCtx := tenantctx.SystemContext(ctx, "bootstrap:"+name,
				"poll cloud signals for all tenants")
			tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
			if err != nil {
				app.Logger.Warnw("cloud signal tenant scan failed", "task", name, "error", err)
				return
			}
			for _, t := range tenants {
				if ctx.Err() != nil {
					return
				}
				run(tenantctx.WithTenantID(sysCtx, t.ID), t.ID)
			}
		}

		safeGo("cloud-signal-alarm-sync", func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				runForTenants("cloud-signal-alarm-sync", app.CloudSignal.runAlarmRound)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})

		safeGo("cloud-signal-vulnerability-sync", func() {
			ticker := time.NewTicker(30 * time.Minute)
			defer ticker.Stop()
			for {
				runForTenants("cloud-signal-vulnerability-sync", app.CloudSignal.runVulnerabilityRound)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}

	// BPMN task timeout scanner（恢复兜底）。主路径是 task_due 定时器	// （createUserTask 注册、到期由 TimerEventHandler 分发四动作）；本扫描器每 2 分钟
	// 兜底处理无 timer 的任务（注册失败、timer 丢失、功能关闭的部署）。
	// dispatchTimeoutAction 带 claim-once 条件更新，双路径下同一任务只生效一次。
	// 一般 running 实例的卡死阈值：超过 24 小时仍未结束即产出告警。
	// 只观测不处置，阈值取得宽是为避免误报正在等待外部事件/人工的长流程。
	const bpmnStuckInstanceThreshold = 24 * time.Hour
	safeGo("bpmn-timeout-scanner", func() {
		scanner := service.NewTimeoutScanner(app.DBClient, app.Logger)
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:bpmn-timeout-scanner",
					"scan all tenants for overdue BPMN tasks")
				tenants, err := app.DBClient.Tenant.Query().All(sysCtx)
				if err != nil {
					app.Logger.Warnw("BPMN timeout scanner tenant scan failed", "error", err)
					continue
				}
				for _, t := range tenants {
					tenantCtx := tenantctx.WithTenantID(sysCtx, t.ID)
					processed, err := scanner.ScanOverdueTasks(tenantCtx, t.ID)
					if err != nil {
						app.Logger.Warnw("BPMN timeout scan failed", "error", err, "tenant_id", t.ID)
						continue
					}
					if processed > 0 {
						app.Logger.Infow("BPMN timeout scan completed", "tenant_id", t.ID, "processed", processed)
					}
					// 会签 finalizing 卡死恢复：抢占 finalizing 后、系统推进前
					// 进程崩溃的父任务在此兜底（正常路径毫秒级完成，5 分钟
					// 宽限后仍未推进即恢复），详见 ScanStuckFinalizingTasks。
					recovered, err := scanner.ScanStuckFinalizingTasks(tenantCtx, t.ID)
					if err != nil {
						app.Logger.Warnw("BPMN finalizing recovery scan failed", "error", err, "tenant_id", t.ID)
						continue
					}
					if recovered > 0 {
						app.Logger.Infow("BPMN finalizing recovery scan completed", "tenant_id", t.ID, "recovered", recovered)
					}
					// 会签「投票已提交、结论已定但父任务未被认领」的崩溃窗口接续：
					// Vote 在投票事务 commit 之后才抢占 finalizing，中间崩溃时
					// 父任务仍 assigned/created，finalizing 扫描器不会接续（P2-01）。
					unclaimed, err := scanner.ScanUnclaimedCountersignParents(tenantCtx, t.ID)
					if err != nil {
						app.Logger.Warnw("BPMN unclaimed countersign scan failed", "error", err, "tenant_id", t.ID)
					} else if unclaimed > 0 {
						app.Logger.Infow("BPMN unclaimed countersign recovery completed", "tenant_id", t.ID, "recovered", unclaimed)
					}
					// 一般 running 实例的卡死检测（只观测不处置）：
					// 引擎 DetectStuckInstances 此前无生产调用方（P3-01），
					// 现在每轮扫描产出结构化告警，供运维定位卡在哪个活动。
					stuck, err := scanner.ScanStuckInstances(tenantCtx, t.ID, bpmnStuckInstanceThreshold)
					if err != nil {
						app.Logger.Warnw("BPMN stuck instance scan failed", "error", err, "tenant_id", t.ID)
						continue
					}
					if stuck > 0 {
						app.Logger.Warnw("BPMN stuck instances detected", "tenant_id", t.ID, "count", stuck)
					}
				}
			}
		}
	})

	// 连接器入站去重表的过期清理。
	//
	// InboundDedup.CleanupExpired 此前**没有任何生产调用点**（只有单测调），
	// 表只增不减：每条 IM 回调一行、永不过期删除，长期运行会持续膨胀。
	// HandleBeforeProcess 已能覆盖过期行，这里补周期清理，把行数压在窗口量级。
	safeGo("connector-inbound-dedup-cleanup", func() {
		dedup := connector.NewInboundDeduper(app.DBClient, 5*time.Minute)
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:connector-inbound-dedup-cleanup",
					"purge expired connector inbound dedup rows across all tenants")
				removed, err := dedup.CleanupExpired(sysCtx)
				if err != nil {
					app.Logger.Warnw("connector inbound dedup cleanup failed", "error", err)
					continue
				}
				if removed > 0 {
					app.Logger.Infow("connector inbound dedup rows purged", "removed", removed)
				}
			}
		}
	})

	// 市场 auto_upgrade 后台执行：把「目录发布了新已发布版本」变成「开了自动升级的
	// 租户真的升上去」。
	//
	// 只在 worker/all 进程跑（startBackgroundTasks 的调用点已保证）：api 多副本各跑一遍
	// 会让同一批安装记录被并发升级。单轮超时 5 分钟——升级会触碰连接器运行态，
	// 一个不响的提供方不能把 ticker 永久占住。
	if app.MarketplaceService != nil {
		safeGo("marketplace-auto-upgrade", func() {
			ticker := time.NewTicker(15 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				sysCtx := tenantctx.SystemContext(ctx, "bootstrap:marketplace-auto-upgrade",
					"apply marketplace auto-upgrade across all tenants")
				roundCtx, cancel := context.WithTimeout(sysCtx, 5*time.Minute)
				summary, err := app.MarketplaceService.RunAutoUpgradePass(roundCtx)
				cancel()
				if err != nil {
					app.Logger.Warnw("marketplace auto-upgrade pass failed", "error", err)
					continue
				}
				if summary.Upgraded > 0 || summary.Failed > 0 {
					app.Logger.Infow("marketplace auto-upgrade pass completed",
						"scanned", summary.Scanned, "upgraded", summary.Upgraded,
						"skipped", summary.Skipped, "failed", summary.Failed,
						"failures", summary.Failures)
				}
			}
		})
	}

	// Timer Event scheduler: in-memory wheel with DB-backed recovery.
	// TimerEventHandler bridges timer firing to BPMN process engine.
	safeGo("timer-scheduler", func() {
		if err := app.TimerScheduler.Start(ctx); err != nil {
			app.Logger.Warnw("timer scheduler start failed", "error", err)
		}
		<-ctx.Done()
		app.TimerScheduler.Stop()
	})

	// 全部后台任务已登记并启动：此后 liveness 才允许为 true（端口先于
	// 任务就绪时提前返回健康会掩盖启动期故障）。
	if app.workerHealth != nil {
		app.workerHealth.MarkRuntimeStarted()
	}
}

// StopBackgroundTasks 等待所有由 startBackgroundTasks 启动的后台 goroutine
// 退出。调用方需先取消传入 startBackgroundTasks 的 ctx，使得 goroutine 内部的
// select 能感知到 Done 信号；本方法提供在取消之后的同步等待点，
// 超时则强制返回，避免关闭流程被无响应的后台任务永远阻塞。
//
// 默认超时 30 秒。可由 ITSM_BACKGROUND_SHUTDOWN_TIMEOUT_SECONDS 覆盖。
func (app *Application) StopBackgroundTasks() {
	timeout := 30 * time.Second
	if v := os.Getenv("ITSM_BACKGROUND_SHUTDOWN_TIMEOUT_SECONDS"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil && d > 0 {
			timeout = d
		}
	}
	done := make(chan struct{})
	go func() {
		app.backgroundWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		app.Logger.Info("all background tasks stopped cleanly")
	case <-time.After(timeout):
		app.Logger.Warnw("background tasks shutdown timed out; some goroutines may still be running",
			"timeout", timeout)
	}
}
