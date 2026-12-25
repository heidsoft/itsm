package bpmn

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"

	"go.uber.org/zap"
)

// ChangeServiceTaskHandler 变更服务任务处理器
type ChangeServiceTaskHandler struct {
	HandlerBase
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewChangeServiceTaskHandler 创建变更处理器
func NewChangeServiceTaskHandler(client *ent.Client, logger *zap.SugaredLogger) *ChangeServiceTaskHandler {
	return &ChangeServiceTaskHandler{
		client: client,
		logger: logger,
	}
}

func (h *ChangeServiceTaskHandler) GetTaskType() string {
	return "change_task"
}

func (h *ChangeServiceTaskHandler) GetHandlerID() string {
	return "change_service_handler"
}

// Execute 执行变更服务任务
func (h *ChangeServiceTaskHandler) Execute(ctx context.Context, task *ent.ProcessTask, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	action, _ := variables["action"].(string)
	switch action {
	case "create_change":
		return h.createChange(ctx, variables)
	case "update_change":
		return h.updateChange(ctx, variables)
	case "approve_change":
		return h.approveChange(ctx, variables)
	case "reject_change":
		return h.rejectChange(ctx, variables)
	case "schedule_change":
		return h.scheduleChange(ctx, variables)
	case "implement_change":
		return h.implementChange(ctx, variables)
	case "verify_change":
		return h.verifyChange(ctx, variables)
	case "close_change":
		return h.closeChange(ctx, variables)
	case "assess_risk":
		return h.assessRisk(ctx, variables)
	case "notify_stakeholders":
		return h.notifyStakeholders(ctx, variables)
	default:
		return nil, serviceTaskActionError("change_task", task, action, changeServiceTaskActions)
	}
}

// changeServiceTaskActions 是 change_task 支持的全部动作，供错误信息与 Validate 共用。
var changeServiceTaskActions = []string{
	"create_change", "update_change", "approve_change", "reject_change",
	"schedule_change", "implement_change", "verify_change", "close_change",
	"assess_risk", "notify_stakeholders",
}

// Validate 验证配置
func (h *ChangeServiceTaskHandler) Validate(ctx context.Context, config map[string]interface{}) error {
	return validateServiceTaskAction("change_task", config, changeServiceTaskActions)
}

// getChangeByIDWithTenant 按 ID + TenantID + 未软删查询 Change，
// 找不到或不属于该租户均返回错误。这是所有操作的前置守卫，防止 IDOR。
func (h *ChangeServiceTaskHandler) getChangeByIDWithTenant(ctx context.Context, changeID, tenantID int) (*ent.Change, error) {
	if changeID <= 0 {
		return nil, fmt.Errorf("无效的变更ID: %d", changeID)
	}
	if tenantID <= 0 {
		return nil, fmt.Errorf("无效的租户ID: %d", tenantID)
	}
	c, err := h.client.Change.Query().
		Where(
			change.ID(changeID),
			change.TenantID(tenantID),
			change.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("变更不存在或不属于当前租户: %d (tenant=%d)", changeID, tenantID)
	}
	return c, nil
}

// isTerminalChangeStatus 与 dto.ChangeBaseTransitions 中出边为空集合的终态一致：
// rejected / cancelled / closed 不允许任何服务任务改写或复活。
func isTerminalChangeStatus(status string) bool {
	return status == common.ChangeStatusRejected ||
		status == common.ChangeStatusCancelled ||
		status == common.ChangeStatusClosed
}

// isArchivedChangeStatus 表示除归档动作外不应再改写字段的状态：
// completed / rolled_back 仅允许通过 close_change 归档，不得再改标题或风险等级。
func isArchivedChangeStatus(status string) bool {
	return isTerminalChangeStatus(status) ||
		status == common.ChangeStatusCompleted ||
		status == string(dto.ChangeStatusRolledBack)
}

// getWritableChangeByIDWithTenant 读取可写变更：租户隔离 + 软删过滤 + 终态拒绝。
func (h *ChangeServiceTaskHandler) getWritableChangeByIDWithTenant(ctx context.Context, changeID, tenantID int, action string) (*ent.Change, error) {
	c, err := h.getChangeByIDWithTenant(ctx, changeID, tenantID)
	if err != nil {
		return nil, err
	}
	if isTerminalChangeStatus(string(c.Status)) {
		return nil, fmt.Errorf("%s失败: 变更 %d 已处于终态 %s，禁止通过服务任务改写", action, c.ID, c.Status)
	}
	return c, nil
}

// validateChangeStatusTransition 强制所有状态写入走变更状态机单一事实源
// （dto.IsValidChangeStatusTransition + common.StatusValueAllowed 数据库 CHECK 词表）。
func validateChangeStatusTransition(c *ent.Change, targetStatus, action string) error {
	if isTerminalChangeStatus(string(c.Status)) {
		return fmt.Errorf("%s失败: 变更 %d 已处于终态 %s，禁止改写为 %s", action, c.ID, c.Status, targetStatus)
	}
	if !common.StatusValueAllowed("changes", "status", targetStatus) {
		return fmt.Errorf("%s失败: 变更 %d 目标状态 %q 不在 changes.status 词表内", action, c.ID, targetStatus)
	}
	if !dto.IsValidChangeStatusTransition(string(c.Status), targetStatus, c.Type) {
		return fmt.Errorf("%s失败: 非法变更状态转换 %s -> %s (change=%d, type=%s)",
			action, c.Status, targetStatus, c.ID, c.Type)
	}
	return nil
}

// updateChangeWithCAS 以租户 + 软删 + 读时状态为条件写入，确定性地把
// 读校验与写之间的 TOCTOU 与并发状态漂移变成失败，而不是静默跨租/覆盖写。
func (h *ChangeServiceTaskHandler) updateChangeWithCAS(ctx context.Context, c *ent.Change, action string, apply func(*ent.ChangeUpdate)) error {
	update := h.client.Change.Update().
		Where(
			change.IDEQ(c.ID),
			change.TenantIDEQ(c.TenantID),
			change.DeletedAtIsNil(),
			change.StatusEQ(c.Status),
		)
	apply(update)
	affected, err := update.Save(ctx)
	if err != nil {
		return fmt.Errorf("%s失败: %w", action, err)
	}
	if affected == 0 {
		return fmt.Errorf("%s失败: 变更 %d 已被其他操作改写，请重试", action, c.ID)
	}
	return nil
}

// createChange 创建变更
func (h *ChangeServiceTaskHandler) createChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	title, _ := variables["title"].(string)
	description, _ := variables["description"].(string)
	changeType, _ := variables["type"].(string)
	priority, _ := variables["priority"].(string)

	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		h.logger.Errorw("BPMN createChange 缺少租户上下文", "error", err)
		return nil, fmt.Errorf("创建变更失败: %w", err)
	}

	if title == "" {
		return nil, fmt.Errorf("变更标题不能为空")
	}

	change, err := h.client.Change.Create().
		SetTitle(title).
		SetDescription(description).
		SetType(changeType).
		SetPriority(priority).
		SetStatus("draft").
		SetCreatedBy(GetIntFromVars(variables, "created_by")).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("创建变更失败: %w", err)
	}

	h.logger.Infow("Change created via BPMN", "change_id", change.ID, "title", title, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success:    true,
		Message:    fmt.Sprintf("变更 %d 已创建", change.ID),
		OutputVars: map[string]interface{}{"change_id": change.ID, "tenant_id": tenantID},
	}, nil
}

// updateChange 更新变更
func (h *ChangeServiceTaskHandler) updateChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("更新变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "更新变更")
	if err != nil {
		return nil, err
	}

	status, hasStatus := variables["status"].(string)
	hasStatus = hasStatus && status != ""
	if hasStatus {
		if err := validateChangeStatusTransition(c, status, "更新变更"); err != nil {
			return nil, err
		}
	} else if isArchivedChangeStatus(string(c.Status)) {
		return nil, fmt.Errorf("更新变更失败: 变更 %d 已处于 %s 状态，禁止改写字段", c.ID, c.Status)
	}

	if err := h.updateChangeWithCAS(ctx, c, "更新变更", func(u *ent.ChangeUpdate) {
		if title, ok := variables["title"].(string); ok && title != "" {
			u.SetTitle(title)
		}
		if description, ok := variables["description"].(string); ok && description != "" {
			u.SetDescription(description)
		}
		if hasStatus {
			u.SetStatus(change.Status(status))
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change updated via BPMN", "change_id", changeID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 已更新", changeID),
	}, nil
}

// approveChange 审批变更
func (h *ChangeServiceTaskHandler) approveChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("审批变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "审批变更")
	if err != nil {
		return nil, err
	}

	target := string(dto.ChangeStatusPending)
	if dto.NormalizeChangeTransitionStatus(string(c.Status)) == dto.NormalizeChangeTransitionStatus(target) {
		// 已处于待审批态：幂等 no-op，不重复写时间戳或状态。
		return &dto.ServiceTaskResult{
			Success: true,
			Message: fmt.Sprintf("变更 %d 已提交审批", changeID),
		}, nil
	}
	if err := validateChangeStatusTransition(c, target, "审批变更"); err != nil {
		return nil, err
	}
	if err := h.updateChangeWithCAS(ctx, c, "审批变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(target))
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change submitted for approval via BPMN", "change_id", changeID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 已提交审批", changeID),
	}, nil
}

// rejectChange 驳回变更
func (h *ChangeServiceTaskHandler) rejectChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	reason, _ := variables["reject_reason"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("驳回变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "驳回变更")
	if err != nil {
		return nil, err
	}

	target := common.ChangeStatusRejected
	if err := validateChangeStatusTransition(c, target, "驳回变更"); err != nil {
		return nil, err
	}
	if err := h.updateChangeWithCAS(ctx, c, "驳回变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(target))
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change rejected via BPMN", "change_id", changeID, "reason", reason, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 已驳回: %s", changeID, reason),
	}, nil
}

// scheduleChange 排期变更
func (h *ChangeServiceTaskHandler) scheduleChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("排期变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "排期变更")
	if err != nil {
		return nil, err
	}

	target := common.ChangeStatusScheduled
	if err := validateChangeStatusTransition(c, target, "排期变更"); err != nil {
		return nil, err
	}

	// 解析日期时间
	var plannedStart, plannedEnd time.Time
	if startStr, ok := variables["planned_start_date"].(string); ok && startStr != "" {
		plannedStart, _ = time.Parse(time.RFC3339, startStr)
	}
	if endStr, ok := variables["planned_end_date"].(string); ok && endStr != "" {
		plannedEnd, _ = time.Parse(time.RFC3339, endStr)
	}

	if err := h.updateChangeWithCAS(ctx, c, "排期变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(target))
		if !plannedStart.IsZero() {
			u.SetPlannedStartDate(plannedStart)
		}
		if !plannedEnd.IsZero() {
			u.SetPlannedEndDate(plannedEnd)
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change scheduled via BPMN", "change_id", changeID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 已排期", changeID),
	}, nil
}

// implementChange 实施变更
func (h *ChangeServiceTaskHandler) implementChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("实施变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "实施变更")
	if err != nil {
		return nil, err
	}

	target := common.ChangeStatusInProgress
	if err := validateChangeStatusTransition(c, target, "实施变更"); err != nil {
		return nil, err
	}

	now := time.Now()
	if err := h.updateChangeWithCAS(ctx, c, "实施变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(target)).SetActualStartDate(now)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change implementation started via BPMN", "change_id", changeID, "title", c.Title, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 开始实施", changeID),
	}, nil
}

// verifyChange 验证变更
func (h *ChangeServiceTaskHandler) verifyChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	verificationResult, _ := variables["verification_result"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("验证变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "验证变更")
	if err != nil {
		return nil, err
	}

	// 目标状态必须落在 changes.status 的 CHECK 词表内：
	// 旧字面量 verification_passed/verification_failed 不在词表，生产 PG 撞 23514
	// 直接让验证服务任务失败，语义上用词表内的 completed/failed 表达。
	newStatus := string(dto.ChangeStatusCompleted)
	if verificationResult == "failed" {
		newStatus = string(dto.ChangeStatusFailed)
	}
	if err := validateChangeStatusTransition(c, newStatus, "验证变更"); err != nil {
		return nil, err
	}
	if err := h.updateChangeWithCAS(ctx, c, "验证变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(newStatus))
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change verification via BPMN", "change_id", changeID, "result", verificationResult, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 验证结果: %s", changeID, verificationResult),
	}, nil
}

// closeChange 关闭变更
func (h *ChangeServiceTaskHandler) closeChange(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	feedback, _ := variables["feedback"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("关闭变更失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "关闭变更")
	if err != nil {
		return nil, err
	}

	target := common.ChangeStatusClosed
	if err := validateChangeStatusTransition(c, target, "关闭变更"); err != nil {
		return nil, err
	}

	now := time.Now()
	if err := h.updateChangeWithCAS(ctx, c, "关闭变更", func(u *ent.ChangeUpdate) {
		u.SetStatus(change.Status(target)).SetActualEndDate(now)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change closed via BPMN", "change_id", changeID, "feedback", feedback, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 已关闭", changeID),
	}, nil
}

// assessRisk 评估变更风险
func (h *ChangeServiceTaskHandler) assessRisk(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("评估变更风险失败: %w", err)
	}

	c, err := h.getWritableChangeByIDWithTenant(ctx, changeID, tenantID, "评估风险")
	if err != nil {
		return nil, err
	}
	if isArchivedChangeStatus(string(c.Status)) {
		return nil, fmt.Errorf("评估风险失败: 变更 %d 已处于 %s 状态，禁止改写风险等级", c.ID, c.Status)
	}

	// 根据变更类型确定风险等级
	riskLevel := "medium"
	if c.Type == "emergency" {
		riskLevel = "high"
	} else if c.Type == "minor" {
		riskLevel = "low"
	}

	if err := h.updateChangeWithCAS(ctx, c, "评估风险", func(u *ent.ChangeUpdate) {
		u.SetRiskLevel(riskLevel)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Change risk assessed via BPMN",
		"change_id", changeID, "risk_level", riskLevel, "impact_scope", c.ImpactScope, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 风险评估完成: %s", changeID, riskLevel),
		OutputVars: map[string]interface{}{
			"risk_level":   riskLevel,
			"impact_scope": c.ImpactScope,
		},
	}, nil
}

// notifyStakeholders 通知利益相关者
func (h *ChangeServiceTaskHandler) notifyStakeholders(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	changeID := GetIntFromVars(variables, "change_id")
	notificationType, _ := variables["notification_type"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("通知利益相关者失败: %w", err)
	}

	c, err := h.getChangeByIDWithTenant(ctx, changeID, tenantID)
	if err != nil {
		return nil, err
	}

	h.logger.Infow("Stakeholders notification via BPMN",
		"change_id", changeID,
		"change_title", c.Title,
		"notification_type", notificationType,
		"tenant_id", tenantID,
	)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("变更 %d 利益相关者已通知", changeID),
	}, nil
}

// Ensure ChangeServiceTaskHandler implements ServiceTaskHandlerInterface
var _ ServiceTaskHandlerInterface = (*ChangeServiceTaskHandler)(nil)
