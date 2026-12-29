package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"itsm-backend/connector"
	feishuConnector "itsm-backend/connector/builtin/feishu"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/department"
	"itsm-backend/ent/group"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/sladefinition"
	"itsm-backend/ent/slastate"
	entTicket "itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketcategory"
	entTicketComment "itsm-backend/ent/ticketcomment"
	"itsm-backend/ent/tickettag"
	"itsm-backend/ent/tickettemplate"
	"itsm-backend/ent/tickettype"
	entTicketworkflowrecord "itsm-backend/ent/ticketworkflowrecord"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/datascope"
	"itsm-backend/repository/base"
	"itsm-backend/repository/ticket"
	"itsm-backend/service/sla"

	"github.com/xuri/excelize/v2"
	"go.uber.org/zap"
)

// TicketService 改进版的工单服务
// 使用构造函数注入和 Repository 模式
type TicketService struct {
	repo                   ticket.Repository
	client                 *ent.Client // 用于 ProcessInstance 等系统级查询（不走 Repository）
	logger                 *zap.SugaredLogger
	notificationSvc        *TicketNotificationService
	approvalSvc            *ApprovalService
	automationRuleSvc      *TicketAutomationRuleService
	slaSvc                 *TicketSLAService
	assignmentSmartService *TicketAssignmentSmartService
	connectorManager       *connector.Manager // 连接器管理器，用于飞书等外部集成

	// 流程触发（V1 兼容语义）
	processTriggerSvc       ProcessTriggerServiceInterface
	processResolver         *ProcessResolver
	workflowOutboxEnabled   bool
	sideEffectOutboxEnabled bool

	slaStore *sla.Store // sla_states 表读取入口
}

// TicketServiceConfig 工单服务配置
// 所有依赖都在配置中明确声明
type TicketServiceConfig struct {
	Repository            ticket.Repository
	Client                *ent.Client // 可选；传入后可用作 ProcessInstance 等系统级查询
	Logger                *zap.SugaredLogger
	NotificationService   *TicketNotificationService
	ApprovalService       *ApprovalService
	AutomationRuleService *TicketAutomationRuleService
	SLAService            *TicketSLAService
	ProcessTriggerService ProcessTriggerServiceInterface
	ProcessResolver       *ProcessResolver
	ConnectorManager      *connector.Manager // 连接器管理器
}

// NewTicketService 创建工单服务
// 使用构造函数注入，所有依赖必须显式传入
func NewTicketService(cfg *TicketServiceConfig) *TicketService {
	if cfg.Repository == nil {
		panic("Repository is required")
	}
	if cfg.Logger == nil {
		panic("Logger is required")
	}

	s := &TicketService{
		repo:              cfg.Repository,
		client:            cfg.Client,
		logger:            cfg.Logger,
		notificationSvc:   cfg.NotificationService,
		approvalSvc:       cfg.ApprovalService,
		automationRuleSvc: cfg.AutomationRuleService,
		slaSvc:            cfg.SLAService,
		processTriggerSvc: cfg.ProcessTriggerService,
		processResolver:   cfg.ProcessResolver,
		connectorManager:  cfg.ConnectorManager,
	}
	if cfg.Client != nil {
		assignmentService := NewTicketAssignmentService(cfg.Client, cfg.Logger)
		assignmentRuleService := NewTicketAssignmentRuleService(cfg.Client, cfg.Logger)
		s.assignmentSmartService = NewTicketAssignmentSmartService(cfg.Client, cfg.Logger, assignmentService, assignmentRuleService)
	}
	return s
}

// NewTicketServiceForTest 构造一个最小可运行的 TicketService（仅用于测试）
// 自动构造一个 EntRepository，避免每个测试都要写完整配置
func NewTicketServiceForTest(client *ent.Client, logger *zap.SugaredLogger) *TicketService {
	return NewTicketService(&TicketServiceConfig{
		Repository: ticket.NewEntRepository(client, logger),
		Client:     client,
		Logger:     logger,
	})
}

// SetNotificationService 注入通知服务（运行时依赖注入）
func (s *TicketService) SetNotificationService(n *TicketNotificationService) {
	s.notificationSvc = n
}

// SetApprovalService 注入审批服务（运行时依赖注入）
func (s *TicketService) SetApprovalService(a *ApprovalService) {
	s.approvalSvc = a
}

// SetProcessTriggerService 注入流程触发服务（运行时依赖注入）
func (s *TicketService) SetProcessTriggerService(p ProcessTriggerServiceInterface) {
	s.processTriggerSvc = p
}

// SetSLAService 注入 SLA 服务（运行时依赖注入）
func (s *TicketService) SetSLAService(svc *TicketSLAService) {
	s.slaSvc = svc
}

// SetSLAStore 注入 sla_states 表的持久化 store
func (s *TicketService) SetSLAStore(store *sla.Store) {
	s.slaStore = store
}

// getSLAStore 返回可用的 SLA store，优先直接字段，其次从 slaSvc 获取。
func (s *TicketService) getSLAStore() *sla.Store {
	if s.slaStore != nil {
		return s.slaStore
	}
	if s.slaSvc != nil {
		return s.slaSvc.SLAStore()
	}
	return nil
}

// SetProcessResolver 注入流程解析器（运行时依赖注入）
func (s *TicketService) SetProcessResolver(r *ProcessResolver) {
	s.processResolver = r
}

// EnableWorkflowOutbox makes ticket creation persist the workflow-start command
// in the same transaction as the ticket. Production wiring must enable this;
// the legacy direct trigger remains only for isolated tests and old embedders.
func (s *TicketService) EnableWorkflowOutbox() { s.workflowOutboxEnabled = true }

// EnableSideEffectOutbox routes ticket automation and connector synchronization
// through the durable command worker instead of request-scoped goroutines.
func (s *TicketService) EnableSideEffectOutbox() { s.sideEffectOutboxEnabled = true }

func (s *TicketService) enqueueTicketFeishuSync(ctx context.Context, tkt *ticket.Ticket, tenantID int, event string) error {
	if !s.sideEffectOutboxEnabled || tkt == nil {
		return nil
	}
	_, err := commandbus.Enqueue(ctx, s.client, commandbus.EnqueueRequest{
		TenantID: tenantID, CommandType: commandbus.CommandSyncTicketFeishu,
		AggregateType: "ticket", AggregateID: tkt.ID,
		IdempotencyKey: fmt.Sprintf("ticket:%d:feishu:sync:v%d", tkt.ID, tkt.Version),
		Payload:        map[string]interface{}{"event": event, "version": tkt.Version},
	})
	if err != nil {
		return fmt.Errorf("enqueue ticket feishu sync: %w", err)
	}
	return nil
}

// syncTicketToFeishuLegacyAsync 是 outbox 未开启时的兜底路径，把 5 处相同的
// "goroutine + 飞书 connector + 嵌套事务"样板收敛到一个 helper。调用形状：
//
//	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
//	    s.syncTicketToFeishuLegacyAsync(tkt, tenantID)
//	}
//
// 这条路径的已知缺陷，排查同步丢失时先看这里：
//   - fire-and-forget goroutine：主事务已提交才发现问题，只能记日志，没有重试和 dead-letter
//   - 嵌套 s.client.Tx(ctx2) 会在主事务提交后打开新事务，主从之间没有一致性
//   - 可靠路径是 operational_commands outbox + 独立 worker（见 syncTicketToFeishu），
//     EnableSideEffectOutbox() 打开后不再走这里
func (s *TicketService) syncTicketToFeishuLegacyAsync(tkt *ticket.Ticket, tenantID int) {
	go func() {
		ctx2, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, ok := s.connectorManager.Get(tenantID, "feishu")
		if !ok {
			// 飞书连接器未配置，忽略
			return
		}
		feishuConn, ok := conn.(*feishuConnector.Feishu)
		if !ok {
			return
		}
		// 命令纪律：数据库事务内禁止连接器/HTTP 外部调用——mapping 读写
		// 由 SyncTicketToFeishu 内部短事务分相处理，不再包一层 tx。
		if _, err := feishuConn.SyncTicketToFeishu(ctx2, s.client, s.toEntTicket(tkt)); err != nil {
			s.logger.Warnw("Failed to sync ticket to feishu", "error", err, "ticket_id", tkt.ID)
			return
		}
	}()
}

func (s *TicketService) updateTicketWithFeishuCommand(ctx context.Context, id int, params *ticket.UpdateParams, tenantID int, event string) (*ticket.Ticket, error) {
	if !s.sideEffectOutboxEnabled {
		return s.repo.Update(ctx, id, params, tenantID)
	}
	if updater, ok := s.repo.(ticket.TransactionalUpdater); ok {
		return updater.UpdateWithTxHook(ctx, id, params, tenantID, func(tx *ent.Tx, updated *ticket.Ticket) error {
			// 飞书同步是副作用，入队失败不应回滚主流程（best-effort）。
			if _, err := commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
				TenantID: tenantID, CommandType: commandbus.CommandSyncTicketFeishu,
				AggregateType: "ticket", AggregateID: updated.ID,
				IdempotencyKey: fmt.Sprintf("ticket:%d:feishu:sync:v%d", updated.ID, updated.Version),
				Payload:        map[string]interface{}{"event": event, "version": updated.Version},
			}); err != nil {
				s.logger.Warnw("Enqueue ticket feishu sync failed (best-effort, ignoring)", "error", err, "ticket_id", updated.ID)
			}
			return nil
		})
	}
	updated, err := s.repo.Update(ctx, id, params, tenantID)
	if err != nil {
		return nil, err
	}
	// 飞书同步是副作用，入队失败仅告警，不影响主流程（best-effort）。
	if err := s.enqueueTicketFeishuSync(ctx, updated, tenantID, event); err != nil {
		s.logger.Warnw("Enqueue ticket feishu sync failed (best-effort, ignoring)", "error", err, "ticket_id", updated.ID)
	}
	return updated, nil
}

// runCreateTicketTx 封装「ticket INSERT + 通知入箱」的同一事务边界，是 CreateTicket 内
// 唯一的事务持有点。fn 必须在 tx 内完成所有写入并在出错时返回，调用方根据返回错误决定
// rollback 或 commit。当前只覆盖 ticket INSERT 与 NotifyTicketCreatedTx；SLA 期限、
// 审批触发等其他副作用仍在事务外。
func (s *TicketService) runCreateTicketTx(
	ctx context.Context,
	params *ticket.CreateParams,
	tenantID int,
	fn func(tx *ent.Tx) error,
) error {
	if s.client == nil {
		return fmt.Errorf("ticket service not configured with ent client")
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin create-ticket transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			s.logger.Errorw("create-ticket transaction rollback failed", "error", rollbackErr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create-ticket transaction: %w", err)
	}
	return nil
}

// CreateTicket 创建工单
func (s *TicketService) CreateTicket(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) (*ticket.Ticket, error) {
	if req == nil {
		return nil, common.NewBusinessError(common.ParamErrorCode, "request不能为nil", "")
	}
	s.logger.Infow("Creating ticket", "tenant_id", tenantID, "title", req.Title)
	if strings.TrimSpace(req.Title) == "" {
		return nil, common.NewBusinessError(common.ParamErrorCode, "title不能为空", "")
	}
	switch ticket.Priority(req.Priority) {
	case ticket.PriorityLow, ticket.PriorityMedium, ticket.PriorityHigh, ticket.PriorityUrgent, ticket.PriorityCritical:
	default:
		return nil, common.NewBusinessError(common.ParamErrorCode, "无效的工单优先级", req.Priority)
	}
	if err := s.validateCreateTicketReferences(ctx, req, tenantID); err != nil {
		return nil, err
	}
	configuredType, err := s.validateConfiguredTicketType(ctx, req, tenantID)
	if err != nil {
		return nil, err
	}

	ticketType := normalizeCreateTicketType(req.Type, req.FormFields)
	assigneeID := req.AssigneeID
	if assigneeID == 0 {
		assigneeID = s.defaultTierOneAssignee(ctx, tenantID)
	}
	categoryID := req.CategoryID
	// 若仅传入分类名称（前端下拉选值），按名解析为分类ID，与 UpdateTicket 行为保持一致
	if categoryID == nil && strings.TrimSpace(req.Category) != "" {
		if s.client == nil {
			return nil, common.NewBusinessError(common.ParamErrorCode, "无法解析工单分类", "")
		}
		category, err := s.client.TicketCategory.Query().
			Where(ticketcategory.NameEQ(strings.TrimSpace(req.Category)), ticketcategory.TenantIDEQ(tenantID), ticketcategory.IsActiveEQ(true)).
			Only(ctx)
		if err == nil {
			categoryID = &category.ID
		} else if !ent.IsNotFound(err) {
			return nil, fmt.Errorf("resolve ticket category: %w", err)
		}
	}
	// 流程 Key 优先级（与 process_resolver.go 的语义一致）：
	// 1. 请求显式指定（req.WorkflowDefinitionKey）——最高优先，不再被 TicketType 静默覆盖；
	// 2. TicketType 配置的 WorkflowDefinitionKey；
	// 3. TicketCategory 配置的 WorkflowDefinitionKey（分类级默认流程，工单类型未配置时生效）；
	// 4. 空 → triggerWorkflowForTicket 内走 ProcessResolver（绑定表）→ 兜底。
	workflowDefinitionKey := req.WorkflowDefinitionKey
	if workflowDefinitionKey == "" && configuredType != nil && configuredType.WorkflowDefinitionKey != "" {
		workflowDefinitionKey = configuredType.WorkflowDefinitionKey
	}
	if workflowDefinitionKey == "" && categoryID != nil {
		key, err := s.categoryWorkflowKey(ctx, *categoryID, tenantID)
		if err != nil {
			return nil, err
		}
		workflowDefinitionKey = key
	}

	// 转换 DTO 到领域参数
	params := &ticket.CreateParams{
		Title:          req.Title,
		Description:    req.Description,
		Type:           ticketType,
		FormFields:     req.FormFields,
		Priority:       ticket.Priority(req.Priority),
		RequesterID:    req.RequesterID,
		TemplateID:     req.TemplateID,
		ParentTicketID: req.ParentTicketID,
		TagIDs:         uniqueIDs(req.TagIDs),
	}
	if configuredType != nil {
		params.TicketTypeID = &configuredType.ID
		params.TicketTypeCode = configuredType.Code
		params.TicketTypeName = configuredType.Name
		if req.Priority == "" || req.Priority == "medium" {
			params.Priority = ticket.Priority(configuredType.DefaultPriority)
		}
	}

	if assigneeID != 0 {
		params.AssigneeID = &assigneeID
	}
	if categoryID != nil {
		params.CategoryID = categoryID
	}

	// ticket INSERT 与工单创建通知在同一事务内落库：创建失败时不会出现
	// 「主表不存在但已派发通知」或反之的不一致状态。
	// 其他后续副作用（智能分配 / SLA 期限 / 审批触发）不在这个事务范围内，独立提交，
	// 其失败仅记 warnw 不阻塞工单创建。
	//
	// 工单号在事务外预生成：撞唯一索引会把整条事务标记为 aborted(25P02)，事务内无法重试，
	// 只能回滚后重开事务。重试时 GenerateTicketNumber 会取到新的序列值，因此重试是有效的。
	// 详见 ticket.ErrTicketNumberConflict。
	// QA-0388 fail-closed 预检：配置要求必须审批却解析不到流程时，必须在工单
	// 持久化（含通知入箱）之前阻断。否则事务提交后 TriggerApproval 的错误只能被
	// warn 吞掉，形成「工单已创建、审批链路静默缺失」的半完成状态。
	// 作用域由 ApprovalService 从认证租户与库内业务对象解析，不信任请求体。
	if s.approvalSvc != nil {
		if preflightErr := s.approvalSvc.PreflightApprovalRequirement(ctx, &ApprovalTriggerRequest{
			TicketType:  string(ticketType),
			Priority:    string(params.Priority),
			RequesterID: req.RequesterID,
			TenantID:    tenantID,
		}); preflightErr != nil {
			return nil, common.NewBusinessError(common.ParamErrorCode, preflightErr.Error(), "")
		}
	}

	var tkt *ticket.Ticket
	const createTicketMaxAttempts = 3
	for attempt := 0; attempt < createTicketMaxAttempts; attempt++ {
		ticketNumber, numErr := s.repo.GenerateTicketNumber(ctx, tenantID)
		if numErr != nil {
			return nil, fmt.Errorf("generate ticket number: %w", numErr)
		}
		params.TicketNumber = ticketNumber

		err = s.runCreateTicketTx(ctx, params, tenantID, func(tx *ent.Tx) error {
			created, err := s.repo.CreateWithTx(ctx, tx, params, tenantID)
			if err != nil {
				return err
			}
			tkt = created

			if s.notificationSvc != nil {
				entTicket := s.toEntTicket(tkt)
				if err := s.notificationSvc.NotifyTicketCreatedTx(ctx, tx, entTicket); err != nil {
					return fmt.Errorf("enqueue ticket-created notification: %w", err)
				}
			}
			if s.workflowOutboxEnabled {
				_, err := commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
					TenantID: tenantID, CommandType: commandbus.CommandStartBPMN,
					AggregateType: "ticket", AggregateID: created.ID,
					IdempotencyKey: fmt.Sprintf("ticket:%d:workflow:start", created.ID),
					Payload: map[string]interface{}{
						"businessType": "ticket", "businessId": created.ID,
						"workflowDefinitionKey": workflowDefinitionKey,
					},
				})
				if err != nil {
					return fmt.Errorf("enqueue ticket workflow: %w", err)
				}
			}
			if s.sideEffectOutboxEnabled {
				commands := []commandbus.EnqueueRequest{
					{
						TenantID: tenantID, CommandType: commandbus.CommandExecuteTicketRules, AggregateType: "ticket", AggregateID: created.ID,
						IdempotencyKey: fmt.Sprintf("ticket:%d:rules:create", created.ID), Payload: map[string]interface{}{"event": "created"},
					},
					{
						TenantID: tenantID, CommandType: commandbus.CommandSyncTicketFeishu, AggregateType: "ticket", AggregateID: created.ID,
						IdempotencyKey: fmt.Sprintf("ticket:%d:feishu:sync:v%d", created.ID, created.Version), Payload: map[string]interface{}{"event": "created", "version": created.Version},
					},
				}
				for _, command := range commands {
					if _, err := commandbus.EnqueueTx(ctx, tx, command); err != nil {
						return fmt.Errorf("enqueue ticket side effect %s: %w", command.CommandType, err)
					}
				}
			}
			return nil
		})
		if err == nil {
			break
		}
		// 工单号冲突：事务已回滚且已 aborted，重开事务用新号重试。
		// 其他错误（业务校验、通知入箱失败等）一律不重试，直接上抛。
		if !errors.Is(err, ticket.ErrTicketNumberConflict) {
			s.logger.Errorw("Failed to create ticket", "error", err)
			return nil, err
		}
		if attempt == createTicketMaxAttempts-1 {
			s.logger.Errorw("Failed to create ticket: ticket number conflict persisted after retries",
				"error", err, "attempts", createTicketMaxAttempts, "tenant_id", tenantID)
			return nil, err
		}
		s.logger.Warnw("ticket number conflict, retrying in a fresh transaction",
			"tenant_id", tenantID, "attempt", attempt+1, "error", err)
	}
	if configuredType != nil {
		if err := s.client.TicketType.UpdateOneID(configuredType.ID).AddUsageCount(1).SetUpdatedAt(time.Now()).Exec(ctx); err != nil {
			s.logger.Warnw("Failed to increment ticket type usage count", "error", err, "ticket_type_id", configuredType.ID, "ticket_id", tkt.ID)
		}
	}

	// 自动分配只在工单类型显式开启时触发（绑定规则优先，否则走智能分配）。
	// 未配置工单类型的通用工单必须保持未分配，进入服务台待领取队列由坐席接单；
	// 此前 configuredType==nil 也会走智能分配，候选池含管理员/终端用户，实测新单
	// 被派给管理员，服务台接单命中「已分配给其他处理人」409，工单卡在 new。
	if tkt.AssigneeID == nil && s.assignmentSmartService != nil && configuredType != nil && configuredType.AutoAssignEnabled {
		var assignment *dto.AutoAssignResponse
		var err error
		if configuredType.AssignmentRuleID != 0 {
			assignment, err = s.assignmentSmartService.AutoAssignWithRule(ctx, tkt.ID, tenantID, configuredType.AssignmentRuleID)
		} else {
			assignment, err = s.assignmentSmartService.AutoAssign(ctx, tkt.ID, tenantID)
		}
		if err != nil {
			s.logger.Warnw("Automatic ticket assignment failed", "error", err, "ticket_id", tkt.ID)
		} else if assignment != nil {
			tkt.AssigneeID = assignment.AssignedTo
		}
	}

	// 计算 SLA（如果配置了 SLA 服务）
	if s.slaSvc != nil {
		var slaResult *SLADeadlineResult
		var err error
		definitionID := 0
		if configuredType != nil && configuredType.SLAEnabled && configuredType.DefaultSLAID != 0 {
			definitionID = int(configuredType.DefaultSLAID)
		}
		// QA-0387：统一入口消费域配置继承；作用域由 TicketSLAService 从库内工单归属解析，
		// 不信任调用方传入的组织 ID。绑定定义仅在域配置未命中时作为回退。
		slaResult, err = s.slaSvc.CalculateSLADeadlineForTicket(ctx, tenantID, tkt.ID, 0, 0, definitionID, string(tkt.Type), string(tkt.Priority))
		if err != nil {
			s.logger.Warnw("Failed to calculate SLA", "error", err)
		} else {
			err = s.repo.UpdateSLADeadlines(ctx, tkt.ID, slaResult.ResponseDeadline, slaResult.ResolutionDeadline, &slaResult.SLADefinitionID, tenantID)
			if err != nil {
				s.logger.Warnw("Failed to update SLA deadlines", "error", err)
			}

			// 双写：内联字段之外同步写一份 sla_states，切读完成后内联字段才退役
			if store := s.slaSvc.SLAStore(); store != nil {
				if err := store.SaveDeadlines(ctx, tenantID, "ticket", tkt.ID, slaResult.SLADefinitionID, slaResult.ResponseDeadline, slaResult.ResolutionDeadline); err != nil {
					s.logger.Warnw("Failed to dual-write SLA state for ticket, continuing", "error", err)
				}
			}
		}
	}

	// 触发审批（同步，走 ApprovalService，查找匹配工作流并创建 ApprovalRecord）。
	// 工单创建必须进入审批链路，否则审批记录缺失、服务请求无法闭环。
	// 这里传入 tkt.DepartmentID，让 dept_manager 动态审批人解析有上下文；
	// ApprovalService 仍会在 req.DepartmentID==0 时以 ticket/requester 兜底。
	deptID := 0
	if tkt.DepartmentID != nil {
		deptID = *tkt.DepartmentID
	}
	if s.approvalSvc != nil {
		if _, err := s.approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
			TicketID:         tkt.ID,
			TicketNumber:     tkt.TicketNumber,
			TicketTitle:      tkt.Title,
			TicketType:       string(tkt.Type),
			Priority:         string(tkt.Priority),
			RequesterID:      tkt.RequesterID,
			TenantID:         tenantID,
			DepartmentID:     deptID,
			ApproverFallback: true,
		}); err != nil {
			// 预检与执行之间流程被删/停用的竞态：不再静默降级，明确返回可追溯错误。
			// 其余瞬时性失败仍按既有策略只告警，不改变工单创建结果。
			if errors.Is(err, ErrApprovalRequiredWithoutWorkflow) {
				s.logger.Errorw("Approval required but no workflow after ticket persisted",
					"error", err, "ticket_id", tkt.ID)
				return nil, common.NewBusinessError(common.ParamErrorCode, err.Error(), "")
			}
			s.logger.Warnw("Approval trigger failed", "error", err, "ticket_id", tkt.ID)
		}
	}

	// 事务入箱在 runCreateTicketTx 内完成，这里不再重复调用。

	// 异步执行自动化规则
	// 同样使用独立 ctx，避免请求生命周期结束导致异步任务中断。
	if s.automationRuleSvc != nil && !s.sideEffectOutboxEnabled {
		go func() {
			ctx2, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := s.automationRuleSvc.ExecuteRulesForTicket(ctx2, tkt.ID, tenantID); err != nil {
				s.logger.Warnw("Automation rules failed", "error", err)
			}
		}()
	}

	// 异步触发 BPMN 流程（V1 兼容语义）：建单必须让工单进入流程引擎。
	// 使用独立 ctx，否则控制器响应后 workflow 触发立即被取消。
	if s.processTriggerSvc != nil && !s.workflowOutboxEnabled {
		go func() {
			ctx2, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := s.triggerWorkflowForTicket(ctx2, tkt, tenantID, workflowDefinitionKey); err != nil {
				// outbox 未启用时这是 at-most-once 触发，失败即该单永久无流程实例——
				// 必须按错误级别暴露（附补跑指引），不能用可重试语义的 warn 掩盖。
				s.logger.Errorw("Workflow trigger failed (non-outbox fire-and-forget, delivery=at-most-once)",
					"error", err, "ticket_id", tkt.ID,
					"remedy", "启用 ITSM workflow outbox 或人工调用 /process-trigger 重放")
			}
		}()
	}

	s.logger.Infow("Ticket created", "ticket_id", tkt.ID, "ticket_number", tkt.TicketNumber)

	// 异步同步工单到飞书
	// 必须使用独立 ctx，否则飞书同步在响应返回后立即失败。
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(tkt, tenantID)
	}

	return tkt, nil
}

func (s *TicketService) validateConfiguredTicketType(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) (*ent.TicketType, error) {
	code := strings.TrimSpace(req.TypeID)
	if req.TicketTypeID == nil && code == "" {
		return nil, nil
	}
	if s.client == nil {
		return nil, common.NewBusinessError(common.InternalErrorCode, "无法校验工单类型", "")
	}
	query := s.client.TicketType.Query().Where(tickettype.TenantIDEQ(int64(tenantID)))
	if req.TicketTypeID != nil {
		query = query.Where(tickettype.IDEQ(*req.TicketTypeID))
	} else {
		query = query.Where(tickettype.CodeEQ(code))
	}
	configured, err := query.Only(ctx)
	if err != nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "工单类型不存在", "")
	}
	if configured.Status != string(dto.TicketTypeStatusActive) {
		return nil, common.NewBusinessError(common.ParamErrorCode, "工单类型已停用", "")
	}
	if req.FormFields == nil {
		req.FormFields = make(map[string]interface{})
	}
	definitions := convertCustomFields(configured.CustomFields)
	allowed := make(map[string]dto.CustomFieldDefinition, len(definitions))
	for _, field := range definitions {
		allowed[field.Name] = field
		if field.Readonly {
			if suppliedValue, supplied := req.FormFields[field.Name]; supplied && fmt.Sprint(suppliedValue) != fmt.Sprint(field.DefaultValue) {
				return nil, common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 为只读字段", "")
			}
			if field.DefaultValue != nil {
				req.FormFields[field.Name] = field.DefaultValue
			}
		}
	}
	for key := range req.FormFields {
		if _, ok := allowed[key]; !ok {
			return nil, common.NewBusinessError(common.ParamErrorCode, "包含未定义字段", key)
		}
	}
	for _, field := range definitions {
		value, exists := req.FormFields[field.Name]
		if !exists && field.DefaultValue != nil {
			value, exists = field.DefaultValue, true
			req.FormFields[field.Name] = value
		}
		if field.Required && (!exists || value == nil || strings.TrimSpace(fmt.Sprint(value)) == "") {
			return nil, common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 为必填项", "")
		}
		if !exists || value == nil {
			continue
		}
		if (field.Type == dto.CustomFieldTypeSelect || field.Type == dto.CustomFieldTypeRadio) && !customFieldOptionExists(field.Options, value) {
			return nil, common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的选项无效", "")
		}
		if field.Type == dto.CustomFieldTypeMultiSelect {
			values, ok := value.([]interface{})
			if !ok {
				return nil, common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 必须是数组", "")
			}
			for _, item := range values {
				if !customFieldOptionExists(field.Options, item) {
					return nil, common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的选项无效", "")
				}
			}
		}
		if err := s.validateCustomFieldValue(ctx, tenantID, field, value); err != nil {
			return nil, err
		}
	}
	return configured, nil
}

func (s *TicketService) validateCustomFieldValue(ctx context.Context, tenantID int, field dto.CustomFieldDefinition, value interface{}) error {
	if value == nil {
		return nil
	}
	switch field.Type {
	case dto.CustomFieldTypeText, dto.CustomFieldTypeTextarea:
		text, ok := value.(string)
		if !ok {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 必须是文本", "")
		}
		if field.Validation != nil {
			if field.Validation.Min != nil && len([]rune(text)) < *field.Validation.Min {
				return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 长度不足", "")
			}
			if field.Validation.Max != nil && len([]rune(text)) > *field.Validation.Max {
				return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 长度超限", "")
			}
			if field.Validation.Pattern != "" {
				pattern, err := regexp.Compile(field.Validation.Pattern)
				if err != nil || !pattern.MatchString(text) {
					return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 格式无效", "")
				}
			}
		}
	case dto.CustomFieldTypeNumber:
		number, err := strconv.ParseFloat(fmt.Sprint(value), 64)
		if err != nil {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 必须是数字", "")
		}
		if field.Validation != nil {
			if field.Validation.Min != nil && number < float64(*field.Validation.Min) {
				return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 小于最小值", "")
			}
			if field.Validation.Max != nil && number > float64(*field.Validation.Max) {
				return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 超过最大值", "")
			}
		}
	case dto.CustomFieldTypeBoolean, dto.CustomFieldTypeCheckbox:
		if _, ok := value.(bool); !ok {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 必须是布尔值", "")
		}
	case dto.CustomFieldTypeDate, dto.CustomFieldTypeDatetime:
		dateValue, ok := value.(string)
		if !ok {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 必须是日期字符串", "")
		}
		layout := "2006-01-02"
		if field.Type == dto.CustomFieldTypeDatetime {
			layout = time.RFC3339
		}
		if _, err := time.Parse(layout, dateValue); err != nil {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 日期格式无效", "")
		}
	case dto.CustomFieldTypeUser, dto.CustomFieldTypeUserPicker:
		id, err := interfaceInt(value)
		if err != nil {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的用户无效", "")
		}
		// DB 故障与「记录不存在」必须分开：旧实现用 `exists, _ :=` 吞掉 err，
		// err!=nil 时 exists=false，把服务端故障伪装成 1001「不存在或无权引用」，
		// 既误导客户端改参数重试，又丢失 driver 错误日志。
		userExists, err := s.client.User.Query().Where(user.IDEQ(id), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验字段 %s 的用户引用时查询失败: %w", field.Label, err)
		}
		if !userExists {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的用户不存在或无权引用", "")
		}
	case dto.CustomFieldTypeDepartment, dto.CustomFieldTypeDepartmentPicker:
		id, err := interfaceInt(value)
		if err != nil {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的部门无效", "")
		}
		deptExists, err := s.client.Department.Query().Where(department.IDEQ(id), department.TenantIDEQ(tenantID)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验字段 %s 的部门引用时查询失败: %w", field.Label, err)
		}
		if !deptExists {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的部门不存在或无权引用", "")
		}
	case dto.CustomFieldTypeCI:
		id, err := interfaceInt(value)
		if err != nil {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的CI无效", "")
		}
		ciExists, err := s.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(id), configurationitem.TenantIDEQ(tenantID)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验字段 %s 的CI引用时查询失败: %w", field.Label, err)
		}
		if !ciExists {
			return common.NewBusinessError(common.ParamErrorCode, "字段 "+field.Label+" 的CI不存在或无权引用", "")
		}
	}
	return nil
}

func interfaceInt(value interface{}) (int, error) { return strconv.Atoi(fmt.Sprint(value)) }

func customFieldOptionExists(options []dto.CustomFieldOption, value interface{}) bool {
	for _, option := range options {
		if fmt.Sprint(option.Value) == fmt.Sprint(value) {
			return true
		}
	}
	return false
}

// defaultTierOneAssignee selects a stable, active member of the tenant's
// tier1-support group. A missing or empty group leaves the ticket unassigned
// rather than making ticket creation unavailable.
func (s *TicketService) defaultTierOneAssignee(ctx context.Context, tenantID int) int {
	if s.client == nil {
		return 0
	}
	member, err := s.client.Group.Query().
		Where(group.TenantIDEQ(tenantID), group.NameEQ("tier1-support")).
		QueryMembers().
		Where(user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Order(ent.Asc(user.FieldID)).
		First(ctx)
	if err != nil {
		if !ent.IsNotFound(err) {
			s.logger.Warnw("Failed to resolve tier-1 support assignee", "error", err, "tenant_id", tenantID)
		}
		return 0
	}
	return member.ID
}

func (s *TicketService) validateCreateTicketReferences(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) error {
	// Mock-backed unit tests may intentionally construct the service without an
	// Ent client. Production wiring and integration tests always provide it.
	if s.client == nil {
		return nil
	}
	if req.RequesterID <= 0 {
		return common.NewBusinessError(common.ParamErrorCode, "requesterId必须为当前租户中的有效用户", "")
	}
	requesterExists, err := s.client.User.Query().
		Where(user.IDEQ(req.RequesterID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("验证申请人失败: %w", err)
	}
	if !requesterExists {
		return common.NewBusinessError(common.NotFoundCode, "申请人不存在或不可用", "")
	}
	if req.AssigneeID > 0 {
		assigneeExists, err := s.client.User.Query().
			Where(user.IDEQ(req.AssigneeID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("验证处理人失败: %w", err)
		}
		if !assigneeExists {
			return common.NewBusinessError(common.NotFoundCode, "处理人不存在或不可用", "")
		}
	}
	if req.CategoryID != nil {
		categoryExists, err := s.client.TicketCategory.Query().
			Where(ticketcategory.IDEQ(*req.CategoryID), ticketcategory.TenantIDEQ(tenantID), ticketcategory.IsActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("验证工单分类失败: %w", err)
		}
		if !categoryExists {
			return common.NewBusinessError(common.NotFoundCode, "工单分类不存在或不可用", "")
		}
	}
	if req.TemplateID != nil {
		templateExists, err := s.client.TicketTemplate.Query().
			Where(tickettemplate.IDEQ(*req.TemplateID), tickettemplate.TenantIDEQ(tenantID), tickettemplate.IsActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("验证工单模板失败: %w", err)
		}
		if !templateExists {
			return fmt.Errorf("工单模板不存在或不可用")
		}
	}
	if req.ParentTicketID != nil {
		parentExists, err := s.client.Ticket.Query().
			Where(entTicket.IDEQ(*req.ParentTicketID), entTicket.TenantIDEQ(tenantID), entTicket.DeletedAtIsNil()).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("验证父工单失败: %w", err)
		}
		if !parentExists {
			return fmt.Errorf("父工单不存在")
		}
	}
	tagIDs := uniqueIDs(req.TagIDs)
	if len(tagIDs) > 0 {
		count, err := s.client.TicketTag.Query().
			Where(tickettag.IDIn(tagIDs...), tickettag.TenantIDEQ(tenantID), tickettag.IsActiveEQ(true)).
			Count(ctx)
		if err != nil {
			return fmt.Errorf("验证工单标签失败: %w", err)
		}
		if count != len(tagIDs) {
			return fmt.Errorf("工单标签不存在或不可用")
		}
	}
	return nil
}

func normalizeCreateTicketType(reqType string, formFields ...map[string]interface{}) ticket.Type {
	if isSupportedTicketType(reqType) {
		return ticket.Type(reqType)
	}

	for _, fields := range formFields {
		if fields == nil {
			continue
		}
		if value, ok := fields["type"].(string); ok && isSupportedTicketType(value) {
			return ticket.Type(value)
		}
	}

	return ticket.TypeIncident
}

// normalizeTicketTypeString 大小写归一：请求值大小写不敏感匹配合法词表
func normalizeTicketTypeString(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func isSupportedTicketType(value string) bool {
	switch ticket.Type(normalizeTicketTypeString(value)) {
	case ticket.TypeIncident, ticket.TypeProblem, ticket.TypeChange, ticket.TypeServiceRequest,
		"improvement", "ticket",
		// general/assignment 来自 ticket_types 码表和 process_bindings，
		// 词表缺这两项会让建单直接 1001 被拒
		"general", "assignment":
		return true
	default:
		return false
	}
}

// isTicketDataScopeAllRole 判断角色是否拥有全租户工单可见权限（DataScopeAll）。
// 词表单一源：domain/role.IsAdminLike（经 datascope 暴露）。此前本文件另写
// {super_admin, admin, manager, sysadmin}，比单一事实源少 audit_admin，
// 使审计员在工单域被按普通角色收窄；各域现在共用同一份枚举。
func isTicketDataScopeAllRole(role string) bool {
	return datascope.IsDataScopeAllRole(role)
}

// enforceTicketRowScope 行级数据权限（M-7 修复）：非全量数据角色
// （isTicketDataScopeAllRole==false）只能删除自己创建(requester)或分配给自己
// (assignee)的工单；全量角色放行。越权时返回 common.ForbiddenError，使上层
// 映射为 HTTP 403 而非 500。这是安全关键路径：即使调用方忘记传归属过滤，
// 这里仍会兜底拒绝跨 Owner 删除。
// currentUserID <= 0 表示系统操作/AI 工具调用，跳过行级校验。
func (s *TicketService) enforceTicketRowScope(ctx context.Context, id, tenantID, currentUserID int, currentRole string) error {
	// 系统操作跳过校验
	if currentUserID <= 0 {
		return nil
	}
	if isTicketDataScopeAllRole(currentRole) {
		return nil
	}
	t, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return err
	}
	owned := t.RequesterID == currentUserID
	if t.AssigneeID != nil {
		owned = owned || *t.AssigneeID == currentUserID
	}
	if !owned {
		return common.NewForbiddenError(fmt.Sprintf("无权限删除工单 %d：仅工单创建人或处理人可删除", id))
	}
	return nil
}

// categoryWorkflowKey 返回分类配置的默认流程 Key；未配置时返回空串。
// 分类可能来自请求 ID 或按名称解析，统一按本租户启用中的分类取值。
func (s *TicketService) categoryWorkflowKey(ctx context.Context, categoryID, tenantID int) (string, error) {
	if s.client == nil {
		return "", nil
	}
	category, err := s.client.TicketCategory.Query().
		Where(ticketcategory.IDEQ(categoryID), ticketcategory.TenantIDEQ(tenantID), ticketcategory.IsActiveEQ(true)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("resolve ticket category workflow: %w", err)
	}
	return category.WorkflowDefinitionKey, nil
}

// triggerWorkflowForTicket 异步触发工单关联的 BPMN 流程
// 逻辑参考 V1 (ticket_service.go:221-279)，适配 V2 的 DDD 领域模型
func (s *TicketService) triggerWorkflowForTicket(ctx context.Context, tkt *ticket.Ticket, tenantID int, workflowDefinitionKey string) error {
	// 构造流程变量
	variables := map[string]interface{}{
		"ticket_id":     tkt.ID,
		"ticket_number": tkt.TicketNumber,
		"title":         tkt.Title,
		"description":   tkt.Description,
		"priority":      string(tkt.Priority),
		"status":        string(tkt.Status),
		"requester_id":  tkt.RequesterID,
	}
	if tkt.AssigneeID != nil {
		variables["assignee_id"] = *tkt.AssigneeID
	}

	// 解析 process key：1.请求指定 2.Resolver 3.兜底
	processKey := workflowDefinitionKey
	if processKey == "" && s.processResolver != nil {
		// ProcessResolver 当前接口需要 *ent.Ticket，临时转换为 ent 适配
		resolved, err := s.processResolver.ResolveWithPriority(ctx, s.toEntTicket(tkt), workflowDefinitionKey)
		if err != nil {
			return fmt.Errorf("failed to resolve process key: %w", err)
		}
		processKey = resolved
	}
	if processKey == "" {
		processKey = "ticket_general_flow"
	}

	triggerReq := &dto.ProcessTriggerRequest{
		BusinessType:         dto.BusinessTypeTicket,
		BusinessID:           tkt.ID,
		ProcessDefinitionKey: processKey,
		Variables:            variables,
		TriggeredBy:          fmt.Sprintf("%d", tkt.RequesterID),
		TriggeredAt:          time.Now(),
		TenantID:             tenantID,
	}

	resp, err := s.processTriggerSvc.TriggerProcess(ctx, triggerReq)
	if err != nil {
		return fmt.Errorf("failed to trigger workflow: %w", err)
	}

	s.logger.Infow(
		"Workflow triggered for ticket",
		"ticket_id", tkt.ID,
		"process_instance_id", resp.ProcessInstanceID,
		"process_key", processKey,
		"business_key", resp.BusinessKey,
	)
	return nil
}

// GetWorkflowStatus 获取工单关联的流程状态
// 与 V1 (ticket_service.go:282-319) 等价
func (s *TicketService) GetWorkflowStatus(ctx context.Context, ticketID int, tenantID int) (*dto.ProcessTriggerResponse, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for workflow status query")
	}
	businessKey := fmt.Sprintf("ticket:%d", ticketID)

	processInstance, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.BusinessKey(businessKey),
			processinstance.TenantID(tenantID),
		).
		WithDefinition().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("未找到工单关联的流程实例")
		}
		return nil, fmt.Errorf("查询流程实例失败: %w", err)
	}

	processDefName := ""
	if processInstance.Edges.Definition != nil {
		processDefName = processInstance.Edges.Definition.Name
	}

	return &dto.ProcessTriggerResponse{
		ProcessInstanceID:     processInstance.ID,
		ProcessDefinitionKey:  processInstance.ProcessDefinitionKey,
		ProcessDefinitionName: processDefName,
		BusinessKey:           processInstance.BusinessKey,
		Status:                mapProcessStatusToDTO(processInstance.Status),
		CurrentActivityID:     processInstance.CurrentActivityID,
		CurrentActivityName:   processInstance.CurrentActivityName,
		StartTime:             processInstance.StartTime,
		EndTime:               &processInstance.EndTime,
	}, nil
}

// CancelWorkflow 取消工单关联的流程
func (s *TicketService) CancelWorkflow(ctx context.Context, ticketID int, tenantID int, reason string) error {
	if s.client == nil {
		return fmt.Errorf("ent client not available for workflow cancel")
	}
	businessKey := fmt.Sprintf("ticket:%d", ticketID)

	processInstance, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.BusinessKey(businessKey),
			processinstance.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("未找到工单关联的流程实例")
		}
		return fmt.Errorf("查询流程实例失败: %w", err)
	}

	if s.processTriggerSvc != nil {
		return s.processTriggerSvc.CancelProcess(ctx, processInstance.ID, reason, tenantID)
	}
	return fmt.Errorf("流程触发服务未配置")
}

// SyncTicketStatusWithWorkflow 同步工单状态与流程状态
func (s *TicketService) SyncTicketStatusWithWorkflow(ctx context.Context, ticketID int, tenantID int) error {
	workflowStatus, err := s.GetWorkflowStatus(ctx, ticketID, tenantID)
	if err != nil {
		s.logger.Warnw("Failed to get workflow status for sync", "error", err, "ticket_id", ticketID)
		return err
	}

	var newStatus ticket.Status
	switch workflowStatus.Status {
	case dto.ProcessStatusCompleted:
		newStatus = ticket.StatusResolved
	case dto.ProcessStatusTerminated, dto.ProcessStatusSuspended:
		newStatus = ticket.StatusPending
	default:
		return nil
	}

	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return err
	}
	_, err = s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{Status: &newStatus, Version: current.Version}, tenantID, "workflow_status_synced")
	if err != nil {
		return fmt.Errorf("同步工单状态失败: %w", err)
	}

	s.logger.Infow(
		"Ticket status synced with workflow",
		"ticket_id", ticketID,
		"workflow_status", workflowStatus.Status,
		"ticket_status", string(newStatus),
	)
	return nil
}

// mapProcessStatusToDTO 映射流程状态（与 V1 mapProcessStatus 等价）
func mapProcessStatusToDTO(status string) dto.ProcessStatus {
	switch status {
	case "running", "active":
		return dto.ProcessStatusRunning
	case "completed":
		return dto.ProcessStatusCompleted
	case "suspended":
		return dto.ProcessStatusSuspended
	case "terminated", "cancelled":
		return dto.ProcessStatusTerminated
	default:
		return dto.ProcessStatusPending
	}
}

// GetTicket 获取工单
func (s *TicketService) GetTicket(ctx context.Context, id int, tenantID int) (*ticket.Ticket, error) {
	updated, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// GetTicketByNumber 根据编号获取工单
func (s *TicketService) GetTicketByNumber(ctx context.Context, ticketNumber string, tenantID int) (*ticket.Ticket, error) {
	return s.repo.GetByNumber(ctx, ticketNumber, tenantID)
}

// UpdateTicket 更新工单
func (s *TicketService) UpdateTicket(ctx context.Context, id int, req *dto.UpdateTicketRequest, tenantID int, currentUserID int, currentRole string) (*ticket.Ticket, error) {
	if req == nil {
		return nil, common.NewBusinessError(common.ParamErrorCode, "request不能为nil", "")
	}
	s.logger.Infow("Updating ticket", "ticket_id", id, "tenant_id", tenantID)

	// 行级权限校验
	if err := s.enforceTicketRowScope(ctx, id, tenantID, currentUserID, currentRole); err != nil {
		return nil, err
	}

	// 获取当前工单
	current, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	// 状态转换验证
	if req.Status != "" && ticket.Status(req.Status) != current.Status {
		if !current.CanTransitionTo(ticket.Status(req.Status)) {
			return nil, &ticket.StateError{
				CurrentStatus: current.Status,
				Message:       "invalid state transition",
			}
		}
	}
	if req.Status == string(ticket.StatusResolved) && strings.TrimSpace(req.Resolution) == "" &&
		(current.Resolution == nil || strings.TrimSpace(*current.Resolution) == "") {
		return nil, fmt.Errorf("解决工单时必须填写解决方案")
	}

	// 转换更新参数——乐观锁要求客户端必须传入 version，禁止回退到 current.Version 绕过检查
	if req.Version <= 0 {
		return nil, fmt.Errorf("缺少 version 字段，更新必须携带当前版本号")
	}
	params := &ticket.UpdateParams{
		Version: req.Version,
	}

	if req.Title != "" {
		params.Title = &req.Title
	}
	if req.Description != "" {
		params.Description = &req.Description
	}
	if req.Status != "" {
		status := ticket.Status(req.Status)
		params.Status = &status
	}
	if req.Type != "" {
		if req.Type != "ticket" && !isSupportedTicketType(req.Type) {
			return nil, fmt.Errorf("无效的工单类型: %s", req.Type)
		}
		ticketType := normalizeCreateTicketType(req.Type)
		params.Type = &ticketType
	}
	if req.Priority != "" {
		priority := ticket.Priority(req.Priority)
		params.Priority = &priority
	}
	if req.FormFields != nil {
		if current.TicketTypeID == nil {
			return nil, fmt.Errorf("未配置工单类型的工单不能写入动态字段")
		}
		// 更新是 patch 语义：先合并已有值，再做整体校验，避免未传的必填字段误报缺失。
		merged := make(map[string]interface{}, len(current.FormFields)+len(req.FormFields))
		for k, v := range current.FormFields {
			merged[k] = v
		}
		for k, v := range req.FormFields {
			merged[k] = v
		}
		validationRequest := &dto.CreateTicketRequest{TicketTypeID: current.TicketTypeID, FormFields: merged}
		if _, err := s.validateConfiguredTicketType(ctx, validationRequest, tenantID); err != nil {
			return nil, err
		}
		params.FormFields = &validationRequest.FormFields
	}
	if req.AssigneeID != 0 {
		if err := s.ValidateAssignee(ctx, req.AssigneeID, tenantID); err != nil {
			return nil, err
		}
		params.AssigneeID = &req.AssigneeID
	}
	categoryID := req.CategoryID
	if categoryID == nil && strings.TrimSpace(req.Category) != "" {
		if s.client == nil {
			return nil, fmt.Errorf("无法解析工单分类")
		}
		category, err := s.client.TicketCategory.Query().
			Where(ticketcategory.NameEQ(strings.TrimSpace(req.Category)), ticketcategory.TenantIDEQ(tenantID), ticketcategory.IsActiveEQ(true)).
			Only(ctx)
		if err != nil {
			return nil, fmt.Errorf("工单分类不存在或不可用")
		}
		categoryID = &category.ID
	}
	if categoryID != nil {
		if *categoryID != 0 && s.client != nil {
			exists, err := s.client.TicketCategory.Query().
				Where(ticketcategory.IDEQ(*categoryID), ticketcategory.TenantIDEQ(tenantID), ticketcategory.IsActiveEQ(true)).
				Exist(ctx)
			if err != nil {
				return nil, fmt.Errorf("验证工单分类失败: %w", err)
			}
			if !exists {
				return nil, fmt.Errorf("工单分类不存在或不可用")
			}
		}
		params.CategoryID = categoryID
	}
	if req.Tags != nil {
		params.ReplaceTags = true
		if len(req.Tags) > 0 {
			if s.client == nil {
				return nil, fmt.Errorf("无法解析工单标签")
			}
			tagIDs, err := NewTicketTagService(s.client).ResolveTagIDsByNames(ctx, req.Tags, tenantID, true)
			if err != nil {
				return nil, fmt.Errorf("解析工单标签失败: %w", err)
			}
			params.TagIDs = tagIDs
		}
	}
	if req.Resolution != "" {
		params.Resolution = &req.Resolution
	}

	// 更新工单
	updated, err := s.updateTicketWithFeishuCommand(ctx, id, params, tenantID, "updated")
	if err != nil {
		s.logger.Errorw("Failed to update ticket", "error", err)
		return nil, err
	}

	s.logger.Infow("Ticket updated", "ticket_id", id)

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// DeleteTicket 删除工单
func (s *TicketService) DeleteTicket(ctx context.Context, id int, tenantID int, currentUserID int, currentRole string) error {
	if err := s.enforceTicketRowScope(ctx, id, tenantID, currentUserID, currentRole); err != nil {
		return err
	}
	return s.repo.Delete(ctx, id, tenantID)
}

// ListTickets 列表查询工单。
// 阻断8 修复：新增 currentUserID + currentRole 参数，按角色注入行级数据权限。
// - 管理角色（isTicketDataScopeAllRole → domain/role.IsAdminLike）：DataScopeAll，可见全租户工单。
// - 普通角色（end_user/agent 等）：DataScopeOwnedOrAssigned，仅可见本人创建或分配给自己的工单。
// 这是安全关键路径：即使前端不传 RequesterID 过滤，service 层也会强制收窄。
func (s *TicketService) ListTickets(ctx context.Context, req *dto.ListTicketsRequest, tenantID int, currentUserID int, currentRole string) (*dto.ListTicketsResponse, error) {
	// 构建过滤参数
	filters := &ticket.FilterParams{}
	if req.Status != "" {
		status := ticket.Status(req.Status)
		filters.Status = &status
	}
	if req.Priority != "" {
		priority := ticket.Priority(req.Priority)
		filters.Priority = &priority
	}
	if req.RequesterID != nil {
		filters.RequesterID = req.RequesterID
	}
	if req.AssigneeID != nil {
		filters.AssigneeID = req.AssigneeID
	}
	if req.Type != "" {
		ticketType := ticket.Type(req.Type)
		filters.Type = &ticketType
	}
	if req.CategoryID != nil {
		filters.CategoryID = req.CategoryID
	}
	if req.ParentTicketID != nil {
		filters.ParentTicketID = req.ParentTicketID
	}
	if req.TemplateID != nil {
		filters.TemplateID = req.TemplateID
	}
	filters.IsOverdue = req.IsOverdue
	if req.Keyword != "" {
		filters.Keyword = req.Keyword
	}
	if req.DateFrom != nil {
		filters.DateFrom = req.DateFrom
	}
	if req.DateTo != nil {
		filters.DateTo = req.DateTo
	}

	// 阻断8：按角色注入行级数据权限。
	// 管理角色放行全租户；普通角色强制收窄到本人创建或分配给自己的工单。
	filters.CurrentUserID = currentUserID
	if isTicketDataScopeAllRole(currentRole) {
		filters.DataScope = datascope.DataScopeAll
	} else {
		filters.DataScope = datascope.DataScopeOwnedOrAssigned
	}

	// 分页参数
	pagination := &base.QueryParams{
		Page:     req.Page,
		PageSize: req.PageSize,
		OrderBy:  req.SortBy,
		OrderDir: req.SortOrder,
	}

	// 查询
	result, err := s.repo.List(ctx, tenantID, filters, pagination)
	if err != nil {
		return nil, err
	}

	// 批量查 sla_states，避免逐行 N+1
	var slaStates map[int]*ent.SLAState
	if store := s.getSLAStore(); store != nil && len(result.Data) > 0 {
		ids := make([]int, 0, len(result.Data))
		for _, t := range result.Data {
			ids = append(ids, t.ID)
		}
		slaStates, _ = store.BatchGetStates(ctx, tenantID, "ticket", ids)
	}

	// 转换为 DTO
	totalPages := 0
	if req.PageSize > 0 {
		totalPages = (result.Total + req.PageSize - 1) / req.PageSize
	}
	response := &dto.ListTicketsResponse{
		Total:      result.Total,
		Page:       req.Page,
		PageSize:   req.PageSize,
		TotalPages: totalPages,
		Items:      make([]*dto.TicketResponse, len(result.Data)),
	}

	for i, t := range result.Data {
		var st *ent.SLAState
		if slaStates != nil {
			st = slaStates[t.ID]
		}
		response.Items[i] = s.toTicketResponseWithSLA(t, st)
	}

	return response, nil
}

// ValidateAssignee 校验处理人属于指定租户且处于激活状态。
// 创建路径 validateCreateTicketReferences 和批量指派 AssignTickets 仍是各自的内联副本。
func (s *TicketService) ValidateAssignee(ctx context.Context, assigneeID, tenantID int) error {
	if s.client == nil {
		return nil
	}
	exists, err := s.client.User.Query().
		Where(user.IDEQ(assigneeID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("验证处理人失败: %w", err)
	}
	if !exists {
		return fmt.Errorf("处理人不存在或不可用")
	}
	return nil
}

// ValidateCategory 校验工单分类属于指定租户。
// 与 ValidateAssignee 同族，供 handlers/ticket 的更新入口经 TicketProductionService 调用：
// 创建路径已在 TicketCoreService.Create 内联校验，更新路径此前没有任何校验。
// 判定口径与创建路径一致（只比租户，不比 is_active），避免顺带改掉激活策略。
// 缺 client 时 fail closed：这是租户隔离判定，静默放行等于把校验变成可选。
func (s *TicketService) ValidateCategory(ctx context.Context, categoryID, tenantID int) error {
	if s.client == nil {
		return fmt.Errorf("无法校验工单分类")
	}
	exists, err := s.client.TicketCategory.Query().
		Where(ticketcategory.IDEQ(categoryID), ticketcategory.TenantIDEQ(tenantID)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("验证工单分类失败: %w", err)
	}
	if !exists {
		// 文案必须落在 isUserInputUpdateError 的模式表里，否则 handler 会把
		// 用户输入错误当服务端故障返回 500。与共享层 UpdateTicket 的同款判定共用同一句。
		return fmt.Errorf("工单分类不存在或不可用")
	}
	return nil
}

// AssignTicket 分配工单
func (s *TicketService) AssignTicket(ctx context.Context, ticketID int, assigneeID int, tenantID int) (*ticket.Ticket, error) {
	s.logger.Infow("Assigning ticket", "ticket_id", ticketID, "assignee_id", assigneeID)
	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := current.Assign(assigneeID); err != nil {
		return nil, err
	}
	if err := s.ValidateAssignee(ctx, assigneeID, tenantID); err != nil {
		return nil, err
	}
	status := current.Status
	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{
		AssigneeID: &assigneeID,
		Status:     &status,
		Version:    current.Version,
	}, tenantID, "assigned")
	if err != nil {
		return nil, err
	}

	// 发送通知
	if s.notificationSvc != nil {
		if err := s.notificationSvc.NotifyTicketAssigned(ctx, ticketID, assigneeID, tenantID); err != nil {
			s.logger.Warnw("Assignment notification enqueue failed", "error", err, "ticket_id", ticketID)
		}
	}

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// ResolveTicket 解决工单
func (s *TicketService) ResolveTicket(ctx context.Context, ticketID int, resolution string, tenantID int) (*ticket.Ticket, error) {
	s.logger.Infow("Resolving ticket", "ticket_id", ticketID)
	resolution = strings.TrimSpace(resolution)
	if resolution == "" {
		return nil, fmt.Errorf("解决方案不能为空")
	}

	// 获取工单
	tkt, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}

	// 状态转换验证
	if !tkt.CanTransitionTo(ticket.StatusResolved) {
		return nil, &ticket.StateError{
			CurrentStatus: tkt.Status,
			Message:       "cannot resolve ticket from current status",
		}
	}

	status := ticket.StatusResolved
	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{
		Status:     &status,
		Resolution: &resolution,
		Version:    tkt.Version,
	}, tenantID, "resolved")
	if err != nil {
		return nil, err
	}

	s.logger.Infow("Ticket resolved", "ticket_id", ticketID)

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// CloseTicket 关闭工单
func (s *TicketService) CloseTicket(ctx context.Context, ticketID int, tenantID int, feedback string) (*ticket.Ticket, error) {
	s.logger.Infow("Closing ticket", "ticket_id", ticketID, "tenant_id", tenantID)

	// 获取工单
	tkt, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}

	// 状态转换验证
	if !tkt.CanTransitionTo(ticket.StatusClosed) {
		return nil, &ticket.StateError{
			CurrentStatus: tkt.Status,
			Message:       "cannot close ticket from current status",
		}
	}

	status := ticket.StatusClosed
	params := &ticket.UpdateParams{Status: &status, Version: tkt.Version}
	if strings.TrimSpace(feedback) != "" {
		feedback = strings.TrimSpace(feedback)
		params.Resolution = &feedback
	}
	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, params, tenantID, "closed")
	if err != nil {
		return nil, err
	}

	s.logger.Infow("Ticket closed", "ticket_id", ticketID)

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// GetTicketStats 获取工单统计
// 遗留路径：签名中没有操作者身份，只能给出租户全量口径。
// 路由上真正生效的是 handlers/ticket 的 GetStats（带行级数据范围），本方法仅测试可达。
func (s *TicketService) GetTicketStats(ctx context.Context, tenantID int) (*dto.TicketStatsResponse, error) {
	statusCounts, err := s.repo.CountByStatus(ctx, tenantID, datascope.DataScopeAll, 0, nil)
	if err != nil {
		return nil, err
	}

	overdue, err := s.repo.FindOverdue(ctx, tenantID)
	if err != nil {
		s.logger.Warnw("Failed to get overdue tickets", "error", err)
	}

	total := 0
	for _, count := range statusCounts {
		total += count
	}

	return &dto.TicketStatsResponse{
		Total:        total,
		Open:         statusCounts[ticket.StatusNew] + statusCounts[ticket.StatusOpen],
		InProgress:   statusCounts[ticket.StatusInProgress],
		Resolved:     statusCounts[ticket.StatusResolved],
		Pending:      statusCounts[ticket.StatusNew] + statusCounts[ticket.StatusPending],
		HighPriority: 0, // 需要单独查询
		Overdue:      len(overdue),
	}, nil
}

// ==================== 辅助方法 ====================

// toTicketResponseWithSLA 转换为 DTO 响应，SLA 字段优先从 slaState 读取。
func (s *TicketService) toTicketResponseWithSLA(t *ticket.Ticket, slaState *ent.SLAState) *dto.TicketResponse {
	resp := &dto.TicketResponse{
		ID:             t.ID,
		TicketNumber:   t.TicketNumber,
		Title:          t.Title,
		Description:    t.Description,
		Status:         string(t.Status),
		Priority:       string(t.Priority),
		Type:           string(t.Type),
		TicketTypeCode: t.TicketTypeCode,
		TicketTypeName: t.TicketTypeName,
		FormFields:     t.FormFields,
		RequesterID:    t.RequesterID,
		TenantID:       t.TenantID,
		Version:        t.Version,
		CreatedAt:      t.CreatedAt,
		UpdatedAt:      t.UpdatedAt,
	}

	if t.AssigneeID != nil {
		resp.AssigneeID = *t.AssigneeID
	}
	if t.TicketTypeID != nil {
		resp.TicketTypeID = *t.TicketTypeID
	}
	if t.CategoryID != nil {
		resp.CategoryID = *t.CategoryID
	}
	if t.DepartmentID != nil {
		resp.DepartmentID = *t.DepartmentID
	}
	if t.ParentTicketID != nil {
		resp.ParentTicketID = *t.ParentTicketID
	}
	resp.TemplateID = t.TemplateID
	if t.Resolution != nil {
		resp.Resolution = *t.Resolution
	}
	resp.ResolvedAt = t.ResolvedAt
	resp.ClosedAt = t.ClosedAt
	resp.FirstResponseAt = t.FirstResponseAt

	// SLA fields — prefer sla_states table when available
	if slaState != nil {
		if !slaState.ResponseDeadline.IsZero() {
			resp.SLAResponseDeadline = &slaState.ResponseDeadline
		}
		if !slaState.ResolutionDeadline.IsZero() {
			resp.SLAResolutionDeadline = &slaState.ResolutionDeadline
		}
	}
	// 没有 sla_states 记录就是没有 SLA，不回退到工单内联字段

	return resp
}

// toEntTicket 转换为 Ent 工单（兼容现有 ProcessResolver / BPMN 触发）
// 用于 BPMN 流程解析、触发、状态同步等需要走 Ent 查询的场景。
// 这是一个临时方案：理想情况下 ProcessResolver 应该接受领域模型。
func (s *TicketService) toEntTicket(t *ticket.Ticket) *ent.Ticket {
	entTicket := &ent.Ticket{
		ID:                     t.ID,
		TicketNumber:           t.TicketNumber,
		Title:                  t.Title,
		Description:            t.Description,
		Status:                 string(t.Status),
		Type:                   string(t.Type),
		TicketTypeCodeSnapshot: t.TicketTypeCode,
		TicketTypeNameSnapshot: t.TicketTypeName,
		FormFields:             t.FormFields,
		Priority:               string(t.Priority),
		RequesterID:            t.RequesterID,
		TenantID:               t.TenantID,
		Version:                t.Version,
		CreatedAt:              t.CreatedAt,
		UpdatedAt:              t.UpdatedAt,
	}
	if t.DepartmentID != nil {
		entTicket.DepartmentID = *t.DepartmentID
	}
	if t.AssigneeID != nil {
		entTicket.AssigneeID = *t.AssigneeID
	}
	if t.TicketTypeID != nil {
		entTicket.TicketTypeID = *t.TicketTypeID
	}
	if t.CategoryID != nil {
		entTicket.CategoryID = *t.CategoryID
	}
	if t.Resolution != nil {
		entTicket.Resolution = *t.Resolution
	}
	if t.ResolvedAt != nil {
		entTicket.ResolvedAt = *t.ResolvedAt
	}
	entTicket.ClosedAt = t.ClosedAt
	return entTicket
}

// ==================== 状态变更 / SLA / 批量 / 升级 / 查询（V1 兼容） ====================

// UpdateTicketStatus 更新工单状态（等价 V1.TicketService.UpdateTicketStatus）
func (s *TicketService) UpdateTicketStatus(ctx context.Context, ticketID int, status string, tenantID int, operatorID int) (*ticket.Ticket, error) {
	s.logger.Infow("Updating ticket status", "ticket_id", ticketID, "status", status, "tenant_id", tenantID, "operator_id", operatorID)

	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}

	if !IsValidTicketStatusTransition(string(current.Status), status) {
		return nil, fmt.Errorf("invalid status transition: %s -> %s", current.Status, status)
	}
	if status == string(ticket.StatusResolved) && (current.Resolution == nil || strings.TrimSpace(*current.Resolution) == "") {
		return nil, fmt.Errorf("解决工单必须通过 ResolveTicket 提交解决方案")
	}

	targetStatus := ticket.Status(status)
	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{Status: &targetStatus, Version: current.Version}, tenantID, "status_updated")
	if err != nil {
		s.logger.Errorw("Failed to update ticket status", "error", err, "ticket_id", ticketID)
		return nil, fmt.Errorf("failed to update ticket status: %w", err)
	}

	// 如果是解决或关闭状态，标记 FirstResponse / Resolved 时间
	if status == string(ticket.StatusResolved) || status == string(ticket.StatusClosed) {
		if updated.FirstResponseAt == nil {
			_ = s.repo.MarkFirstResponse(ctx, ticketID, tenantID)
		}
	}

	s.logger.Infow("Ticket status updated", "ticket_id", ticketID, "new_status", status)
	updated, err = s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// 定义已下沉到 dto 包；别名是同一类型而非新定义，JSON 字段与 tag 不变。
type TicketSLAInfo = dto.TicketSLAInfo

// GetTicketSLAState 从 sla_states 表查询工单的 SLA 状态。
func (s *TicketService) GetTicketSLAState(ctx context.Context, tenantID int, ticketID int) (*ent.SLAState, error) {
	if s.client == nil {
		return nil, nil
	}
	return s.client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.AggregateIDEQ(ticketID),
		).
		Only(ctx)
}

// GetTicketSLAInfo 获取工单 SLA 信息
func (s *TicketService) GetTicketSLAInfo(ctx context.Context, ticketID int, tenantID int) (*TicketSLAInfo, error) {
	tkt, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}

	info := &TicketSLAInfo{
		TicketID:         tkt.ID,
		TicketNumber:     tkt.TicketNumber,
		Priority:         string(tkt.Priority),
		SLADefinitionID:  0,
		ResponseDeadline: time.Time{},
	}

	// SLA 字段以 sla_states 表为准
	slaState, err := s.client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.AggregateIDEQ(ticketID),
		).
		Only(ctx)
	if err == nil && slaState != nil {
		info.SLADefinitionID = slaState.SLADefinitionID
		info.ResponseDeadline = slaState.ResponseDeadline
		info.ResolutionDeadline = slaState.ResolutionDeadline
		if !slaState.FirstResponseAt.IsZero() {
			info.FirstResponseAt = &slaState.FirstResponseAt
		}
		if !slaState.ResolvedAt.IsZero() {
			info.ResolvedAt = &slaState.ResolvedAt
		}
		if slaState.Status == "paused" && !slaState.PausedAt.IsZero() {
			info.Paused = true
			info.PausedAt = slaState.PausedAt
		}
	} else {
		// Fallback to inline fields
		if tkt.SLADefinitionID != nil {
			info.SLADefinitionID = *tkt.SLADefinitionID
		}
		if tkt.SLAResponseDeadline != nil {
			info.ResponseDeadline = *tkt.SLAResponseDeadline
		}
		if tkt.SLAResolutionDeadline != nil {
			info.ResolutionDeadline = *tkt.SLAResolutionDeadline
		}
		if tkt.FirstResponseAt != nil {
			info.FirstResponseAt = tkt.FirstResponseAt
		}
		if tkt.ResolvedAt != nil {
			info.ResolvedAt = tkt.ResolvedAt
		}
		// 无 sla_states 行时，直接读工单实体内嵌的暂停字段以保持一致。
		if s.client != nil {
			if entTkt, err := s.client.Ticket.Query().
				Where(entTicket.ID(ticketID), entTicket.TenantID(tenantID), entTicket.DeletedAtIsNil()).
				Only(ctx); err == nil && entTkt.SLAStatus == "paused" && !entTkt.SLAPausedAt.IsZero() {
				info.Paused = true
				info.PausedAt = entTkt.SLAPausedAt
			}
		}
	}

	// 获取 SLA 定义名称：定义 ID 来自 sla_states/工单内联字段，必须带 tenant 谓词，
	// 否则跨租户定义 ID 会把别的租户的名称投影到当前租户响应里。
	if info.SLADefinitionID > 0 && s.client != nil {
		sla, err := s.client.SLADefinition.Query().
			Where(
				sladefinition.ID(info.SLADefinitionID),
				sladefinition.TenantID(tenantID),
			).
			Select(sladefinition.FieldName).
			Only(ctx)
		if err == nil && sla != nil {
			info.SLADefinitionName = sla.Name
		}
	}

	now := time.Now()
	if info.Paused && !info.PausedAt.IsZero() {
		now = info.PausedAt
	}
	if info.FirstResponseAt != nil {
		info.ResponseTimeLeft = 0
		info.IsResponseBreached = false
	} else if now.After(info.ResponseDeadline) && !info.ResponseDeadline.IsZero() {
		info.ResponseTimeLeft = 0
		info.IsResponseBreached = true
	} else if !info.ResponseDeadline.IsZero() {
		info.ResponseTimeLeft = int(info.ResponseDeadline.Sub(now).Minutes())
	}

	if info.ResolvedAt != nil {
		info.ResolutionTimeLeft = 0
		info.IsResolutionBreached = false
	} else if now.After(info.ResolutionDeadline) && !info.ResolutionDeadline.IsZero() {
		info.ResolutionTimeLeft = 0
		info.IsResolutionBreached = true
	} else if !info.ResolutionDeadline.IsZero() {
		info.ResolutionTimeLeft = int(info.ResolutionDeadline.Sub(now).Minutes())
	}

	return info, nil
}

// BatchDeleteTickets 批量删除工单
func (s *TicketService) BatchDeleteTickets(ctx context.Context, ticketIDs []int, tenantID int, currentUserID int, currentRole string) error {
	s.logger.Infow("Batch deleting tickets", "ticket_ids", ticketIDs, "tenant_id", tenantID)
	if len(ticketIDs) == 0 {
		return nil
	}
	// M-7 修复：行级数据权限。非全量角色必须对集合中每一个工单都有归属，
	// 任一越权即整体拒绝（fail closed），避免“夹带”他人工单。
	if !isTicketDataScopeAllRole(currentRole) {
		for _, id := range ticketIDs {
			t, err := s.repo.GetByID(ctx, id, tenantID)
			if err != nil {
				return err
			}
			owned := t.RequesterID == currentUserID
			if t.AssigneeID != nil {
				owned = owned || *t.AssigneeID == currentUserID
			}
			if !owned {
				return common.NewForbiddenError(fmt.Sprintf("批量删除被拒绝：工单 %d 非当前用户创建或分配", id))
			}
		}
	}
	return s.repo.BatchDelete(ctx, ticketIDs, tenantID)
}

// EscalateTicket 升级工单
func (s *TicketService) EscalateTicket(ctx context.Context, ticketID int, reason string, tenantID int, escalatedBy int) (*ticket.Ticket, error) {
	s.logger.Infow("Escalating ticket", "ticket_id", ticketID, "reason", reason, "tenant_id", tenantID)

	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}

	// 状态机校验：升级会强制置为 in_progress，终态（已解决/已关闭/已取消）不允许被拉回
	if !IsValidTicketStatusTransition(string(current.Status), string(ticket.StatusInProgress)) {
		return nil, fmt.Errorf("invalid status transition for escalation: %s -> %s", current.Status, ticket.StatusInProgress)
	}

	newPriority := s.getEscalatedPriority(string(current.Priority))
	newAssignee := s.getEscalationAssignee(newPriority, tenantID)

	params := &ticket.UpdateParams{
		Version: current.Version,
		Priority: func() *ticket.Priority {
			p := ticket.Priority(newPriority)
			return &p
		}(),
		AssigneeID: &newAssignee,
		Status: func() *ticket.Status {
			st := ticket.StatusInProgress
			return &st
		}(),
	}

	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, params, tenantID, "escalated")
	if err != nil {
		s.logger.Errorw("Failed to escalate ticket", "error", err, "ticket_id", ticketID)
		return nil, fmt.Errorf("failed to escalate ticket: %w", err)
	}

	// QA-0439：escalate 是生命周期关键动作，必须落 workflow_records 供历史
	// 追溯（词表 WorkflowActionEscalate 早已定义但从未被写入，属死枚举）。
	// 记录失败仅告警不回滚——升级主流程已提交，审计增强不阻断业务。
	if _, rerr := s.client.TicketWorkflowRecord.Create().
		SetAction(string(dto.WorkflowActionEscalate)).
		SetTicketID(ticketID).
		SetOperatorID(escalatedBy).
		SetTenantID(tenantID).
		SetFromStatus(string(current.Status)).
		SetToStatus(string(updated.Status)).
		SetReason(reason).
		SetCreatedAt(time.Now()).
		Save(ctx); rerr != nil {
		s.logger.Warnw("Failed to record escalate workflow record", "ticket_id", ticketID, "operator_id", escalatedBy, "error", rerr)
	}

	if s.notificationSvc != nil {
		if err := s.notificationSvc.NotifyTicketAssigned(ctx, ticketID, newAssignee, tenantID); err != nil {
			s.logger.Warnw("Escalation notification enqueue failed", "error", err, "ticket_id", ticketID)
		}
	}

	s.logger.Infow("Ticket escalated", "ticket_id", ticketID, "new_priority", newPriority, "new_assignee", newAssignee)

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}

	return updated, nil
}

// SearchTickets 高级搜索工单
func (s *TicketService) SearchTickets(ctx context.Context, searchTerm string, tenantID int) ([]*ticket.Ticket, error) {
	s.logger.Infow("Searching tickets", "search_term", searchTerm, "tenant_id", tenantID)
	term := strings.TrimSpace(searchTerm)
	if term == "" {
		return []*ticket.Ticket{}, nil
	}
	// V2 Repository 暂不提供全文搜索，走 ent 客户端查询并转为领域模型
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for search")
	}
	ents, err := s.client.Ticket.Query().
		Where(
			entTicket.TenantID(tenantID),
			entTicket.Or(
				entTicket.TitleContains(strings.ToLower(term)),
				entTicket.DescriptionContains(strings.ToLower(term)),
			),
		).
		Order(ent.Desc(entTicket.FieldCreatedAt)).
		Limit(100).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to search tickets: %w", err)
	}
	result := make([]*ticket.Ticket, len(ents))
	for i, e := range ents {
		result[i] = s.entToDomain(e)
	}
	return result, nil
}

// GetOverdueTickets 获取逾期工单（V2 走 SLA 服务或 Repository 兜底）
func (s *TicketService) GetOverdueTickets(ctx context.Context, tenantID int) ([]*ticket.Ticket, error) {
	s.logger.Infow("Getting overdue tickets", "tenant_id", tenantID)
	if s.slaSvc != nil {
		ents, err := s.slaSvc.GetOverdueTickets(ctx, tenantID)
		if err == nil {
			result := make([]*ticket.Ticket, len(ents))
			for i, e := range ents {
				result[i] = s.entToDomain(e)
			}
			return result, nil
		}
		s.logger.Warnw("slaSvc.GetOverdueTickets failed, falling back", "error", err)
	}
	ents, err := s.repo.FindOverdue(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to get overdue tickets: %w", err)
	}
	return ents, nil
}

// GetTicketsByAssignee 获取指定处理人的工单
func (s *TicketService) GetTicketsByAssignee(ctx context.Context, assigneeID int, tenantID int) ([]*ticket.Ticket, error) {
	s.logger.Infow("Getting tickets by assignee", "assignee_id", assigneeID, "tenant_id", tenantID)
	return s.repo.FindByAssignee(ctx, assigneeID, tenantID)
}

// GetTicketActivity 获取工单活动日志（合并 comments、attachments、状态变更）
func (s *TicketService) GetTicketActivity(ctx context.Context, ticketID int, tenantID int) ([]map[string]interface{}, error) {
	s.logger.Infow("Getting ticket activity", "ticket_id", ticketID, "tenant_id", tenantID)
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for activity query")
	}
	tkt, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("工单不存在: %w", err)
	}

	// QA-0439：ticket_workflow_records 是第一事实源——各动作入口（accept/reject/
	// forward/cc/approve/reopen/escalate…）落库时已带真实 operator，读侧以它为主
	// 并富化姓名；工单字段合成（created/assigned/first_response/resolved/closed/
	// rating）仅兜底 records 词表未覆盖的动作。全表统一按 createdAt 稳定倒序，
	// 修复旧实现把 assigned 挂在 UpdatedAt 上导致的历史乱序与操作者丢失。
	type activityEntry struct {
		action   string
		details  string
		ts       time.Time
		userID   int
		userName string
		oldValue interface{}
		newValue interface{}
	}
	entries := make([]activityEntry, 0, 8)

	// —— 1) 第一事实源：workflow_records（带租户谓词）——
	records, rerr := s.client.TicketWorkflowRecord.Query().
		Where(
			entTicketworkflowrecord.TicketIDEQ(ticketID),
			entTicketworkflowrecord.TenantIDEQ(tenantID),
		).
		Order(ent.Asc(entTicketworkflowrecord.FieldCreatedAt)).
		All(ctx)
	if rerr != nil {
		s.logger.Warnw("Failed to get workflow records for activity", "ticket_id", ticketID, "error", rerr)
	}

	// operator 批量富化：单次查询 + 租户谓词（同族泄漏防线见 QA-0352/0368/0373），
	// 脏 operator_id（跨租/已删）留空姓名，不虚构、不 panic。
	operatorIDs := make([]int, 0, len(records))
	seen := make(map[int]bool, len(records))
	for _, r := range records {
		if r.OperatorID > 0 && !seen[r.OperatorID] {
			operatorIDs = append(operatorIDs, r.OperatorID)
			seen[r.OperatorID] = true
		}
	}
	operatorNames := make(map[int]string, len(operatorIDs))
	if len(operatorIDs) > 0 {
		users, uerr := s.client.User.Query().
			Where(user.IDIn(operatorIDs...), user.TenantIDEQ(tenantID)).
			All(ctx)
		if uerr != nil {
			s.logger.Warnw("Failed to enrich workflow record operators", "ticket_id", ticketID, "error", uerr)
		}
		for _, u := range users {
			name := u.Name
			if name == "" {
				name = u.Username
			}
			operatorNames[u.ID] = name
		}
	}

	acceptRecordedAt := time.Time{}
	recordedActions := make(map[string]bool, len(records))
	for _, r := range records {
		recordedActions[r.Action] = true
		if r.Action == string(dto.WorkflowActionAccept) && acceptRecordedAt.IsZero() {
			acceptRecordedAt = r.CreatedAt
		}
		entries = append(entries, activityEntry{
			action:   r.Action,
			details:  workflowRecordDetails(r.Action, r.Reason, r.Comment),
			ts:       r.CreatedAt,
			userID:   r.OperatorID,
			userName: operatorNames[r.OperatorID],
			newValue: firstNonEmptyStr(r.Reason, r.Comment),
		})
	}

	// —— 2) 兜底合成：records 词表未覆盖的生命周期事实 ——
	requesterName := s.lookupUserName(ctx, tenantID, tkt.RequesterID)
	entries = append(entries, activityEntry{
		action: "created", details: "工单已创建", ts: tkt.CreatedAt,
		userID: tkt.RequesterID, userName: requesterName, newValue: tkt.Title,
	})

	comments, cerr := s.client.TicketComment.Query().
		Where(entTicketComment.TicketID(ticketID)).
		// QA-0373: 评论作者富化必须按当前租户收窄（保留既有防线）。
		WithUser(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) }).
		Order(ent.Asc(entTicketComment.FieldCreatedAt)).
		All(ctx)
	if cerr != nil {
		s.logger.Warnw("Failed to get comments for activity", "error", cerr)
	} else {
		for _, c := range comments {
			userName := ""
			if c.Edges.User != nil {
				userName = c.Edges.User.Name
				if userName == "" {
					userName = c.Edges.User.Username
				}
			}
			entries = append(entries, activityEntry{
				action: "commented", details: "添加了评论", ts: c.CreatedAt,
				userID: c.UserID, userName: userName,
			})
		}
	}

	assigneeName := ""
	if tkt.AssigneeID != nil && *tkt.AssigneeID > 0 {
		assigneeName = s.lookupUserName(ctx, tenantID, *tkt.AssigneeID)
		// 分配时间优先取 records 首条 accept（受理即分配，QA-0439 排序语义），
		// 无 records 时退回 UpdatedAt（存量数据兼容）。
		assignedAt := tkt.UpdatedAt
		if !acceptRecordedAt.IsZero() {
			assignedAt = acceptRecordedAt
		}
		entries = append(entries, activityEntry{
			action: "assigned", details: "工单已分配", ts: assignedAt,
			userID: *tkt.AssigneeID, userName: assigneeName,
			newValue: fmt.Sprintf("%d", *tkt.AssigneeID),
		})
	}
	if tkt.FirstResponseAt != nil {
		frUser, frName := 0, ""
		if tkt.AssigneeID != nil && *tkt.AssigneeID > 0 {
			frUser = *tkt.AssigneeID
			frName = assigneeName
		}
		entries = append(entries, activityEntry{
			action: "first_response", details: "首次响应工单", ts: *tkt.FirstResponseAt,
			userID: frUser, userName: frName,
		})
	}
	// QA-0439 复验：resolve/close 已由状态写入事务落 workflow_records（带真实操作者）。
	// 兜底合成只在 records 未覆盖该动作时生效，否则同一动作会出现两条——一条带操作者、
	// 一条 uid=0 的合成条目，前端仍会把后者显示为「系统」。
	if tkt.ResolvedAt != nil && !recordedActions[string(dto.WorkflowActionResolve)] {
		entries = append(entries, activityEntry{
			action: "resolved", details: "工单已解决", ts: *tkt.ResolvedAt,
		})
	}
	if tkt.ClosedAt != nil && !recordedActions[string(dto.WorkflowActionClose)] {
		entries = append(entries, activityEntry{
			action: "closed", details: "工单已关闭", ts: *tkt.ClosedAt,
		})
	}
	if tkt.RatedAt != nil {
		ratedName := ""
		if tkt.RatedBy != nil && *tkt.RatedBy > 0 {
			ratedName = s.lookupUserName(ctx, tenantID, *tkt.RatedBy)
		}
		entries = append(entries, activityEntry{
			action: "rated", details: "满意度评价", ts: *tkt.RatedAt,
			userID:   nilIntVal(tkt.RatedBy),
			userName: ratedName,
			newValue: tkt.RatingComment,
		})
	}

	// —— 3) 统一稳定排序：createdAt 倒序（QA-0439 乱序修复）——
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].ts.After(entries[j].ts) })

	// 响应契约与全局 API 字段规范一致：camelCase + id，前端历史 Tab 直接消费
	activities := make([]map[string]interface{}, 0, len(entries))
	for seq, e := range entries {
		activities = append(activities, map[string]interface{}{
			"id":        seq + 1,
			"action":    e.action,
			"details":   e.details,
			"createdAt": e.ts,
			"userId":    e.userID,
			"userName":  e.userName,
			"oldValue":  e.oldValue,
			"newValue":  e.newValue,
		})
	}
	return activities, nil
}

// lookupUserName 租户内按主键富化用户展示名（Name 优先，退 Username），查不到留空。
func (s *TicketService) lookupUserName(ctx context.Context, tenantID, userID int) string {
	if userID <= 0 {
		return ""
	}
	u, err := s.client.User.Query().
		Where(user.IDEQ(userID), user.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		return ""
	}
	if u.Name != "" {
		return u.Name
	}
	return u.Username
}

// workflowRecordDetails 把 records 动作词表映射为历史展示文案，reason/comment 作补充。
func workflowRecordDetails(action, reason, comment string) string {
	switch action {
	case string(dto.WorkflowActionAccept):
		return "受理工单"
	case string(dto.WorkflowActionReject):
		return "驳回工单"
	case string(dto.WorkflowActionWithdraw):
		return "撤回工单"
	case string(dto.WorkflowActionForward):
		return "转派工单"
	case string(dto.WorkflowActionCC):
		return "抄送工单"
	case string(dto.WorkflowActionEscalate):
		return "升级工单"
	case string(dto.WorkflowActionApprove):
		return "审批通过"
	case string(dto.WorkflowActionApproveReject):
		return "审批驳回"
	case string(dto.WorkflowActionDelegate):
		return "审批委托"
	case string(dto.WorkflowActionResolve):
		return "工单已解决"
	case string(dto.WorkflowActionClose):
		return "工单已关闭"
	case string(dto.WorkflowActionReopen):
		return "工单已重开"
	}
	if reason != "" {
		return reason
	}
	if comment != "" {
		return comment
	}
	return action
}

// firstNonEmptyStr 返回第一个非空字符串（全空返回空串）。
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// nilIntVal 取 *int 值（nil 返回 0），用于可选操作者字段合成。
func nilIntVal(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// ==================== 辅助函数 ====================

// getEscalatedPriority 获取升级后的优先级
func (s *TicketService) getEscalatedPriority(currentPriority string) string {
	switch currentPriority {
	case "low":
		return "medium"
	case "medium":
		return "high"
	case "high":
		return "critical"
	default:
		return "high"
	}
}

// getEscalationAssignee 获取升级后的处理人
func (s *TicketService) getEscalationAssignee(priority string, tenantID int) int {
	switch priority {
	case "critical":
		return 1
	case "high":
		return 2
	default:
		return 3
	}
}

// entToDomain 将 ent.Ticket 转为领域模型（用于 SearchTickets / GetOverdueTickets 等结果适配）
func (s *TicketService) entToDomain(e *ent.Ticket) *ticket.Ticket {
	if e == nil {
		return nil
	}
	t := &ticket.Ticket{
		ID:           e.ID,
		TicketNumber: e.TicketNumber,
		Title:        e.Title,
		Description:  e.Description,
		Status:       ticket.Status(e.Status),
		Type:         ticket.Type(e.Type),
		Priority:     ticket.Priority(e.Priority),
		RequesterID:  e.RequesterID,
		TenantID:     e.TenantID,
		Version:      e.Version,
		CreatedAt:    e.CreatedAt,
		UpdatedAt:    e.UpdatedAt,
	}
	if e.AssigneeID > 0 {
		aid := e.AssigneeID
		t.AssigneeID = &aid
	}
	if e.CategoryID > 0 {
		cid := e.CategoryID
		t.CategoryID = &cid
	}
	if e.Resolution != "" {
		r := e.Resolution
		t.Resolution = &r
	}
	if !e.FirstResponseAt.IsZero() {
		ft := e.FirstResponseAt
		t.FirstResponseAt = &ft
	}
	if !e.ResolvedAt.IsZero() {
		rt := e.ResolvedAt
		t.ResolvedAt = &rt
	}
	return t
}

// ==================== 导出/导入/批量分配/分析 ====================

// ticketExportHeaders 是工单导出的列顺序，与 ExportTickets 写入的行 map key 一一对应。
var ticketExportHeaders = []string{"工单编号", "标题", "描述", "状态", "优先级", "创建时间", "更新时间"}

// ExportTickets 导出工单。
//
// 导出是「第二个读取通道」，必须与列表共用同一套可见性判定：
//   - 租户隔离（TenantID）；
//   - 软删过滤（DeletedAtIsNil）—— 已删除的工单不该出现在导出文件里；
//   - 行级数据权限（ticket.DataScopePredicates）—— 普通角色只能导出本人
//     创建或分配给本人的工单，否则一次导出就能把全租户工单连同描述正文
//     下载走，绕开列表页 DataScope。
//
// 三者缺一都会让导出比页面「看得更多」，这是本次修复的核心。
func (s *TicketService) ExportTickets(ctx context.Context, tenantID int, filters map[string]interface{}, format string, currentUserID int, currentRole string) ([]byte, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for export")
	}
	query := s.client.Ticket.Query().Where(
		entTicket.TenantID(tenantID),
		entTicket.DeletedAtIsNil(),
	)
	if status, ok := filters["status"].(string); ok && status != "" {
		query = query.Where(entTicket.StatusEQ(status))
	}
	if priority, ok := filters["priority"].(string); ok && priority != "" {
		query = query.Where(entTicket.PriorityEQ(priority))
	}
	// 行级数据权限：与列表/统计同一口径（datascope 单一源 → 同一谓词函数）。
	scope := datascope.ForTicketReader(currentRole)
	query = query.Where(ticket.DataScopePredicates(scope, currentUserID)...)
	// 导出必须有显式排序：按自然顺序返回时，同一份数据两次导出的行序会不一致。
	tickets, err := query.Order(ent.Asc(entTicket.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	exportData := make([]map[string]interface{}, 0, len(tickets))
	for _, t := range tickets {
		exportData = append(exportData, map[string]interface{}{
			"工单编号": t.TicketNumber,
			"标题":   t.Title,
			"描述":   t.Description,
			"状态":   t.Status,
			"优先级":  t.Priority,
			"创建时间": t.CreatedAt.Format("2006-01-02 15:04:05"),
			"更新时间": t.UpdatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	switch format {
	case "csv":
		return s.generateCSV(exportData, ticketExportHeaders)
	case "excel":
		return s.generateExcel(exportData, ticketExportHeaders)
	case "json":
		return json.Marshal(exportData)
	default:
		return nil, fmt.Errorf("不支持的导出格式: %s", format)
	}
}

// ImportTickets 导入工单
func (s *TicketService) ImportTickets(ctx context.Context, tenantID int, data []byte, format string) error {
	var tickets []map[string]interface{}
	switch format {
	case "csv":
		parsed, err := s.parseCSV(data)
		if err != nil {
			return err
		}
		tickets = parsed
	case "excel":
		parsed, err := s.parseExcel(data)
		if err != nil {
			return err
		}
		tickets = parsed
	case "json":
		if err := json.Unmarshal(data, &tickets); err != nil {
			return err
		}
	default:
		return fmt.Errorf("不支持的导入格式: %s", format)
	}
	for _, ticketData := range tickets {
		title, _ := ticketData["标题"].(string)
		desc, _ := ticketData["描述"].(string)
		priority, _ := ticketData["优先级"].(string)
		_, err := s.CreateTicket(ctx, &dto.CreateTicketRequest{
			Title:       title,
			Description: desc,
			Priority:    priority,
			RequesterID: 1,
		}, tenantID)
		if err != nil {
			return fmt.Errorf("导入工单失败: %v", err)
		}
	}
	return nil
}

// AssignTickets 批量分配工单
func (s *TicketService) AssignTickets(ctx context.Context, tenantID int, ticketIDs []int, assigneeID int) error {
	if s.client == nil {
		return fmt.Errorf("ent client not available for assign")
	}
	assigneeExists, err := s.client.User.Query().Where(user.IDEQ(assigneeID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).Exist(ctx)
	if err != nil || !assigneeExists {
		return fmt.Errorf("分配者不存在: %v", err)
	}
	for _, ticketID := range ticketIDs {
		current, err := s.repo.GetByID(ctx, ticketID, tenantID)
		if err != nil {
			return fmt.Errorf("查询工单 %d 失败: %v", ticketID, err)
		}
		if err := current.Assign(assigneeID); err != nil {
			return fmt.Errorf("分配工单 %d 失败: %v", ticketID, err)
		}
		status := current.Status
		if _, err := s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{
			AssigneeID: &assigneeID, Status: &status, Version: current.Version,
		}, tenantID, "batch_assigned"); err != nil {
			return fmt.Errorf("分配工单 %d 失败: %v", ticketID, err)
		}
	}
	return nil
}

// BatchCloseTickets 批量关闭工单。
// 逐条执行状态机校验，单条失败不阻塞其余工单，结果通过 BatchResult 返回。
func (s *TicketService) BatchCloseTickets(ctx context.Context, ticketIDs []int, tenantID int, closeReason string) *BatchResult {
	result := &BatchResult{Total: len(ticketIDs)}
	for _, ticketID := range ticketIDs {
		if _, err := s.CloseTicket(ctx, ticketID, tenantID, closeReason); err != nil {
			result.FailedIDs = append(result.FailedIDs, ticketID)
			s.logger.Warnw("batch close: skip ticket", "ticket_id", ticketID, "error", err)
		} else {
			result.Succeeded++
		}
	}
	return result
}

// BatchUpdatePriority 批量更新优先级。
// 逐条执行，单条失败不阻塞其余工单，结果通过 BatchResult 返回。
func (s *TicketService) BatchUpdatePriority(ctx context.Context, ticketIDs []int, priority string, tenantID int) *BatchResult {
	result := &BatchResult{Total: len(ticketIDs)}
	for _, ticketID := range ticketIDs {
		current, err := s.repo.GetByID(ctx, ticketID, tenantID)
		if err != nil {
			result.FailedIDs = append(result.FailedIDs, ticketID)
			s.logger.Warnw("batch update priority: skip ticket", "ticket_id", ticketID, "error", err)
			continue
		}
		p := ticket.Priority(priority)
		_, err = s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{
			Priority: &p, Version: current.Version,
		}, tenantID, "batch_priority_updated")
		if err != nil {
			result.FailedIDs = append(result.FailedIDs, ticketID)
			s.logger.Warnw("batch update priority: skip ticket", "ticket_id", ticketID, "error", err)
		} else {
			result.Succeeded++
		}
	}
	return result
}

// BatchResult 批量操作结果
type BatchResult struct {
	Total     int   `json:"total"`
	Succeeded int   `json:"succeeded"`
	FailedIDs []int `json:"failedIds"`
}

// ==================== 模板 CRUD ====================

// CreateTicketTemplate 创建工单模板
func (s *TicketService) CreateTicketTemplate(ctx context.Context, tenantID int, req interface{}) (interface{}, error) {
	createReq, ok := req.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("无效的请求参数类型")
	}
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for template")
	}
	formFields := createReq.FormFields
	if formFields == nil {
		formFields = make(map[string]interface{})
	}
	if len(createReq.Fields) > 0 {
		formFields["fields"] = createReq.Fields
	}
	isActive := true
	if createReq.IsActive != nil {
		isActive = *createReq.IsActive
	}
	priority := strings.TrimSpace(createReq.Priority)
	if priority == "" {
		priority = "medium"
	}

	templateService := NewTicketTemplateService(s.client)
	serviceReq := &CreateTemplateRequest{
		Name:          createReq.Name,
		Description:   createReq.Description,
		Category:      createReq.Category,
		Priority:      priority,
		FormFields:    formFields,
		WorkflowSteps: createReq.WorkflowSteps,
		IsActive:      isActive,
		TenantID:      tenantID,
	}
	template, err := templateService.CreateTemplate(ctx, serviceReq)
	if err != nil {
		return nil, err
	}
	return s.toTicketTemplateDTO(template)
}

// UpdateTicketTemplate 更新工单模板
func (s *TicketService) UpdateTicketTemplate(ctx context.Context, tenantID int, templateID int, req interface{}) (interface{}, error) {
	updateReq, ok := req.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("无效的请求参数类型")
	}
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for template")
	}
	formFields := updateReq.FormFields
	if formFields == nil && len(updateReq.Fields) > 0 {
		formFields = map[string]interface{}{"fields": updateReq.Fields}
	} else if len(updateReq.Fields) > 0 {
		formFields["fields"] = updateReq.Fields
	}
	isActive := updateReq.IsActive
	priority := strings.TrimSpace(updateReq.Priority)
	templateService := NewTicketTemplateService(s.client)
	serviceReq := &UpdateTemplateRequest{
		Name:          updateReq.Name,
		Description:   updateReq.Description,
		Category:      updateReq.Category,
		Priority:      priority,
		FormFields:    formFields,
		WorkflowSteps: updateReq.WorkflowSteps,
		IsActive:      isActive,
	}
	template, err := templateService.UpdateTemplate(ctx, templateID, serviceReq, tenantID)
	if err != nil {
		return nil, err
	}
	return s.toTicketTemplateDTO(template)
}

// DeleteTicketTemplate 删除工单模板
func (s *TicketService) DeleteTicketTemplate(ctx context.Context, tenantID int, templateID int) error {
	if s.client == nil {
		return fmt.Errorf("ent client not available for template")
	}
	templateService := NewTicketTemplateService(s.client)
	return templateService.DeleteTemplate(ctx, templateID, tenantID)
}

// GetTicketTemplates 获取工单模板列表
func (s *TicketService) GetTicketTemplates(ctx context.Context, tenantID int) ([]interface{}, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for template")
	}
	templateService := NewTicketTemplateService(s.client)
	// 不带 Page/PageSize：ListTemplates 只在两者都为正时才加 Limit，
	// 这里要的是契约声明的全量列表。写死 PageSize=100 会让第 101 个模板
	// 既不出现在 items 里，也不体现在 handler 的 total=len(items) 上。
	templates, _, err := templateService.ListTemplates(ctx, &ListTemplatesRequest{
		TenantID:  tenantID,
		SortBy:    "created_at",
		SortOrder: "desc",
	})
	if err != nil {
		return nil, err
	}
	result := make([]interface{}, 0, len(templates))
	for _, template := range templates {
		templateDTO, err := s.toTicketTemplateDTO(template)
		if err != nil {
			return nil, err
		}
		result = append(result, templateDTO)
	}
	return result, nil
}

// GetTicketTemplate 获取工单模板详情
func (s *TicketService) GetTicketTemplate(ctx context.Context, tenantID int, templateID int) (*dto.TicketTemplate, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for template")
	}
	templateService := NewTicketTemplateService(s.client)
	template, err := templateService.GetTemplate(ctx, templateID, tenantID)
	if err != nil {
		return nil, err
	}
	return s.toTicketTemplateDTO(template)
}

// UpdateTicketTemplateStatus 启用或停用工单模板
func (s *TicketService) UpdateTicketTemplateStatus(ctx context.Context, tenantID int, templateID int, isActive bool) (*dto.TicketTemplate, error) {
	returned, err := s.UpdateTicketTemplate(ctx, tenantID, templateID, &dto.TicketTemplate{
		IsActive: &isActive,
	})
	if err != nil {
		return nil, err
	}
	template, ok := returned.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("invalid template response type")
	}
	return template, nil
}

// CopyTicketTemplate 复制工单模板
func (s *TicketService) CopyTicketTemplate(ctx context.Context, tenantID int, templateID int, newName string) (*dto.TicketTemplate, error) {
	source, err := s.GetTicketTemplate(ctx, tenantID, templateID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(newName) == "" {
		newName = source.Name + " - 副本"
	}
	copied, err := s.CreateTicketTemplate(ctx, tenantID, &dto.TicketTemplate{
		Name:          newName,
		Description:   source.Description,
		Category:      source.Category,
		Priority:      source.Priority,
		Fields:        source.Fields,
		FormFields:    source.FormFields,
		WorkflowSteps: source.WorkflowSteps,
		IsActive:      source.IsActive,
	})
	if err != nil {
		return nil, err
	}
	template, ok := copied.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("invalid template response type")
	}
	return template, nil
}

// GetTicketTemplateCategories 获取模板分类
func (s *TicketService) GetTicketTemplateCategories(ctx context.Context, tenantID int) ([]string, error) {
	templates, err := s.GetTicketTemplates(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	categories := make([]string, 0)
	for _, item := range templates {
		template, ok := item.(*dto.TicketTemplate)
		if !ok || strings.TrimSpace(template.Category) == "" {
			continue
		}
		if !seen[template.Category] {
			seen[template.Category] = true
			categories = append(categories, template.Category)
		}
	}
	return categories, nil
}

func (s *TicketService) toTicketTemplateDTO(template *ent.TicketTemplate) (*dto.TicketTemplate, error) {
	var formFields map[string]interface{}
	if len(template.FormFields) > 0 {
		if err := json.Unmarshal(template.FormFields, &formFields); err != nil {
			s.logger.Warnw("反序列化表单字段失败", "error", err, "template_id", template.ID)
			formFields = make(map[string]interface{})
		}
	} else {
		formFields = make(map[string]interface{})
	}

	var workflowSteps []map[string]interface{}
	if len(template.WorkflowSteps) > 0 {
		if err := json.Unmarshal(template.WorkflowSteps, &workflowSteps); err != nil {
			s.logger.Warnw("反序列化工作流步骤失败", "error", err, "template_id", template.ID)
			workflowSteps = nil
		}
	}

	fields := make([]map[string]interface{}, 0)
	if rawFields, ok := formFields["fields"]; ok {
		if encoded, err := json.Marshal(rawFields); err == nil {
			_ = json.Unmarshal(encoded, &fields)
		}
	}

	isActive := template.IsActive
	return &dto.TicketTemplate{
		ID:            template.ID,
		Name:          template.Name,
		Description:   template.Description,
		Category:      template.Category,
		Priority:      template.Priority,
		Fields:        fields,
		FormFields:    formFields,
		WorkflowSteps: workflowSteps,
		IsActive:      &isActive,
		CreatedAt:     template.CreatedAt,
		UpdatedAt:     template.UpdatedAt,
	}, nil
}

// ==================== CSV / Excel / JSON 独立实现（V2 不依赖 V1） ====================

// generateCSV 生成 CSV
func (s *TicketService) generateCSV(data []map[string]interface{}, headers []string) ([]byte, error) {
	var buf bytes.Buffer
	// Excel/WPS 没有 UTF-8 BOM 会把中文列按本地编码解析成乱码。
	buf.WriteString("\ufeff")
	writer := csv.NewWriter(&buf)
	if err := writer.Write(headers); err != nil {
		return nil, err
	}
	for _, row := range data {
		record := make([]string, 0, len(headers))
		for _, header := range headers {
			value := row[header]
			if value == nil {
				record = append(record, "")
			} else {
				record = append(record, fmt.Sprintf("%v", value))
			}
		}
		if err := writer.Write(sanitizeSpreadsheetRow(record)); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// generateExcel 生成 xlsx 字节流，与下载文件名声明的 .xlsx 格式保持一致。
func (s *TicketService) generateExcel(data []map[string]interface{}, headers []string) ([]byte, error) {
	const sheet = "Sheet1"
	f := excelize.NewFile()
	setCell := func(col, row int, value interface{}) error {
		cell, err := excelize.CoordinatesToCellName(col, row)
		if err != nil {
			return err
		}
		f.SetCellValue(sheet, cell, value)
		return nil
	}
	for i, header := range headers {
		if err := setCell(i+1, 1, header); err != nil {
			return nil, err
		}
	}
	for rowIndex, row := range data {
		for colIndex, header := range headers {
			value := ""
			if v := row[header]; v != nil {
				value = fmt.Sprintf("%v", v)
			}
			if err := setCell(colIndex+1, rowIndex+2, sanitizeSpreadsheetCell(value)); err != nil {
				return nil, err
			}
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, fmt.Errorf("生成Excel失败: %w", err)
	}
	return buf.Bytes(), nil
}

// parseCSV 解析 CSV
func (s *TicketService) parseCSV(data []byte) ([]map[string]interface{}, error) {
	reader := csv.NewReader(bytes.NewReader(data))
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("CSV文件格式错误")
	}
	headers := records[0]
	result := make([]map[string]interface{}, 0, len(records)-1)
	for i := 1; i < len(records); i++ {
		row := make(map[string]interface{})
		for j, header := range headers {
			if j < len(records[i]) {
				row[header] = records[i][j]
			}
		}
		result = append(result, row)
	}
	return result, nil
}

// parseExcel 解析 Excel（与 V1 一致：暂返回空结果）
func (s *TicketService) parseExcel(data []byte) ([]map[string]interface{}, error) {
	return []map[string]interface{}{}, nil
}

// ==================== MSP 相关方法 ====================

// GetCustomerTicketsForMSP 获取 MSP 视角下的客户工单。
// 第二个返回值是该客户租户（叠加 status 过滤）的全量计数：分页信封的 total 必须是总量，
// 历史实现只返回当前页列表，handler 只能用 len() 冒充 total。
func (s *TicketService) GetCustomerTicketsForMSP(ctx context.Context, userID, customerTenantID int, status *string, page, pageSize int) ([]*ticket.Ticket, int, error) {
	if s.client == nil {
		return nil, 0, fmt.Errorf("ent client not available for MSP query")
	}
	query := s.client.Ticket.Query().Where(entTicket.TenantIDEQ(customerTenantID))
	if status != nil && *status != "" {
		query = query.Where(entTicket.StatusEQ(*status))
	}
	total, err := query.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count customer tickets for MSP: %w", err)
	}
	if page > 0 && pageSize > 0 {
		offset := (page - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}
	query = query.Order(ent.Desc(entTicket.FieldCreatedAt))
	ents, err := query.All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get customer tickets for MSP: %w", err)
	}
	result := make([]*ticket.Ticket, len(ents))
	for i, e := range ents {
		result[i] = s.entToDomain(e)
	}
	return result, total, nil
}

// AssignMSPTechnician 为工单分配 MSP 技术员
func (s *TicketService) AssignMSPTechnician(ctx context.Context, ticketID, customerTenantID, assignerID int) (*ticket.Ticket, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for MSP assign")
	}
	t, err := s.client.Ticket.Get(ctx, ticketID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("工单不存在")
		}
		return nil, err
	}
	if t.TenantID != customerTenantID {
		return nil, fmt.Errorf("工单不属于指定客户租户")
	}
	// 分配与同步命令在 EntRepository 中同事务提交。
	current, err := s.repo.GetByID(ctx, ticketID, customerTenantID)
	if err != nil {
		return nil, err
	}
	if err := current.Assign(assignerID); err != nil {
		return nil, err
	}
	status := current.Status
	updated, err := s.updateTicketWithFeishuCommand(ctx, ticketID, &ticket.UpdateParams{
		AssigneeID: &assignerID, Status: &status, Version: current.Version,
	}, customerTenantID, "msp_assigned")
	if err != nil {
		return nil, fmt.Errorf("failed to assign MSP technician: %w", err)
	}

	// 异步同步工单到飞书
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		go func() {
			ctx2, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			// 获取Feishu连接器
			conn, ok := s.connectorManager.Get(customerTenantID, "feishu")
			if !ok {
				// 飞书连接器未配置，忽略
				return
			}
			feishuConn, ok := conn.(*feishuConnector.Feishu)
			if !ok {
				return
			}
			// 命令纪律：数据库事务内禁止连接器/HTTP 外部调用——mapping 读写
			// 由 SyncTicketToFeishu 内部短事务分相处理，不再包一层 tx。
			if _, err := feishuConn.SyncTicketToFeishu(ctx2, s.client, s.toEntTicket(updated)); err != nil {
				s.logger.Warnw("Failed to sync ticket to feishu", "error", err, "ticket_id", updated.ID)
				return
			}
		}()
	}

	return updated, nil
}

// GetMSPCustomerReports 获取 MSP 客户报告。
//
// 本方法按 mspTenantID 聚合 MSP 自己租户下的工单，不按被服务的客户租户分组，
// 因此一次只产出一行汇总。这里只统一字段契约（camelCase DTO），不改变统计口径。
func (s *TicketService) GetMSPCustomerReports(ctx context.Context, mspTenantID int, dateFrom, dateTo time.Time) ([]*dto.MSPCustomerReportResponse, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for MSP reports")
	}
	query := s.client.Ticket.Query().Where(entTicket.TenantID(mspTenantID))
	if !dateFrom.IsZero() {
		query = query.Where(entTicket.CreatedAtGTE(dateFrom))
	}
	if !dateTo.IsZero() {
		query = query.Where(entTicket.CreatedAtLTE(dateTo))
	}
	tickets, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get MSP customer reports: %w", err)
	}
	statusCount := make(map[string]int)
	for _, t := range tickets {
		statusCount[t.Status]++
	}
	return []*dto.MSPCustomerReportResponse{{
		MSPTenantID:   mspTenantID,
		DateFrom:      reportTimePtr(dateFrom),
		DateTo:        reportTimePtr(dateTo),
		TotalTickets:  len(tickets),
		StatusSummary: statusCount,
	}}, nil
}

// GetMSPPerformanceReports 获取 MSP 性能报告（口径限制同上，单行汇总）。
func (s *TicketService) GetMSPPerformanceReports(ctx context.Context, mspTenantID int, dateFrom, dateTo time.Time) ([]*dto.MSPPerformanceReportResponse, error) {
	if s.client == nil {
		return nil, fmt.Errorf("ent client not available for MSP performance")
	}
	query := s.client.Ticket.Query().Where(entTicket.TenantID(mspTenantID))
	if !dateFrom.IsZero() {
		query = query.Where(entTicket.CreatedAtGTE(dateFrom))
	}
	if !dateTo.IsZero() {
		query = query.Where(entTicket.CreatedAtLTE(dateTo))
	}
	tickets, err := query.All(ctx)
	if err != nil {
		return nil, err
	}
	resolvedCount := 0
	var totalResolutionTime time.Duration
	for _, t := range tickets {
		if t.Status == "resolved" {
			resolvedCount++
			if !t.UpdatedAt.IsZero() {
				totalResolutionTime += t.UpdatedAt.Sub(t.CreatedAt)
			}
		}
	}
	avgResolution := time.Duration(0)
	if resolvedCount > 0 {
		avgResolution = totalResolutionTime / time.Duration(resolvedCount)
	}
	return []*dto.MSPPerformanceReportResponse{{
		MSPTenantID:        mspTenantID,
		DateFrom:           reportTimePtr(dateFrom),
		DateTo:             reportTimePtr(dateTo),
		TotalTickets:       len(tickets),
		ResolvedTickets:    resolvedCount,
		AvgResolutionHours: avgResolution.Hours(),
	}}, nil
}

// reportTimePtr 把零值时间映射为 nil，避免响应里出现 0001-01-01 这种伪日期。
func reportTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
