package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/emailconversation"
	"itsm-backend/ent/group"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/incidentalert"
	"itsm-backend/ent/incidentevent"
	"itsm-backend/ent/incidentmetric"
	"itsm-backend/ent/incidentrule"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/supportcontract"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"

	"go.uber.org/zap"
)

// 事件领域哨兵错误。定义已下沉到 dto 包，此处保留变量别名，使 service 公开名不变，
// 且 handler 与 service 判定的仍是同一个 error 实例（errors.Is 可命中包装链）。
var (
	ErrIncidentNotFound                  = dto.ErrIncidentNotFound
	ErrIncidentTerminal                  = dto.ErrIncidentTerminal
	ErrIncidentEscalationLevelInvalid    = dto.ErrIncidentEscalationLevelInvalid
	ErrIncidentEscalationLevelNotGreater = dto.ErrIncidentEscalationLevelNotGreater
	ErrIncidentEscalationReasonRequired  = dto.ErrIncidentEscalationReasonRequired
	ErrEmailContractNotActive            = dto.ErrEmailContractNotActive
	ErrIncidentInvalidTransition         = dto.ErrIncidentInvalidTransition
	ErrIncidentResolutionRequired        = dto.ErrIncidentResolutionRequired
	ErrIncidentCloseNotesRequired        = dto.ErrIncidentCloseNotesRequired
	ErrIncidentVersionConflict           = dto.ErrIncidentVersionConflict
)

// EmailIncidentCommand 值类型已下沉 dto；同名别名保持调用点零改动。
type EmailIncidentCommand = dto.EmailIncidentCommand

type incidentCreateOptions struct {
	isAutomated           bool
	emailConversationID   *int
	supportContractID     *int
	assignmentGroupID     *int
	allowInactiveContract bool
}

type IncidentService struct {
	priorityMatrixService *PriorityMatrixService
	client                *ent.Client
	logger                *zap.SugaredLogger
	processTriggerService ProcessTriggerServiceInterface
	ruleEngine            *IncidentRuleEngine
	rawDB                 *sql.DB // incident_number_seq 单一号源发号用
	workflowOutboxEnabled bool
	rulesOutboxEnabled    bool
	slaSvc                *TicketSLAService
	// approvalBridge 把事件生命周期动作（确认/解决/关闭）桥接到 BPMN 流程待办，
	// 与工单/变更/服务请求同一原语（AdvanceBusinessWorkflowWithClient，事务内）。
	// nil 时（单测/旧组装）生命周期照常流转，只是流程实例不随动——与工单域
	// 未装配 bridge 时的降级语义一致：未接线不是阻断项，分叉由盘点工具暴露。
	approvalBridge *BPMNApprovalBridge
}

// SetSLAService 注入SLA服务，用于创建Incident时自动绑定SLA策略
func (s *IncidentService) SetSLAService(sla *TicketSLAService) {
	s.slaSvc = sla
}

func NewIncidentService(client *ent.Client, logger *zap.SugaredLogger, slaSvc *TicketSLAService) *IncidentService {
	svc := &IncidentService{
		client: client,
		logger: logger,
		slaSvc: slaSvc,
	}
	if client != nil {
		// 事件生命周期动作统一桥接到 BPMN 流程待办，避免流程实例悬挂
		// （acknowledge/resolve/close 与工单 accept/resolve/close 同构）。
		svc.approvalBridge = NewBPMNApprovalBridge(client, logger)
	}
	return svc
}

// advanceIncidentWorkflow 在调用方事务内把事件生命周期动作推进到 BPMN 流程。
// 三态语义（与 AdvanceBusinessWorkflowWithClient 一致）：
//   - (false, nil) 事件从未绑定流程 → 业务事务照常提交（存量/未配置租户的本意回退）；
//   - (true, nil)  已推进流程待办 → 业务状态与流程状态原子一致；
//   - (_, err)    已绑定流程但推进失败（无待办/越权/引擎错误）→ 整单回滚。
//
// 刻意在事务内调用：bridge 完成放在业务事务外会重现工单域已消除的两段提交分叉
// （流程已推进、业务写入失败 → 流程状态永久领先业务状态）。
func (s *IncidentService) advanceIncidentWorkflow(ctx context.Context, txc *ent.Client, incidentID, userID, tenantID int, action string, extra map[string]interface{}) error {
	if s.approvalBridge == nil {
		return nil
	}
	variables := map[string]interface{}{
		"incident_id":    incidentID,
		"incidentAction": action,
	}
	for k, v := range extra {
		variables[k] = v
	}
	handled, err := s.approvalBridge.AdvanceBusinessWorkflowWithClient(
		ctx, txc, tenantID, userID, string(dto.BusinessTypeIncident), incidentID, variables, 1,
	)
	if err != nil {
		return fmt.Errorf("同步流程任务失败: %w", err)
	}
	if handled {
		s.logger.Infow("Incident lifecycle bridged to BPMN task",
			"incident_id", incidentID, "tenant_id", tenantID, "action", action, "actor_user_id", userID)
	}
	return nil
}

// SetProcessTriggerService 设置流程触发服务
func (s *IncidentService) SetProcessTriggerService(triggerService ProcessTriggerServiceInterface) {
	s.processTriggerService = triggerService
}

func (s *IncidentService) EnableWorkflowOutbox() { s.workflowOutboxEnabled = true }
func (s *IncidentService) EnableRulesOutbox()    { s.rulesOutboxEnabled = true }

func (s *IncidentService) SetPriorityMatrixService(pms *PriorityMatrixService) {
	s.priorityMatrixService = pms
}

// SetRawDB 设置原生数据库连接，供 incident_number_seq 单一号源发号使用
func (s *IncidentService) SetRawDB(db *sql.DB) {
	s.rawDB = db
}

func (s *IncidentService) SetRuleEngine(engine *IncidentRuleEngine) {
	s.ruleEngine = engine
}

// CreateIncident 创建事件
func (s *IncidentService) CreateIncident(ctx context.Context, req *dto.CreateIncidentRequest, tenantID, userID int) (*dto.IncidentResponse, error) {
	return s.createIncident(ctx, req, tenantID, userID, incidentCreateOptions{})
}

// CreateAutomatedIncident 供系统集成（云监控建单桥等）使用：reporter 是自动化
// 账号，is_automated 置 true，让报表能区分人工建单与自动建单。
func (s *IncidentService) CreateAutomatedIncident(ctx context.Context, req *dto.CreateIncidentRequest, tenantID, reporterID int) (*dto.IncidentResponse, error) {
	return s.createIncident(ctx, req, tenantID, reporterID, incidentCreateOptions{isAutomated: true})
}

func (s *IncidentService) CreateFromEmail(ctx context.Context, tenantID int, command EmailIncidentCommand) (*dto.IncidentResponse, error) {
	if command.ConversationID <= 0 || command.SupportContractID <= 0 || command.ReporterUserID <= 0 {
		return nil, errors.New("email conversation, support contract and automation reporter are required")
	}
	existing, err := s.client.Incident.Query().Where(
		incident.TenantIDEQ(tenantID), incident.EmailConversationIDEQ(command.ConversationID),
	).Only(ctx)
	if err == nil {
		return dto.ToIncidentResponse(existing), nil
	}
	if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("check email incident idempotency: %w", err)
	}
	metadata := make(map[string]interface{}, len(command.Metadata)+2)
	for key, value := range command.Metadata {
		metadata[key] = value
	}
	metadata["emailConversationId"] = command.ConversationID
	metadata["supportContractId"] = command.SupportContractID
	if command.OverrideContract {
		if strings.TrimSpace(command.OverrideReason) == "" {
			return nil, errors.New("contract override reason is required")
		}
		metadata["contractOverride"] = true
		metadata["contractOverrideReason"] = command.OverrideReason
	}
	req := &dto.CreateIncidentRequest{Title: command.Title, Description: command.Description, Type: "incident", Impact: command.Impact, Urgency: command.Urgency, Category: command.Category, Source: "email", AssigneeID: command.AssigneeID, Metadata: metadata}
	response, createErr := s.createIncident(ctx, req, tenantID, command.ReporterUserID, incidentCreateOptions{isAutomated: true, emailConversationID: &command.ConversationID, supportContractID: &command.SupportContractID, assignmentGroupID: command.AssignmentGroupID, allowInactiveContract: command.OverrideContract})
	if createErr != nil && ent.IsConstraintError(createErr) {
		existing, lookupErr := s.client.Incident.Query().Where(incident.TenantIDEQ(tenantID), incident.EmailConversationIDEQ(command.ConversationID)).Only(ctx)
		if lookupErr == nil {
			return dto.ToIncidentResponse(existing), nil
		}
	}
	return response, createErr
}

// ValidateAssignee 校验处理人属于指定租户且处于激活状态。
// 与同文件的 validateIncidentAssignee 谓词相同，区别是本函数允许 client 为 nil
// 且不拒绝 assigneeID<=0；创建/更新/指派路径仍走 validateIncidentAssignee。
func (s *IncidentService) ValidateAssignee(ctx context.Context, assigneeID, tenantID int) error {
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

func (s *IncidentService) createIncident(ctx context.Context, req *dto.CreateIncidentRequest, tenantID, userID int, options incidentCreateOptions) (*dto.IncidentResponse, error) {
	s.logger.Infow("Creating incident", "title", req.Title, "tenant_id", tenantID, "user_id", userID)
	if strings.TrimSpace(req.Title) == "" {
		return nil, fmt.Errorf("incident title is required")
	}
	reporterExists, err := s.client.User.Query().
		Where(user.IDEQ(userID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to validate reporter: %w", err)
	}
	if !reporterExists {
		return nil, fmt.Errorf("reporter not found or inactive")
	}
	if req.AssigneeID != nil {
		if err := s.validateIncidentAssignee(ctx, *req.AssigneeID, tenantID); err != nil {
			return nil, err
		}
	}
	if options.assignmentGroupID != nil {
		exists, validateErr := s.client.Group.Query().Where(group.IDEQ(*options.assignmentGroupID), group.TenantIDEQ(tenantID)).Exist(ctx)
		if validateErr != nil || !exists {
			return nil, errors.New("assignment group not found in tenant")
		}
	}
	if options.emailConversationID != nil {
		exists, validateErr := s.client.EmailConversation.Query().Where(emailconversation.IDEQ(*options.emailConversationID), emailconversation.TenantIDEQ(tenantID)).Exist(ctx)
		if validateErr != nil || !exists {
			return nil, errors.New("email conversation not found in tenant")
		}
	}
	var configurationItems []*ent.ConfigurationItem
	if len(req.ConfigurationItemIDs) > 0 {
		configurationItems, err = s.client.ConfigurationItem.Query().
			Where(configurationitem.IDIn(req.ConfigurationItemIDs...), configurationitem.TenantIDEQ(tenantID)).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to validate configuration items: %w", err)
		}
		if len(configurationItems) != len(req.ConfigurationItemIDs) {
			return nil, fmt.Errorf("one or more configuration items not found")
		}
	}

	// 生成事件编号
	incidentNumber, err := s.generateIncidentNumber(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to generate incident number: %w", err)
	}

	// 设置检测时间
	detectedAt := time.Now()
	if req.DetectedAt != nil {
		detectedAt = *req.DetectedAt
	}

	impact := req.Impact
	if impact == "" {
		impact = "medium"
	}
	urgency := req.Urgency
	if urgency == "" {
		urgency = "medium"
	}
	severity := req.Severity
	if severity == "" {
		severity = "medium"
	}
	source := req.Source
	if source == "" {
		source = "manual"
	}

	// 计算优先级
	priority := req.Priority
	if priority == "" && s.priorityMatrixService != nil {
		calculatedPriority, err := s.priorityMatrixService.CalculatePriority(tenantID, impact, urgency)
		if err != nil {
			s.logger.Warnw("Failed to calculate priority, using default medium", "error", err)
			priority = "medium"
		} else {
			priority = calculatedPriority
		}
	}

	// 如果最终priority还是空，使用默认值
	if priority == "" {
		priority = "medium"
	}

	incidentType := req.Type
	if incidentType == "" {
		incidentType = "incident"
	}

	// SLA 计算是只读的，但内部走根 client 查询 SLA 定义与工作日历。必须在开启
	// 事务之前完成：事务已占用一条连接池连接时再去申请根 client 连接，在受限池
	// 下会自锁（池=1 时每次建单都永久阻塞，池=N 时 N 个并发建单耗死整个池）。
	// 计算失败维持原有降级语义：仅告警，事件照常创建、不带 SLA 截止时间。
	var slaResult *SLADeadlineResult
	if s.slaSvc != nil {
		s.logger.Infow("SLA binding start", "slaSvc_nil", s.slaSvc == nil, "priority", priority)
		calculated, calcErr := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", priority)
		if calcErr != nil {
			s.logger.Warnw("Failed to calculate SLA for incident, continuing without SLA", "error", calcErr)
		} else {
			slaResult = calculated
			s.logger.Infow("SLA calculated", "definition_id", slaResult.SLADefinitionID, "response_deadline", slaResult.ResponseDeadline, "resolution_deadline", slaResult.ResolutionDeadline)
		}
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to start incident transaction: %w", err)
	}
	rollback := func(cause error) (*dto.IncidentResponse, error) {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			s.logger.Errorw("Failed to rollback incident transaction", "error", rollbackErr)
		}
		return nil, cause
	}
	if options.supportContractID != nil {
		contractQuery := tx.SupportContract.Query().Where(supportcontract.IDEQ(*options.supportContractID), supportcontract.TenantIDEQ(tenantID))
		if !options.allowInactiveContract {
			contractQuery.Where(supportcontract.StatusEQ("active"))
		}
		active, contractErr := contractQuery.Exist(ctx)
		if contractErr != nil {
			return rollback(fmt.Errorf("recheck support contract: %w", contractErr))
		}
		if !active {
			return rollback(ErrEmailContractNotActive)
		}
	}
	create := tx.Incident.Create().
		SetTitle(req.Title).
		SetDescription(req.Description).
		SetStatus("new").
		SetType(incidentType).
		SetPriority(priority).
		SetSeverity(severity).
		SetImpact(impact).
		SetUrgency(urgency).
		SetIncidentNumber(incidentNumber).
		SetReporterID(userID).
		SetCategory(req.Category).
		SetSubcategory(req.Subcategory).
		SetImpactAnalysis(dto.StructToMap(req.ImpactAnalysis)).
		SetSource(source).
		SetMetadata(req.Metadata).
		SetDetectedAt(detectedAt).
		SetIsAutomated(options.isAutomated).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		AddConfigurationItemIDs(req.ConfigurationItemIDs...)
	if req.AssigneeID != nil {
		create.SetAssigneeID(*req.AssigneeID)
	}
	if options.assignmentGroupID != nil {
		create.SetAssignmentGroupID(*options.assignmentGroupID)
	}
	if options.emailConversationID != nil {
		create.SetEmailConversationID(*options.emailConversationID)
	}
	incidentEntity, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create incident", "error", err)
		return rollback(fmt.Errorf("failed to create incident: %w", err))
	}

	// 绑定 SLA 策略：内联截止时间必须写进同一事务，保证事件与其 SLA 字段原子一致。
	// 这里只用 tx 句柄，不触碰根 client。
	if slaResult != nil {
		slaUpdater := tx.Incident.UpdateOne(incidentEntity)
		if slaResult.SLADefinitionID > 0 {
			slaUpdater.SetSLADefinitionID(slaResult.SLADefinitionID)
		}
		if slaResult.ResponseDeadline != nil {
			slaUpdater.SetSLAResponseDeadline(*slaResult.ResponseDeadline)
		}
		if slaResult.ResolutionDeadline != nil {
			slaUpdater.SetSLAResolutionDeadline(*slaResult.ResolutionDeadline)
		}
		if err := slaUpdater.Exec(ctx); err != nil {
			s.logger.Warnw("Failed to set SLA deadlines on incident, continuing", "error", err)
		}
	}

	_, err = tx.IncidentEvent.Create().
		SetIncidentID(incidentEntity.ID).
		SetEventType("creation").
		SetEventName("事件创建").
		SetDescription(fmt.Sprintf("事件 %s 已创建", incidentNumber)).
		SetStatus("active").
		SetSeverity("info").
		SetSource("system").
		SetUserID(userID).
		SetOccurredAt(time.Now()).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		return rollback(fmt.Errorf("failed to create incident event: %w", err))
	}
	if s.workflowOutboxEnabled {
		_, err = commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
			TenantID: tenantID, CommandType: commandbus.CommandStartBPMN,
			AggregateType: "incident", AggregateID: incidentEntity.ID,
			IdempotencyKey: fmt.Sprintf("incident:%d:workflow:start", incidentEntity.ID),
			Payload:        map[string]interface{}{"businessType": "incident", "businessId": incidentEntity.ID},
		})
		if err != nil {
			return rollback(fmt.Errorf("enqueue incident workflow: %w", err))
		}
	}
	if s.rulesOutboxEnabled {
		_, err = commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
			TenantID: tenantID, CommandType: commandbus.CommandExecuteIncidentRules,
			AggregateType: "incident", AggregateID: incidentEntity.ID,
			IdempotencyKey: fmt.Sprintf("incident:%d:rules:create", incidentEntity.ID),
			Payload:        map[string]interface{}{"event": "created"},
		})
		if err != nil {
			return rollback(fmt.Errorf("enqueue incident rules: %w", err))
		}
	}
	if err := tx.Commit(); err != nil {
		return rollback(fmt.Errorf("failed to commit incident transaction: %w", err))
	}

	// 双写：内联字段之外同步写一份 sla_states，切读完成后内联字段才退役。
	// 必须在 Commit 之后用根 client 独立连接完成；放在事务内会与上面的计算一样
	// 形成自锁。失败仅告警，与原有降级语义一致。
	if slaResult != nil {
		if store := s.slaSvc.SLAStore(); store != nil {
			if err := store.SaveDeadlines(ctx, tenantID, "incident", incidentEntity.ID, slaResult.SLADefinitionID, slaResult.ResponseDeadline, slaResult.ResolutionDeadline); err != nil {
				s.logger.Warnw("Failed to dual-write SLA state for incident, continuing", "error", err)
			}
		}
	}
	incidentEntity.Edges.ConfigurationItems = configurationItems

	// 执行事件规则
	if !s.rulesOutboxEnabled {
		go func() {
			ruleCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if s.ruleEngine != nil {
				if err := s.ruleEngine.ExecuteRulesForIncident(ruleCtx, incidentEntity.ID, tenantID); err != nil {
					s.logger.Errorw("Incident rule execution completed with failures", "error", err, "incident_id", incidentEntity.ID)
				}
				return
			}
			s.executeIncidentRules(ruleCtx, incidentEntity.ID, tenantID)
		}()
	}

	// 兼容未启用 outbox 的单元测试/旧组装；生产组装只允许持久化命令路径。
	if s.processTriggerService != nil && !s.workflowOutboxEnabled {
		go func() {
			workflowCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := s.triggerWorkflowForIncident(workflowCtx, incidentEntity.ID, tenantID); err != nil {
				// outbox 未启用时这是 at-most-once 触发，失败即该单永久无流程实例。
				s.logger.Errorw("Failed to trigger workflow for incident (non-outbox fire-and-forget, delivery=at-most-once)",
					"error", err, "incident_id", incidentEntity.ID,
					"remedy", "启用 ITSM workflow outbox 或人工调用 /process-trigger 重放")
			}
		}()
	}

	s.logger.Infow("Incident created successfully", "id", incidentEntity.ID, "number", incidentNumber)

	// 重新查询以获取 SLA 更新后的最新数据（事务 UPDATE 后 incidentEntity 缓存未刷新）
	freshIncident, err := s.client.Incident.Get(ctx, incidentEntity.ID)
	if err != nil {
		s.logger.Warnw("Failed to refetch incident after SLA update, using original", "error", err)
		freshIncident = incidentEntity
	}
	return s.toIncidentResponse(freshIncident), nil
}

// GetIncident 获取事件
func (s *IncidentService) GetIncident(ctx context.Context, id int, tenantID int) (*dto.IncidentResponse, error) {
	incidentEntity, err := s.client.Incident.Query().
		Where(
			incident.IDEQ(id),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		WithConfigurationItems().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentNotFound
		}
		s.logger.Errorw("Failed to get incident", "error", err, "id", id)
		return nil, fmt.Errorf("failed to get incident: %w", err)
	}

	return s.toIncidentResponse(incidentEntity), nil
}

// ListIncidents 获取事件列表
func (s *IncidentService) ListIncidents(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}) ([]*dto.IncidentResponse, int, error) {
	query := s.client.Incident.Query().
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil())
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 10
	}
	if size > 200 {
		size = 200
	}

	// 应用过滤器
	if status, ok := filters["status"].(string); ok && status != "" {
		query = query.Where(incident.StatusEQ(status))
	}
	if priority, ok := filters["priority"].(string); ok && priority != "" {
		query = query.Where(incident.PriorityEQ(priority))
	}
	if severity, ok := filters["severity"].(string); ok && severity != "" {
		query = query.Where(incident.SeverityEQ(severity))
	}
	if category, ok := filters["category"].(string); ok && category != "" {
		query = query.Where(incident.CategoryEQ(category))
	}
	if source, ok := filters["source"].(string); ok && source != "" {
		query = query.Where(incident.SourceEQ(source))
	}
	if keyword, ok := filters["keyword"].(string); ok && keyword != "" {
		// 关键词搜索：标题、描述、事件编号
		query = query.Where(
			incident.Or(
				incident.TitleContains(keyword),
				incident.DescriptionContains(keyword),
				incident.IncidentNumberContains(keyword),
			),
		)
	}
	if assigneeID, ok := filters["assignee_id"].(int); ok && assigneeID > 0 {
		query = query.Where(incident.AssigneeIDEQ(assigneeID))
	}
	if isMajor, ok := filters["is_major_incident"].(bool); ok {
		query = query.Where(incident.IsMajorIncidentEQ(isMajor))
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count incidents", "error", err)
		return nil, 0, fmt.Errorf("failed to count incidents: %w", err)
	}

	// 分页查询
	incidents, err := query.
		WithConfigurationItems().
		Offset((page - 1) * size).
		Limit(size).
		Order(ent.Desc(incident.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list incidents", "error", err)
		return nil, 0, fmt.Errorf("failed to list incidents: %w", err)
	}

	responses := make([]*dto.IncidentResponse, len(incidents))
	for i, incidentEntity := range incidents {
		responses[i] = s.toIncidentResponse(incidentEntity)
	}

	return responses, total, nil
}

// LinkIncidentCIs links configuration items to an incident.
func (s *IncidentService) LinkIncidentCIs(ctx context.Context, incidentID int, ciIDs []int, tenantID int) error {
	incidentEntity, err := s.client.Incident.Query().
		Where(incident.IDEQ(incidentID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentNotFound
		}
		return fmt.Errorf("failed to get incident: %w", err)
	}
	if len(ciIDs) == 0 {
		return nil
	}

	// 去重后再比较：id 列在 **任意** 连接只能出现一次，重复入参会让
	// `count != len(ciIDs)` 把合法请求判成「配置项不存在」。
	uniqueCIIDs := make([]int, 0, len(ciIDs))
	seenCI := make(map[int]struct{}, len(ciIDs))
	for _, id := range ciIDs {
		if _, dup := seenCI[id]; dup {
			continue
		}
		seenCI[id] = struct{}{}
		uniqueCIIDs = append(uniqueCIIDs, id)
	}

	count, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDIn(uniqueCIIDs...), configurationitem.TenantIDEQ(incidentEntity.TenantID)).
		Count(ctx)
	if err != nil {
		return fmt.Errorf("failed to validate configuration items: %w", err)
	}
	if count != len(uniqueCIIDs) {
		return fmt.Errorf("one or more configuration items not found")
	}

	if _, err := s.client.Incident.UpdateOneID(incidentID).
		Where(incident.TenantIDEQ(incidentEntity.TenantID), incident.DeletedAtIsNil()).
		AddConfigurationItemIDs(uniqueCIIDs...).
		Save(ctx); err != nil {
		return fmt.Errorf("failed to link configuration items: %w", err)
	}
	return nil
}

// GetIncidentCIs returns the configuration items linked to an incident.
func (s *IncidentService) GetIncidentCIs(ctx context.Context, incidentID int, tenantID int) ([]dto.CIInfo, error) {
	incidentEntity, err := s.client.Incident.Query().
		Where(incident.IDEQ(incidentID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		WithConfigurationItems().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentNotFound
		}
		return nil, fmt.Errorf("failed to get incident configuration items: %w", err)
	}

	cis := make([]dto.CIInfo, 0, len(incidentEntity.Edges.ConfigurationItems))
	for _, ci := range incidentEntity.Edges.ConfigurationItems {
		cis = append(cis, dto.CIInfo{ID: ci.ID, Name: ci.Name})
	}
	return cis, nil
}

// UpdateIncident 更新事件
// P2 #27：DTO 的 Force 死字段已删除（handler 从不透传，且 force-update
// 权限从未授予任何角色、无 HTTP 链路可达此处）——版本乐观锁恒生效。
// GetIncidentMetadata 返回事件最新 metadata 与版本。告警提升在回写跟进工单关联
// 遇到版本冲突时用它在同一租户边界内重读，避免拿建单时的过期快照覆盖并发写入。
func (s *IncidentService) GetIncidentMetadata(ctx context.Context, id, tenantID int) (map[string]interface{}, int, error) {
	row, err := s.client.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, 0, ErrIncidentNotFound
		}
		return nil, 0, fmt.Errorf("get incident metadata: %w", err)
	}
	return row.Metadata, row.Version, nil
}

func (s *IncidentService) UpdateIncident(ctx context.Context, id int, req *dto.UpdateIncidentRequest, tenantID int) (*dto.IncidentResponse, error) {
	s.logger.Infow("Updating incident", "id", id, "tenant_id", tenantID)

	// 获取当前事件实体
	currentIncident, err := s.client.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentNotFound
		}
		return nil, fmt.Errorf("failed to get incident: %w", err)
	}

	// 版本检查（乐观锁）
	if req.Version > 0 && currentIncident.Version != req.Version {
		return nil, common.NewVersionConflictError(
			"事件",
			id,
			req.Version,
			currentIncident.Version,
		)
	}

	// 如果要更新状态，验证状态转换是否合法。状态未变化（编辑表单原样回传当前状态）
	// 视为普通字段更新，不参与状态机与生命周期动作校验。
	if req.Status != nil && *req.Status != currentIncident.Status {
		// 验证状态转换
		if !isValidIncidentStatusTransition(currentIncident.Status, *req.Status) {
			return nil, fmt.Errorf("invalid status transition from '%s' to '%s'", currentIncident.Status, *req.Status)
		}
		// 解决与关闭必须走专用动作，确保解决说明、关闭备注和审计事件不可被通用更新绕过。
		if *req.Status == common.IncidentStatusResolved || *req.Status == common.IncidentStatusClosed {
			return nil, fmt.Errorf("use the dedicated resolve or close action for this status transition")
		}
		// 离开已解决/已关闭状态是重开动作：专用动作在事务内回写 SLA 权威状态
		// （ReopenInTx）并写重开审计事件；通用更新只清业务时间戳，会把 sla_states
		// 留在 met/breached，导致重开后的超期事件永久退出逾期扫描（QA-0340 同构面）。
		if currentIncident.Status == common.IncidentStatusResolved || currentIncident.Status == common.IncidentStatusClosed {
			return nil, fmt.Errorf("use the dedicated reopen action for this status transition")
		}
		// QA-0506：取消是生命周期动作，必须走专用事务动作同事务收口 SLA
		// （CancelIncident），不得与字段编辑混合提交——裸写状态会把 sla_states
		// 永久留在 active/paused，规则引擎 StatusChangeAction 的取消同样经过这里。
		if *req.Status == common.IncidentStatusCancelled {
			if updateIncidentRequestHasFieldEdits(req) {
				return nil, common.NewBusinessError(common.ConflictCode,
					"取消事件是生命周期动作，请单独提交，不能与其他字段编辑混合", "")
			}
			if err := s.CancelIncident(ctx, id, 0, tenantID); err != nil {
				return nil, err
			}
			refreshed, err := s.client.Incident.Query().
				Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
				Only(ctx)
			if err != nil {
				return nil, err
			}
			return s.toIncidentResponse(refreshed), nil
		}
	}
	if req.AssigneeID != nil {
		if err := s.validateIncidentAssignee(ctx, *req.AssigneeID, tenantID); err != nil {
			return nil, err
		}
	}

	// 计算优先级：如果用户没有显式传入Priority，但修改了Impact或Urgency，则自动重新计算
	priority := req.Priority
	if priority == nil && s.priorityMatrixService != nil && (req.Impact != nil || req.Urgency != nil) {
		// 使用新的Impact或现有Impact
		impact := currentIncident.Impact
		if req.Impact != nil {
			impact = *req.Impact
		}

		// 使用新的Urgency或现有Urgency
		urgency := currentIncident.Urgency
		if req.Urgency != nil {
			urgency = *req.Urgency
		}

		calculatedPriority, err := s.priorityMatrixService.CalculatePriority(tenantID, impact, urgency)
		if err != nil {
			s.logger.Warnw("Failed to calculate priority during update, keeping current value", "error", err)
		} else {
			priority = &calculatedPriority
		}
	}

	updateQuery := s.client.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		SetUpdatedAt(time.Now())
	if req.Version > 0 {
		updateQuery.Where(incident.VersionEQ(req.Version))
	}

	if req.Title != nil {
		updateQuery.SetTitle(*req.Title)
	}
	if req.Description != nil {
		updateQuery.SetDescription(*req.Description)
	}
	// 状态时间戳（resolved_at/closed_at）只由专用生命周期动作写入：本入口已拒绝
	// 解决/关闭/重开转换，这里不再原地改写时间戳，避免「状态未变但时间被刷新」。
	if req.Status != nil {
		updateQuery.SetStatus(*req.Status)
	}
	if priority != nil {
		updateQuery.SetPriority(*priority)
	}
	if req.Severity != nil {
		updateQuery.SetSeverity(*req.Severity)
	}
	if req.Impact != nil {
		updateQuery.SetImpact(*req.Impact)
	}
	if req.Urgency != nil {
		updateQuery.SetUrgency(*req.Urgency)
	}
	if req.AssigneeID != nil {
		updateQuery.SetAssigneeID(*req.AssigneeID)
	}
	if req.ImpactAnalysis != nil {
		updateQuery.SetImpactAnalysis(dto.StructToMap(req.ImpactAnalysis))
	}
	if req.RootCause != nil {
		updateQuery.SetRootCause(dto.StructToMap(req.RootCause))
	}
	if req.ResolutionSteps != nil {
		updateQuery.SetResolutionSteps(dto.StructSliceToMapSlice(req.ResolutionSteps))
	}
	if req.Metadata != nil {
		updateQuery.SetMetadata(req.Metadata)
	}
	if req.Category != nil {
		updateQuery.SetCategory(*req.Category)
	}
	if req.Subcategory != nil {
		updateQuery.SetSubcategory(*req.Subcategory)
	}

	// 自动增加版本号
	updateQuery.AddVersion(1)

	incidentEntity, err := updateQuery.Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			if req.Version > 0 {
				latest, lookupErr := s.client.Incident.Query().
					Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
					Only(ctx)
				if lookupErr == nil {
					return nil, common.NewVersionConflictError("事件", id, req.Version, latest.Version)
				}
			}
			return nil, ErrIncidentNotFound
		}
		s.logger.Errorw("Failed to update incident", "error", err)
		return nil, fmt.Errorf("failed to update incident: %w", err)
	}

	// 记录事件更新活动
	_, err = s.CreateIncidentEvent(ctx, &dto.CreateIncidentEventRequest{
		IncidentID:  id,
		EventType:   "update",
		EventName:   "事件更新",
		Description: "事件信息已更新",
		Status:      "active",
		Severity:    "info",
		Source:      "system",
	}, tenantID)
	if err != nil {
		s.logger.Errorw("Failed to create incident event", "error", err)
	}

	s.logger.Infow("Incident updated successfully", "id", id)
	return s.toIncidentResponse(incidentEntity), nil
}

// updateIncidentRequestHasFieldEdits 判断请求在 status/version 之外是否还携带
// 其他字段修改（QA-0506：取消是纯生命周期动作，禁止混合编辑导致部分生效）。
func updateIncidentRequestHasFieldEdits(req *dto.UpdateIncidentRequest) bool {
	return req.Title != nil || req.Description != nil || req.Priority != nil || req.Severity != nil ||
		req.Impact != nil || req.Urgency != nil || req.Category != nil || req.Subcategory != nil ||
		req.AssigneeID != nil || len(req.RelatedCIIDs) > 0 || req.ImpactAnalysis != nil ||
		req.RootCause != nil || len(req.ResolutionSteps) > 0 || req.Metadata != nil
}

// AssignIncident 分配事件
func (s *IncidentService) AssignIncident(ctx context.Context, id int, assigneeID int, tenantID int) (*dto.IncidentResponse, error) {
	s.logger.Infow("Assigning incident", "id", id, "assignee_id", assigneeID, "tenant_id", tenantID)

	// 获取当前事件
	current, err := s.client.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentNotFound
		}
		return nil, fmt.Errorf("failed to get incident: %w", err)
	}

	if err := s.validateIncidentAssignee(ctx, assigneeID, tenantID); err != nil {
		return nil, err
	}

	// 更新分配人（版本条件更新，防止并发分配静默覆盖）
	updatedIncident, err := s.client.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(current.Version)).
		SetAssigneeID(assigneeID).
		SetUpdatedAt(time.Now()).
		AddVersion(1).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentVersionConflict
		}
		s.logger.Errorw("Failed to assign incident", "error", err, "id", id)
		return nil, fmt.Errorf("failed to assign incident: %w", err)
	}

	// 记录分配活动
	s.CreateIncidentEvent(ctx, &dto.CreateIncidentEventRequest{
		IncidentID:  id,
		EventType:   "assignment",
		EventName:   "事件分配",
		Description: fmt.Sprintf("事件已分配给用户 %d", assigneeID),
		Status:      "active",
		Severity:    "info",
		Source:      "user",
	}, tenantID)

	s.logger.Infow("Incident assigned successfully", "id", id, "assignee_id", assigneeID)
	return s.toIncidentResponse(updatedIncident), nil
}

func (s *IncidentService) validateIncidentAssignee(ctx context.Context, assigneeID, tenantID int) error {
	if assigneeID <= 0 {
		return fmt.Errorf("invalid assignee id")
	}
	assigneeExists, err := s.client.User.Query().
		Where(user.IDEQ(assigneeID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("failed to validate assignee: %w", err)
	}
	if !assigneeExists {
		return fmt.Errorf("assignee not found or inactive")
	}
	return nil
}

func (s *IncidentService) ensureActiveIncident(ctx context.Context, incidentID, tenantID int) error {
	exists, err := s.client.Incident.Query().
		Where(incident.IDEQ(incidentID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("failed to validate incident: %w", err)
	}
	if !exists {
		return ErrIncidentNotFound
	}
	return nil
}

// DeleteIncident 软删除事件，保留事件、活动、告警与指标用于审计。
func (s *IncidentService) DeleteIncident(ctx context.Context, id int, tenantID int) error {
	s.logger.Infow("Deleting incident", "id", id, "tenant_id", tenantID)

	// First verify the incident belongs to the current tenant
	updated, err := s.client.Incident.Update().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		SetDeletedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		AddVersion(1).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to delete incident: %w", err)
	}
	if updated != 1 {
		return fmt.Errorf("cross-tenant access denied: incident not found")
	}

	s.logger.Infow("Incident deleted successfully", "id", id)
	return nil
}

// CreateIncidentEvent 创建事件活动记录
func (s *IncidentService) CreateIncidentEvent(ctx context.Context, req *dto.CreateIncidentEventRequest, tenantID int) (*dto.IncidentEventResponse, error) {
	s.logger.Infow("Creating incident event", "incident_id", req.IncidentID, "type", req.EventType)
	if err := s.ensureActiveIncident(ctx, req.IncidentID, tenantID); err != nil {
		return nil, err
	}

	// 提交人归因校验（2026-12-15 codex 审计 P1-06）：请求体的 userId 直接落库为
	// 活动操作者，此前不校验租户归属——活动可被归到任意用户（含其他租户用户 ID），
	// 破坏调查归因。与 createIncidentEventTx 的事务版校验同口径：必须是本租户活跃用户。
	if req.UserID != nil {
		actorExists, err := s.client.User.Query().
			Where(user.IDEQ(*req.UserID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return nil, fmt.Errorf("validate incident event actor: %w", err)
		}
		if !actorExists {
			return nil, common.NewBusinessError(common.ParamErrorCode,
				"活动操作者无效：用户不存在于当前租户或已停用", "")
		}
	}

	occurredAt := time.Now()
	if req.OccurredAt != nil {
		occurredAt = *req.OccurredAt
	}

	eventBuilder := s.client.IncidentEvent.Create().
		SetIncidentID(req.IncidentID).
		SetEventType(req.EventType).
		SetEventName(req.EventName).
		SetDescription(req.Description).
		SetStatus(req.Status).
		SetSeverity(req.Severity).
		SetData(req.Data).
		SetOccurredAt(occurredAt).
		SetSource(req.Source).
		SetMetadata(req.Metadata).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now())

	if req.UserID != nil {
		eventBuilder.SetUserID(*req.UserID)
	}

	event, err := eventBuilder.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create incident event", "error", err)
		return nil, fmt.Errorf("failed to create incident event: %w", err)
	}

	s.logger.Infow("Incident event created successfully", "id", event.ID)
	return s.toIncidentEventResponse(event), nil
}

func createIncidentEventTx(ctx context.Context, tx *ent.Tx, req *dto.CreateIncidentEventRequest, tenantID int) error {
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(req.IncidentID)).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("validate incident for event: %w", err)
	}
	if incidentEntity.TenantID != tenantID {
		return fmt.Errorf("validate incident for event: incident does not belong to tenant")
	}
	if req.UserID != nil {
		actorExists, err := tx.User.Query().
			Where(user.IDEQ(*req.UserID), user.TenantIDEQ(incidentEntity.TenantID), user.ActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("validate incident event actor: %w", err)
		}
		if !actorExists {
			return fmt.Errorf("validate incident event actor: actor not found in tenant or inactive")
		}
	}

	occurredAt := time.Now()
	if req.OccurredAt != nil {
		occurredAt = *req.OccurredAt
	}
	builder := tx.IncidentEvent.Create().SetIncidentID(req.IncidentID).SetEventType(req.EventType).
		SetEventName(req.EventName).SetDescription(req.Description).SetStatus(req.Status).
		SetSeverity(req.Severity).SetData(req.Data).SetOccurredAt(occurredAt).SetSource(req.Source).
		SetMetadata(req.Metadata).SetTenantID(tenantID).SetCreatedAt(time.Now()).SetUpdatedAt(time.Now())
	if req.UserID != nil {
		builder.SetUserID(*req.UserID)
	}
	_, err = builder.Save(ctx)
	return err
}

func createIncidentAlertTx(ctx context.Context, tx *ent.Tx, req *dto.CreateIncidentAlertRequest, tenantID int) error {
	incidentExists, err := tx.Incident.Query().
		Where(incident.IDEQ(req.IncidentID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("validate incident for alert: %w", err)
	}
	if !incidentExists {
		return ErrIncidentNotFound
	}

	triggeredAt := time.Now()
	if req.TriggeredAt != nil {
		triggeredAt = *req.TriggeredAt
	}
	_, err = tx.IncidentAlert.Create().
		SetIncidentID(req.IncidentID).
		SetAlertType(req.AlertType).
		SetAlertName(req.AlertName).
		SetMessage(req.Message).
		SetSeverity(req.Severity).
		SetStatus("active").
		SetChannels(req.Channels).
		SetRecipients(req.Recipients).
		SetTriggeredAt(triggeredAt).
		SetMetadata(req.Metadata).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	return err
}

// CreateIncidentAlert 创建事件告警
func (s *IncidentService) CreateIncidentAlert(ctx context.Context, req *dto.CreateIncidentAlertRequest, tenantID int) (*dto.IncidentAlertResponse, error) {
	s.logger.Infow("Creating incident alert", "incident_id", req.IncidentID, "type", req.AlertType)
	if err := s.ensureActiveIncident(ctx, req.IncidentID, tenantID); err != nil {
		return nil, err
	}

	triggeredAt := time.Now()
	if req.TriggeredAt != nil {
		triggeredAt = *req.TriggeredAt
	}

	alert, err := s.client.IncidentAlert.Create().
		SetIncidentID(req.IncidentID).
		SetAlertType(req.AlertType).
		SetAlertName(req.AlertName).
		SetMessage(req.Message).
		SetSeverity(req.Severity).
		SetStatus("active").
		SetChannels(req.Channels).
		SetRecipients(req.Recipients).
		SetTriggeredAt(triggeredAt).
		SetMetadata(req.Metadata).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create incident alert", "error", err)
		return nil, fmt.Errorf("failed to create incident alert: %w", err)
	}

	s.logger.Infow("Incident alert created successfully", "id", alert.ID)
	return s.toIncidentAlertResponse(alert), nil
}

// CreateIncidentMetric 创建事件指标
func (s *IncidentService) CreateIncidentMetric(ctx context.Context, req *dto.CreateIncidentMetricRequest, tenantID int) (*dto.IncidentMetricResponse, error) {
	s.logger.Infow("Creating incident metric", "incident_id", req.IncidentID, "type", req.MetricType)
	if err := s.ensureActiveIncident(ctx, req.IncidentID, tenantID); err != nil {
		return nil, err
	}

	measuredAt := time.Now()
	if req.MeasuredAt != nil {
		measuredAt = *req.MeasuredAt
	}

	metric, err := s.client.IncidentMetric.Create().
		SetIncidentID(req.IncidentID).
		SetMetricType(req.MetricType).
		SetMetricName(req.MetricName).
		SetMetricValue(req.MetricValue).
		SetUnit(req.Unit).
		SetMeasuredAt(measuredAt).
		SetTags(req.Tags).
		SetMetadata(req.Metadata).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create incident metric", "error", err)
		return nil, fmt.Errorf("failed to create incident metric: %w", err)
	}

	s.logger.Infow("Incident metric created successfully", "id", metric.ID)
	return s.toIncidentMetricResponse(metric), nil
}

// GetIncidentMonitoring 获取事件监控数据
func (s *IncidentService) GetIncidentMonitoring(ctx context.Context, req *dto.IncidentMonitoringRequest, tenantID int) (*dto.IncidentMonitoringResponse, error) {
	s.logger.Infow("Getting incident monitoring data", "tenant_id", tenantID)

	// 解析时间范围
	startTime, err := time.Parse(time.RFC3339, req.StartTime)
	if err != nil {
		return nil, fmt.Errorf("invalid start_time format: %w", err)
	}
	endTime, err := time.Parse(time.RFC3339, req.EndTime)
	if err != nil {
		return nil, fmt.Errorf("invalid end_time format: %w", err)
	}

	query := s.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.CreatedAtGTE(startTime),
			incident.CreatedAtLTE(endTime),
		)

	// 应用过滤器
	if req.IncidentID != nil {
		query = query.Where(incident.IDEQ(*req.IncidentID))
	}
	if req.Category != nil {
		query = query.Where(incident.CategoryEQ(*req.Category))
	}
	if req.Priority != nil {
		query = query.Where(incident.PriorityEQ(*req.Priority))
	}
	if req.Status != nil {
		query = query.Where(incident.StatusEQ(*req.Status))
	}

	// 获取事件列表
	incidents, err := query.All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get incidents", "error", err)
		return nil, fmt.Errorf("failed to get incidents: %w", err)
	}

	// 计算统计数据
	totalIncidents := len(incidents)
	var openIncidents, resolvedIncidents, closedIncidents, criticalIncidents, highPriorityIncidents int
	var totalResolutionTime float64
	var resolvedCount int

	for _, incidentEntity := range incidents {
		switch incidentEntity.Status {
		case "new", "in_progress":
			openIncidents++
		case "resolved":
			resolvedIncidents++
			if !incidentEntity.ResolvedAt.IsZero() {
				resolutionTime := incidentEntity.ResolvedAt.Sub(incidentEntity.CreatedAt).Hours()
				totalResolutionTime += resolutionTime
				resolvedCount++
			}
		case "closed":
			closedIncidents++
		}

		if incidentEntity.Severity == "critical" {
			criticalIncidents++
		}
		if incidentEntity.Priority == "high" || incidentEntity.Priority == "urgent" {
			highPriorityIncidents++
		}
	}

	// 计算平均解决时间
	var averageResolutionTime float64
	if resolvedCount > 0 {
		averageResolutionTime = totalResolutionTime / float64(resolvedCount)
	}

	// 计算解决率
	var resolutionRate float64
	if totalIncidents > 0 {
		resolutionRate = float64(resolvedIncidents+closedIncidents) / float64(totalIncidents) * 100
	}

	// 计算升级率
	var escalationRate float64
	if totalIncidents > 0 {
		var escalatedCount int
		for _, incidentEntity := range incidents {
			if incidentEntity.EscalationLevel > 0 {
				escalatedCount++
			}
		}
		escalationRate = float64(escalatedCount) / float64(totalIncidents) * 100
	}

	// 构建响应
	response := &dto.IncidentMonitoringResponse{
		TotalIncidents:        totalIncidents,
		OpenIncidents:         openIncidents,
		ResolvedIncidents:     resolvedIncidents,
		ClosedIncidents:       closedIncidents,
		CriticalIncidents:     criticalIncidents,
		HighPriorityIncidents: highPriorityIncidents,
		AverageResolutionTime: averageResolutionTime,
		ResolutionRate:        resolutionRate,
		EscalationRate:        escalationRate,
	}

	// 转换事件列表
	response.Incidents = make([]dto.IncidentResponse, len(incidents))
	for i, incidentEntity := range incidents {
		response.Incidents[i] = *s.toIncidentResponse(incidentEntity)
	}

	return response, nil
}

// EscalateIncident 升级事件
func (s *IncidentService) EscalateIncident(ctx context.Context, req *dto.IncidentEscalationRequest, tenantID int) (*dto.IncidentEscalationResponse, error) {
	s.logger.Infow("Escalating incident", "incident_id", req.IncidentID, "level", req.EscalationLevel)
	if req.EscalationLevel < 1 || req.EscalationLevel > 5 {
		return nil, ErrIncidentEscalationLevelInvalid
	}
	if strings.TrimSpace(req.Reason) == "" {
		return nil, ErrIncidentEscalationReasonRequired
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin incident escalation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 在同一事务内读取并以版本条件更新，升级、事件和告警必须共同成功。
	current, err := tx.Incident.Query().
		Where(
			incident.IDEQ(req.IncidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentNotFound
		}
		return nil, fmt.Errorf("failed to get incident: %w", err)
	}
	if current.Status == common.IncidentStatusResolved || current.Status == common.IncidentStatusClosed || current.Status == common.IncidentStatusCancelled {
		return nil, ErrIncidentTerminal
	}
	if req.EscalationLevel <= current.EscalationLevel {
		return nil, fmt.Errorf("%w: %d", ErrIncidentEscalationLevelNotGreater, current.EscalationLevel)
	}

	// 更新事件升级信息
	now := time.Now()
	incidentEntity, err := tx.Incident.UpdateOneID(req.IncidentID).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(current.Version)).
		SetEscalationLevel(req.EscalationLevel).
		SetEscalatedAt(now).
		SetUpdatedAt(now).
		AddVersion(1).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrIncidentVersionConflict
		}
		s.logger.Errorw("Failed to escalate incident", "error", err)
		return nil, fmt.Errorf("failed to escalate incident: %w", err)
	}

	// 记录升级活动
	err = createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID:  req.IncidentID,
		EventType:   "escalation",
		EventName:   "事件升级",
		Description: fmt.Sprintf("事件升级到级别 %d: %s", req.EscalationLevel, req.Reason),
		Status:      "active",
		Severity:    "high",
		Data: map[string]interface{}{
			"escalation_level": req.EscalationLevel,
			"reason":           req.Reason,
		},
		Source: "system",
	}, tenantID)
	if err != nil {
		return nil, fmt.Errorf("create escalation event: %w", err)
	}

	// 创建升级告警
	err = createIncidentAlertTx(ctx, tx, &dto.CreateIncidentAlertRequest{
		IncidentID: req.IncidentID,
		AlertType:  "escalation",
		AlertName:  "事件升级告警",
		Message:    fmt.Sprintf("事件 %s 已升级到级别 %d", incidentEntity.IncidentNumber, req.EscalationLevel),
		Severity:   "high",
		Channels:   []string{"email", "sms"},
		Recipients: []string{"manager@company.com"},
		Metadata: map[string]interface{}{
			"escalation_level": req.EscalationLevel,
			"reason":           req.Reason,
		},
	}, tenantID)
	if err != nil {
		return nil, fmt.Errorf("create escalation alert: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit incident escalation: %w", err)
	}

	// 构建响应
	response := &dto.IncidentEscalationResponse{
		ID:              incidentEntity.ID,
		IncidentID:      req.IncidentID,
		EscalationLevel: req.EscalationLevel,
		Reason:          req.Reason,
		Status:          "active",
		NotifiedUsers:   req.NotifyUsers,
		AutoAssigned:    req.AutoAssign,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	s.logger.Infow("Incident escalated successfully", "incident_id", req.IncidentID, "level", req.EscalationLevel)
	return response, nil
}

// generateIncidentNumber 与 HTTP 创建（handlers/incident）、BPMN 服务任务共用
// incident_number_seq 单一号源（database.GenerateIncidentNumber）。
// 云信号自动建单与邮件建单曾走独立的 Redis 序列 + 随机后缀，与 PG 序列是两套
// 独立号源、会互撞；收敛后所有创建路径共用同一序列，禁止再引入第二套号源。
func (s *IncidentService) generateIncidentNumber(ctx context.Context) (string, error) {
	now := time.Now()
	if s.rawDB != nil {
		return database.GenerateIncidentNumber(ctx, s.rawDB, now.Year(), int(now.Month()))
	}
	// 测试夹具未注入 rawDB：唯一后缀兜底，保持全局唯一约束不被打破
	return fmt.Sprintf("INC-%04d%02d-%s", now.Year(), int(now.Month()), uniqueFallbackSuffix()), nil
}

func (s *IncidentService) executeIncidentRules(ctx context.Context, incidentID int, tenantID int) {
	s.logger.Infow("Executing incident rules", "incident_id", incidentID)

	// 获取激活的事件规则
	rules, err := s.client.IncidentRule.Query().
		Where(
			incidentrule.TenantIDEQ(tenantID),
			incidentrule.IsActiveEQ(true),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get incident rules", "error", err)
		return
	}

	// 获取事件信息
	incidentEntity, err := s.client.Incident.Query().
		Where(
			incident.IDEQ(incidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get incident", "error", err)
		return
	}

	// 执行每个规则
	for _, rule := range rules {
		if s.evaluateRuleConditions(rule.Conditions, incidentEntity) {
			s.executeRuleActions(ctx, rule, incidentEntity, tenantID)
		}
	}
}

func (s *IncidentService) evaluateRuleConditions(conditions map[string]interface{}, incident *ent.Incident) bool {
	// 简化的条件评估逻辑
	if priority, ok := conditions["priority"].([]string); ok {
		for _, p := range priority {
			if incident.Priority == p {
				return true
			}
		}
	}
	if severity, ok := conditions["severity"].([]string); ok {
		for _, s := range severity {
			if incident.Severity == s {
				return true
			}
		}
	}
	if status, ok := conditions["status"].(string); ok {
		return incident.Status == status
	}
	return false
}

func (s *IncidentService) executeRuleActions(ctx context.Context, rule *ent.IncidentRule, incident *ent.Incident, tenantID int) {
	s.logger.Infow("Executing rule actions", "rule_id", rule.ID, "incident_id", incident.ID)

	// 记录规则执行
	execution, err := s.client.IncidentRuleExecution.Create().
		SetRuleID(rule.ID).
		SetIncidentID(incident.ID).
		SetStatus("running").
		SetStartedAt(time.Now()).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create rule execution", "error", err)
		return
	}

	// 执行动作
	for _, action := range rule.Actions {
		if actionType, ok := action["type"].(string); ok {
			switch actionType {
			case "escalate":
				s.executeEscalationAction(ctx, action, incident, tenantID)
			case "notify":
				s.executeNotificationAction(ctx, action, incident, tenantID)
			case "assign":
				s.executeAssignmentAction(ctx, action, incident, tenantID)
			}
		}
	}

	// 更新规则执行状态
	_, err = s.client.IncidentRuleExecution.UpdateOneID(execution.ID).
		SetStatus("completed").
		SetCompletedAt(time.Now()).
		SetResult("Rule executed successfully").
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update rule execution", "error", err)
	}

	// 更新规则执行次数
	_, err = s.client.IncidentRule.UpdateOneID(rule.ID).
		SetExecutionCount(rule.ExecutionCount + 1).
		SetLastExecutedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update rule execution count", "error", err)
	}
}

func (s *IncidentService) executeEscalationAction(ctx context.Context, action map[string]interface{}, incident *ent.Incident, tenantID int) {
	if level, ok := action["level"].(int); ok {
		_, err := s.EscalateIncident(ctx, &dto.IncidentEscalationRequest{
			IncidentID:      incident.ID,
			EscalationLevel: level,
			Reason:          "自动升级",
			NotifyUsers:     []int{},
			AutoAssign:      false,
		}, tenantID)
		if err != nil {
			s.logger.Errorw("Failed to execute escalation action", "error", err)
		}
	}
}

func (s *IncidentService) executeNotificationAction(ctx context.Context, action map[string]interface{}, incident *ent.Incident, tenantID int) {
	channels := []string{"email"}
	if ch, ok := action["channels"].([]string); ok {
		channels = ch
	}

	recipients := []string{"admin@company.com"}
	if rec, ok := action["recipients"].([]string); ok {
		recipients = rec
	}

	message := "事件需要关注"
	if msg, ok := action["message"].(string); ok {
		message = msg
	}

	_, err := s.CreateIncidentAlert(ctx, &dto.CreateIncidentAlertRequest{
		IncidentID: incident.ID,
		AlertType:  "notification",
		AlertName:  "规则触发通知",
		Message:    message,
		Severity:   "medium",
		Channels:   channels,
		Recipients: recipients,
	}, tenantID)
	if err != nil {
		s.logger.Errorw("Failed to execute notification action", "error", err)
	}
}

func (s *IncidentService) executeAssignmentAction(ctx context.Context, action map[string]interface{}, incident *ent.Incident, tenantID int) {
	if assigneeID, ok := action["assignee_id"].(int); ok {
		_, err := s.UpdateIncident(ctx, incident.ID, &dto.UpdateIncidentRequest{
			AssigneeID: &assigneeID,
		}, tenantID)
		if err != nil {
			s.logger.Errorw("Failed to execute assignment action", "error", err)
		}
	}
}

// isValidIncidentStatusTransition 检查事件状态转换是否合法。
// 阻断6 修复：委托给 common.IsValidIncidentStatusTransition，保持单一事实来源，
// 避免 service 层与 handlers/incident 层两套白名单漂移。
func isValidIncidentStatusTransition(currentStatus, newStatus string) bool {
	return common.IsValidIncidentStatusTransition(currentStatus, newStatus)
}

// 转换为响应DTO
func (s *IncidentService) toIncidentResponse(incident *ent.Incident) *dto.IncidentResponse {
	return dto.ToIncidentResponse(incident)
}

func (s *IncidentService) toIncidentEventResponse(event *ent.IncidentEvent) *dto.IncidentEventResponse {
	return &dto.IncidentEventResponse{
		ID:          event.ID,
		IncidentID:  event.IncidentID,
		EventType:   event.EventType,
		EventName:   event.EventName,
		Description: event.Description,
		Status:      event.Status,
		Severity:    event.Severity,
		Data:        event.Data,
		OccurredAt:  event.OccurredAt,
		UserID:      &event.UserID,
		Source:      event.Source,
		Metadata:    event.Metadata,
		TenantID:    event.TenantID,
		CreatedAt:   event.CreatedAt,
		UpdatedAt:   event.UpdatedAt,
	}
}

func (s *IncidentService) toIncidentAlertResponse(alert *ent.IncidentAlert) *dto.IncidentAlertResponse {
	return &dto.IncidentAlertResponse{
		ID:             alert.ID,
		IncidentID:     alert.IncidentID,
		AlertType:      alert.AlertType,
		AlertName:      alert.AlertName,
		Message:        alert.Message,
		Severity:       alert.Severity,
		Status:         alert.Status,
		Channels:       alert.Channels,
		Recipients:     alert.Recipients,
		TriggeredAt:    alert.TriggeredAt,
		AcknowledgedAt: &alert.AcknowledgedAt,
		ResolvedAt:     &alert.ResolvedAt,
		AcknowledgedBy: &alert.AcknowledgedBy,
		Metadata:       alert.Metadata,
		TenantID:       alert.TenantID,
		CreatedAt:      alert.CreatedAt,
		UpdatedAt:      alert.UpdatedAt,
	}
}

func (s *IncidentService) toIncidentMetricResponse(metric *ent.IncidentMetric) *dto.IncidentMetricResponse {
	return &dto.IncidentMetricResponse{
		ID:          metric.ID,
		IncidentID:  metric.IncidentID,
		MetricType:  metric.MetricType,
		MetricName:  metric.MetricName,
		MetricValue: metric.MetricValue,
		Unit:        metric.Unit,
		MeasuredAt:  metric.MeasuredAt,
		Tags:        metric.Tags,
		Metadata:    metric.Metadata,
		TenantID:    metric.TenantID,
		CreatedAt:   metric.CreatedAt,
		UpdatedAt:   metric.UpdatedAt,
	}
}

// GetIncidentStats 获取事件统计信息

// AcknowledgeIncident 流转事件状态到 acknowledged
func (s *IncidentService) AcknowledgeIncident(ctx context.Context, id, userID, tenantID int) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start acknowledge transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 获取当前事件状态进行验证
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}
	// 验证状态转换是否合法
	if !isValidIncidentStatusTransition(incidentEntity.Status, common.IncidentStatusAcknowledged) {
		return fmt.Errorf("%w: from '%s' to '%s'", ErrIncidentInvalidTransition, incidentEntity.Status, common.IncidentStatusAcknowledged)
	}

	now := time.Now()
	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetStatus(common.IncidentStatusAcknowledged).
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	if err := createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "acknowledgement", EventName: "事件确认",
		Description: fmt.Sprintf("事件由用户 %d 确认", userID), Status: "active", Severity: "info",
		UserID: &userID, Source: "user",
	}, tenantID); err != nil {
		return fmt.Errorf("create acknowledgement event: %w", err)
	}
	// BPMN 桥接：确认动作随业务事务原子推进流程待办（无绑定时为 no-op）。
	if err := s.advanceIncidentWorkflow(ctx, tx.Client(), id, userID, tenantID, "acknowledge", nil); err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveIncident 流转事件状态到 resolved
func (s *IncidentService) ResolveIncident(ctx context.Context, id, userID, tenantID int, resolution, rootCause string) error {
	if strings.TrimSpace(resolution) == "" {
		return ErrIncidentResolutionRequired
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start resolve transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 获取当前事件状态进行验证
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}
	actorExists, err := tx.User.Query().
		Where(user.IDEQ(userID), user.TenantIDEQ(incidentEntity.TenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("validate incident actor: %w", err)
	}
	if !actorExists {
		return fmt.Errorf("validate incident actor: actor not found in tenant or inactive")
	}

	// 验证状态转换是否合法
	if !isValidIncidentStatusTransition(incidentEntity.Status, common.IncidentStatusResolved) {
		return fmt.Errorf("%w: from '%s' to '%s'", ErrIncidentInvalidTransition, incidentEntity.Status, common.IncidentStatusResolved)
	}

	now := time.Now()
	rootCauseData := incidentEntity.RootCause
	if rootCauseData == nil {
		rootCauseData = make(map[string]interface{})
	}
	if strings.TrimSpace(rootCause) != "" {
		rootCauseData["rootCause"] = strings.TrimSpace(rootCause)
		rootCauseData["status"] = "confirmed"
	}
	resolutionSteps := incidentEntity.ResolutionSteps
	resolutionSteps = append(resolutionSteps, map[string]interface{}{
		"step": len(resolutionSteps) + 1, "description": strings.TrimSpace(resolution),
		"executedBy": fmt.Sprintf("%d", userID), "executedAt": now, "status": "completed",
	})
	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetStatus(common.IncidentStatusResolved).
		SetResolvedAt(now).
		ClearClosedAt().
		SetRootCause(rootCauseData).
		SetResolutionSteps(resolutionSteps).
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	// SLA 合规必须在同一事务里收口：事件已 resolved 但 sla_states 仍 active
	// 会让违规扫描继续盯一个已解决的事件，也让 /incidents/:id/sla 永远没有 resolvedAt。
	if s.slaSvc != nil && s.slaSvc.SLAStore() != nil {
		if err := s.slaSvc.SLAStore().RecordResolutionInTx(ctx, tx, tenantID, "incident", id, now); err != nil {
			return fmt.Errorf("record incident SLA resolution: %w", err)
		}
	}
	if err := createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "resolution", EventName: "事件解决",
		Description: strings.TrimSpace(resolution), Status: "active", Severity: "info",
		Data:   map[string]interface{}{"rootCause": strings.TrimSpace(rootCause)},
		UserID: &userID, Source: "user",
	}, tenantID); err != nil {
		return fmt.Errorf("create resolution event: %w", err)
	}
	// BPMN 桥接：解决动作随业务事务原子推进流程待办（无绑定时为 no-op）。
	if err := s.advanceIncidentWorkflow(ctx, tx.Client(), id, userID, tenantID, "resolve",
		map[string]interface{}{"resolution": strings.TrimSpace(resolution), "rootCause": strings.TrimSpace(rootCause)}); err != nil {
		return err
	}
	return tx.Commit()
}

// CloseIncident 流转事件状态到 closed
func (s *IncidentService) CloseIncident(ctx context.Context, id, userID, tenantID int, closeNotes string) error {
	if strings.TrimSpace(closeNotes) == "" {
		return ErrIncidentCloseNotesRequired
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start close transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 获取当前事件状态进行验证
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}

	// 验证状态转换是否合法
	if !isValidIncidentStatusTransition(incidentEntity.Status, common.IncidentStatusClosed) {
		return fmt.Errorf("%w: from '%s' to '%s'", ErrIncidentInvalidTransition, incidentEntity.Status, common.IncidentStatusClosed)
	}

	now := time.Now()
	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetStatus(common.IncidentStatusClosed).
		SetClosedAt(now).
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	if err := createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "closure", EventName: "事件关闭",
		Description: strings.TrimSpace(closeNotes), Status: "active", Severity: "info",
		UserID: &userID, Source: "user",
	}, tenantID); err != nil {
		return fmt.Errorf("create closure event: %w", err)
	}
	// BPMN 桥接：关闭动作随业务事务原子推进流程待办（无绑定时为 no-op）。
	if err := s.advanceIncidentWorkflow(ctx, tx.Client(), id, userID, tenantID, "close",
		map[string]interface{}{"closeNotes": strings.TrimSpace(closeNotes)}); err != nil {
		return err
	}
	return tx.Commit()
}

// ReopenIncident 将已解决或已关闭的事件重新流转到 in_progress
func (s *IncidentService) ReopenIncident(ctx context.Context, id, userID, tenantID int) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start reopen transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}

	if incidentEntity.Status != common.IncidentStatusResolved && incidentEntity.Status != common.IncidentStatusClosed {
		return fmt.Errorf("%w: only resolved or closed incidents can be reopened", ErrIncidentInvalidTransition)
	}

	now := time.Now()
	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetStatus(common.IncidentStatusInProgress).
		ClearResolvedAt().
		ClearClosedAt().
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	if err := createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "reopen", EventName: "事件重新打开",
		Description: fmt.Sprintf("事件由用户 %d 重新打开", userID), Status: "active", Severity: "info",
		UserID: &userID, Source: "user",
	}, tenantID); err != nil {
		return fmt.Errorf("create reopen event: %w", err)
	}
	// SLA 合规必须在同一事务里回写：事件已重开但 sla_states 仍是 met/breached
	// 会让违规扫描不再盯这个事件（只扫 active 行），也会让后续解决被
	// RecordResolutionInTx 的「已 resolved 幂等早退」吞掉。
	if s.slaSvc != nil && s.slaSvc.SLAStore() != nil {
		if err := s.slaSvc.SLAStore().ReopenInTx(ctx, tx, tenantID, "incident", id); err != nil {
			return fmt.Errorf("reopen incident SLA state: %w", err)
		}
	}
	return tx.Commit()
}

// CancelIncident 取消事件（QA-0506）。
//
// cancelled 与 resolved/closed 同为生命周期动作：状态机白名单允许八个状态
// 进入 cancelled（common/constants.go），但此前没有任何专用事务动作——
// 通用更新入口裸写业务状态后返回，sla_states（aggregate_type=incident）
// 永久停留在 active/paused，事件已终态而 SLA 仍在计时的半截事实会误导
// SLA 读模型、看板分母与到期判定。本动作与 ResolveIncident 同构：
//
//	状态机校验 → CAS 写 cancelled → 同事务收口 sla_states
//	（RecordResolutionInTx：met/breached + resolved_at，幂等）→ 审计事件
//	→ BPMN 桥接推进 → 提交。
//
// userID<=0 表示系统动作（规则引擎/自动化），审计事件记 system 来源；
// BPMN 桥接对 actorID<=0 已有防御（claimBuiltinWork 直接跳过认领）。
// 未绑定 SLA（无 sla_states 行）是合法状态，RecordResolutionInTx 按幂等跳过。
// 重复取消（已 cancelled）按幂等成功处理，不改写首次收口时间戳。
func (s *IncidentService) CancelIncident(ctx context.Context, id, userID, tenantID int) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start cancel transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentNotFound
		}
		return err
	}
	// 重复取消幂等：终态一致、首次 SLA 收口时间戳不得改写。
	if incidentEntity.Status == common.IncidentStatusCancelled {
		return nil
	}
	if !isValidIncidentStatusTransition(incidentEntity.Status, common.IncidentStatusCancelled) {
		return fmt.Errorf("%w: from '%s' to '%s'", ErrIncidentInvalidTransition, incidentEntity.Status, common.IncidentStatusCancelled)
	}

	now := time.Now()
	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetStatus(common.IncidentStatusCancelled).
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	// SLA 合规必须在同一事务里收口（QA-0506 本体）：事件已 cancelled 而
	// sla_states 仍 active/paused 是半截事实。暂停中的 SLA 以暂停时刻为
	// 有效判定点（resolutionStatus 内置），逾期事实保留为 breached。
	if s.slaSvc != nil && s.slaSvc.SLAStore() != nil {
		if err := s.slaSvc.SLAStore().RecordResolutionInTx(ctx, tx, tenantID, "incident", id, now); err != nil {
			return fmt.Errorf("record incident SLA cancellation: %w", err)
		}
	}
	event := &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "cancellation", EventName: "事件取消",
		Description: "事件已取消", Status: "active", Severity: "info", Source: "system",
	}
	if userID > 0 {
		event.UserID = &userID
		event.Source = "user"
	}
	if err := createIncidentEventTx(ctx, tx, event, tenantID); err != nil {
		return fmt.Errorf("create cancellation event: %w", err)
	}
	// BPMN 桥接：取消动作随业务事务原子推进流程待办（无绑定时为 no-op）。
	if err := s.advanceIncidentWorkflow(ctx, tx.Client(), id, userID, tenantID, "cancel",
		map[string]interface{}{"cancelledAt": now}); err != nil {
		return err
	}
	return tx.Commit()
}

// EscalateToMajorIncident 将事件升级为重大事件（Major Incident）
// 写入影响评估信息，提升严重程度，并记录审计事件
func (s *IncidentService) EscalateToMajorIncident(ctx context.Context, id, userID, tenantID int, req *dto.EscalateMajorIncidentRequest) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin major incident escalation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	incidentEntity, err := tx.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}

	if incidentEntity.IsMajorIncident {
		return fmt.Errorf("incident is already a major incident")
	}
	if incidentEntity.Status == common.IncidentStatusResolved || incidentEntity.Status == common.IncidentStatusClosed {
		return fmt.Errorf("resolved or closed incidents cannot be escalated to major incident")
	}

	now := time.Now()
	impactAnalysis := incidentEntity.ImpactAnalysis
	if impactAnalysis == nil {
		impactAnalysis = make(map[string]interface{})
	}
	impactAnalysis["majorIncident"] = map[string]interface{}{
		"impactScope":       req.ImpactScope,
		"businessImpact":    strings.TrimSpace(req.BusinessImpact),
		"communicationPlan": strings.TrimSpace(req.CommunicationPlan),
		"escalatedBy":       userID,
		"escalatedAt":       now,
	}

	err = tx.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.VersionEQ(incidentEntity.Version)).
		SetIsMajorIncident(true).
		SetSeverity("critical").
		SetImpactAnalysis(impactAnalysis).
		SetEscalatedAt(now).
		AddEscalationLevel(1).
		SetUpdatedAt(now).
		AddVersion(1).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrIncidentVersionConflict
		}
		return err
	}
	if err := createIncidentEventTx(ctx, tx, &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "major_incident_escalation", EventName: "升级为重大事件",
		Description: strings.TrimSpace(req.BusinessImpact), Status: "active", Severity: "critical",
		Data: map[string]interface{}{
			"impactScope":       req.ImpactScope,
			"communicationPlan": strings.TrimSpace(req.CommunicationPlan),
		},
		UserID: &userID, Source: "user",
	}, tenantID); err != nil {
		return fmt.Errorf("create major incident event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit major incident escalation: %w", err)
	}
	return nil
}

func (s *IncidentService) GetIncidentStats(ctx context.Context, tenantID int) (*dto.IncidentStatsResponse, error) {
	s.logger.Infow("Getting incident stats", "tenant_id", tenantID)

	// 获取总事件数
	totalIncidents, err := s.client.Incident.Query().
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count total incidents", "error", err)
		return nil, fmt.Errorf("failed to count total incidents: %w", err)
	}

	// 获取开放事件数（new, in_progress）
	openIncidents, err := s.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.StatusIn("new", "acknowledged", "assigned", "triaged", "in_progress", "on_hold", "escalated"),
		).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count open incidents", "error", err)
		return nil, fmt.Errorf("failed to count open incidents: %w", err)
	}

	// 获取关键事件数（severity = critical）
	criticalIncidents, err := s.client.Incident.Query().
		Where(incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil(), incident.SeverityEQ("critical")).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count critical incidents", "error", err)
		return nil, fmt.Errorf("failed to count critical incidents: %w", err)
	}

	// 获取主要事件数（使用 severity = critical 或 priority = high/urgent 作为主要事件）
	majorIncidents, err := s.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.Or(
				incident.SeverityEQ("critical"),
				incident.PriorityIn("high", "urgent"),
			),
		).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count major incidents", "error", err)
		return nil, fmt.Errorf("failed to count major incidents: %w", err)
	}

	// 获取已解决的事件，计算平均解决时间
	resolvedIncidents, err := s.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.StatusEQ("resolved"),
			incident.ResolvedAtNotNil(),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get resolved incidents", "error", err)
		return nil, fmt.Errorf("failed to get resolved incidents: %w", err)
	}

	var totalResolutionTime float64
	var totalAcknowledgeTime float64
	resolvedCount := len(resolvedIncidents)
	acknowledgedCount := 0

	for _, inc := range resolvedIncidents {
		if !inc.ResolvedAt.IsZero() && !inc.DetectedAt.IsZero() {
			resolutionTime := inc.ResolvedAt.Sub(inc.DetectedAt).Hours()
			totalResolutionTime += resolutionTime
		}
		// 使用 detected_at 到 created_at 的时间差作为确认时间（简化实现）
		if !inc.DetectedAt.IsZero() && !inc.CreatedAt.IsZero() {
			acknowledgeTime := inc.DetectedAt.Sub(inc.CreatedAt).Hours()
			if acknowledgeTime > 0 {
				totalAcknowledgeTime += acknowledgeTime
				acknowledgedCount++
			}
		}
	}

	var avgResolutionTime float64
	if resolvedCount > 0 {
		avgResolutionTime = totalResolutionTime / float64(resolvedCount)
	}

	var mtta float64
	if acknowledgedCount > 0 {
		mtta = totalAcknowledgeTime / float64(acknowledgedCount)
	}

	var mttr float64 = avgResolutionTime

	return &dto.IncidentStatsResponse{
		TotalIncidents:    totalIncidents,
		OpenIncidents:     openIncidents,
		CriticalIncidents: criticalIncidents,
		MajorIncidents:    majorIncidents,
		AvgResolutionTime: avgResolutionTime,
		MTTA:              mtta,
		MTTR:              mttr,
	}, nil
}

// GetIncidentEvents 获取指定事件的活动记录
func (s *IncidentService) GetIncidentEvents(ctx context.Context, incidentID int, tenantID int) ([]dto.IncidentEventResponse, error) {
	s.logger.Infow("Getting incident events", "incident_id", incidentID, "tenant_id", tenantID)

	// 验证事件是否存在且属于该租户
	incident, err := s.client.Incident.Query().
		Where(
			incident.ID(incidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("incident not found or not accessible")
		}
		return nil, fmt.Errorf("failed to verify incident: %w", err)
	}

	// 获取事件的活动记录
	events, err := s.client.IncidentEvent.Query().
		Where(
			incidentevent.IncidentIDEQ(incident.ID),
			incidentevent.TenantIDEQ(tenantID),
		).
		Order(ent.Desc("created_at")).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query incident events: %w", err)
	}

	responses := make([]dto.IncidentEventResponse, len(events))
	for i, event := range events {
		responses[i] = *s.toIncidentEventResponse(event)
	}

	return responses, nil
}

// GetIncidentAlerts 获取指定事件的告警
func (s *IncidentService) GetIncidentAlerts(ctx context.Context, incidentID int, tenantID int) ([]dto.IncidentAlertResponse, error) {
	s.logger.Infow("Getting incident alerts", "incident_id", incidentID, "tenant_id", tenantID)

	// 验证事件是否存在且属于该租户
	incident, err := s.client.Incident.Query().
		Where(
			incident.ID(incidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("incident not found or not accessible")
		}
		return nil, fmt.Errorf("failed to verify incident: %w", err)
	}

	// 获取事件的告警
	alerts, err := s.client.IncidentAlert.Query().
		Where(
			incidentalert.IncidentIDEQ(incident.ID),
			incidentalert.TenantIDEQ(tenantID),
		).
		Order(ent.Desc("created_at")).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query incident alerts: %w", err)
	}

	responses := make([]dto.IncidentAlertResponse, len(alerts))
	for i, alert := range alerts {
		responses[i] = *s.toIncidentAlertResponse(alert)
	}

	return responses, nil
}

// GetIncidentMetrics 获取指定事件的指标
func (s *IncidentService) GetIncidentMetrics(ctx context.Context, incidentID int, tenantID int) ([]dto.IncidentMetricResponse, error) {
	s.logger.Infow("Getting incident metrics", "incident_id", incidentID, "tenant_id", tenantID)

	// 验证事件是否存在且属于该租户
	incident, err := s.client.Incident.Query().
		Where(
			incident.ID(incidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("incident not found or not accessible")
		}
		return nil, fmt.Errorf("failed to verify incident: %w", err)
	}

	// 获取事件的指标
	metrics, err := s.client.IncidentMetric.Query().
		Where(
			incidentmetric.IncidentIDEQ(incident.ID),
			incidentmetric.TenantIDEQ(tenantID),
		).
		Order(ent.Desc("created_at")).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query incident metrics: %w", err)
	}

	responses := make([]dto.IncidentMetricResponse, len(metrics))
	for i, metric := range metrics {
		responses[i] = *s.toIncidentMetricResponse(metric)
	}

	return responses, nil
}

// GetIncidentComments returns comment events for an incident.
func (s *IncidentService) GetIncidentComments(ctx context.Context, incidentID, tenantID int) ([]dto.IncidentEventResponse, error) {
	if err := s.ensureActiveIncident(ctx, incidentID, tenantID); err != nil {
		return nil, err
	}
	events, err := s.client.IncidentEvent.Query().
		Where(incidentevent.IncidentIDEQ(incidentID), incidentevent.TenantIDEQ(tenantID), incidentevent.EventTypeEQ("comment")).
		Order(ent.Desc("created_at")).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query incident comments: %w", err)
	}
	responses := make([]dto.IncidentEventResponse, len(events))
	for i, event := range events {
		responses[i] = *s.toIncidentEventResponse(event)
	}
	return responses, nil
}

// DeleteIncidentComment removes a comment belonging to the specified incident and tenant.
func (s *IncidentService) DeleteIncidentComment(ctx context.Context, incidentID, commentID, tenantID int) error {
	deleted, err := s.client.IncidentEvent.Delete().Where(
		incidentevent.IDEQ(commentID), incidentevent.IncidentIDEQ(incidentID),
		incidentevent.TenantIDEQ(tenantID), incidentevent.EventTypeEQ("comment"),
	).Exec(ctx)
	if err != nil {
		return fmt.Errorf("failed to delete incident comment: %w", err)
	}
	if deleted != 1 {
		return ErrIncidentNotFound
	}
	return nil
}

// ResolveIncidentAlert resolves an active alert in the current tenant.
func (s *IncidentService) ResolveIncidentAlert(ctx context.Context, alertID, userID, tenantID int) error {
	now := time.Now()
	updated, err := s.client.IncidentAlert.Update().Where(
		incidentalert.IDEQ(alertID), incidentalert.TenantIDEQ(tenantID), incidentalert.StatusNEQ("resolved"),
	).SetStatus("resolved").SetResolvedAt(now).SetUpdatedAt(now).Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to resolve incident alert: %w", err)
	}
	if updated != 1 {
		return ErrIncidentNotFound
	}
	s.logger.Infow("Incident alert resolved", "alert_id", alertID, "tenant_id", tenantID, "user_id", userID)
	return nil
}

// triggerWorkflowForIncident 为事件触发工作流
func (s *IncidentService) triggerWorkflowForIncident(ctx context.Context, incidentID int, tenantID int) error {
	// 获取事件信息
	inc, err := s.client.Incident.Query().
		Where(
			incident.IDEQ(incidentID),
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("failed to get incident: %w", err)
	}

	// 构建流程变量
	variables := map[string]interface{}{
		"incident_id":     inc.ID,
		"incident_number": inc.IncidentNumber,
		"title":           inc.Title,
		"description":     inc.Description,
		"priority":        inc.Priority,
		"severity":        inc.Severity,
		"status":          inc.Status,
		"category":        inc.Category,
		"reporter_id":     inc.ReporterID,
		"assignee_id":     inc.AssigneeID,
	}

	// 根据严重程度选择不同的流程
	// 注意: incident_general_flow 不存在，使用 incident_emergency_flow 作为默认
	processKey := "incident_emergency_flow"
	if inc.Severity == "critical" || inc.Priority == "urgent" {
		processKey = "incident_emergency_flow"
	}

	// 触发流程
	triggerReq := &dto.ProcessTriggerRequest{
		BusinessType:         dto.BusinessTypeIncident,
		BusinessID:           incidentID,
		ProcessDefinitionKey: processKey,
		Variables:            variables,
		TriggeredBy:          fmt.Sprintf("%d", inc.ReporterID),
		TriggeredAt:          time.Now(),
		TenantID:             tenantID,
	}

	resp, err := s.processTriggerService.TriggerProcess(ctx, triggerReq)
	if err != nil {
		return fmt.Errorf("failed to trigger workflow: %w", err)
	}

	s.logger.Infow(
		"Workflow triggered for incident",
		"incident_id", incidentID,
		"process_instance_id", resp.ProcessInstanceID,
		"process_key", processKey,
	)

	return nil
}

// GetWorkflowStatus 获取事件关联的流程状态
func (s *IncidentService) GetWorkflowStatus(ctx context.Context, incidentID int, tenantID int) (*dto.ProcessTriggerResponse, error) {
	businessKey := fmt.Sprintf("incident:%d", incidentID)

	// 直接查询流程实例
	processInstance, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.BusinessKey(businessKey),
			processinstance.TenantID(tenantID),
		).
		WithDefinition().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("未找到事件关联的流程实例")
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
		Status:                s.mapProcessStatus(processInstance.Status),
		CurrentActivityID:     processInstance.CurrentActivityID,
		CurrentActivityName:   processInstance.CurrentActivityName,
		StartTime:             processInstance.StartTime,
		EndTime:               &processInstance.EndTime,
	}, nil
}

// mapProcessStatus 映射流程状态
func (s *IncidentService) mapProcessStatus(status string) dto.ProcessStatus {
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
