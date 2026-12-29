package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalrecord"
	"itsm-backend/ent/approvalworkflow"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/user"
	"itsm-backend/service/approver"
	"itsm-backend/service/bpmn"

	"go.uber.org/zap"
)

// ErrLegacyApprovalRetired permanently rejects legacy approval writes, including
// direct service and worker callers. Historical data requires explicit migration.
var ErrLegacyApprovalRetired = errors.New("legacy approval submission is retired; use BPMN task decisions")

// EffectiveConfigResolver 是审批策略消费的域配置解析窄契约。
// 生产装配传入 *ConfigInheritanceService；未装配时审批保持既有流程解析行为。
type EffectiveConfigResolver interface {
	GetEffectiveConfig(
		ctx context.Context,
		tenantID, departmentID, teamID int,
		configType, configKey string,
	) (*dto.ResolvedConfig, error)
}

// 工单审批和 SLA 共用部门归属。建单前使用已认证申请人，落库后只取工单记录。
// 0,nil 代表无部门，可继承租户配置。读取失败时调用方必须走各自的异常策略。
func ticketConfigDepartment(ctx context.Context, client *ent.Client, tenantID, ticketID, requesterID int) (int, error) {
	if tenantID <= 0 {
		return 0, errors.New("missing tenant for ticket config scope")
	}
	if ticketID == 0 && requesterID == 0 {
		return 0, nil
	}
	if client == nil {
		return 0, errors.New("missing client for ticket config scope")
	}
	if ticketID > 0 {
		item, err := client.Ticket.Query().
			Where(ticket.IDEQ(ticketID), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).
			Select(ticket.FieldDepartmentID, ticket.FieldRequesterID).Only(ctx)
		if err != nil {
			return 0, fmt.Errorf("read ticket config scope: %w", err)
		}
		if item.DepartmentID > 0 {
			return item.DepartmentID, nil
		}
		requesterID = item.RequesterID
	}
	if requesterID <= 0 {
		return 0, nil
	}
	requester, err := client.User.Query().
		Where(user.IDEQ(requesterID), user.TenantIDEQ(tenantID), user.DeletedAtIsNil()).
		Select(user.FieldDepartmentID).Only(ctx)
	if err != nil {
		return 0, fmt.Errorf("read requester config scope: %w", err)
	}
	return requester.DepartmentID, nil
}

type ApprovalService struct {
	client         *ent.Client
	logger         *zap.SugaredLogger
	configResolver EffectiveConfigResolver
}

func NewApprovalService(client *ent.Client, logger *zap.SugaredLogger) *ApprovalService {
	return &ApprovalService{
		client: client,
		logger: logger,
	}
}

// SetConfigResolver 注入统一域配置服务，供审批策略在运行时读取有效配置。
func (s *ApprovalService) SetConfigResolver(resolver EffectiveConfigResolver) {
	s.configResolver = resolver
}

func (s *ApprovalService) MigrateWorkflowToBPMN(ctx context.Context, workflowID, tenantID int, dryRun bool) (*LegacyApprovalMigrationResult, error) {
	workflow, err := s.client.ApprovalWorkflow.Query().
		Where(approvalworkflow.ID(workflowID), approvalworkflow.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("legacy approval workflow not found: %w", err)
	}
	return NewLegacyApprovalMigrationService(s.client).Migrate(ctx, workflow, dryRun)
}

// CreateWorkflow 创建审批工作流
func (s *ApprovalService) CreateWorkflow(ctx context.Context, req *dto.CreateApprovalWorkflowRequest, tenantID int) (*dto.ApprovalWorkflowResponse, error) {
	s.logger.Infow("Creating approval workflow", "name", req.Name, "tenant_id", tenantID)

	// 强类型转换：ApprovalNodeRequest -> ApprovalNodeConfig -> map (Ent存储)
	configs := dto.NodesToConfigs(req.Nodes)
	nodesMap, err := nodesToMaps(configs)
	if err != nil {
		s.logger.Errorw("Failed to convert nodes to maps", "error", err)
		return nil, fmt.Errorf("failed to convert approval nodes: %w", err)
	}

	create := s.client.ApprovalWorkflow.Create().
		SetName(req.Name).
		SetDescription(req.Description).
		SetNodes(nodesMap).
		SetIsActive(req.IsActive).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now())

	if req.TicketType != nil {
		create = create.SetTicketType(*req.TicketType)
	}
	if req.Priority != nil {
		create = create.SetPriority(*req.Priority)
	}

	workflow, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create approval workflow", "error", err)
		return nil, fmt.Errorf("failed to create approval workflow: %w", err)
	}

	return s.toWorkflowResponse(ctx, workflow), nil
}

// UpdateWorkflow 更新审批工作流
func (s *ApprovalService) UpdateWorkflow(ctx context.Context, id int, req *dto.UpdateApprovalWorkflowRequest, tenantID int) (*dto.ApprovalWorkflowResponse, error) {
	s.logger.Infow("Updating approval workflow", "id", id, "tenant_id", tenantID)

	update := s.client.ApprovalWorkflow.Update().
		Where(
			approvalworkflow.IDEQ(id),
			approvalworkflow.TenantIDEQ(tenantID),
		).
		SetUpdatedAt(time.Now())

	if req.Name != nil {
		update = update.SetName(*req.Name)
	}
	if req.Description != nil {
		update = update.SetDescription(*req.Description)
	}
	if req.TicketType != nil {
		update = update.SetTicketType(*req.TicketType)
	}
	if req.Priority != nil {
		update = update.SetPriority(*req.Priority)
	}
	if req.Nodes != nil {
		// 强类型转换：ApprovalNodeRequest -> ApprovalNodeConfig -> map (Ent存储)
		configs := dto.NodesToConfigs(*req.Nodes)
		nodesMap, err := nodesToMaps(configs)
		if err != nil {
			s.logger.Errorw("Failed to convert nodes to maps", "error", err)
			return nil, fmt.Errorf("failed to convert approval nodes: %w", err)
		}
		update = update.SetNodes(nodesMap)
	}
	if req.IsActive != nil {
		update = update.SetIsActive(*req.IsActive)
	}

	_, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update approval workflow", "error", err)
		return nil, fmt.Errorf("failed to update approval workflow: %w", err)
	}

	// 重新获取更新后的工作流
	workflow, err := s.client.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.IDEQ(id),
			approvalworkflow.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get updated workflow: %w", err)
	}

	return s.toWorkflowResponse(ctx, workflow), nil
}

// DeleteWorkflow 删除审批工作流
func (s *ApprovalService) DeleteWorkflow(ctx context.Context, id int, tenantID int) error {
	s.logger.Infow("Deleting approval workflow", "id", id, "tenant_id", tenantID)

	// 先检查是否存在
	_, err := s.client.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.IDEQ(id),
			approvalworkflow.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("workflow not found")
		}
		return fmt.Errorf("failed to query workflow: %w", err)
	}

	// 删除：必须在写路径上再次叠加租户谓词，闭合「读校验」与「主键删除」之间的 TOCTOU 窗口。
	// 历史脏数据 / 并发写 / 跨租重装可使行在两步之间归属变化；裸 DeleteOneID 会销毁他租工作流。
	// 与 QA-0384（group）/ QA-0389（approval_chain）同族修法。
	err = s.client.ApprovalWorkflow.DeleteOneID(id).
		Where(approvalworkflow.TenantIDEQ(tenantID)).
		Exec(ctx)
	if err != nil {
		// 与读校验同口径返回「不存在」，避免通过错误差异泄漏他租工作流存在性。
		if ent.IsNotFound(err) {
			return fmt.Errorf("workflow not found")
		}
		s.logger.Errorw("Failed to delete approval workflow", "error", err)
		return fmt.Errorf("failed to delete approval workflow: %w", err)
	}

	return nil
}

// ListWorkflows 获取审批工作流列表
func (s *ApprovalService) ListWorkflows(ctx context.Context, filter *dto.WorkflowListFilter, tenantID int, page, pageSize int) ([]*dto.ApprovalWorkflowResponse, int, error) {
	s.logger.Infow("Listing approval workflows", "tenant_id", tenantID)

	query := s.client.ApprovalWorkflow.Query().
		Where(approvalworkflow.TenantIDEQ(tenantID))

	if filter != nil {
		if filter.TicketType != "" {
			query = query.Where(approvalworkflow.TicketTypeEQ(filter.TicketType))
		}
		if filter.Priority != "" {
			query = query.Where(approvalworkflow.PriorityEQ(filter.Priority))
		}
		if filter.IsActive != nil {
			query = query.Where(approvalworkflow.IsActiveEQ(*filter.IsActive))
		}
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count approval workflows", "error", err)
		return nil, 0, fmt.Errorf("failed to count approval workflows: %w", err)
	}

	// 分页查询
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	workflows, err := query.
		Order(ent.Desc(approvalworkflow.FieldCreatedAt)).
		Offset(offset).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list approval workflows", "error", err)
		return nil, 0, fmt.Errorf("failed to list approval workflows: %w", err)
	}

	responses := make([]*dto.ApprovalWorkflowResponse, len(workflows))
	for i, workflow := range workflows {
		responses[i] = s.toWorkflowResponse(ctx, workflow)
	}

	return responses, total, nil
}

// GetWorkflow 获取审批工作流详情
func (s *ApprovalService) GetWorkflow(ctx context.Context, id int, tenantID int) (*dto.ApprovalWorkflowResponse, error) {
	s.logger.Infow("Getting approval workflow", "id", id, "tenant_id", tenantID)

	workflow, err := s.client.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.IDEQ(id),
			approvalworkflow.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get approval workflow", "error", err)
		return nil, fmt.Errorf("failed to get approval workflow: %w", err)
	}

	return s.toWorkflowResponse(ctx, workflow), nil
}

// GetApprovalRecords 获取审批记录
func (s *ApprovalService) GetApprovalRecords(ctx context.Context, req *dto.GetApprovalRecordsRequest, tenantID int) ([]*dto.ApprovalRecordResponse, int, error) {
	s.logger.Infow("Getting approval records", "tenant_id", tenantID)

	query := s.client.ApprovalRecord.Query().
		Where(approvalrecord.TenantIDEQ(tenantID))

	if req.TicketID != nil {
		query = query.Where(approvalrecord.TicketIDEQ(*req.TicketID))
	}
	if req.WorkflowID != nil {
		query = query.Where(approvalrecord.WorkflowIDEQ(*req.WorkflowID))
	}
	if req.Status != nil && *req.Status != "" {
		query = query.Where(approvalrecord.StatusEQ(*req.Status))
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count approval records", "error", err)
		return nil, 0, fmt.Errorf("failed to count approval records: %w", err)
	}

	// 分页查询
	page := req.Page
	if page < 1 {
		page = 1
	}
	pageSize := req.PageSize
	if pageSize < 1 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	records, err := query.
		Order(ent.Desc(approvalrecord.FieldCreatedAt)).
		Offset(offset).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get approval records", "error", err)
		return nil, 0, fmt.Errorf("failed to get approval records: %w", err)
	}

	responses := make([]*dto.ApprovalRecordResponse, len(records))
	for i, record := range records {
		responses[i] = s.toRecordResponse(record)
	}

	return responses, total, nil
}

// SubmitApproval is retained as a fail-closed tombstone for all legacy callers.
// Deprecated: use BPMN user task decisions. This never writes or auto-migrates data.
func (s *ApprovalService) SubmitApproval(ctx context.Context, recordID int, userID int, action string, comment string, delegateToUserID *int, tenantID int) error {
	return ErrLegacyApprovalRetired
}

// 辅助方法：转换为响应DTO
func (s *ApprovalService) toWorkflowResponse(ctx context.Context, workflow *ent.ApprovalWorkflow) *dto.ApprovalWorkflowResponse {
	// 强类型反序列化：map -> ApprovalNodeConfig
	configs, err := mapsToNodes(workflow.Nodes)
	if err != nil {
		s.logger.Errorw("Failed to parse workflow nodes", "error", err, "workflow_id", workflow.ID)
		configs = []dto.ApprovalNodeConfig{}
	}

	// 使用强类型转换生成响应节点
	nodes := dto.ConfigsToResponses(configs)

	// 获取审批人姓名（批量查询优化）
	for i := range nodes {
		node := &nodes[i]
		if len(node.ApproverIDs) == 0 {
			node.ApproverNames = []string{}
			continue
		}
		node.ApproverNames = make([]string, len(node.ApproverIDs))
		for j, id := range node.ApproverIDs {
			userEntity, err := s.client.User.Query().
				Where(
					user.IDEQ(id),
					user.TenantIDEQ(workflow.TenantID),
				).
				Only(ctx)
			if err != nil {
				node.ApproverNames[j] = fmt.Sprintf("用户%d", id)
				continue
			}
			node.ApproverNames[j] = userEntity.Name
		}
	}

	response := &dto.ApprovalWorkflowResponse{
		ID:          workflow.ID,
		Name:        workflow.Name,
		Description: workflow.Description,
		Nodes:       nodes,
		IsActive:    workflow.IsActive,
		TenantID:    workflow.TenantID,
		CreatedAt:   workflow.CreatedAt,
		UpdatedAt:   workflow.UpdatedAt,
	}

	if workflow.TicketType != "" {
		response.TicketType = &workflow.TicketType
	}
	if workflow.Priority != "" {
		response.Priority = &workflow.Priority
	}

	return response
}

func (s *ApprovalService) toRecordResponse(record *ent.ApprovalRecord) *dto.ApprovalRecordResponse {
	response := &dto.ApprovalRecordResponse{
		ID:           record.ID,
		TicketID:     record.TicketID,
		TicketNumber: record.TicketNumber,
		TicketTitle:  record.TicketTitle,
		WorkflowID:   record.WorkflowID,
		WorkflowName: record.WorkflowName,
		CurrentLevel: record.CurrentLevel,
		TotalLevels:  record.TotalLevels,
		ApproverID:   record.ApproverID,
		ApproverName: record.ApproverName,
		Status:       record.Status,
		CreatedAt:    record.CreatedAt,
	}

	if record.Action != "" {
		response.Action = &record.Action
	}
	if record.Comment != "" {
		response.Comment = &record.Comment
	}
	if !record.ProcessedAt.IsZero() {
		response.ProcessedAt = &record.ProcessedAt
	}

	return response
}

// ApprovalTriggerRequest 审批触发请求
type ApprovalTriggerRequest struct {
	TicketID     int
	TicketNumber string
	TicketTitle  string
	TicketType   string // incident, change, service_request, ticket
	Priority     string
	RequesterID  int
	Amount       float64
	TenantID     int
	// DepartmentID / TeamID / ProjectID 是动态审批人解析的上下文。
	// 传 0 时 TriggerApproval 会回退到工单本身的字段，再到 requester 的部门/团队/项目，
	// 最后回退为读取不到的全错（避免静默丢级）。
	DepartmentID int
	TeamID       int
	ProjectID    int
	// ApproverFallback 解析失败时的最后迫降；为空则尝试租户管理员，仍找不到才记录失败。
	ApproverFallback bool
}

// TriggerApproval 触发审批流程
// PreflightApprovalRequirement 在工单持久化前做只读预检，复用 TriggerApproval 的
// 策略评估（evaluateApprovalConfigPolicy）与流程解析（resolveApprovalWorkflow），
// 作用域同样只取认证租户与业务对象在库内的可信归属，不信任调用方传入的组织 ID。
//
// 仅在「配置要求必须审批且解析不到可用流程」时返回 ErrApprovalRequiredWithoutWorkflow，
// 使 CreateTicket 能在事务前 fail-closed，避免工单已落库、审批链路却静默缺失的半完成状态。
// 配置读取失败、流程解析错误等仍一律放行，交由 TriggerApproval 按既有安全策略处理；
// 这里不写审计，审计仍由真正执行的 TriggerApproval 记录一次，避免伪造决策记录。
func (s *ApprovalService) PreflightApprovalRequirement(ctx context.Context, req *ApprovalTriggerRequest) error {
	if s == nil || req == nil {
		return nil
	}
	policy := s.evaluateApprovalConfigPolicy(ctx, req)
	if policy.Decision != approvalPolicyDecisionRequireByConfig || policy.Field == nil {
		return nil
	}
	workflow, _, err := s.resolveApprovalWorkflow(ctx, req.TicketType, req.Priority, req.TenantID)
	if err != nil || workflow != nil {
		return nil
	}
	return fmt.Errorf("%w: 域配置要求工单类型 %q 必须审批，但未找到可用审批流程（来源 %s v%d）",
		ErrApprovalRequiredWithoutWorkflow,
		req.TicketType, policy.Field.SourceScope, policy.Field.SourceVersion,
	)
}

func (s *ApprovalService) TriggerApproval(ctx context.Context, req *ApprovalTriggerRequest) ([]*ent.ApprovalRecord, error) {
	if req == nil {
		return nil, fmt.Errorf("审批触发请求不能为空")
	}
	s.logger.Infow("Triggering approval", "ticket_number", req.TicketNumber, "ticket_type", req.TicketType, "priority", req.Priority)

	// 以增强上下文丰富 req：动态审批人解析依赖部门/团队/项目 ID，
	// requester 找不到部门时会到工单，查不到再记 warn。不覆盖调用方显式传入的 ID。
	if req.DepartmentID == 0 || req.TeamID == 0 || req.ProjectID == 0 {
		s.enrichApproverContext(ctx, req)
	}

	// 审批策略：通过统一域配置服务解析 approval_workflow / <ticketType> 的
	// 有效配置（global → tenant → department → team），作用域只取认证租户与
	// 业务对象（工单/申请人）在库内的可信归属，不信任调用方传入的任意组织 ID。
	policy := s.evaluateApprovalConfigPolicy(ctx, req)
	if policy.Decision == approvalPolicyDecisionSkipByConfig {
		s.recordApprovalConfigPolicyAudit(ctx, req, policy)
		s.logger.Infow("Approval skipped by domain config",
			"ticket_id", req.TicketID,
			"ticket_type", req.TicketType,
			"source_scope", policy.Field.SourceScope,
			"source_config_id", policy.Field.SourceConfigID,
			"source_version", policy.Field.SourceVersion,
		)
		return []*ent.ApprovalRecord{}, nil
	}

	// 配置读取失败/非法时执行明确安全策略：不跳过审批、不读取跨租配置，
	// 回退到既有租户内流程解析，并把失败原因写入审计。
	if policy.Decision == approvalPolicyDecisionConfigReadError {
		s.logger.Errorw("Approval policy config read failed; falling back to tenant-scoped workflow resolution",
			"ticket_id", req.TicketID, "tenant_id", req.TenantID, "error", policy.Err)
	} else if policy.Decision == approvalPolicyDecisionInvalidConfig {
		s.logger.Warnw("Approval policy config invalid; falling back to tenant-scoped workflow resolution",
			"ticket_id", req.TicketID, "tenant_id", req.TenantID, "reason", policy.Reason)
	}

	// ②/③ 解析审批的工单类型对应的流程：BPMN ProcessBinding 优先，未迁移类型回退旧 ApprovalWorkflow。
	workflow, _, err := s.resolveApprovalWorkflow(ctx, req.TicketType, req.Priority, req.TenantID)
	if err != nil {
		s.logger.Warnw("Error resolving approval workflow", "error", err)
		s.recordApprovalConfigPolicyAudit(ctx, req, policy)
		return nil, nil
	}

	if workflow == nil {
		if policy.Decision == approvalPolicyDecisionRequireByConfig {
			policy.Decision = approvalPolicyDecisionRequireWithoutWorkflow
			policy.Reason = "approval_required=true but no active approval workflow resolved"
			s.recordApprovalConfigPolicyAudit(ctx, req, policy)
			return nil, fmt.Errorf("%w: 域配置要求工单类型 %q 必须审批，但未找到可用审批流程（来源 %s v%d）",
				ErrApprovalRequiredWithoutWorkflow,
				req.TicketType, policy.Field.SourceScope, policy.Field.SourceVersion,
			)
		}
		s.recordApprovalConfigPolicyAudit(ctx, req, policy)
		s.logger.Info("No active approval workflow found, skipping approval")
		return nil, nil
	}

	s.recordApprovalConfigPolicyAudit(ctx, req, policy)

	// BPMN 流程实例由 ticket_service 的 CommandStartBPMN outbox 命令统一启动（businessKey=ticket:<id>），
	// 审批中心 UI 已迁移到直接消费 GET /bpmn/tasks，ApprovalRecord 不再写入。
	// 保留 workflow 解析作为 guard：确认工单类型有绑定的审批流程才返回成功。
	s.logger.Infow("TriggerApproval: ApprovalRecord write disabled, BPMN tasks are the authoritative source",
		"ticket_id", req.TicketID,
		"ticket_number", req.TicketNumber,
		"workflow_id", workflow.ID,
		"workflow_name", workflow.Name,
	)

	return []*ent.ApprovalRecord{}, nil
}

// 审批策略配置契约：configType=approval_workflow，configKey=工单类型（如 incident），
// 配置值字段 approval_required(bool) 决定该作用域下该类型工单是否需要审批。
const (
	ApprovalPolicyConfigType    = "approval_workflow"
	approvalPolicyRequiredField = "approval_required"
)

// ErrApprovalRequiredWithoutWorkflow 表示域配置要求必须审批，但解析不到可用审批流程。
// 调用方用它区分「配置性硬失败」与「瞬时性失败」，避免静默跳过审批链路。
var ErrApprovalRequiredWithoutWorkflow = errors.New("approval required but no active workflow")

type approvalPolicyDecision string

const (
	approvalPolicyDecisionDefault                approvalPolicyDecision = "default_existing_workflow"
	approvalPolicyDecisionSkipByConfig           approvalPolicyDecision = "skip_by_config"
	approvalPolicyDecisionRequireByConfig        approvalPolicyDecision = "require_by_config"
	approvalPolicyDecisionRequireWithoutWorkflow approvalPolicyDecision = "require_without_workflow"
	approvalPolicyDecisionConfigReadError        approvalPolicyDecision = "config_read_error_fallback"
	approvalPolicyDecisionInvalidConfig          approvalPolicyDecision = "invalid_config_fallback"
)

type approvalConfigPolicyResult struct {
	Decision approvalPolicyDecision
	Field    *dto.ConfigFieldSource
	Resolved *dto.ResolvedConfig
	Reason   string
	Err      error
}

// evaluateApprovalConfigPolicy 读取审批策略有效配置并给出决策。
// 任何失败都不跳过审批（fail-safe），原因交给调用方记日志与审计。
func (s *ApprovalService) evaluateApprovalConfigPolicy(ctx context.Context, req *ApprovalTriggerRequest) approvalConfigPolicyResult {
	if s == nil || s.configResolver == nil {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionDefault,
			Reason:   "config_resolver_not_wired",
		}
	}
	if req.TenantID <= 0 {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionDefault,
			Reason:   "missing_tenant_context",
		}
	}
	ticketType := strings.ToLower(strings.TrimSpace(req.TicketType))
	if ticketType == "" {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionDefault,
			Reason:   "missing_ticket_type",
		}
	}

	departmentID, err := ticketConfigDepartment(ctx, s.client, req.TenantID, req.TicketID, req.RequesterID)
	if err != nil {
		return approvalConfigPolicyResult{Decision: approvalPolicyDecisionConfigReadError, Reason: "scope_read_error", Err: err}
	}
	// 团队归属尚未确定，不使用调用方传入的团队。
	resolved, err := s.configResolver.GetEffectiveConfig(ctx, req.TenantID, departmentID, 0, ApprovalPolicyConfigType, ticketType)
	if err != nil {
		if errors.Is(err, dto.ErrConfigNotFound) {
			return approvalConfigPolicyResult{
				Decision: approvalPolicyDecisionDefault,
				Reason:   "no_config_matched",
			}
		}
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionConfigReadError,
			Reason:   "config_read_error",
			Err:      err,
		}
	}
	if resolved == nil {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionDefault,
			Reason:   "no_config_matched",
		}
	}

	field, ok := resolved.FieldSources[approvalPolicyRequiredField]
	if !ok {
		// 兼容自定义 resolver 未填充 FieldSources 的情况：只认最终值里的布尔字段，
		// 但不伪造来源；真实 ConfigInheritanceService 始终填充 FieldSources。
		raw, exists := resolved.Value[approvalPolicyRequiredField]
		if !exists {
			return approvalConfigPolicyResult{
				Decision: approvalPolicyDecisionDefault,
				Resolved: resolved,
				Reason:   "approval_required_field_absent",
			}
		}
		required, isBool := raw.(bool)
		if !isBool {
			return approvalConfigPolicyResult{
				Decision: approvalPolicyDecisionInvalidConfig,
				Resolved: resolved,
				Reason:   "approval_required_not_bool",
			}
		}
		field = dto.ConfigFieldSource{
			Value:           required,
			SourceScope:     scopeKind(resolved.Source),
			SourceVersion:   resolved.Version,
			InheritancePath: []string{resolved.Source},
		}
	}

	required, isBool := field.Value.(bool)
	if !isBool {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionInvalidConfig,
			Field:    &field,
			Resolved: resolved,
			Reason:   "approval_required_not_bool",
		}
	}

	if !required {
		return approvalConfigPolicyResult{
			Decision: approvalPolicyDecisionSkipByConfig,
			Field:    &field,
			Resolved: resolved,
			Reason:   "approval_required_false",
		}
	}
	return approvalConfigPolicyResult{
		Decision: approvalPolicyDecisionRequireByConfig,
		Field:    &field,
		Resolved: resolved,
		Reason:   "approval_required_true",
	}
}

// recordApprovalConfigPolicyAudit 记录审批实际使用的配置来源与版本，供追溯。
// 审计写入失败只告警，不改变审批决策。
func (s *ApprovalService) recordApprovalConfigPolicyAudit(ctx context.Context, req *ApprovalTriggerRequest, result approvalConfigPolicyResult) {
	if s == nil || s.client == nil || result.Reason == "config_resolver_not_wired" {
		return
	}
	payload := map[string]interface{}{
		"ticketId":   req.TicketID,
		"ticketType": req.TicketType,
		"configType": ApprovalPolicyConfigType,
		"configKey":  strings.ToLower(strings.TrimSpace(req.TicketType)),
		"decision":   string(result.Decision),
		"reason":     result.Reason,
		"tenantId":   req.TenantID,
	}
	if result.Field != nil {
		payload["approvalRequired"] = result.Field.Value
		payload["sourceScope"] = result.Field.SourceScope
		payload["sourceConfigId"] = result.Field.SourceConfigID
		payload["sourceVersion"] = result.Field.SourceVersion
		payload["inherited"] = result.Field.Inherited
		payload["overridden"] = result.Field.Overridden
		payload["inheritancePath"] = result.Field.InheritancePath
	}
	if result.Resolved != nil {
		payload["configSource"] = result.Resolved.Source
		payload["configInheritMode"] = result.Resolved.InheritMode
		payload["configVersion"] = result.Resolved.Version
	}
	if result.Err != nil {
		payload["error"] = result.Err.Error()
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		s.logger.Warnw("序列化审批配置策略审计失败", "error", err, "ticket_id", req.TicketID)
		return
	}
	body := string(bodyBytes)
	_, err = s.client.AuditLog.Create().
		SetTenantID(req.TenantID).
		SetUserID(0).
		SetResource(fmt.Sprintf("ticket:%d", req.TicketID)).
		SetAction("approval_config_evaluated").
		SetPath(fmt.Sprintf("service://tickets/%d/approval-config-policy", req.TicketID)).
		SetMethod("DOMAIN").
		SetStatusCode(0).
		SetNillableRequestBody(&body).
		Save(ctx)
	if err != nil {
		s.logger.Warnw("记录审批配置策略审计失败", "error", err, "ticket_id", req.TicketID)
	}
}

// resolveApprovalWorkflow 解析工单类型对应的审批工作流。
// ② 改为优先通过 BPMN ProcessBinding(business_type="approval", subType=工单类型) 解析迁移后的
// legacy_approval_* 流程定义；未迁移的工单类型回退旧 ApprovalWorkflow 查询以兼容历史数据。
// 返回值：(用于生成审批记录的原始 ApprovalWorkflow, BPMN 流程定义 Key 或空串)。
func (s *ApprovalService) resolveApprovalWorkflow(ctx context.Context, ticketType, priority string, tenantID int) (*ent.ApprovalWorkflow, string, error) {
	bindingSvc := NewProcessBindingService(s.client)
	binding, err := bindingSvc.FindBestBinding(ctx, dto.BusinessType("approval"), ticketType, tenantID)
	if err == nil && binding != nil {
		if wid := parseLegacyApprovalWorkflowID(binding.ProcessDefinitionKey); wid > 0 {
			if wf, werr := s.client.ApprovalWorkflow.Get(ctx, wid); werr == nil {
				return wf, binding.ProcessDefinitionKey, nil
			}
		}
	}
	// 兼容回退：未迁移类型仍按旧 ApprovalWorkflow 查询。
	wf, ferr := s.findMatchingWorkflow(ctx, ticketType, priority, tenantID)
	if ferr != nil {
		return nil, "", ferr
	}
	return wf, "", nil
}

// parseLegacyApprovalWorkflowID 从迁移流程定义 Key（legacy_approval_<id>）提取原始工作流 ID。
func parseLegacyApprovalWorkflowID(key string) int {
	const prefix = "legacy_approval_"
	if !strings.HasPrefix(key, prefix) {
		return 0
	}
	id, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
	if err != nil {
		return 0
	}
	return id
}

// findMatchingWorkflow 查找匹配的审批工作流
func (s *ApprovalService) findMatchingWorkflow(ctx context.Context, ticketType, priority string, tenantID int) (*ent.ApprovalWorkflow, error) {
	// 先尝试精确匹配（类型+优先级）
	workflow, err := s.client.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.TenantIDEQ(tenantID),
			approvalworkflow.IsActiveEQ(true),
			approvalworkflow.TicketTypeEQ(ticketType),
			approvalworkflow.PriorityEQ(priority),
		).
		First(ctx)

	if err == nil && workflow != nil {
		return workflow, nil
	}

	// 尝试匹配类型（不带优先级）
	workflow, err = s.client.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.TenantIDEQ(tenantID),
			approvalworkflow.IsActiveEQ(true),
			approvalworkflow.TicketTypeEQ(ticketType),
		).
		First(ctx)

	if err == nil && workflow != nil {
		return workflow, nil
	}

	// 没有找到匹配的审批工作流
	return nil, nil
}

// workflowNode 审批节点
type workflowNode struct {
	Level         int
	Name          string
	ApproverIDs   []int
	ApprovalMode  string
	AssigneeType  string
	AssigneeValue string
	TimeoutHours  int
}

// parseWorkflowNodes 解析工作流节点（强类型版本）
func (s *ApprovalService) parseWorkflowNodes(nodesJSON interface{}) ([]workflowNode, error) {
	if nodesJSON == nil {
		return nil, nil
	}

	// 将 interface{} 转为 []map[string]interface{}
	var nodesArray []map[string]interface{}
	switch v := nodesJSON.(type) {
	case []map[string]interface{}:
		nodesArray = v
	case []interface{}:
		nodesArray = make([]map[string]interface{}, 0, len(v))
		for _, raw := range v {
			if m, ok := raw.(map[string]interface{}); ok {
				nodesArray = append(nodesArray, m)
			}
		}
	default:
		return nil, fmt.Errorf("invalid nodes format")
	}

	// 使用强类型转换器解析
	configs, err := mapsToNodes(nodesArray)
	if err != nil {
		return nil, fmt.Errorf("failed to parse workflow nodes: %w", err)
	}

	nodes := make([]workflowNode, 0, len(configs))
	for i, config := range configs {
		node := workflowNode{
			Level:         config.Level,
			Name:          config.Name,
			ApproverIDs:   config.ApproverIDs,
			ApprovalMode:  string(config.ApprovalMode),
			AssigneeType:  config.AssigneeType,
			AssigneeValue: config.AssigneeValue,
		}
		if node.Level < 1 {
			node.Level = i + 1
		}
		if node.Name == "" {
			node.Name = fmt.Sprintf("第 %d 级审批", i+1)
		}
		if node.ApprovalMode == "" {
			node.ApprovalMode = "any"
		}
		if config.TimeoutHours != nil {
			node.TimeoutHours = *config.TimeoutHours
		}

		// 如果 AssigneeType 仍为空：尝试从原始节点 map 提取审批人规格，
		// 兼容 legacy snake_case 形状（approver_type / assignee_type / role 等），
		// 与迁移脚本 resolveLegacyApprovalAssignee 的 candidateGroups 语义保持一致。
		// 动态角色（如 manager）一律按候选组（group）解析，使 ApprovalRecord 镜像的
		// 审批人与 BPMN 引擎任务的候选用户一致；同时兼容 camelCase ApproverType 直接为 manager。
		if node.AssigneeType == "" {
			if at, av := extractApproverSpec(nodesArray[i]); at != "" {
				node.AssigneeType, node.AssigneeValue = at, av
			} else {
				switch config.ApproverType {
				case "manager":
					node.AssigneeType = "group"
					node.AssigneeValue = "manager"
				case dto.ApprovalNodeTypeDeptManager,
					dto.ApprovalNodeTypeTeamLeader,
					dto.ApprovalNodeTypeProjectManager,
					dto.ApprovalNodeTypeTempTeamLeader,
					dto.ApprovalNodeTypeAmountBased:
					node.AssigneeType = string(config.ApproverType)
				}
			}
		}

		nodes = append(nodes, node)
	}

	return nodes, nil
}

// extractApproverSpec 从原始节点 map 提取审批人规格（assigneeType/assigneeValue）。
// 兼容三种 legacy 形状：camelCase(assigneeType/assigneeValue)、snake_case(assignee_type/assignee_value)、
// 以及 seeder 形状(approver_type + role/user_id/group)。动态角色（如 manager/dept_manager）按候选组解析，
// 与 BPMN 引擎 resolveLegacyApprovalAssignee 的 candidateGroups 语义对齐，保证镜像审批人与引擎候选用户一致。
func extractApproverSpec(raw map[string]interface{}) (string, string) {
	if v, ok := raw["assigneeType"].(string); ok && v != "" {
		return v, fmt.Sprint(raw["assigneeValue"])
	}
	if v, ok := raw["assignee_type"].(string); ok && v != "" {
		return v, fmt.Sprint(raw["assignee_value"])
	}
	if at, ok := raw["approver_type"].(string); ok && at != "" {
		switch at {
		case "role":
			return "role", fmt.Sprint(raw["role"])
		case "user":
			return "user", fmt.Sprint(raw["user_id"])
		case "group":
			return "group", fmt.Sprint(raw["group"])
		default:
			// 动态角色（manager 等）按候选组名解析
			return "group", at
		}
	}
	return "", ""
}

// resolveApprover 解析审批人。
//
// 上下文增强（i2 P0 修复）：
//   - 当 assigneeType 为动态角色（dept_manager/team_leader/project_manager）且未提供
//     assigneeValue 或解析失败时，回退使用 req.DepartmentID/TeamID/ProjectID；
//   - 重复的 registry 构造与 resolver 注册被推迟到调用点必要类型，避免每次重建。
func (s *ApprovalService) resolveApprover(ctx context.Context, assigneeType, assigneeValue string, tenantID int, amount float64, req *ApprovalTriggerRequest) (int, string, error) {
	switch assigneeType {
	case "role":
		// 根据角色查找用户
		user, err := s.client.User.Query().
			Where(user.RoleEQ(user.Role(assigneeValue)), user.TenantID(tenantID), user.Active(true)).
			First(ctx)
		if err != nil || user == nil {
			// 如果没找到，返回错误而不是回退到用户ID 1
			return 0, "", fmt.Errorf("未找到具有角色 '%s' 的有效用户", assigneeValue)
		}
		return user.ID, user.Name, nil
	case "user":
		// 根据用户ID查找
		userID, err := strconv.Atoi(assigneeValue)
		if err != nil {
			return 0, "", fmt.Errorf("无效的用户ID: %s", assigneeValue)
		}
		user, err := s.client.User.Query().
			Where(user.ID(userID), user.TenantID(tenantID)).
			Only(ctx)
		if err != nil || user == nil {
			return 0, "", fmt.Errorf("未找到用户ID: %d", userID)
		}
		return user.ID, user.Name, nil
	case "group":
		// 候选组解析，与 BPMN 引擎的 GroupResolver 一致，保证镜像审批人与引擎候选用户同源。
		// ApprovalRecord 单记录模型与 legacy role 解析一致：取组内首位候选人为该节点审批人。
		resolver := bpmn.NewGroupResolver(s.client)
		ids, _, err := resolver.ExpandGroupsToUsers(ctx, tenantID, assigneeValue)
		if err != nil {
			return 0, "", err
		}
		if len(ids) == 0 {
			return 0, "", fmt.Errorf("审批组 '%s' 未解析到成员", assigneeValue)
		}
		return ids[0], "", nil
	case "dept_manager", "team_leader", "project_manager", "temp_team_leader":
		// 优先使用 req 中的上下文 ID；否则尝试解析 assigneeValue；
		// 都为 0/无效时记错误，由调用点迫降。
		scopeID := 0
		if req != nil {
			switch assigneeType {
			case "dept_manager":
				scopeID = req.DepartmentID
			case "team_leader", "temp_team_leader":
				scopeID = req.TeamID
			case "project_manager":
				scopeID = req.ProjectID
			}
		}
		if scopeID == 0 {
			if parsed, perr := strconv.Atoi(assigneeValue); perr == nil {
				scopeID = parsed
			}
		}
		if scopeID == 0 {
			return 0, "", fmt.Errorf("%s 缺少有效的范围 ID（department/team/project）", assigneeType)
		}

		appCtx := &approver.ApproverContext{TenantID: tenantID}
		switch assigneeType {
		case "dept_manager":
			appCtx.DepartmentID = scopeID
		case "team_leader", "temp_team_leader":
			appCtx.TeamID = scopeID
		case "project_manager":
			appCtx.ProjectID = scopeID
		}

		registry := approver.NewResolverRegistry(s.logger)
		registry.Register(approver.NewDeptManagerResolver())
		registry.Register(approver.NewTeamLeaderResolver())
		registry.Register(approver.NewProjectMgrResolver())
		registry.Register(approver.NewTempTeamResolver())

		approvers, err := registry.Resolve(ctx, s.client, assigneeType, appCtx)
		if err != nil {
			return 0, "", err
		}
		if len(approvers) == 0 {
			return 0, "", fmt.Errorf("未解析到审批人: %s/%s", assigneeType, assigneeValue)
		}
		return approvers[0].UserID, approvers[0].UserName, nil
	case "amount_based":
		thresholds, err := parseAmountThresholds(assigneeValue)
		if err != nil {
			return 0, "", err
		}
		registry := approver.NewResolverRegistry(s.logger)
		registry.Register(approver.NewAmountResolver(thresholds))
		approvers, err := registry.Resolve(ctx, s.client, "amount_based", &approver.ApproverContext{
			TenantID: tenantID,
			Amount:   amount,
		})
		if err != nil {
			return 0, "", fmt.Errorf("amount_based approver resolution failed: %w", err)
		}
		if len(approvers) == 0 {
			return 0, "", fmt.Errorf("amount_based resolved no approvers")
		}
		return approvers[0].UserID, approvers[0].UserName, nil
	default:
		return 0, "", fmt.Errorf("不支持的审批人类型: %s", assigneeType)
	}
}

// enrichApproverContext 用工单本身与 requester 的所属部门/团队/项目丰富 req 上下文。
// 调用方已显式给出的 ID 不会被覆盖。client 为 nil 时直接返回，避免在单元测试场景下 panic。
func (s *ApprovalService) enrichApproverContext(ctx context.Context, req *ApprovalTriggerRequest) {
	if req == nil || s == nil || s.client == nil {
		return
	}

	// 1. 先查工单本身的部门（如果调用方未指定 DepartmentID）
	if req.DepartmentID == 0 && req.TicketID > 0 {
		t, err := s.client.Ticket.Query().
			Where(
				ticket.IDEQ(req.TicketID),
				ticket.TenantIDEQ(req.TenantID),
			).
			Only(ctx)
		if err == nil && t != nil {
			if req.DepartmentID == 0 {
				req.DepartmentID = t.DepartmentID
			}
		}
	}

	// 2. 用 requester 兜底（适用于工单无部门或 service_request 等场景）
	if req.RequesterID > 0 {
		u, err := s.client.User.Query().
			Where(
				user.IDEQ(req.RequesterID),
				user.TenantIDEQ(req.TenantID),
			).
			Only(ctx)
		if err == nil && u != nil {
			if req.DepartmentID == 0 {
				req.DepartmentID = u.DepartmentID
			}
		}
	}
}

// resolveTenantAdminApprover 寻找租户内第一位 active 的 super_admin/管理员，
// 用于动态审批人解析失败时的最后迫降；找不到则返回 error，由调用方记 audit。
func (s *ApprovalService) resolveTenantAdminApprover(ctx context.Context, tenantID int) (int, string, error) {
	if s == nil || s.client == nil || tenantID <= 0 {
		return 0, "", fmt.Errorf("approver service not initialized")
	}
	adminRoles := []user.Role{
		user.Role("super_admin"),
		user.Role("tenant_admin"),
		user.Role("admin"),
		user.Role("workflow_admin"),
	}
	for _, role := range adminRoles {
		admin, err := s.client.User.Query().
			Where(
				user.RoleEQ(role),
				user.TenantIDEQ(tenantID),
				user.Active(true),
			).
			First(ctx)
		if err == nil && admin != nil {
			return admin.ID, admin.Name, nil
		}
	}
	return 0, "", fmt.Errorf("no tenant admin available for fallback in tenant %d", tenantID)
}

func parseAmountThresholds(raw string) ([]approver.AmountThreshold, error) {
	if raw == "" {
		return nil, fmt.Errorf("amount_based requires assignee_value thresholds")
	}

	parts := strings.Split(raw, ",")
	thresholds := make([]approver.AmountThreshold, 0, len(parts))
	for _, part := range parts {
		rangeAndRole := strings.Split(strings.TrimSpace(part), ":")
		if len(rangeAndRole) != 2 {
			return nil, fmt.Errorf("invalid amount threshold %q", part)
		}
		bounds := strings.Split(rangeAndRole[0], "-")
		if len(bounds) != 2 {
			return nil, fmt.Errorf("invalid amount range %q", rangeAndRole[0])
		}
		minAmount, err := strconv.ParseFloat(bounds[0], 64)
		if err != nil {
			return nil, fmt.Errorf("invalid min amount %q: %w", bounds[0], err)
		}
		maxAmount, err := strconv.ParseFloat(bounds[1], 64)
		if err != nil {
			return nil, fmt.Errorf("invalid max amount %q: %w", bounds[1], err)
		}
		role := strings.TrimSpace(rangeAndRole[1])
		if role == "" {
			return nil, fmt.Errorf("amount threshold role cannot be empty")
		}
		thresholds = append(thresholds, approver.AmountThreshold{
			MinAmount: minAmount,
			MaxAmount: maxAmount,
			Role:      role,
		})
	}
	return thresholds, nil
}
