package service_request

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	domainProvisioning "itsm-backend/domain/provisioning"
	domainrole "itsm-backend/domain/role"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/provisioningtask"
	entrole "itsm-backend/ent/role"
	"itsm-backend/ent/servicecatalog"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/datascope"
	"itsm-backend/service/sla"

	"go.uber.org/zap"
)

// Constants for approval steps
const (
	ApprovalStepManager  = "manager"
	ApprovalStepIT       = "it"
	ApprovalStepSecurity = "security"

	SRStatusSubmitted        = domainServiceRequest.StatusSubmitted
	SRStatusManagerApproved  = domainServiceRequest.StatusManagerApproved
	SRStatusITApproved       = domainServiceRequest.StatusITApproved
	SRStatusSecurityApproved = domainServiceRequest.StatusSecurityApproved
	SRStatusRejected         = domainServiceRequest.StatusRejected
	SRStatusProvisioning     = domainServiceRequest.StatusProvisioning
	SRStatusDelivered        = domainServiceRequest.StatusDelivered
	SRStatusFailed           = domainServiceRequest.StatusFailed
	SRStatusCancelled        = domainServiceRequest.StatusCancelled

	ApprovalStatusPending   = "pending"
	ApprovalStatusApproved  = "approved"
	ApprovalStatusRejected  = "rejected"
	ApprovalStatusCancelled = "cancelled"

	// V1 审批时限配置（小时）
	ApprovalTimeoutManager  = 24
	ApprovalTimeoutIT       = 48
	ApprovalTimeoutSecurity = 72

	// Roles：单一源在 domain/role。
	// 保留域内别名以最小化调用点改动；新代码一律用 domainrole 常量。
	RoleAdmin      = domainrole.Admin
	RoleSuperAdmin = domainrole.SuperAdmin
	RoleManager    = domainrole.Manager
	RoleAgent      = domainrole.Agent
	RoleTechnician = domainrole.Technician
	RoleITAdmin    = domainrole.ITAdmin
	RoleSecAdmin   = domainrole.SecurityAdmin
)

// 服务请求优先级。取值口径与工单 domain（handlers/ticket 的
// ticketPriorityOrder、dto/ticket_dto.go 的 oneof 约束）保持一致，
// 不另立一套词表：审批链 ConditionPriorities 的白名单是跨聚合通用语义，
// 服务请求与变更/工单必须用同一套优先级取值，否则同一份审批链在不同聚合上
// 命中结果会不一致。
const (
	ServiceRequestPriorityLow      = "low"
	ServiceRequestPriorityMedium   = "medium"
	ServiceRequestPriorityHigh     = "high"
	ServiceRequestPriorityCritical = "critical"
	ServiceRequestPriorityUrgent   = "urgent"
)

// serviceRequestPriorities 是服务请求优先级的合法取值闭集。
var serviceRequestPriorities = map[string]bool{
	ServiceRequestPriorityLow:      true,
	ServiceRequestPriorityMedium:   true,
	ServiceRequestPriorityHigh:     true,
	ServiceRequestPriorityCritical: true,
	ServiceRequestPriorityUrgent:   true,
}

// errApprovalChainBlocked 是「激活链存在但必需层无合格审批人且策略为阻断」的域内哨兵。
// 调用方据此把它与「无激活链 / 解析异常」区分开：前者必须失败关闭（审批绕过防线）。
// 用哨兵而非裸 error 文案比较，避免文案漂移导致防线失效。
var errApprovalChainBlocked = errors.New("approval chain blocked: required level has no eligible approver")

// errApprovalChainUnavailable 是「激活链存在但解析基础设施异常」的域内哨兵。
// P0-A 缺陷 C：查询/求值异常此前与「无激活链」共用 perr!=nil 分支被降级默认三级，
// 数据库抖动即静默绕过已配置审批链；现在异常一律失败关闭，无链以 (nil, nil) 表达。
var errApprovalChainUnavailable = errors.New("approval chain unavailable: resolver infrastructure error")

// srMaxApprovalChainLevels 是服务请求审批链支持的层级上限。
// 状态机（SRStatusManagerApproved→ITApproved→SecurityApproved）、履约门禁与
// 前端均按三级建模；超过必须拒绝提交而非截断，动态多级审批为独立重构项。
//
// 值取自 domain/servicerequest.MaxApprovalChainLevels（单一事实源）：
// service_catalog 域在**绑定**目录专属审批链时也要用同一上限判定可用性，
// 绑定方向是 service_request → service_catalog 单向，共享常量必须落在
// domain/ 这一中立层（K1.3 INV-09）。
const srMaxApprovalChainLevels = domainServiceRequest.MaxApprovalChainLevels

type workflowCommandCreator interface {
	CreateWithWorkflowCommand(context.Context, *ServiceRequest, []*ServiceRequestApproval) (*ServiceRequest, error)
}

type Service struct {
	repo           Repository
	scRepo         service_catalog.Repository
	cmdbRepo       cmdb.Repository
	client         *ent.Client
	logger         *zap.SugaredLogger
	approvalBridge SRApprovalBridge
	// approvalChain 解析审批展示/投影层级；审批写入必须先成功完成 BPMN 待办,
	// 不再允许无运行中实例或无待办时回退到业务侧裁决。
	approvalChain ApprovalChainResolver
	// slaSvc 为服务请求提供 SLA 绑定与读面（2026-10-21 统一绑定落地）。
	slaSvc                SRSLAService
	workflowOutboxEnabled bool
	// notifier 供运维批量终止旧版流程实例后提示发起人重建；未注入时静默跳过。
	notifier SystemNotifier
}

// NewService 构造服务请求域服务。
//
// approvalChain 是审批链求值窄契约（组合根注入共享层引擎的具体指针，
// 隐式满足）；opts 承载其余外部依赖（BPMN 流程桥接），由组合根显式注入——
// 本域不构造共享层对象（与 problem 域 WorkflowBridge 同一口径）。
// 未注入时（单测/旧组装）本域照常流转，流程实例不随动——未接线不是阻断项。
func NewService(repo Repository, scRepo service_catalog.Repository, cmdbRepo cmdb.Repository, entClient *ent.Client, logger *zap.SugaredLogger, approvalChain ApprovalChainResolver, opts ...ServiceOption) *Service {
	svc := &Service{
		repo:          repo,
		scRepo:        scRepo,
		cmdbRepo:      cmdbRepo,
		client:        entClient,
		logger:        logger,
		approvalChain: approvalChain,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// EnableWorkflowOutbox opts the service into the atomic outbox path:
// Create will call CreateWithWorkflowCommand so the business row and the
// CommandStartBPMN outbox row share one transaction.
func (s *Service) EnableWorkflowOutbox() { s.workflowOutboxEnabled = true }

var _ ProvisioningDeliveryListener = (*Service)(nil)

// SetSLAService 注入 SLA 服务（装配缺失时服务请求降级为无 SLA 绑定，不阻断创建）。
func (s *Service) SetSLAService(slaSvc SRSLAService) { s.slaSvc = slaSvc }

// bindSLAOnCreate 仅绑定真实定义或有效继承策略。后者的定义外键为 NULL。
// 未配置、配置读取失败及非法配置生成的兜底时限不能作为绑定依据。
func (s *Service) bindSLAOnCreate(ctx context.Context, tenantID, requestID int) {
	if s.slaSvc == nil {
		return
	}
	slaResult, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "service_request", "")
	if err != nil {
		s.logger.Warnw("Failed to calculate service request SLA deadline, continuing without SLA binding",
			"tenant_id", tenantID, "request_id", requestID, "error", err)
		return
	}
	if slaResult == nil || (slaResult.SLADefinitionID == 0 && !slaResult.InheritedPolicyApplied) {
		return
	}
	store := s.slaSvc.SLAStore()
	if store == nil {
		return
	}
	if err := store.SaveDeadlines(ctx, tenantID, "service_request", requestID, slaResult.SLADefinitionID, slaResult.ResponseDeadline, slaResult.ResolutionDeadline); err != nil {
		s.logger.Warnw("Failed to save service request SLA state, continuing", "request_id", requestID, "error", err)
	}
}

// OnProvisioningStarted 交付任务开始执行：SLA 首次响应从这一刻起算。
func (s *Service) OnProvisioningStarted(ctx context.Context, tenantID, serviceRequestID, actorUserID int) {
	if err := s.markSLAFirstResponse(ctx, tenantID, serviceRequestID); err != nil {
		s.logger.Warnw("交付开始时记录 SLA 首响失败", "request_id", serviceRequestID, "tenant_id", tenantID, "error", err)
	}
}

// OnProvisioningFinished 交付任务结束：成功时记录解决并推进流程作业节点；
// 失败不推进也不写解决时间，保留待办供修复后重试。
//
// 交付事务已提交，后续副作用失败不得回滚交付结论（业务已 delivered），
// 也不得让业务永久停在 SLA / 流程不一致状态：收口失败时入队幂等的持久化
// 补偿命令，复用既有 Command Bus outbox（worker 自动重试、dead_letter、
// handlers/operations 可见运营重放），不重复造可靠性框架。
func (s *Service) OnProvisioningFinished(ctx context.Context, tenantID, serviceRequestID, actorUserID int, delivered bool, detail string) {
	if !delivered {
		return
	}
	if err := s.finalizeDeliveryFollowups(ctx, tenantID, actorUserID, serviceRequestID); err != nil {
		s.enqueueDeliveryFinalize(ctx, tenantID, actorUserID, serviceRequestID, err)
	}
}

// finalizeDeliveryFollowups 幂等执行交付后的三项收口副作用：SLA 首响、
// SLA 解决、流程作业任务推进。三步各自幂等（SLA 检查时间零值、
// CompleteBusinessWorkTasks 无待办时返回 0），可安全被 worker 重试与人工重放。
func (s *Service) finalizeDeliveryFollowups(ctx context.Context, tenantID, actorUserID, requestID int) error {
	var errs []error
	if err := s.markSLAFirstResponse(ctx, tenantID, requestID); err != nil {
		errs = append(errs, fmt.Errorf("sla first response: %w", err))
	}
	if err := s.markSLAResolved(ctx, tenantID, requestID); err != nil {
		errs = append(errs, fmt.Errorf("sla resolved: %w", err))
	}
	if err := s.advanceDeliveryWorkflow(ctx, tenantID, actorUserID, requestID); err != nil {
		errs = append(errs, fmt.Errorf("delivery workflow: %w", err))
	}
	return errors.Join(errs...)
}

// enqueueDeliveryFinalize 把交付后收口失败转成幂等持久化补偿命令。
// 幂等键按 serviceRequestID 唯一，重复回调或并发入队命中唯一约束时视为
// 已登记（补偿命令已存在），不产生重复命令。
func (s *Service) enqueueDeliveryFinalize(ctx context.Context, tenantID, actorUserID, requestID int, cause error) {
	if s.client == nil || tenantID <= 0 || requestID <= 0 {
		s.logger.Errorw("交付后收口失败且无法入队补偿命令",
			"request_id", requestID, "tenant_id", tenantID, "error", cause)
		return
	}
	key := fmt.Sprintf("sr-delivery-finalize:%d", requestID)
	_, err := commandbus.Enqueue(ctx, s.client, commandbus.EnqueueRequest{
		TenantID:       tenantID,
		CommandType:    commandbus.CommandFinalizeServiceRequestDelivery,
		AggregateType:  "service_request",
		AggregateID:    requestID,
		IdempotencyKey: key,
		Payload:        map[string]interface{}{"actorUserID": actorUserID},
	})
	if err != nil {
		// 幂等键已存在（重复回调/并发）：补偿命令已登记，属正常收敛。
		existing, qerr := s.client.OperationalCommand.Query().
			Where(
				operationalcommand.TenantIDEQ(tenantID),
				operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
				operationalcommand.IdempotencyKeyEQ(key),
			).
			Only(ctx)
		if qerr == nil && existing != nil {
			return
		}
		s.logger.Errorw("交付后收口补偿命令入队失败，需运营人工重建",
			"request_id", requestID, "tenant_id", tenantID, "idempotency_key", key,
			"error", err, "cause", cause)
		return
	}
	s.logger.Warnw("交付后收口副作用失败，已入队持久化补偿命令",
		"request_id", requestID, "tenant_id", tenantID, "idempotency_key", key, "error", cause)
}

// HandleFinalizeDeliveryFollowups 是 Command Bus 的幂等收口补偿 handler。
// 任一三步失败均返回 error 交 worker 按退避重试，耗尽后落 dead_letter 与
// last_error，由既有 handlers/operations 运营入口查询并重放。
func (s *Service) HandleFinalizeDeliveryFollowups(ctx context.Context, cmd *ent.OperationalCommand) error {
	if cmd == nil {
		return errors.New("nil service request delivery finalize command")
	}
	actorUserID := 0
	if raw, ok := cmd.Payload["actorUserID"]; ok {
		switch v := raw.(type) {
		case float64:
			actorUserID = int(v)
		case int:
			actorUserID = v
		case int64:
			actorUserID = int(v)
		}
	}
	return s.finalizeDeliveryFollowups(ctx, cmd.TenantID, actorUserID, cmd.AggregateID)
}

func (s *Service) serviceRequestSLAStore() *sla.Store {
	if s.slaSvc == nil {
		return nil
	}
	return s.slaSvc.SLAStore()
}

// markSLAFirstResponse 只补记首次响应：重复审批或重复回调不得把响应时间越改越晚。
func (s *Service) markSLAFirstResponse(ctx context.Context, tenantID, requestID int) error {
	store := s.serviceRequestSLAStore()
	if store == nil {
		return nil
	}
	state, err := store.GetState(ctx, tenantID, "service_request", requestID)
	if err != nil {
		// 未绑定 SLA 是合法状态（同 binding 缺失口径），不是收口异常。
		if ent.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("load service request SLA state: %w", err)
	}
	if !state.FirstResponseAt.IsZero() {
		return nil
	}
	if err := store.RecordFirstResponse(ctx, tenantID, "service_request", requestID, time.Now()); err != nil {
		return fmt.Errorf("record service request SLA first response: %w", err)
	}
	return nil
}

// settleTerminalSLA 收口不可逆终态（rejected / cancelled）的 SLA 权威态。
//
// 与 delivered 分支的 finalizeDeliveryFollowups 不同，驳回/取消不得推进履约作业
// 任务，只做幂等的首次响应与解决时间补记；状态由 Store 按权威截止时间判定
// met/breached，已 breached 的状态保持 breached，迟到终态不抹除违规事实。
// 业务终态已经提交，收口失败不得回滚业务结论，但必须显式记录错误，禁止静默跳过。
func (s *Service) settleTerminalSLA(ctx context.Context, tenantID, requestID, actorID int) {
	var errs []error
	if err := s.markSLAFirstResponse(ctx, tenantID, requestID); err != nil {
		errs = append(errs, fmt.Errorf("sla first response: %w", err))
	}
	if err := s.markSLAResolved(ctx, tenantID, requestID); err != nil {
		errs = append(errs, fmt.Errorf("sla resolved: %w", err))
	}
	if err := errors.Join(errs...); err != nil {
		s.logger.Errorw("服务请求终态 SLA 收口失败",
			"request_id", requestID, "tenant_id", tenantID, "actor_id", actorID, "error", err)
	}
}

// markSLAResolved 记录解决时间；已 breached 的状态由 Store 保持 breached。
func (s *Service) markSLAResolved(ctx context.Context, tenantID, requestID int) error {
	store := s.serviceRequestSLAStore()
	if store == nil {
		return nil
	}
	state, err := store.GetState(ctx, tenantID, "service_request", requestID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("load service request SLA state: %w", err)
	}
	if !state.ResolvedAt.IsZero() {
		return nil
	}
	if err := store.RecordResolution(ctx, tenantID, "service_request", requestID, time.Now()); err != nil {
		return fmt.Errorf("record service request SLA resolution: %w", err)
	}
	return nil
}

// advanceDeliveryWorkflow 在交付成功后关闭模板里的作业待办（执行服务/用户确认）。
// 错误上抛给 finalizeDeliveryFollowups 的调用方（自动交付 OnProvisioningFinished /
// 手工交付 UpdateStatus）入队补偿命令，不得把交付结果改回失败。
func (s *Service) advanceDeliveryWorkflow(ctx context.Context, tenantID, actorUserID, requestID int) error {
	if s.approvalBridge == nil {
		return nil
	}
	completed, err := s.approvalBridge.CompleteBusinessWorkTasks(
		ctx, tenantID, actorUserID, string(dto.BusinessTypeServiceRequest), requestID,
		map[string]interface{}{"satisfied": true, "deliveryResult": "delivered"}, 5,
	)
	if err != nil {
		return fmt.Errorf("complete delivery work tasks: %w", err)
	}
	if completed > 0 {
		s.logger.Infow("交付完成后已推进流程作业任务",
			"request_id", requestID, "tenant_id", tenantID, "completed", completed)
	}
	return nil
}

// Create submits a new service request
func (s *Service) Create(ctx context.Context, tenantID, requesterID int, catalogID int, reqData *ServiceRequest) (*ServiceRequest, error) {
	if _, _, err := s.repo.GetUserContext(ctx, requesterID, tenantID); err != nil {
		return nil, common.NewBadRequestError("Requester not found or inactive", err)
	}
	// 1. Validate Service Catalog
	cat, err := s.scRepo.Get(ctx, tenantID, catalogID)
	if err != nil {
		return nil, common.NewNotFoundError("Service Catalog")
	}
	if cat.CloudServiceID > 0 && cat.CITypeID == 0 {
		return nil, common.NewBadRequestError("关联云服务时必须配置CI类型", nil)
	}
	if cat.Status != "enabled" && cat.Status != "active" {
		return nil, common.NewBadRequestError("Service Catalog is not enabled", nil)
	}

	// 2. Validate Request Data
	if !reqData.ComplianceAck {
		return nil, common.NewBadRequestError("Compliance acknowledgement required", nil)
	}
	if reqData.NeedsPublicIP && len(reqData.SourceIPWhitelist) == 0 {
		return nil, common.NewBadRequestError("Source IP whitelist required for public IP", nil)
	}
	if reqData.ExpireAt == nil {
		return nil, common.NewBadRequestError("Expiration date required", nil)
	}
	if !reqData.ExpireAt.After(time.Now()) {
		return nil, common.NewBadRequestError("Expiration date must be in the future", nil)
	}
	if strings.TrimSpace(reqData.Title) == "" {
		return nil, common.NewBadRequestError("Request title is required", nil)
	}
	switch reqData.DataClassification {
	case "public", "internal", "confidential", "restricted":
	default:
		return nil, common.NewBadRequestError("Invalid data classification", nil)
	}
	// 优先级是审批求值上下文的可信输入，非法值必须失败关闭：静默修正会把
	// 「紧急件」当成「普通件」求值，带 conditionPriorities 的必需层被跳过
	// 等于绕过该层审批。缺省在此归一到 medium（HTTP 入口已做同样归一，
	// service 层独立兜底，保证任何调用方都拿不到空优先级）。
	if strings.TrimSpace(reqData.Priority) == "" {
		reqData.Priority = ServiceRequestPriorityMedium
	}
	if !serviceRequestPriorities[strings.TrimSpace(reqData.Priority)] {
		return nil, common.NewBadRequestError("Invalid priority", nil)
	}
	reqData.Priority = strings.TrimSpace(reqData.Priority)

	// 2.5 提交幂等快速路径：同一 (tenant, requester, requestId) 已落库则直接返回既有申请。
	// 构建审批链之前命中，零审批链构建、零 SLA 重绑定、零 outbox 副作用。
	// 并发竞态由 repository 的唯一约束兜底（见 Create/CreateWithWorkflowCommand）。
	if reqData.RequestKey != nil && *reqData.RequestKey != "" {
		existing, err := s.repo.GetByRequestKey(ctx, tenantID, requesterID, *reqData.RequestKey)
		if err != nil {
			return nil, common.NewInternalError("Failed to check request idempotency", err)
		}
		if existing != nil {
			return existing, nil
		}
	}

	// 3. Prepare Service Request
	newReq := &ServiceRequest{
		TenantID:           tenantID,
		CatalogID:          catalogID,
		RequesterID:        requesterID,
		RequestKey:         reqData.RequestKey,
		Status:             SRStatusSubmitted,
		CurrentLevel:       1,
		TotalLevels:        3,
		ComplianceAck:      reqData.ComplianceAck,
		NeedsPublicIP:      reqData.NeedsPublicIP,
		DataClassification: reqData.DataClassification,
		Title:              reqData.Title,
		Reason:             reqData.Reason,
		FormData:           reqData.FormData,
		CostCenter:         reqData.CostCenter,
		SourceIPWhitelist:  reqData.SourceIPWhitelist,
		ExpireAt:           reqData.ExpireAt,
		Priority:           reqData.Priority,
	}

	if cat.CITypeID > 0 {
		ciID, err := s.ensureLinkedCI(ctx, tenantID, cat, reqData)
		if err != nil {
			return nil, err
		}
		newReq.CiID = ciID
	}

	// 4. 构建审批步骤：若租户存在 service_request 激活审批链，则用审批链求值引擎解析
	//    审批人/会签阈值/fallback（全程租户隔离，堵住跨租户注入与无审批人自审）；
	//    无激活链时回退默认三级（manager/it/security）。
	//    P0-A 规则一致性（2026-12-26）：链层级 >3 拒绝提交（不截断）、链解析异常
	//    失败关闭（不降级默认链）、会签阈值超可批人数拒绝提交（不钳制）。
	//    三类不支持/不安全的配置一律在提交入口拒绝（失败关闭），动态多级审批为独立重构项。
	now := time.Now()
	totalLevels := 3
	approvals := make([]*ServiceRequestApproval, 0)
	// chainPolicyApplied 表示审批策略已由审批链求值结果决定（含 0 个待审批层级）。
	// 此时不得再落入默认三级兜底：链已明确判定无需人工审批。
	chainPolicyApplied := false

	// 服务目录声明免审批时直接进入履约门禁（security_approved），不生成审批行：
	// 默认三级只是「目录要求审批却没配审批链」的兜底，不能反过来给免审批项制造待办。
	if !cat.RequiresApproval {
		approvedAt := now
		newReq.Status = SRStatusSecurityApproved
		newReq.CurrentLevel = 0
		newReq.TotalLevels = 0
		newReq.ApprovedAt = &approvedAt
		totalLevels = 0
	} else if s.approvalChain != nil {
		// 审批策略按「目录绑定 > 租户激活链 > 系统默认」解析。
		// 目录绑定（service_catalogs.approval_chain_id）是最高优先级：两个目录
		// 可以走两条不同审批链。目录未绑定时才回退租户激活链。
		policy, perr := s.resolveApprovalPolicy(ctx, tenantID, requesterID, cat.ApprovalChainID, reqData.Priority)
		switch {
		case errors.Is(perr, errApprovalChainBlocked):
			// 链存在但必需层无合格审批人且策略为阻断：失败关闭，对齐 change 域 SubmitChange。
			// 不能吞成 warning 后降级默认三级——那会绕过配置的审批层级/指定审批人/会签阈值/fallback，
			// 构成实质性审批绕过。零写入（本分支位于 Save 之前）。
			return nil, common.NewBusinessError(common.ConflictCode,
				"审批链存在阻塞层级（必需层缺少审批人），请先配置审批人", "")
		case errors.Is(perr, errApprovalChainUnavailable):
			// P0-A 缺陷 C：解析基础设施异常必须失败关闭。此前的 perr!=nil 分支把
			// 「无激活链」与「查询/求值异常」混在一起降级默认三级，数据库抖动即
			// 静默绕过已配置审批链。现在无激活链由 Source=system_default 表达，异常一律拒绝。
			return nil, common.NewBusinessError(common.ConflictCode,
				"审批链解析失败，为避免绕过已配置的审批层级本次提交已拒绝，请稍后重试或联系管理员核查审批链配置", "")
		case perr == nil && policy != nil && policy.Plan != nil && len(policy.Plan.Levels) > 0:
			plan := policy.Plan
			// 公共契约（dto.ApprovalChainEvaluation.ActionableLevels）：只有
			// Status=pending 的层需要人工审批。satisfied 层（条件跳过 /
			// 非必需层无审批人 / 显式 fallback=auto_approve）已按策略放行，
			// 不得生成待审批行——否则会把「引擎已判定无需审批」反向变成
			// 必须由默认角色人工批准的卡点。
			levels := plan.ActionableLevels()
			// P0-A 缺陷 A：服务请求状态机/履约门禁当前仅支持三级；待审批层级
			// 超过必须拒绝提交，不得静默 levels[:3] 丢弃第 4 级起的必需审批
			// （审批绕过）。动态多级审批属独立重构项，落地前配置超限一律 409。
			if len(levels) > srMaxApprovalChainLevels {
				return nil, common.NewBusinessError(common.ConflictCode,
					fmt.Sprintf("服务请求审批链共 %d 级，当前状态机仅支持 1-%d 级；请将审批链收敛到 %d 级以内后重新提交",
						len(levels), srMaxApprovalChainLevels, srMaxApprovalChainLevels), "")
			}
			chainPolicyApplied = true
			if len(levels) == 0 {
				// 所有层级均已被策略满足（条件跳过 / auto_approve）：直接进入
				// 履约门禁，与目录免审批同一语义，不生成审批行。
				// 若落回下方默认三级兜底，会把「策略已放行」反转为「需要三级人工审批」。
				approvedAt := now
				newReq.Status = SRStatusSecurityApproved
				newReq.CurrentLevel = 0
				newReq.TotalLevels = 0
				newReq.ApprovedAt = &approvedAt
				totalLevels = 0
			} else {
				stepLabels := []string{ApprovalStepManager, ApprovalStepIT, ApprovalStepSecurity}
				for i, lv := range levels {
					// 步骤标签必须按链的**原层级**（lv.Level）分配，不能用过滤后的
					// 下标 i：
					//   - 标签决定审批资格（checkEligibility 按标签匹配角色）：按下标
					//     分配时，条件跳过的层会让后续层拿到靠前的标签（如链上 L2
					//     拿到 manager），而该层实际配置的审批人（如 agent）会被
					//     判为无资格，形成「无人可批」死锁。
					//
					// 但审批行的 Level 必须保持从 1 起连续编号（i+1）：Level 是
					// 服务请求的**推进序号**——审批执行按 CurrentLevel 匹配待批行，
					// 状态推进按 srLevelApprovedStatus(level, total) 计算。若用链
					// 原层级编号，条件跳过 L1 后待批行 Level=2 而 CurrentLevel=1，
					// 审批行永远匹配不上，流程卡死。
					labelIndex := lv.Level - 1
					if labelIndex < 0 || labelIndex >= len(stepLabels) {
						// 链层级超出服务请求三级语义：上面的层级上限校验已拒绝，
						// 这里仅作防御，避免越界 panic。
						return nil, common.NewBusinessError(common.ConflictCode,
							fmt.Sprintf("审批链层级 %d 超出服务请求支持范围 1-%d", lv.Level, len(stepLabels)), "")
					}
					label := stepLabels[labelIndex]
					timeout := []int{ApprovalTimeoutManager, ApprovalTimeoutIT, ApprovalTimeoutSecurity}[labelIndex]
					dueAt := now.Add(time.Duration(timeout) * time.Hour)
					approvals = append(approvals, &ServiceRequestApproval{
						TenantID:     tenantID,
						Level:        i + 1,
						Step:         label,
						Status:       ApprovalStatusPending,
						TimeoutHours: timeout,
						DueAt:        &dueAt,
						Node: map[string]interface{}{
							"approver_ids":     intsToIfaces(lv.ApproverIDs),
							"approver_names":   stringsToIfaces(lv.ApproverNames),
							"quorum_type":      lv.ApprovalType,
							"quorum_threshold": lv.Threshold,
							"required":         lv.Required,
							"approved_ids":     []interface{}{},
							"step_label":       label,
						},
					})
				}
				totalLevels = len(levels)
				// P0-A 缺陷 B：链路径会签阈值足额校验（失败关闭）。治理配置的会签阈值
				// 反映审批意图，钳制到可批人数等于篡改规则；只允许在保存前拒绝。
				// levels 已按 ActionableLevels 过滤，与 approvals 一一对应，
				// 不再对 satisfied 层做无意义的阈值校验。
				if ferr := ensureChainQuorumFeasible(approvals, levels, requesterID); ferr != nil {
					return nil, ferr
				}
			}
		default:
			// perr == nil && plan == nil：租户无激活链，走存量默认三级兜底。
		}
	}

	if cat.RequiresApproval && !chainPolicyApplied && len(approvals) == 0 {
		// 默认三级审批（manager/it/security）
		defaultSteps := []struct {
			level        int
			step         string
			timeoutHours int
		}{
			{1, ApprovalStepManager, ApprovalTimeoutManager},
			{2, ApprovalStepIT, ApprovalTimeoutIT},
			{3, ApprovalStepSecurity, ApprovalTimeoutSecurity},
		}
		for _, st := range defaultSteps {
			dueAt := now.Add(time.Duration(st.timeoutHours) * time.Hour)
			approvals = append(approvals, &ServiceRequestApproval{
				TenantID:     tenantID,
				Level:        st.level,
				Step:         st.step,
				Status:       ApprovalStatusPending,
				TimeoutHours: st.timeoutHours,
				DueAt:        &dueAt,
			})
		}
		totalLevels = 3
	}

	newReq.TotalLevels = totalLevels

	// 4.5 自动分配审批人：按角色解析（manager/it_admin/security_admin），
	// 若同部门找不到则回退到租户内同角色用户，最后回退 super_admin。
	// 防止审批链解析失败时出现「审批人=空」的全员可审/无人可审状态。
	requesterDept, _, _ := s.repo.GetUserContext(ctx, requesterID, tenantID)
	s.enrichApprovalsWithApprovers(ctx, tenantID, approvals, requesterDept, requesterID)

	// 4.6 提交那一刻收敛审批计划：名单剔除发起人、会签阈值钳制到实际可批人数。
	// 会启动真实 BPMN 流程时额外 fail-closed：任一级无人可批就在创建阶段拒绝，
	// 而不是等请求落库、流程启动后用户点审批按钮才发现是死路（只能删掉重提）。
	s.normalizeApprovalPlan(approvals, requesterID)
	if s.workflowOutboxEnabled {
		if err := s.ensureActionableApprovalPlan(approvals); err != nil {
			return nil, err
		}
	}

	// 5. Save（outbox 启用时在同一事务内 enqueue CommandStartBPMN，
	// 保证业务行与流程启动命令的原子性；与 incident/ticket/change 域对齐。）
	var created *ServiceRequest
	if s.workflowOutboxEnabled {
		if creator, ok := s.repo.(workflowCommandCreator); ok {
			created, err = creator.CreateWithWorkflowCommand(ctx, newReq, approvals)
			if err != nil {
				s.logger.Errorw("Failed to create service request with workflow command", "error", err)
				return nil, common.NewInternalError("Failed to create service request", err)
			}
		}
	}
	if created == nil {
		created, err = s.repo.Create(ctx, newReq, approvals)
		if err != nil {
			s.logger.Errorw("Failed to create service request", "error", err)
			return nil, common.NewInternalError("Failed to create service request", err)
		}
	}

	// SLA 绑定在请求落库后进行：查不到定义只是「无 SLA」，不阻断创建
	// （与 ticket/incident/problem 同一口径——能力缺失降级，主流程不失败）。
	s.bindSLAOnCreate(ctx, tenantID, created.ID)
	return created, nil
}

func (s *Service) ensureLinkedCI(ctx context.Context, tenantID int, cat *service_catalog.ServiceCatalog, reqData *ServiceRequest) (int, error) {
	_ = cat
	cloudResourceRefID := parseIntField(reqData.FormData, "cloud_resource_ref_id")
	if cloudResourceRefID > 0 {
		existing, err := s.cmdbRepo.GetCIByCloudResourceRefID(ctx, tenantID, cloudResourceRefID)
		if err == nil && existing != nil {
			return existing.ID, nil
		}
		if err != nil && !ent.IsNotFound(err) {
			return 0, common.NewInternalError("查询关联CI失败", err)
		}
	}
	// 新 CI 必须在审批完成后的 provisioning 阶段由履约器/连接器创建，
	// 提交申请时不能提前向 CMDB 写入 active 资产。
	return 0, nil
}

func parseIntField(formData map[string]interface{}, key string) int {
	if formData == nil {
		return 0
	}
	switch v := formData[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return 0
		}
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return 0
}

// Get retrieves a service request with approvals
func (s *Service) Get(ctx context.Context, id, tenantID int) (*ServiceRequest, []*ServiceRequestApproval, error) {
	req, approvals, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return nil, nil, err
	}
	return req, approvals, nil
}

// GetForActor 读取服务请求并执行行级可见性检查。
// 不可见时返回 NotFound 而非 Forbidden：同租户内的存在性本身也不该泄漏。
func (s *Service) GetForActor(ctx context.Context, id, tenantID, actorID int, actorRole string) (*ServiceRequest, []*ServiceRequestApproval, error) {
	return s.GetForActorWithRoles(ctx, id, tenantID, actorID, []string{actorRole})
}

// GetForActorWithRoles 与 GetForActor 同口径，但接受 handler 层物化的全部生效
// 角色（主角色 + m2m 附加角色）。多角色授权下若只看主角色，会出现「待受理队列
// 用权限码看得见、点进详情 404」的断链（AGENTS.md §8：权限判定留在 handler 层）。
func (s *Service) GetForActorWithRoles(ctx context.Context, id, tenantID, actorID int, actorRoles []string) (*ServiceRequest, []*ServiceRequestApproval, error) {
	return s.getForActor(ctx, id, tenantID, actorID, actorRoles, false)
}

// GetForActorWithQueueAccess 在 GetForActorWithRoles 之上，仅为持有受理权限码的
// 操作者补上「未受理单」可见性（req.ProcessorID == nil），与待受理队列的
// DataScopeOwnedOrAssignedOrUnclaimed 严格同口径。
// 绝不扩大到已归属他人的单据，也不把 DataScopeAll 赋予普通服务台。
func (s *Service) GetForActorWithQueueAccess(ctx context.Context, id, tenantID, actorID int, actorRoles []string) (*ServiceRequest, []*ServiceRequestApproval, error) {
	return s.getForActor(ctx, id, tenantID, actorID, actorRoles, true)
}

func (s *Service) getForActor(ctx context.Context, id, tenantID, actorID int, actorRoles []string, allowUnclaimed bool) (*ServiceRequest, []*ServiceRequestApproval, error) {
	req, approvals, err := s.Get(ctx, id, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if !canReadServiceRequest(req, approvals, actorID, actorRoles...) &&
		!(allowUnclaimed && req.ProcessorID == nil && anyServiceRequestOperator(actorRoles)) {
		return nil, nil, common.NewNotFoundError("Service Request")
	}
	return req, approvals, nil
}

// AssertReadable 只做行级可见性判定，不返回业务数据。
// 供挂在服务申请详情下的聚合子读面（如交付任务列表）复用与详情完全相同的
// 判据——详情用 GetForActor 收窄，子读面若只校验 tenant_id 就会出现「详情
// 看不到、子读面却读得到」的越权。不可见/不存在统一返回 NotFound，不在响应
// 层区分，避免泄漏同租户内他人资源的存在性。
func (s *Service) AssertReadable(ctx context.Context, id, tenantID, actorID int, actorRole string) error {
	_, _, err := s.GetForActor(ctx, id, tenantID, actorID, actorRole)
	return err
}

// AssertReadableWithRoles 供传递全部生效角色的读面复用。
func (s *Service) AssertReadableWithRoles(ctx context.Context, id, tenantID, actorID int, actorRoles []string) error {
	_, _, err := s.GetForActorWithRoles(ctx, id, tenantID, actorID, actorRoles)
	return err
}

// canReadServiceRequest 判定行级可见性：管理/全视野角色、发起人、经办人、
// 以及审批链上出现过的审批人可见。actorRoles 为handler层物化的全部生效角色。
func canReadServiceRequest(req *ServiceRequest, approvals []*ServiceRequestApproval, actorID int, actorRoles ...string) bool {
	for _, role := range actorRoles {
		if datascope.IsDataScopeAllRole(role) {
			return true
		}
	}
	if actorID <= 0 {
		return false
	}
	if actorID == req.RequesterID {
		return true
	}
	if req.ProcessorID != nil && *req.ProcessorID == actorID {
		return true
	}
	for _, app := range approvals {
		if app.ApproverID != nil && *app.ApproverID == actorID {
			return true
		}
		if nodeApproverContains(app.Node, actorID) {
			return true
		}
	}
	return false
}

func nodeApproverContains(node map[string]interface{}, userID int) bool {
	return nodeUserListContains(node, "approver_ids", userID)
}

// canOperateServiceRequest 判定行级「可操作资格」：actor 能否推进这条申请的
// 履约状态（受理 provisioning / 交付 delivered）。
//
// 与 canReadServiceRequest 的分工（V16 修复）：
//   - canReadServiceRequest = 「这条申请是否属于我」→ 读面可见性；
//   - canOperateServiceRequest = 「我是否有权处理这条申请」→ 写面行级资格。
//
// 二者口径不同是业务事实，不是实现疏漏：服务台运维的职责就是处理**所有**
// 待履约申请，他既不是申请人也不是审批人。若写面复用读面口径，服务台将
// 没有任何合法受理路径（2026-12-28 实测：#467 引入后合法受理被 404 掉）。
//
// 三条边界（与 docs/api-reference.md 已确认语义一致）：
//  1. 管理角色（admin / super_admin）：全租户可操作，包括接管/改派/交付
//     已被他人受理的申请，与读面 DataScopeAll 同口径；
//  2. 运维角色（agent / technician）：可受理**未归属他人**的申请。
//     「受理」本身就是建立归属的动作——repository 在进入 provisioning 时写入
//     processor_id，因此受理前 processor_id 必然为空或已是本人；
//     已被他人受理的申请不允许抢单，否则两个坐席互相覆盖经办人、履约责任无主；
//  3. 其余角色（end_user / manager / 审批人等）：一律不可推进履约状态。
//
// 刻意不用 datascope.IsDataScopeAllRole 判第一档：那是**数据视野**口径
// （含 manager / sysadmin / audit_admin，可见全租户），不是**操作能力**口径。
// 两者混用会让 manager 拿到推进履约状态的权限——「看得见」不等于「能推进」。
// 角色资格一律以 isServiceRequestOperator（admin / super_admin / agent /
// technician）为单一事实源，与本域既有判定保持一致；handler 层传入全部生效
// 角色（主角色 + m2m 附加角色），与待受理队列的权限码判定同口径。
// 刻意仍不复用 datascope.IsDataScopeAllRole：manager 等只读全视野角色不得
// 因此获得履约写权限。
//
// 跨租户不在此判：租户谓词在仓储层强制，越租户请求取数阶段即 404。
func canOperateServiceRequest(req *ServiceRequest, actorID int, actorRoles ...string) bool {
	if actorID <= 0 {
		return false
	}
	if !anyServiceRequestOperator(actorRoles) {
		return false
	}
	// 管理角色拥有全租户履约管理权，可接管/改派已归属他人的申请；
	// 该例外只授予 admin / super_admin，普通服务台与技术人员的抢单守卫仍在下方生效。
	if anyServiceRequestAdmin(actorRoles) {
		return true
	}
	// 已归属他人：不得抢单。归属人为自己或尚未归属均可受理。
	if req.ProcessorID != nil && *req.ProcessorID != actorID {
		return false
	}
	return true
}

func anyServiceRequestAdmin(roles []string) bool {
	for _, r := range roles {
		if isServiceRequestAdmin(r) {
			return true
		}
	}
	return false
}

func anyServiceRequestOperator(roles []string) bool {
	for _, r := range roles {
		if isServiceRequestOperator(r) {
			return true
		}
	}
	return false
}

// CanActorApproveCurrentLevel 判定 actor 是否具备当前审批节点的审批资格。
//
// 判定口径与 ApplyApproval 的可执行口径保持一致：
//   - 请求必须仍在审批阶段（否则没有"当前节点"可批）；
//   - 当前级必须有一条 pending 审批行（否则本级已结束或尚未开始）；
//   - actor 必须落在该行的 approver_ids 集合内。
//
// 为什么需要它：前端此前只按请求状态渲染「通过/拒绝」按钮，导致任何能打开详情页
// 的人都会看到审批入口，点下去必然失败（发起人自审、非本级审批人越权）。
// 前端无法自行推断——审批人集合存在审批行的 node 里，此前根本不在响应中下发。
//
// 与 checkEligibility 的关系：checkEligibility 是执行期的第二道闸（角色/部门兜底），
// 本函数是第一道闸（是不是这个节点的审批人）。二者都通过才允许点。
func CanActorApproveCurrentLevel(req *ServiceRequest, approvals []*ServiceRequestApproval, actorID int) bool {
	if req == nil || actorID <= 0 {
		return false
	}
	if req.CurrentLevel <= 0 || req.Status != srApprovalStageStatus(req.CurrentLevel) {
		return false
	}
	for _, app := range approvals {
		if app == nil || app.Level != req.CurrentLevel || app.Status != ApprovalStatusPending {
			continue
		}
		return nodeApproverContains(app.Node, actorID)
	}
	return false
}

func nodeUserListContains(node map[string]interface{}, key string, userID int) bool {
	if node == nil {
		return false
	}
	ids, ok := node[key].([]interface{})
	if !ok {
		return false
	}
	for _, raw := range ids {
		switch value := raw.(type) {
		case float64:
			if int(value) == userID {
				return true
			}
		case int:
			if value == userID {
				return true
			}
		case int64:
			if int(value) == userID {
				return true
			}
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && parsed == userID {
				return true
			}
		}
	}
	return false
}

// ApplyApproval processes an approval action
func (s *Service) ApplyApproval(ctx context.Context, id, tenantID, actorID int, action, comment string, userRole, userDept string) (*ServiceRequest, []*ServiceRequestApproval, error) {
	// 1. Validate Inputs before any tenant-scoped reads.
	if tenantID <= 0 || actorID <= 0 {
		return nil, nil, common.NewUnauthorizedError("缺少审批身份或租户上下文")
	}
	if id <= 0 {
		return nil, nil, common.NewBadRequestError("Invalid ID", nil)
	}
	if action != "approve" && action != "reject" {
		return nil, nil, common.NewBadRequestError("Invalid action: "+action, nil)
	}
	if action == "reject" && strings.TrimSpace(comment) == "" {
		return nil, nil, common.NewBadRequestError("Comment required for rejection", nil)
	}

	// 2. Get Request
	req, approvals, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return nil, nil, err
	}
	actorDept, actorName, err := s.repo.GetUserContext(ctx, actorID, tenantID)
	if err != nil {
		return nil, nil, common.NewForbiddenError("Approver not found or inactive")
	}
	if actorID == req.RequesterID && !isServiceRequestAdmin(userRole) {
		return nil, nil, common.NewForbiddenError("Requesters cannot approve their own service requests")
	}
	// 审批只存在于审批阶段：终态或已进入履约的请求即使残留 pending 审批行也不得再投票。
	if req.CurrentLevel <= 0 || req.Status != srApprovalStageStatus(req.CurrentLevel) {
		return nil, nil, common.NewStateConflictError(
			fmt.Sprintf("当前请求不在审批阶段（状态 %s），无法继续审批", req.Status), req.Status)
	}

	// 3. Find Pending Approval for Current Level
	var currentApproval *ServiceRequestApproval
	for _, app := range approvals {
		if app.Level == req.CurrentLevel && app.Status == ApprovalStatusPending {
			currentApproval = app
			break
		}
	}
	if currentApproval == nil {
		return nil, nil, common.NewStateConflictError(
			fmt.Sprintf("当前审批层级（%d）没有可处理的审批记录", req.CurrentLevel), "")
	}

	// 审批人集合只含发起人时，BPMN 会按「审批任务不得落到发起人」的规则把待办
	// 留空指派；业务层若继续走完成路径，只会拿到引擎的原始错误并被包成 500
	// 「操作失败」——用户不知道是自己不能批还是流程坏了。这里提前给出可行动
	// 结论：既不放宽自审批禁令，也不让单管理员租户在审批按钮上撞 500。
	//
	// 只拦「非空且全是发起人」这一种确定形态：approver_ids 缺失是历史数据，
	// 可能仍有静态指派的待办可完成，不属于这里能判定的场景。
	if onlyRequester := approvalOnlyHasRequester(currentApproval.Node, req.RequesterID); onlyRequester {
		return nil, nil, common.NewBusinessError(common.ConflictCode,
			"该审批节点的审批人集合只包含发起人本人，流程禁止自审批：请为服务目录配置其他审批人，或改由他人提交申请", "")
	}

	// normalize 之后名单为空会打显式标记（= 引擎不会指派任何待办）。
	// 创建阶段已 fail-closed，这里兜住修复前落库的历史请求：点审批时给可行动
	// 结论，而不是把引擎的「无待办」原始错误包成 500「操作失败」。
	if s.workflowOutboxEnabled {
		if unstaffed, _ := currentApproval.Node["approval_unstaffed"].(bool); unstaffed {
			role := approvalStepRole(currentApproval.Step)
			return nil, nil, common.NewBusinessError(common.ConflictCode,
				fmt.Sprintf("第 %d 级审批（%s）没有可审批的人：请为租户内除申请人外的用户分配 role=%s 角色，再由该用户完成审批；也可删除本请求重新提交",
					currentApproval.Level, currentApproval.Step, role), "")
		}
	}

	// 4. Check Permissions
	requesterDept, _, err := s.repo.GetUserContext(ctx, req.RequesterID, tenantID)
	if err != nil {
		return nil, nil, common.NewStateConflictError(
			fmt.Sprintf("请求人（#%d）已不可用，无法继续审批", req.RequesterID), "requester unavailable")
	}
	if actorDept == "" {
		actorDept = userDept
	}
	if err := s.checkEligibility(actorID, userRole, actorDept, requesterDept, currentApproval); err != nil {
		return nil, nil, err
	}

	// BPMN 待办是审批写入的前置条件，缺少 bridge/实例/待办均不得回退直批。
	// BPMN 任务完成与业务写入必须在同一事务内，防止"流程已批、业务未批"的不一致。
	if s.approvalBridge == nil || s.client == nil {
		return nil, nil, common.NewBusinessError(common.ConflictCode, "没有可处理的 BPMN 审批任务，请先确认流程绑定与待办状态", "")
	}
	// 待办不存在时不得收集投票：会签要等凑齐 quorum 才完成待办，但前提是流程确实
	// 停在该审批节点上，否则业务侧会记下流程从未裁决的票。
	bound, err := s.approvalBridge.CheckActionableApprovalTask(ctx, tenantID, string(dto.BusinessTypeServiceRequest), id)
	if err != nil {
		return nil, nil, err
	}
	if !bound {
		return nil, nil, common.NewBusinessError(common.ConflictCode, "没有可处理的 BPMN 审批任务，请先确认流程绑定与待办状态", "")
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("开启审批事务失败: %w", err)
	}
	defer tx.Rollback()

	// 5. Process
	now := time.Now()
	status := ApprovalStatusApproved
	nextReqStatus := req.Status
	nextLevel := req.CurrentLevel

	if action == "reject" {
		status = ApprovalStatusRejected
		nextReqStatus = SRStatusRejected
	} else {
		// 审批链驱动的层级：按 node 中解析出的审批人 + 会签阈值(quorum)判定本级是否通过。
		// 串行(阈值1)行为与遗留一致；会签(阈值=审批人数)需全员批准才推进。
		if nodeIDs, ok := currentApproval.Node["approver_ids"].([]interface{}); ok && len(nodeIDs) > 0 {
			// 阈值取不到时兜底取「该层级候选审批人数」而非 1，
			// 避免会签（需全员批准）退化为任意一人即可通过导致 threshold 退化。
			threshold := len(nodeIDs)
			if t, ok2 := currentApproval.Node["quorum_threshold"].(float64); ok2 && int(t) > 0 {
				threshold = int(t)
			}

			// Node 是整块读改写的 JSON，并发投票靠 version CAS 串行化：
			// 写冲突即重读最新 approved_ids 重新合并，两票不再互相覆盖导致 quorum 永不达标。
			quorumMet := false
			for attempt := 0; attempt < 3; attempt++ {
				if fresh, ferr := s.repo.GetApprovalWithClient(ctx, tx.Client(), id, currentApproval.Level, tenantID); ferr == nil && fresh != nil && fresh.Node != nil {
					currentApproval = fresh
				}

				// 记录本次审批人（去重）
				approved := []interface{}{}
				if existing, ok3 := currentApproval.Node["approved_ids"].([]interface{}); ok3 {
					approved = append(approved, existing...)
				}
				already := false
				for _, a := range approved {
					if aid, ok4 := a.(float64); ok4 && int(aid) == actorID {
						already = true
						break
					}
				}
				if !already {
					approved = append(approved, float64(actorID))
				}
				currentApproval.Node["approved_ids"] = approved

				if len(approved) >= threshold {
					quorumMet = true
					break
				}

				// quorum 未满足：本级仍 pending，仅记录审批进度，不推进请求/状态机
				currentApproval.Action = action
				currentApproval.Comment = comment
				currentApproval.ApproverID = &actorID
				currentApproval.ApproverName = actorName
				currentApproval.ProcessedAt = &now
				if err := s.repo.UpdateApprovalWithClient(ctx, tx.Client(), currentApproval); err != nil {
					if errors.Is(err, ErrApprovalWriteConflict) {
						continue
					}
					return nil, nil, common.NewDatabaseError("Failed to update approval", err)
				}
				if err := tx.Commit(); err != nil {
					return nil, nil, fmt.Errorf("提交审批事务失败: %w", err)
				}
				// 会签未凑齐时已记下一票，同样属于首次人工响应。
				s.markSLAFirstResponse(ctx, tenantID, id)
				return s.Get(ctx, id, tenantID)
			}
			if !quorumMet {
				return nil, nil, common.NewBusinessError(common.ConflictCode, "审批并发冲突，请刷新后重试", "")
			}
			// 本级 quorum 满足
			nextReqStatus = srLevelApprovedStatus(req.CurrentLevel, req.TotalLevels)
			if req.CurrentLevel < req.TotalLevels {
				nextLevel = req.CurrentLevel + 1
			}
		} else {
			// 遗留三级：按步骤映射状态
			switch currentApproval.Step {
			case ApprovalStepManager:
				nextReqStatus = SRStatusManagerApproved
			case ApprovalStepIT:
				nextReqStatus = SRStatusITApproved
			case ApprovalStepSecurity:
				nextReqStatus = SRStatusSecurityApproved
			}
			if req.CurrentLevel < req.TotalLevels {
				nextLevel = req.CurrentLevel + 1
			}
		}
	}

	// 6. Update Entities
	// 会签只有凑齐 quorum 的那一票才能完成 BPMN 任务：过早完成会让流程推进到下一级，
	// 而本级业务审批仍是 pending，后续投票会落到错误的节点上。
	completed, bridgeErr := s.approvalBridge.CompleteBusinessApprovalTaskWithClient(
		ctx, tx.Client(), tenantID, actorID, string(dto.BusinessTypeServiceRequest), id, action, comment,
	)
	if bridgeErr != nil {
		// AppError 必须原样透传：桥接层的权限/冲突结论（如「你不是该节点的审批人」）
		// 是唯一能指导用户下一步的信息。用 fmt.Errorf 包装会让 handler 落到兜底
		// 分支返回 500「操作失败」，把可行动文案整个吞掉。
		var appErr *common.AppError
		if errors.As(bridgeErr, &appErr) {
			return nil, nil, appErr
		}
		return nil, nil, fmt.Errorf("同步流程审批任务失败: %w", bridgeErr)
	}
	if !completed {
		return nil, nil, common.NewBusinessError(common.ConflictCode, "没有可处理的 BPMN 审批任务，请先确认流程绑定与待办状态", "")
	}

	currentApproval.Status = status
	currentApproval.Action = action
	currentApproval.Comment = comment
	currentApproval.ApproverID = &actorID
	currentApproval.ApproverName = actorName
	currentApproval.ProcessedAt = &now

	req.Status = nextReqStatus
	if action == "approve" {
		req.CurrentLevel = nextLevel
	}

	if err := s.repo.UpdateRequestAndApprovalWithClient(ctx, tx.Client(), req, currentApproval); err != nil {
		// 审批/请求行被并发终审或推进：涉及已完成的 BPMN 桥接动作，不可自动重放，明确报冲突。
		if errors.Is(err, ErrApprovalWriteConflict) || errors.Is(err, ErrRequestWriteConflict) {
			return nil, nil, common.NewBusinessError(common.ConflictCode, "审批已被并发处理，请刷新后重试", "")
		}
		return nil, nil, common.NewDatabaseError("Failed to update request", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("提交审批事务失败: %w", err)
	}

	// 审批动作本身就是对该请求的首次人工响应；驳回是不可逆终态，须同步收口
	// SLA 权威态，避免业务单据与流程已结束而 sla_states 仍 active / resolved_at 为空。
	if action == "reject" {
		s.settleTerminalSLA(ctx, tenantID, id, actorID)
	} else {
		s.markSLAFirstResponse(ctx, tenantID, id)
	}

	return s.Get(ctx, id, tenantID)
}

// approvalOnlyHasRequester 读出 node.approver_ids，判断这一级是否「只有发起人
// 一个审批人」。这种形态下 BPMN 永远不指派待办（自审批禁令），业务层必须提前
// 给出可行动结论，而不是把引擎错误包成 500。
// 返回 false 的情形包括：名单为空（历史数据，可能有静态指派待办）与名单里
// 还有别人（正常多人审批）。
func approvalOnlyHasRequester(node map[string]interface{}, requesterID int) bool {
	if node == nil {
		return false
	}
	raw, ok := node["approver_ids"].([]interface{})
	if !ok || len(raw) == 0 {
		return false
	}
	for _, item := range raw {
		switch typed := item.(type) {
		case float64:
			if int(typed) != requesterID {
				return false
			}
		case int:
			if typed != requesterID {
				return false
			}
		case int64:
			if int(typed) != requesterID {
				return false
			}
		default:
			// 形态不认识的条目不算「只含发起人」——宁可放过也不误拦。
			return false
		}
	}
	return true
}

func (s *Service) checkEligibility(actorID int, actorRole, actorDept, requesterDept string, approval *ServiceRequestApproval) error {
	actorRole = strings.ToLower(actorRole)
	if actorRole == RoleAdmin || actorRole == RoleSuperAdmin {
		return nil
	}

	// 审批链驱动的层级：仅链上解析出的租户内审批人可审（堵住跨租户注入 / 无审批人自审）。
	// 名单可能是内存态 int（创建时 intsToIfaces 写入）或 JSONB 往返后的 float64，
	// 统一走 nodeApproverIDs 解析——只认其中一种形态会误判合法审批人为 403。
	if approval != nil {
		if ids := nodeApproverIDs(approval.Node); len(ids) > 0 {
			for _, aid := range ids {
				if aid == actorID {
					return nil
				}
			}
			return common.NewForbiddenError("无权限执行该审批链层级的审批")
		}
	}

	step := ""
	if approval != nil {
		step = approval.Step
	}
	// 词表与 DB 真实角色对齐（domain/role 单一源：users.role 实际值
	// manager/it_admin/security_admin）。approver_ids 包含分支已覆盖正常路径，
	// 此处是审批链未持久化 approver_ids 时的兜底。
	switch step {
	case ApprovalStepManager:
		if actorRole == RoleManager && actorDept != "" && strings.EqualFold(actorDept, requesterDept) {
			return nil
		}
	case ApprovalStepIT:
		// IT 层由 it_admin 主签，agent/technician 作为一线/二线处理人可代签
		if actorRole == RoleITAdmin || actorRole == RoleAgent || actorRole == RoleTechnician {
			return nil
		}
	case ApprovalStepSecurity:
		if actorRole == RoleSecAdmin {
			return nil
		}
	}
	return common.NewForbiddenError("Permission denied for this approval step")
}

// srLevelApprovedStatus 返回第 level 级审批通过后的请求状态。
// 委托 domain/servicerequest.LevelApprovedStatus 单一事实源，避免与 BPMN
// 服务任务处理器各写一份映射导致状态漂移。
func srLevelApprovedStatus(level, total int) string {
	return domainServiceRequest.LevelApprovedStatus(level, total)
}

// srApprovalStageStatus 返回「第 level 级待审时」请求应处的状态。
// 与 srLevelApprovedStatus 互为逆映射，用于拒绝终态/履约态残留审批行的投票。
func srApprovalStageStatus(level int) string {
	switch level {
	case 1:
		return SRStatusSubmitted
	case 2:
		return SRStatusManagerApproved
	default:
		return SRStatusITApproved
	}
}

// resolveApproversForStep 根据审批步骤角色解析租户内的候选审批人。
// 步骤到角色的映射：manager→manager, it→it_admin, security→security_admin。
// 若指定部门则优先返回同部门用户，其次回退到租户内同角色用户。
// 找不到候选人不返回错误（会记录 warn），由 admin/super_admin 兜底。
//
// requesterID 会被排除在候选之外：流程引擎对审批任务有自审批禁令，会把发起人
// 从候选池里剔除（reason=requester_filtered_from_pool）。业务层若把发起人写进
// 名单，就会出现「名单非空、可批人数为 0」的分裂状态，待办留空指派。这里在
// 源头就与引擎同口径，让 approver_ids 恒等于「真正能批的人」。
func (s *Service) resolveApproversForStep(ctx context.Context, tenantID int, step string, requesterDept string, requesterID int) []int {
	roleByStep := map[string]string{
		ApprovalStepManager:  RoleManager,
		ApprovalStepIT:       RoleITAdmin,
		ApprovalStepSecurity: RoleSecAdmin,
	}
	role, ok := roleByStep[step]
	if !ok {
		return nil
	}
	// 三级回退：① 同部门同角色 → ② 租户内同角色（不限部门）→ ③ super_admin 兜底。
	// 注意第②级必须存在：种子/真实数据中 manager/security 往往不在 requester 同部门，
	// 缺了它审批链会退化为「审批人=requester 自己（admin）」的独审状态。
	users, err := s.repo.FindActiveUsersByRole(ctx, tenantID, role, requesterDept)
	if err != nil || len(users) == 0 {
		if requesterDept != "" {
			users, err = s.repo.FindActiveUsersByRole(ctx, tenantID, role, "")
		}
	}
	if err != nil || len(users) == 0 {
		s.logger.Warnw("未找到匹配审批人，使用 super_admin 兜底",
			"step", step, "role", role, "department", requesterDept, "err", err)
		// Fallback: 任何 super_admin
		admins, adminErr := s.repo.FindActiveUsersByRole(ctx, tenantID, RoleSuperAdmin, "")
		if adminErr == nil {
			users = admins
		}
	}
	return excludeRequesterFromApprovers(users, requesterID)
}

// excludeRequesterFromApprovers 剔除名单里的发起人。
// 剔除后为空是有意义的结果（= 这一级无人可批），不在这里兜底放宽。
func excludeRequesterFromApprovers(ids []int, requesterID int) []int {
	if requesterID <= 0 {
		return ids
	}
	kept := make([]int, 0, len(ids))
	for _, id := range ids {
		if id != requesterID {
			kept = append(kept, id)
		}
	}
	return kept
}

// nodeApproverIDs 从审批 node 读出 approver_ids，兼容内存态 int 与 JSON 往返后的
// float64 两种形态。读不出来返回 nil。
func nodeApproverIDs(node map[string]interface{}) []int {
	if node == nil {
		return nil
	}
	raw, ok := node["approver_ids"].([]interface{})
	if !ok {
		return nil
	}
	ids := make([]int, 0, len(raw))
	for _, item := range raw {
		switch typed := item.(type) {
		case float64:
			if typed > 0 {
				ids = append(ids, int(typed))
			}
		case int:
			if typed > 0 {
				ids = append(ids, typed)
			}
		case int64:
			if typed > 0 {
				ids = append(ids, int(typed))
			}
		}
	}
	return ids
}

// nodeInt 从审批 node 读整数，兼容 int 与 float64。
func nodeInt(node map[string]interface{}, key string) (int, bool) {
	if node == nil {
		return 0, false
	}
	switch typed := node[key].(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	}
	return 0, false
}

// approvalStepRole 返回审批步骤要求的角色码，用于生成可行动的错误文案。
func approvalStepRole(step string) string {
	switch step {
	case ApprovalStepManager:
		return RoleManager
	case ApprovalStepIT:
		return RoleITAdmin
	case ApprovalStepSecurity:
		return RoleSecAdmin
	}
	return RoleSuperAdmin
}

// normalizeApprovalPlan 在创建阶段把审批计划收敛成与流程引擎同口径的形态：
// 剔除发起人、钳制会签阈值，并给「无人可批」的级别打上显式标记。
//
// 不做这一步的后果在真实租户里很硬：单管理员租户提交后，三级审批的名单里只有
// 发起人自己，引擎按自审批禁令把待办留空指派，请求从此卡在审批环节无法推进
// ——用户只能删掉重提。名单要先收敛，后续的 fail-closed 判定才不会误判。
func (s *Service) normalizeApprovalPlan(approvals []*ServiceRequestApproval, requesterID int) {
	for _, app := range approvals {
		if app.Status != ApprovalStatusPending {
			continue
		}
		if app.Node == nil {
			app.Node = make(map[string]interface{})
		}

		// 审批链路径也会把发起人算进候选（链按角色求值，不看谁提交），
		// 这里统一剔除，两条路径共用同一个口径。
		candidates := excludeRequesterFromApprovers(nodeApproverIDs(app.Node), requesterID)
		app.Node["approver_ids"] = intsToIfaces(candidates)

		// 阈值钳制：会签阈值不能超过实际能批的人数。「三人会签」配在只有一个
		// 可批人的租户上，这一级同样永远凑不齐票。宁可降级为「一人通过即可」，
		// 也不能让请求卡死。
		threshold, ok := nodeInt(app.Node, "quorum_threshold")
		if !ok || threshold < 1 {
			threshold = 1
		}
		if len(candidates) == 0 {
			// 无人可批时阈值没有执行意义，归一到 1，避免历史数据里残留
			// 「三人会签」把后续人工补审批人后的重试再次卡死。
			threshold = 1
		} else if threshold > len(candidates) {
			threshold = len(candidates)
		}
		app.Node["quorum_threshold"] = threshold

		// 显式标记，而不是靠「名单为空」推断：历史数据里空名单可能仍有静态
		// 指派的待办可完成，只有 normalize 之后仍为空才是真的无人可批。
		delete(app.Node, "approval_unstaffed")
		if len(candidates) == 0 {
			app.Node["approval_unstaffed"] = true
		}
	}
}

// ensureActionableApprovalPlan 在请求会进入真实 BPMN 流程时做 fail-closed：
// 任一级无人可批就在创建阶段拒绝，并给出可行动文案。
//
// 只挂在 outbox 起流路径上：死路的根因是引擎对审批任务的空指派，而没有
// CommandStartBPMN 的部署/测试形态走的是同步业务审批，不存在这个失败面。
// 把校验放在创建时，用户当场就知道缺什么人，而不是提交后走到审批按钮才发现
// 请求已经注定卡死、只能删掉重提。
//
// 缺口要**一次报齐**：默认三级审批（manager/it_admin/security_admin）在全新租户
// 里往往同时无人可批。逐级只报第一级会让用户改完一个角色再提交、又撞下一级，
// 连续三次 400 才补齐（prod 实测 O5）。这里收集全部无人可批的级别一起报，
// 让用户一次把角色配齐。
func (s *Service) ensureActionableApprovalPlan(approvals []*ServiceRequestApproval) error {
	missing := make([]string, 0, len(approvals))
	for _, app := range approvals {
		if app.Status != ApprovalStatusPending {
			continue
		}
		unstaffed, _ := app.Node["approval_unstaffed"].(bool)
		if !unstaffed {
			continue
		}
		role := approvalStepRole(app.Step)
		missing = append(missing, fmt.Sprintf("第 %d 级（%s，需 role=%s）", app.Level, app.Step, role))
	}
	if len(missing) == 0 {
		return nil
	}
	return common.NewBadRequestError(
		fmt.Sprintf("以下审批级别没有可审批的人：%s。租户内除申请人外没有这些角色的在职用户，请为每个角色至少分配一名其他用户，或改由他人提交本申请",
			strings.Join(missing, "、")), nil)
}

// enrichApprovalsWithApprovers 补充审批步骤的 approver_ids，确保 checkEligibility
// 能正确路由到具体审批人。
func (s *Service) enrichApprovalsWithApprovers(ctx context.Context, tenantID int, approvals []*ServiceRequestApproval, requesterDept string, requesterID int) {
	for _, app := range approvals {
		if app.Status != ApprovalStatusPending {
			continue
		}
		// 已有 approver_ids 的不覆盖
		if existing, ok := app.Node["approver_ids"].([]interface{}); ok && len(existing) > 0 {
			continue
		}
		if app.Node == nil {
			app.Node = make(map[string]interface{})
		}
		ids := s.resolveApproversForStep(ctx, tenantID, app.Step, requesterDept, requesterID)
		app.Node["approver_ids"] = intsToIfaces(ids)
		app.Node["step_label"] = app.Step
		// 默认三级审批每级是「任一审批人批准即通过」，必须显式落阈值。
		// 不写的话审批执行侧会按「候选审批人数」兜底成本级全员会签：
		// 发起人也在候选名单里时（单管理员租户常见），流程层禁止发起人审批
		// 待办，这一级就永远凑不齐票，请求卡在「已批 1/2 人」。
		if _, ok := app.Node["quorum_threshold"]; !ok {
			app.Node["quorum_threshold"] = 1
		}
	}
}

// ensureChainQuorumFeasible 对审批链路径的会签阈值做足额校验（失败关闭）。
// 链配置的会签阈值反映治理意图；normalizeApprovalPlan 的「钳制到可批人数」
// 只应服务默认三级兜底路径，对链路径等于静默篡改审批规则（P0-A 缺陷 B）。
// 发起人不能自审，剔除发起人后的候选人数才是真实票仓。
// levels 与 approvals 均只包含 ActionableLevels（pending）层；这里仍按公共
// 契约过滤，防止调用方误传完整 Levels 后把 satisfied 层当作必须足额的会签层。
func ensureChainQuorumFeasible(approvals []*ServiceRequestApproval, levels []dto.ApprovalLevelEval, requesterID int) error {
	for i, app := range approvals {
		if i >= len(levels) || !levels[i].Actionable() {
			continue
		}
		if app.Status != ApprovalStatusPending || app.Node == nil {
			continue
		}
		if _, isChainDerived := app.Node["quorum_type"]; !isChainDerived {
			continue
		}
		threshold, _ := nodeInt(app.Node, "quorum_threshold")
		if threshold < 1 {
			threshold = 1
		}
		eligible := len(excludeRequesterFromApprovers(nodeApproverIDs(app.Node), requesterID))
		if threshold > eligible {
			return common.NewBusinessError(common.ConflictCode,
				fmt.Sprintf("第 %d 级会签阈值为 %d，但剔除发起人后仅有 %d 名可批审批人，会签永远无法凑齐；请为该级增加可批审批人，或将阈值下调至不超过可批人数",
					app.Level, threshold, eligible), "")
		}
	}
	return nil
}

func intsToIfaces(in []int) []interface{} {
	out := make([]interface{}, 0, len(in))
	for _, v := range in {
		out = append(out, float64(v))
	}
	return out
}

func stringsToIfaces(in []string) []interface{} {
	out := make([]interface{}, 0, len(in))
	for _, v := range in {
		out = append(out, v)
	}
	return out
}

// ListPendingApprovals lists pending approvals for current user
func (s *Service) ListPendingApprovals(ctx context.Context, tenantID, userID int, role string, page, size int) ([]*ServiceRequest, int, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if tenantID <= 0 || userID <= 0 {
		return nil, 0, common.NewUnauthorizedError("缺少审批身份或租户上下文")
	}
	actorDept, _, err := s.repo.GetUserContext(ctx, userID, tenantID)
	if err != nil {
		return nil, 0, common.NewForbiddenError("Approver not found or inactive")
	}

	// 管理员看全租户待办；其他人只看到「自己确实能批」的那些，
	// 口径与 ApplyApproval/checkEligibility 一致（approver_ids 会员制优先）。
	if isServiceRequestAdmin(role) {
		return s.repo.ListPendingApprovals(ctx, tenantID, 0, "", "", page, size)
	}
	switch role {
	case RoleManager, RoleITAdmin, RoleAgent, RoleTechnician, RoleSecAdmin:
	default:
		return nil, 0, common.NewForbiddenError("Role is not eligible to approve service requests")
	}
	return s.repo.ListApproverPendingRequests(ctx, tenantID, userID, role, actorDept, page, size)
}

func (s *Service) List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceRequest, int, error) {
	return s.repo.List(ctx, tenantID, filters)
}

// CatalogsByID 批量返回同租户下的服务目录项，供列表补齐。
// 查询失败返回空映射，调用方保留缺省字段降级。
func (s *Service) CatalogsByID(ctx context.Context, tenantID int, catalogIDs []int) map[int]*service_catalog.ServiceCatalog {
	out := make(map[int]*service_catalog.ServiceCatalog, len(catalogIDs))
	if s.scRepo == nil || len(catalogIDs) == 0 {
		return out
	}
	catalogs, err := s.scRepo.ListByIDs(ctx, tenantID, catalogIDs)
	if err != nil {
		if s.logger != nil {
			s.logger.Warnw("查询服务请求关联服务目录失败", "tenant_id", tenantID, "error", err)
		}
		return out
	}
	for _, catalog := range catalogs {
		if catalog != nil {
			out[catalog.ID] = catalog
		}
	}
	return out
}

// RequestersByID 批量返回同租户用户的展示信息，供列表与详情补齐申请人。
// 不按 active 过滤：历史申请仍需显示已停用员工的姓名。查询失败返回空映射，
// 调用方保留缺省字段降级，不影响请求主数据。
func (s *Service) RequestersByID(ctx context.Context, tenantID int, userIDs []int) map[int]*dto.UserResponse {
	out := make(map[int]*dto.UserResponse, len(userIDs))
	if s.client == nil || len(userIDs) == 0 {
		return out
	}
	users, err := s.client.User.Query().
		Where(entuser.TenantIDEQ(tenantID), entuser.IDIn(userIDs...)).
		All(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warnw("查询服务请求申请人信息失败", "tenant_id", tenantID, "error", err)
		}
		return out
	}
	for _, u := range users {
		out[u.ID] = &dto.UserResponse{
			ID:       u.ID,
			Username: u.Username,
			Name:     u.Name,
			Email:    u.Email,
			Role:     string(u.Role),
		}
	}
	return out
}

// Update updates a service request
func (s *Service) Update(ctx context.Context, id, tenantID, actorID int, actorRole string, reqData *ServiceRequest) (*ServiceRequest, error) {
	// 1. Get existing request
	req, _, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return nil, common.NewNotFoundError("Service Request")
	}
	if req.Status != SRStatusSubmitted {
		return nil, common.NewStateConflictError(
			fmt.Sprintf("仅 submitted 状态的请求可编辑（当前 %s）", req.Status), req.Status)
	}
	if actorID != req.RequesterID && !isServiceRequestAdmin(actorRole) {
		return nil, common.NewForbiddenError("Only the requester or an administrator can edit this request")
	}

	// 2. 复用 Create 的业务校验（写路径一致性）：编辑态也须满足同样的合规约束，
	// 否则攻击者可在 submitted 阶段绕过创建时的校验写入不合规数据。
	if reqData.ComplianceAckSet && !reqData.ComplianceAck {
		return nil, common.NewBadRequestError("Compliance acknowledgement required", nil)
	}
	if reqData.DataClassification != "" {
		switch reqData.DataClassification {
		case "public", "internal", "confidential", "restricted":
		default:
			return nil, common.NewBadRequestError("Invalid data classification", nil)
		}
	}
	if reqData.NeedsPublicIPSet && reqData.NeedsPublicIP && len(reqData.SourceIPWhitelist) == 0 {
		return nil, common.NewBadRequestError("Source IP whitelist required for public IP", nil)
	}
	if reqData.ExpireAt != nil && !reqData.ExpireAt.After(time.Now()) {
		return nil, common.NewBadRequestError("Expiration date must be in the future", nil)
	}

	// 3. Update fields
	if reqData.Title != "" {
		req.Title = reqData.Title
	}
	if reqData.Reason != "" {
		req.Reason = reqData.Reason
	}
	if reqData.FormData != nil {
		req.FormData = reqData.FormData
	}
	if reqData.CostCenter != "" {
		req.CostCenter = reqData.CostCenter
	}
	if reqData.DataClassification != "" {
		req.DataClassification = reqData.DataClassification
	}
	if reqData.NeedsPublicIPSet {
		req.NeedsPublicIP = reqData.NeedsPublicIP
	}
	if reqData.SourceIPWhitelist != nil {
		req.SourceIPWhitelist = reqData.SourceIPWhitelist
	}
	if reqData.ExpireAt != nil {
		req.ExpireAt = reqData.ExpireAt
	}
	if reqData.ComplianceAckSet {
		req.ComplianceAck = reqData.ComplianceAck
	}

	// 3. Save
	if err := s.repo.Update(ctx, req); err != nil {
		return nil, s.classifyWriteFailure(ctx, req, err, "Failed to update service request")
	}

	return req, nil
}

// classifyWriteFailure 区分条件更新 0 行命中的两种成因。
// Ent 把「版本被并发推进」和「记录已不存在」统一报 NotFoundError；
// 按 id+tenant 复查存在性：仍在 → 版本冲突（409 带双版本号），不在 → 404。
func (s *Service) classifyWriteFailure(ctx context.Context, req *ServiceRequest, opErr error, failMessage string) error {
	if !ent.IsNotFound(opErr) {
		s.logger.Errorw(failMessage, "error", opErr, "id", req.ID)
		return common.NewInternalError(failMessage, opErr)
	}
	current, checkErr := s.repo.Get(ctx, req.ID, req.TenantID)
	if checkErr != nil {
		return common.NewNotFoundError("Service Request")
	}
	return common.NewVersionConflictError("服务请求", req.ID, req.Version, current.Version)
}

// UpdateStatus updates a service request status with tenant isolation.
//
// 行级授权口径（V16 修复）：写面按「可操作资格」判定，不复用读面的可见性。
//
// 为什么两者必须分开：读面可见性 canReadServiceRequest 判的是「这条申请是否
// 属于我」（发起人 / 经办人 / 审批链上的人）。而履约动作的合法主体是**服务台
// 运维角色**（agent / technician / admin），按业务语义就是「所有待履约申请的
// 受理人」——他既不是申请人，也不必是审批人。把读面口径套到写面会让服务台
// 唯一的合法受理路径凭空消失：申请还没分派时 processor_id 为空、发起人不是他、
// 审批链里也没有他，于是合法受理被 404 掉（2026-12-28 实测 #467 引入）。
//
// 连带的自锁：processor_id 只在进入 provisioning 时写入（repository UpdateStatus
// 的 SetProcessorID(actorID)）。若受理动作要求「事先可见」，运维必须先被分派
// 才能受理，但分派恰恰只能由受理动作完成——先有鸡先有蛋。
//
// 写面资格 canOperateServiceRequest 的三条边界：
//  1. 管理角色与超级管理员：全租户可操作，含已归属他人的申请（与读面 DataScopeAll 同口径）；
//  2. 运维角色（agent / technician）：可受理**尚未归属他人**的申请；
//     已被他人受理（processor_id 非空且不是自己）的申请不允许抢单——
//     否则两个坐席可以互相覆盖经办人，履约责任无主；
//  3. 其余角色（end_user / manager 等）：一律不可推进履约状态。
//
// 保持不变的部分：
//   - 读面（GET 详情 / 列表）仍按 canReadServiceRequest 收窄，不可见即 404；
//   - 取消仍限申请人本人或管理员；
//   - 跨租户仍 404（租户谓词在仓储层强制）；
//   - 版本 CAS、履约证据校验、幂等语义均不变；
//   - 拒绝路径零写入（状态、经办人、版本、审批版本均不变）。
func (s *Service) UpdateStatus(ctx context.Context, id, tenantID, actorID int, actorRole, status string, comment ...string) error {
	return s.UpdateStatusWithRoles(ctx, id, tenantID, actorID, []string{actorRole}, status, comment...)
}

// UpdateStatusWithRoles 与 UpdateStatus 同口径，角色资格按全部生效角色判定。
func (s *Service) UpdateStatusWithRoles(ctx context.Context, id, tenantID, actorID int, actorRoles []string, status string, comment ...string) error {
	// 写面取数只做租户隔离，不做行级可见性收窄；行级资格由 canOperateServiceRequest 承担。
	req, _, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return common.NewNotFoundError("Service Request")
	}
	if strings.TrimSpace(status) == "" {
		return common.NewBadRequestError("Status is required", nil)
	}
	if !isValidServiceRequestOperationalTransition(req.Status, status) {
		return common.NewStateConflictError(
			fmt.Sprintf("不允许该状态迁移（%s → %s）", req.Status, status),
			req.Status+" -> "+status)
	}
	if status == SRStatusCancelled {
		if actorID != req.RequesterID && !anyServiceRequestAdmin(actorRoles) {
			return common.NewForbiddenError("Only the requester or an administrator can cancel this request")
		}
	} else if !canOperateServiceRequest(req, actorID, actorRoles...) {
		return common.NewForbiddenError("Only service operators can update fulfillment status")
	}
	// 重复确认不能重写时间或再次推进 SLA 和流程。
	if req.Status == status {
		return nil
	}
	// 手工置为已交付必须有交付证据：有交付任务的申请须存在一条 succeeded 任务，
	// 否则 operator 可以凭空制造「已交付」并污染 SLA resolution 与 BPMN 交付节点
	// （delivered 是不可逆终态，无法事后纠错）。零任务的人工履约形态不受影响。
	if status == SRStatusDelivered && req.Status != SRStatusDelivered {
		if err := s.assertManualDeliveryBacked(ctx, req); err != nil {
			return err
		}
	}
	if err := s.repo.UpdateStatus(ctx, req, status, actorID, comment...); err != nil {
		return s.classifyWriteFailure(ctx, req, err, "Failed to update service request status")
	}
	switch status {
	case SRStatusCancelled:
		s.cancelApprovalFollowUps(ctx, tenantID, actorID, id)
		// 取消与驳回同属不可逆终态：审批行与流程实例收口后，SLA 权威态也必须
		// 一并收口，不得继续停留在 active 计时或误报超时。
		s.settleTerminalSLA(ctx, tenantID, id, actorID)
	case SRStatusProvisioning:
		s.markSLAFirstResponse(ctx, tenantID, id)
	case SRStatusDelivered:
		// 运营手工置为已交付时走与自动交付完全相同的幂等收口与补偿路径：
		// 交付结论已提交，任一步（SLA 首响/解决、流程作业任务推进）失败都不得
		// 回滚，但必须入队持久化补偿命令由 worker 重试，禁止静默丢弃收口。
		if err := s.finalizeDeliveryFollowups(ctx, tenantID, actorID, id); err != nil {
			s.enqueueDeliveryFinalize(ctx, tenantID, actorID, id, err)
		}
	}
	return nil
}

// Assign 分派/转派服务请求的履约责任人（processor_id）。
//
// 业务口径（与 QA-0472 已确认的归属边界一致）：
//   - 仅已受理（provisioning）的单据可分派；未受理先分派会让服务台自锁、无法受理；
//   - 写面用 canOperateServiceRequest 判定操作资格：管理角色（admin/super_admin）
//     可管理全租户已分派单据并改派履约责任人；普通服务台仅在尚未归属或当前经办人
//     本人时可分派/转派，已归属他人的单据不可抢单（403）；
//   - 目标必须是同租户、未软删、启用且具备履约角色的用户，杜绝跨租引用与分派给
//     无法履约的普通员工；
//   - 写入走 AssignProcessor 的租户/状态/版本 CAS，并发分派只有一个赢家（409）。
func (s *Service) Assign(ctx context.Context, id, tenantID, actorID int, actorRole string, assigneeID int) (*ServiceRequest, error) {
	return s.AssignWithRoles(ctx, id, tenantID, actorID, []string{actorRole}, assigneeID)
}

// AssignWithRoles 与 Assign 同口径，操作资格按全部生效角色判定。
func (s *Service) AssignWithRoles(ctx context.Context, id, tenantID, actorID int, actorRoles []string, assigneeID int) (*ServiceRequest, error) {
	if tenantID <= 0 || actorID <= 0 || assigneeID <= 0 {
		return nil, common.NewUnauthorizedError("缺少认证身份或分派目标无效")
	}
	if s.client == nil {
		return nil, common.NewInternalError("无法校验分派目标", errors.New("ent client missing"))
	}
	req, _, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return nil, common.NewNotFoundError("Service Request")
	}
	if req.Status != SRStatusProvisioning {
		return nil, common.NewStateConflictError("仅已受理的服务请求可分派或转派履约责任人", req.Status)
	}
	if !canOperateServiceRequest(req, actorID, actorRoles...) {
		return nil, common.NewForbiddenError("Only the current processor can transfer this service request")
	}
	// 同租户 + 活跃 + 未软删 + 履约角色（主角色或 m2m 附加角色）；
	// 查询失败 fail-closed，绝不回退裸主键。
	eligible, err := s.client.User.Query().Where(
		entuser.ID(assigneeID),
		entuser.TenantIDEQ(tenantID),
		entuser.ActiveEQ(true),
		entuser.DeletedAtIsNil(),
		entuser.Or(
			entuser.RoleIn(entuser.RoleAgent, entuser.RoleTechnician, entuser.RoleAdmin, entuser.RoleSuperAdmin),
			entuser.HasRolesWith(
				entrole.TenantIDEQ(tenantID),
				entrole.CodeIn(RoleAgent, RoleTechnician, RoleAdmin, RoleSuperAdmin),
			),
		),
	).Exist(ctx)
	if err != nil {
		return nil, common.NewInternalError("无法校验分派目标", err)
	}
	if !eligible {
		return nil, common.NewBadRequestError("分派目标不是本租户内具备履约资格的活跃用户", nil)
	}
	// 幂等：分派给当前经办人直接返回，不推进版本、不写审计。
	if req.ProcessorID != nil && *req.ProcessorID == assigneeID {
		return req, nil
	}
	if err := s.repo.AssignProcessor(ctx, req, assigneeID); err != nil {
		return nil, s.classifyWriteFailure(ctx, req, err, "Failed to assign service request processor")
	}
	updated, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, common.NewNotFoundError("Service Request")
	}
	return updated, nil
}

// assertManualDeliveryBacked 校验手工交付（provisioning→delivered）有交付证据。
//
// 交付存在两种合法形态：自动交付目录项会建 provisioning_task（成功后 task=succeeded、
// SR 被回写为 delivered）；人工履约目录项在设计上不建任务，手工推进是唯一交付路径。
// 因此零任务仅对明确的人工履约类型放行；有任务则要求至少一条 succeeded——否则交付任务可能还在排队/执行中，
// 或已失败且从未成功，手工置为 delivered 会制造与任务事实矛盾的假交付，并连带把
// SLA resolution 与 BPMN 交付节点一起污染。
//
// fail-closed：任务查询失败时拒绝交付，不得把「查不到」当「零任务」放行。
func (s *Service) assertManualDeliveryBacked(ctx context.Context, req *ServiceRequest) error {
	tasks, err := s.client.ProvisioningTask.Query().
		Where(
			provisioningtask.ServiceRequestIDEQ(req.ID),
			provisioningtask.TenantIDEQ(req.TenantID),
		).
		All(ctx)
	if err != nil {
		return common.NewStateConflictError(
			fmt.Sprintf("无法确认服务请求 %d 的交付任务状态，拒绝手工交付", req.ID),
			fmt.Sprintf("delivery task lookup failed: %v", err))
	}
	if len(tasks) == 0 {
		catalog, err := s.client.ServiceCatalog.Query().
			Where(servicecatalog.ID(req.CatalogID), servicecatalog.TenantID(req.TenantID)).
			Select(servicecatalog.FieldServiceType).Only(ctx)
		if err != nil {
			return common.NewStateConflictError("无法确认服务目录的履约方式，拒绝手工交付", "catalog lookup failed")
		}
		resource, known := domainProvisioning.CatalogDelivery(strings.ToLower(strings.TrimSpace(catalog.ServiceType)))
		if !known {
			return common.NewStateConflictError("服务目录履约方式未知，拒绝手工交付", "unknown catalog service type")
		}
		if resource != "" {
			return common.NewStateConflictError("自动交付请求缺少成功的交付任务，不能确认已交付", "missing automatic delivery task")
		}
		return nil
	}
	hasSucceeded := false
	for _, task := range tasks {
		switch domainProvisioning.TaskStatus(task.Status) {
		case domainProvisioning.TaskSucceeded:
			hasSucceeded = true
		case domainProvisioning.TaskPending, domainProvisioning.TaskRunning:
			return common.NewStateConflictError(
				fmt.Sprintf("服务请求 %d 的交付任务尚未收口（%s），不得手工置为已交付；请等待执行完成或人工判定",
					req.ID, task.Status),
				fmt.Sprintf("delivery task %d still %s", task.ID, task.Status))
		}
	}
	if !hasSucceeded {
		return common.NewStateConflictError(
			fmt.Sprintf("服务请求 %d 存在交付任务但无成功记录，不得凭空交付；请执行、重试或人工判定任务",
				req.ID),
			fmt.Sprintf("delivery tasks exist but none succeeded for request %d", req.ID))
	}
	return nil
}

// cancelApprovalFollowUps 在请求已取消后收口审批与流程：
// 待审批步骤置为 cancelled，运行中的流程实例终止，避免留下永久悬挂的待办与计时器。
// 业务取消已经提交，后续失败只告警不回滚——回滚会让用户看到「取消失败」但状态已变。
func (s *Service) cancelApprovalFollowUps(ctx context.Context, tenantID, actorID, requestID int) {
	if affected, err := s.repo.CancelPendingApprovals(ctx, tenantID, requestID); err != nil {
		s.logger.Errorw("取消服务请求后失效待审批记录失败",
			"request_id", requestID, "tenant_id", tenantID, "error", err)
	} else if affected > 0 {
		s.logger.Infow("服务请求已取消，待审批记录已失效",
			"request_id", requestID, "tenant_id", tenantID, "affected", affected)
	}

	if s.approvalBridge == nil {
		return
	}
	if err := s.approvalBridge.TerminateBusinessWorkflow(
		ctx, tenantID, actorID, string(dto.BusinessTypeServiceRequest), requestID, "服务请求已取消",
	); err != nil {
		s.logger.Errorw("取消服务请求后终止流程实例失败",
			"request_id", requestID, "tenant_id", tenantID, "error", err)
	}
}

// Delete deletes a service request
func (s *Service) Delete(ctx context.Context, id, tenantID, actorID int, actorRole string) error {
	// 1. Get existing request
	req, _, err := s.repo.GetWithApprovals(ctx, id, tenantID)
	if err != nil {
		return common.NewNotFoundError("Service Request")
	}
	if actorID != req.RequesterID && !isServiceRequestAdmin(actorRole) {
		return common.NewForbiddenError("Only the requester or an administrator can delete this request")
	}
	if req.Status != SRStatusSubmitted && req.Status != SRStatusRejected && req.Status != SRStatusCancelled {
		return common.NewStateConflictError(
			fmt.Sprintf("仅 submitted/rejected/cancelled 状态的请求可删除（当前 %s）", req.Status), req.Status)
	}

	// 2. Delete
	if err := s.repo.Delete(ctx, req); err != nil {
		return s.classifyWriteFailure(ctx, req, err, "Failed to delete service request")
	}

	return nil
}

func isServiceRequestAdmin(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	return role == RoleAdmin || role == RoleSuperAdmin
}

func isServiceRequestOperator(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	return isServiceRequestAdmin(role) || role == RoleAgent || role == RoleTechnician
}

// manualDeliveryTarget 仅为明确的人工服务给出下一步，未知类型不推断交付方式。
func manualDeliveryTarget(status, catalogType string, actorRoles ...string) string {
	if catalogType != "custom" || !anyServiceRequestOperator(actorRoles) {
		return ""
	}
	switch status {
	case SRStatusSecurityApproved:
		return SRStatusProvisioning
	case SRStatusProvisioning:
		return SRStatusDelivered
	}
	return ""
}

func isValidServiceRequestOperationalTransition(current, next string) bool {
	return domainServiceRequest.IsValidOperationalTransition(current, next)
}

// serviceRequestStatusTransitions 引用 domain 层的服务请求运营状态机单一事实源。
// 保留包级变量名以便守卫测试枚举「状态机实际承认的值集合」，与
// common.StatusVocabulary 的数据库 CHECK 词表做包含关系断言；BPMN 服务任务
// 复用同一张表并叠加审批迁移边（domain/servicerequest.IsValidServiceTaskTransition）。
var serviceRequestStatusTransitions = domainServiceRequest.OperationalTransitions

// GetServiceRequestSLA 读取服务请求的 SLA 状态（2026-10-21 统一绑定落地）。
//
// 契约红线（与 problem 域同一口径）：bound=false 是「没配 SLA」的如实回答，
// 绝不返回伪数据让调用方把「能力没接/没配置」读成「SLA 正常且未超时」。
// 存储态为 active 时按 SLAStatus 实时推导 warning/breached（与 problem 一致）。
func (s *Service) GetServiceRequestSLA(ctx context.Context, id, tenantID, actorID int, actorRole string) (*dto.ServiceRequestSLAResponse, error) {
	return s.GetServiceRequestSLAWithRoles(ctx, id, tenantID, actorID, []string{actorRole})
}

// GetServiceRequestSLAWithRoles 与 GetServiceRequestSLA 同口径，行级可见性按全部生效角色判定。
func (s *Service) GetServiceRequestSLAWithRoles(ctx context.Context, id, tenantID, actorID int, actorRoles []string) (*dto.ServiceRequestSLAResponse, error) {
	return s.getServiceRequestSLA(ctx, id, tenantID, actorID, actorRoles, false)
}

// GetServiceRequestSLAWithQueueAccess 与详情同口径，补上未受理单的队列可见性。
func (s *Service) GetServiceRequestSLAWithQueueAccess(ctx context.Context, id, tenantID, actorID int, actorRoles []string) (*dto.ServiceRequestSLAResponse, error) {
	return s.getServiceRequestSLA(ctx, id, tenantID, actorID, actorRoles, true)
}

func (s *Service) getServiceRequestSLA(ctx context.Context, id, tenantID, actorID int, actorRoles []string, allowUnclaimed bool) (*dto.ServiceRequestSLAResponse, error) {
	var (
		req *ServiceRequest
		err error
	)
	if allowUnclaimed {
		req, _, err = s.GetForActorWithQueueAccess(ctx, id, tenantID, actorID, actorRoles)
	} else {
		req, _, err = s.GetForActorWithRoles(ctx, id, tenantID, actorID, actorRoles)
	}
	if err != nil {
		return nil, err
	}
	info := &dto.ServiceRequestSLAResponse{
		RequestID: req.ID,
		Title:     req.Title,
		Status:    req.Status,
		Bound:     false,
		SLAStatus: "unbound",
	}

	if s.slaSvc == nil {
		return info, nil
	}
	store := s.slaSvc.SLAStore()
	if store == nil {
		return info, nil
	}
	state, err := store.GetState(ctx, tenantID, "service_request", id)
	if ent.IsNotFound(err) {
		return info, nil
	}
	if err != nil || state == nil {
		return nil, common.NewInternalError("读取服务请求 SLA 状态失败", err)
	}

	info.Bound = true
	info.SLADefinitionID = state.SLADefinitionID
	info.SLAStatus = state.Status
	info.PausedDurationSec = state.PausedDurationSeconds
	if !state.ResponseDeadline.IsZero() {
		t := state.ResponseDeadline
		info.ResponseDeadline = &t
	}
	if !state.ResolutionDeadline.IsZero() {
		t := state.ResolutionDeadline
		info.ResolutionDeadline = &t
	}
	if !state.FirstResponseAt.IsZero() {
		t := state.FirstResponseAt
		info.FirstResponseAt = &t
	}
	if !state.ResolvedAt.IsZero() {
		t := state.ResolvedAt
		info.ResolvedAt = &t
	}

	// 暂停中的计时冻结与已解决都不做实时推导，直接信任存储态。
	if state.Status != "paused" && state.ResolvedAt.IsZero() {
		derived := sla.SLAStatus(time.Now(),
			info.ResponseDeadline, info.ResolutionDeadline,
			state.FirstResponseAt, state.ResolvedAt)
		if derived == "breached" {
			info.SLAStatus = "breached"
		} else if derived == "warning" && state.Status == "active" {
			info.SLAStatus = "warning"
		}
	}
	return info, nil
}
