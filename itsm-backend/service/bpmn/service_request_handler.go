package bpmn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	domainProvisioning "itsm-backend/domain/provisioning"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/provisioningtask"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

// guardSRStatus 校验待写入 service_requests.status 的值在 9 值词表内。
// SQLite 测试环境无 Postgres 的 ck_service_requests_status_vocabulary CHECK，
// 若不在写入前显式校验，词表外值（approved/in_progress/completed 等）会在
// 测试中假绿、在生产 Postgres 触发 23514 让 BPMN ServiceTask 节点失败。
func guardSRStatus(status string) error {
	if common.StatusValueAllowed("service_requests", "status", status) {
		return nil
	}
	allowed, _ := common.StatusVocabularyFor("service_requests", "status")
	return fmt.Errorf("非法的服务请求状态 %q（BPMN 服务任务只能写入词表内状态：%s）",
		status, strings.Join(allowed, "|"))
}

// bpmnTerminalSRStates 是不可逆终态：进入后服务申请已明确结束，
// BPMN 服务任务不得再改写。与 provisioning 域 r19 的写回守卫同源口径：
//   - cancelled/rejected 被 complete/assign/provision/approve 复活 → 真实开机器/计费
//   - delivered 被 reject/cancel 回退 → 抹掉已交付事实，污染 SLA 与流程审计
//
// failed 是可重试态、security_approved 仍要推进履约，均不在此列。
var bpmnTerminalSRStates = []string{
	domainServiceRequest.StatusRejected,
	domainServiceRequest.StatusDelivered,
	domainServiceRequest.StatusCancelled,
}

// writableSRUpdate 构造带写时终态谓词 + 乐观锁的更新 builder。
// StatusNotIn 在 SQL 层挡住终态改写；AddVersion(1) 让「读校验后、写之前」
// 被并发推进到终态时同样失败关闭（CAS 语义）。租户谓词与读时 getRequestByIDWithTenant
// 同口径，构成双层隔离。
func (h *ServiceRequestServiceTaskHandler) writableSRUpdate(id, tenantID int) *ent.ServiceRequestUpdateOne {
	return writableSRUpdateFor(h.client, id, tenantID)
}

// writableSRUpdateFor 与 writableSRUpdate 同口径，供 generic_task 等复用同一份
// 终态守卫 + 租户谓词 + 乐观锁更新构造，避免第二套写入语义。
func writableSRUpdateFor(client *ent.Client, id, tenantID int) *ent.ServiceRequestUpdateOne {
	return client.ServiceRequest.UpdateOneID(id).
		Where(
			servicerequest.TenantID(tenantID),
			servicerequest.StatusNotIn(bpmnTerminalSRStates...),
		).
		AddVersion(1)
}

// srTerminalGuardErr 把写时谓词未命中（ent.NotFoundError）转成明确中文诊断，
// 其余错误（DB 故障等）按原 action 文案透传，避免吞错。
func srTerminalGuardErr(err error, requestID int, action string) error {
	if err == nil {
		return nil
	}
	if ent.IsNotFound(err) {
		return fmt.Errorf("%s失败: 服务请求 %d 已处于终态(rejected/delivered/cancelled)，BPMN 服务任务不得改写已结束的申请",
			action, requestID)
	}
	return fmt.Errorf("%s失败: %w", action, err)
}

// bpmnRequestKeyPrefix 把 BPMN ServiceTask 的幂等键与 HTTP 提交入口的 requestId 分区。
// 命令层注入的 _idempotencyKey 是服务端生成的，客户端提交的 requestId 不该能自然命中它。
const bpmnRequestKeyPrefix = "bpmn:"

// maxBPMNRequestKeyLen 与 request_key schema 的 MaxLen(128) 对齐。
const maxBPMNRequestKeyLen = 128

// bpmnRequestKey 从命令层注入的 _idempotencyKey 派生服务申请幂等键。
// 无键时返回 nil：保持没有 durable command 的旧调用逐字不变（NULL 在 SQL UNIQUE 下互不相等）。
// 过长时取 sha256 十六进制截断，保持同一 raw key 恒定映射，不漂移。
func bpmnRequestKey(variables map[string]interface{}) *string {
	raw, _ := variables["_idempotencyKey"].(string)
	if raw == "" {
		return nil
	}
	key := bpmnRequestKeyPrefix + raw
	if len(key) > maxBPMNRequestKeyLen {
		sum := sha256.Sum256([]byte(raw))
		key = bpmnRequestKeyPrefix + hex.EncodeToString(sum[:])
	}
	return &key
}

// ServiceRequestServiceTaskHandler 服务请求服务任务处理器
type ServiceRequestServiceTaskHandler struct {
	HandlerBase
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewServiceRequestServiceTaskHandler 创建服务请求处理器
func NewServiceRequestServiceTaskHandler(client *ent.Client, logger *zap.SugaredLogger) *ServiceRequestServiceTaskHandler {
	return &ServiceRequestServiceTaskHandler{
		client: client,
		logger: logger,
	}
}

func (h *ServiceRequestServiceTaskHandler) GetTaskType() string {
	return "service_request_task"
}

func (h *ServiceRequestServiceTaskHandler) GetHandlerID() string {
	return "service_request_handler"
}

// Execute 执行服务请求任务
func (h *ServiceRequestServiceTaskHandler) Execute(ctx context.Context, task *ent.ProcessTask, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	action, _ := variables["action"].(string)
	switch action {
	case "create_request":
		return h.createRequest(ctx, variables)
	case "update_request":
		return h.updateRequest(ctx, variables)
	case "approve_request":
		return h.approveRequest(ctx, variables)
	case "reject_request":
		return h.rejectRequest(ctx, variables)
	case "assign_request":
		return h.assignRequest(ctx, variables)
	case "provision_resource":
		return h.provisionResource(ctx, variables)
	case "complete_request":
		return h.completeRequest(ctx, variables)
	case "cancel_request":
		return h.cancelRequest(ctx, variables)
	default:
		return nil, serviceTaskActionError("service_request_task", task, action, serviceRequestServiceTaskActions)
	}
}

// serviceRequestServiceTaskActions 是 service_request_task 支持的全部动作，供错误信息与 Validate 共用。
var serviceRequestServiceTaskActions = []string{
	"create_request", "update_request", "approve_request", "reject_request",
	"assign_request", "provision_resource", "complete_request", "cancel_request",
}

// Validate 验证配置
func (h *ServiceRequestServiceTaskHandler) Validate(ctx context.Context, config map[string]interface{}) error {
	return validateServiceTaskAction("service_request_task", config, serviceRequestServiceTaskActions)
}

// getRequestByIDWithTenant 按 ID + TenantID 查询，找不到、不属于该租户或已软删除均返回错误。
func (h *ServiceRequestServiceTaskHandler) getRequestByIDWithTenant(ctx context.Context, requestID, tenantID int) (*ent.ServiceRequest, error) {
	if requestID <= 0 {
		return nil, fmt.Errorf("无效的请求ID: %d", requestID)
	}
	if tenantID <= 0 {
		return nil, fmt.Errorf("无效的租户ID: %d", tenantID)
	}
	sr, err := h.client.ServiceRequest.Query().
		Where(
			servicerequest.ID(requestID),
			servicerequest.TenantID(tenantID),
			servicerequest.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("服务请求不存在或不属于当前租户: %d (tenant=%d)", requestID, tenantID)
	}
	return sr, nil
}

// ensureNonTerminalSR 拒绝任何对已终结服务请求（rejected/delivered/cancelled）的改写。
func ensureNonTerminalSR(sr *ent.ServiceRequest, action string) error {
	if domainServiceRequest.IsTerminalStatus(sr.Status) {
		return fmt.Errorf("%s失败: 服务请求 %d 已处于终态 %s，BPMN 服务任务不得改写已结束的申请",
			action, sr.ID, sr.Status)
	}
	return nil
}

// validateSRTaskTransition 强制服务任务的状态写入走 domain 状态机单一事实源：
// 未过审批不得进入履约/交付，已进入履约不得回退审批态或直接驳回，终态不可复活。
func validateSRTaskTransition(sr *ent.ServiceRequest, target, action string) error {
	if domainServiceRequest.IsTerminalStatus(sr.Status) {
		return fmt.Errorf("%s失败: 服务请求 %d 已处于终态 %s，禁止改写为 %s", action, sr.ID, sr.Status, target)
	}
	if !domainServiceRequest.IsValidServiceTaskTransition(sr.Status, target) {
		return fmt.Errorf("%s失败: 非法服务请求状态转换 %s -> %s (request=%d)", action, sr.Status, target, sr.ID)
	}
	return nil
}

// validateSRAssignee 校验处理人存在、同租户且启用（与 HTTP 运营指派同口径），
// 防止流程变量把跨租/停用/不存在用户写成 processor_id。
func (h *ServiceRequestServiceTaskHandler) validateSRAssignee(ctx context.Context, assigneeID, tenantID int, action string) error {
	if assigneeID <= 0 {
		return fmt.Errorf("%s失败: 无效的处理人ID: %d", action, assigneeID)
	}
	ok, err := h.client.User.Query().
		Where(user.IDEQ(assigneeID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("%s失败: 校验处理人失败: %w", action, err)
	}
	if !ok {
		return fmt.Errorf("%s失败: 处理人 %d 不存在、不属于当前租户或已停用", action, assigneeID)
	}
	return nil
}

// assertSRDeliveryEvidence 与运营接口 assertManualDeliveryBacked 同口径：
// 存在交付任务时，至少一条 succeeded 且不得有 pending/running；零任务（人工履约）放行。
// 查询失败 fail-closed，不得把「查不到」当「零任务」放行。
func (h *ServiceRequestServiceTaskHandler) assertSRDeliveryEvidence(ctx context.Context, sr *ent.ServiceRequest) error {
	tasks, err := h.client.ProvisioningTask.Query().
		Where(
			provisioningtask.ServiceRequestIDEQ(sr.ID),
			provisioningtask.TenantIDEQ(sr.TenantID),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("无法确认服务请求 %d 的交付任务状态，拒绝置为已交付: %w", sr.ID, err)
	}
	if len(tasks) == 0 {
		return nil
	}
	hasSucceeded := false
	for _, task := range tasks {
		switch domainProvisioning.TaskStatus(task.Status) {
		case domainProvisioning.TaskSucceeded:
			hasSucceeded = true
		case domainProvisioning.TaskPending, domainProvisioning.TaskRunning:
			return fmt.Errorf("服务请求 %d 的交付任务 %d 尚未收口(%s)，不得置为已交付", sr.ID, task.ID, task.Status)
		}
	}
	if !hasSucceeded {
		return fmt.Errorf("服务请求 %d 存在交付任务但无成功记录，不得置为已交付", sr.ID)
	}
	return nil
}

// srIdempotentReplay 在请求已处于目标态时返回幂等成功结果（不写库、不递增版本）。
func srIdempotentReplay(sr *ent.ServiceRequest, action string) *dto.ServiceTaskResult {
	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已处于 %s，%s 幂等重放不重复写入", sr.ID, sr.Status, action),
	}
}

// createRequest 创建服务请求
func (h *ServiceRequestServiceTaskHandler) createRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	title, _ := variables["title"].(string)
	catalogID := GetIntFromVars(variables, "catalog_id")
	requesterID := GetIntFromVars(variables, "requester_id")
	reason, _ := variables["reason"].(string)

	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		h.logger.Errorw("BPMN createRequest 缺少租户上下文", "error", err)
		return nil, fmt.Errorf("创建服务请求失败: %w", err)
	}

	if title == "" {
		return nil, fmt.Errorf("请求标题不能为空")
	}
	if catalogID <= 0 {
		return nil, fmt.Errorf("服务目录ID不能为空")
	}
	if requesterID <= 0 {
		return nil, fmt.Errorf("申请人ID不能为空")
	}

	// durable command 的崩溃重放会再次调用本 handler，_idempotencyKey 恒定。
	// 快速路径先按 (tenant, requester, request_key) 回查既有申请：命中即复用同一 ID，
	// 让下游审批/履约作用于同一条 SR，避免再次建单后各自开机器。
	requestKey := bpmnRequestKey(variables)
	if requestKey != nil {
		existing, queryErr := h.client.ServiceRequest.Query().
			Where(
				servicerequest.TenantIDEQ(tenantID),
				servicerequest.RequesterIDEQ(requesterID),
				servicerequest.RequestKeyEQ(*requestKey),
			).
			Only(ctx)
		if queryErr == nil {
			h.logger.Infow("ServiceRequest create reused via BPMN idempotency fast path",
				"request_id", existing.ID, "tenant_id", tenantID, "request_key", *requestKey)
			return &dto.ServiceTaskResult{
				Success:    true,
				Message:    fmt.Sprintf("服务请求 %d 已存在，复用幂等结果", existing.ID),
				OutputVars: map[string]interface{}{"request_id": existing.ID, "tenant_id": tenantID},
			}, nil
		}
		if !ent.IsNotFound(queryErr) {
			// 查询异常失败关闭：不降级为新建一条，避免重复副作用。
			return nil, fmt.Errorf("查询幂等键对应的服务请求失败: %w", queryErr)
		}
	}

	sr, err := h.client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalogID).
		SetRequesterID(requesterID).
		SetNillableRequestKey(requestKey).
		SetTitle(title).
		SetReason(reason).
		SetStatus("submitted").
		Save(ctx)
	if err != nil {
		// 并发同键或串行重放撞唯一约束：回查赢家写入的同一行并返回其 ID。
		// 不能把约束错误当失败让 worker 重试，否则 MaxAttempts 死信放大会掩盖重复副作用。
		if ent.IsConstraintError(err) && requestKey != nil {
			existing, lookupErr := h.client.ServiceRequest.Query().
				Where(
					servicerequest.TenantIDEQ(tenantID),
					servicerequest.RequesterIDEQ(requesterID),
					servicerequest.RequestKeyEQ(*requestKey),
				).
				Only(ctx)
			if lookupErr == nil {
				h.logger.Infow("ServiceRequest create conflict reused via BPMN idempotency key",
					"request_id", existing.ID, "tenant_id", tenantID, "request_key", *requestKey)
				return &dto.ServiceTaskResult{
					Success:    true,
					Message:    fmt.Sprintf("服务请求 %d 已存在，复用幂等结果", existing.ID),
					OutputVars: map[string]interface{}{"request_id": existing.ID, "tenant_id": tenantID},
				}, nil
			}
			return nil, fmt.Errorf("创建服务请求失败: %w（幂等回查失败: %v）", err, lookupErr)
		}
		return nil, fmt.Errorf("创建服务请求失败: %w", err)
	}

	h.logger.Infow("ServiceRequest created via BPMN",
		"request_id", sr.ID, "title", title, "catalog_id", catalogID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success:    true,
		Message:    fmt.Sprintf("服务请求 %d 已创建", sr.ID),
		OutputVars: map[string]interface{}{"request_id": sr.ID, "tenant_id": tenantID},
	}, nil
}

// updateRequest 更新服务请求
func (h *ServiceRequestServiceTaskHandler) updateRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("更新服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := ensureNonTerminalSR(sr, "更新服务请求"); err != nil {
		return nil, err
	}

	updateQuery := h.writableSRUpdate(requestID, tenantID)

	if title, ok := variables["title"].(string); ok && title != "" {
		updateQuery.SetTitle(title)
	}
	if reason, ok := variables["reason"].(string); ok && reason != "" {
		updateQuery.SetReason(reason)
	}
	if status, ok := variables["status"].(string); ok && status != "" {
		if err := guardSRStatus(status); err != nil {
			return nil, err
		}
		if err := validateSRTaskTransition(sr, status, "更新服务请求"); err != nil {
			return nil, err
		}
		updateQuery.SetStatus(status)
	}

	_, err = updateQuery.Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "更新服务请求")
	}

	h.logger.Infow("ServiceRequest updated via BPMN", "request_id", requestID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已更新", requestID),
	}, nil
}

// approveRequest 审批通过
func (h *ServiceRequestServiceTaskHandler) approveRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	comment, _ := variables["approver_comment"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("审批服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}

	// 三级审批语义与 handlers/service_request 共用同一映射（domain 单一事实源）：
	// 末级 security_approved、中间级 manager_approved / it_approved。
	// 原实现写入 approved / in_progress，均不在 9 值词表内，会在 Postgres CHECK 下失败。
	newStatus := domainServiceRequest.LevelApprovedStatus(sr.CurrentLevel, sr.TotalLevels)
	if sr.Status == newStatus {
		// 已处于本动作目标态：命令重放幂等成功，不重写时间戳、不递增版本。
		return srIdempotentReplay(sr, "approve_request"), nil
	}
	if err := validateSRTaskTransition(sr, newStatus, "审批服务请求"); err != nil {
		return nil, err
	}
	if err := guardSRStatus(newStatus); err != nil {
		return nil, err
	}
	nextLevel := sr.CurrentLevel
	if sr.CurrentLevel < sr.TotalLevels {
		nextLevel = sr.CurrentLevel + 1
	}

	now := time.Now()
	_, err = h.writableSRUpdate(requestID, tenantID).
		SetStatus(newStatus).
		SetCurrentLevel(nextLevel).
		SetApprovedAt(now).
		SetApproverComment(comment).
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "审批服务请求")
	}

	h.logger.Infow("ServiceRequest approved via BPMN",
		"request_id", requestID, "level", sr.CurrentLevel, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 第 %d 级审批已通过", requestID, sr.CurrentLevel),
	}, nil
}

// rejectRequest 驳回服务请求
func (h *ServiceRequestServiceTaskHandler) rejectRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	reason, _ := variables["reject_reason"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("驳回服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if sr.Status == domainServiceRequest.StatusRejected {
		return srIdempotentReplay(sr, "reject_request"), nil
	}
	if err := validateSRTaskTransition(sr, domainServiceRequest.StatusRejected, "驳回服务请求"); err != nil {
		return nil, err
	}

	_, err = h.writableSRUpdate(requestID, tenantID).
		SetStatus("rejected").
		SetApproverComment(reason).
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "驳回服务请求")
	}

	h.logger.Infow("ServiceRequest rejected via BPMN",
		"request_id", requestID, "reason", reason, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已被驳回: %s", requestID, reason),
	}, nil
}

// assignRequest 分配服务请求
func (h *ServiceRequestServiceTaskHandler) assignRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	assigneeID := GetIntFromVars(variables, "assignee_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("分配服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := ensureNonTerminalSR(sr, "分配服务请求"); err != nil {
		return nil, err
	}
	if err := h.validateSRAssignee(ctx, assigneeID, tenantID, "分配服务请求"); err != nil {
		return nil, err
	}
	if err := validateSRTaskTransition(sr, domainServiceRequest.StatusProvisioning, "分配服务请求"); err != nil {
		return nil, err
	}

	_, err = h.writableSRUpdate(requestID, tenantID).
		SetProcessorID(assigneeID).
		SetStatus(domainServiceRequest.StatusProvisioning).
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "分配服务请求")
	}

	h.logger.Infow("ServiceRequest assigned via BPMN",
		"request_id", requestID, "assignee_id", assigneeID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已分配给用户 %d", requestID, assigneeID),
	}, nil
}

// provisionResource 资源预置（标记开始实施）
func (h *ServiceRequestServiceTaskHandler) provisionResource(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	resourceType, _ := variables["resource_type"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("预置资源失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := ensureNonTerminalSR(sr, "预置资源"); err != nil {
		return nil, err
	}
	if err := validateSRTaskTransition(sr, domainServiceRequest.StatusProvisioning, "预置资源"); err != nil {
		return nil, err
	}

	_, err = h.writableSRUpdate(requestID, tenantID).
		SetStatus(domainServiceRequest.StatusProvisioning).
		SetStartedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "预置资源")
	}

	h.logger.Infow("ServiceRequest resource provisioning via BPMN",
		"request_id", requestID, "resource_type", resourceType, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 资源 %s 正在供应中", requestID, resourceType),
	}, nil
}

// completeRequest 完成服务请求
func (h *ServiceRequestServiceTaskHandler) completeRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	note, _ := variables["completion_note"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("完成服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if sr.Status == domainServiceRequest.StatusDelivered {
		// 已交付后的重放：幂等成功，不重写完成时间、不递增版本。
		return srIdempotentReplay(sr, "complete_request"), nil
	}
	if err := ensureNonTerminalSR(sr, "完成服务请求"); err != nil {
		return nil, err
	}
	if err := validateSRTaskTransition(sr, domainServiceRequest.StatusDelivered, "完成服务请求"); err != nil {
		return nil, err
	}
	if err := h.assertSRDeliveryEvidence(ctx, sr); err != nil {
		return nil, err
	}

	_, err = h.writableSRUpdate(requestID, tenantID).
		SetStatus(domainServiceRequest.StatusDelivered).
		SetCompletedAt(time.Now()).
		SetCompletionNote(note).
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "完成服务请求")
	}

	h.logger.Infow("ServiceRequest completed via BPMN",
		"request_id", requestID, "note", note, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已完成", requestID),
	}, nil
}

// cancelRequest 取消服务请求
func (h *ServiceRequestServiceTaskHandler) cancelRequest(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	requestID := GetIntFromVars(variables, "request_id")
	reason, _ := variables["cancel_reason"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("取消服务请求失败: %w", err)
	}

	sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID)
	if err != nil {
		return nil, err
	}
	if sr.Status == domainServiceRequest.StatusCancelled {
		return srIdempotentReplay(sr, "cancel_request"), nil
	}
	if err := validateSRTaskTransition(sr, domainServiceRequest.StatusCancelled, "取消服务请求"); err != nil {
		return nil, err
	}

	_, err = h.writableSRUpdate(requestID, tenantID).
		SetStatus("cancelled").
		Save(ctx)
	if err != nil {
		return nil, srTerminalGuardErr(err, requestID, "取消服务请求")
	}

	h.logger.Infow("ServiceRequest cancelled via BPMN",
		"request_id", requestID, "reason", reason, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已取消: %s", requestID, reason),
	}, nil
}

// Ensure ServiceRequestServiceTaskHandler implements ServiceTaskHandlerInterface
var _ ServiceTaskHandlerInterface = (*ServiceRequestServiceTaskHandler)(nil)
