package bpmn

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/common"
	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

// IncidentServiceTaskHandler 事件服务任务处理器
type IncidentServiceTaskHandler struct {
	HandlerBase
	client *ent.Client
	logger *zap.SugaredLogger
	// generateNumber 与 HTTP 创建共用 incident_number_seq 发号；
	// 单测注入确定性桩，生产默认走 database.GetRawDB()。
	generateNumber func(ctx context.Context, year, month int) (string, error)
}

// NewIncidentServiceTaskHandler 创建事件处理器
func NewIncidentServiceTaskHandler(client *ent.Client, logger *zap.SugaredLogger) *IncidentServiceTaskHandler {
	return &IncidentServiceTaskHandler{
		client: client,
		logger: logger,
		generateNumber: func(ctx context.Context, year, month int) (string, error) {
			db := database.GetRawDB()
			if db == nil {
				return "", fmt.Errorf("事件编号生成不可用：数据库未初始化")
			}
			return database.GenerateIncidentNumber(ctx, db, year, month)
		},
	}
}

func (h *IncidentServiceTaskHandler) GetTaskType() string {
	return "incident_task"
}

func (h *IncidentServiceTaskHandler) GetHandlerID() string {
	return "incident_service_handler"
}

// Execute 执行事件服务任务
func (h *IncidentServiceTaskHandler) Execute(ctx context.Context, task *ent.ProcessTask, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	action, _ := variables["action"].(string)
	switch action {
	case "create_incident":
		return h.createIncident(ctx, variables)
	case "assign_incident":
		return h.assignIncident(ctx, variables)
	case "escalate_incident":
		return h.escalateIncident(ctx, variables)
	case "resolve_incident":
		return h.resolveIncident(ctx, variables)
	case "close_incident":
		return h.closeIncident(ctx, variables)
	case "update_incident":
		return h.updateIncident(ctx, variables)
	case "acknowledge_incident":
		return h.acknowledgeIncident(ctx, variables)
	case "categorize_incident":
		return h.categorizeIncident(ctx, variables)
	default:
		return nil, serviceTaskActionError("incident_task", task, action, incidentServiceTaskActions)
	}
}

// incidentServiceTaskActions 是 incident_task 支持的全部动作，供错误信息与 Validate 共用。
var incidentServiceTaskActions = []string{
	"create_incident", "assign_incident", "escalate_incident", "resolve_incident",
	"close_incident", "update_incident", "acknowledge_incident", "categorize_incident",
}

// Validate 验证配置
func (h *IncidentServiceTaskHandler) Validate(ctx context.Context, config map[string]interface{}) error {
	return validateServiceTaskAction("incident_task", config, incidentServiceTaskActions)
}

// getIncidentByIDWithTenant 按 ID + TenantID 查询 Incident，找不到或不属于该租户均返回错误。
// 这是所有操作的前置守卫，防止 IDOR；软删除事件同样视为不可见。
func (h *IncidentServiceTaskHandler) getIncidentByIDWithTenant(ctx context.Context, incidentID, tenantID int) (*ent.Incident, error) {
	if incidentID <= 0 {
		return nil, fmt.Errorf("无效的事件ID: %d", incidentID)
	}
	if tenantID <= 0 {
		return nil, fmt.Errorf("无效的租户ID: %d", tenantID)
	}
	i, err := h.client.Incident.Query().
		Where(
			incident.ID(incidentID),
			incident.TenantID(tenantID),
			incident.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("事件不存在或不属于当前租户: %d (tenant=%d)", incidentID, tenantID)
	}
	return i, nil
}

// isTerminalIncidentStatus 与 common.IsValidIncidentStatusTransition 的出边为空集合一致：
// closed / cancelled 不得被任何服务任务改写或复活。
func isTerminalIncidentStatus(status string) bool {
	return status == common.IncidentStatusClosed || status == common.IncidentStatusCancelled
}

// getWritableIncidentByIDWithTenant 读取可写事件：租户隔离 + 软删过滤 + 终态拒绝。
func (h *IncidentServiceTaskHandler) getWritableIncidentByIDWithTenant(ctx context.Context, incidentID, tenantID int, action string) (*ent.Incident, error) {
	inc, err := h.getIncidentByIDWithTenant(ctx, incidentID, tenantID)
	if err != nil {
		return nil, err
	}
	if isTerminalIncidentStatus(inc.Status) {
		return nil, fmt.Errorf("%s失败: 事件 %d 已处于终态 %s，禁止通过服务任务改写", action, inc.ID, inc.Status)
	}
	return inc, nil
}

// validateIncidentStatusTransition 强制所有状态写入走事件状态机单一事实源。
func validateIncidentStatusTransition(inc *ent.Incident, targetStatus, action string) error {
	if isTerminalIncidentStatus(inc.Status) {
		return fmt.Errorf("%s失败: 事件 %d 已处于终态 %s，禁止改写为 %s", action, inc.ID, inc.Status, targetStatus)
	}
	if !common.IsValidIncidentStatusTransition(inc.Status, targetStatus) {
		return fmt.Errorf("%s失败: 非法事件状态转换 %s -> %s (incident=%d)", action, inc.Status, targetStatus, inc.ID)
	}
	return nil
}

// statusAfterIncidentTransition 返回可写入的目标状态；迁移非法时保留当前状态。
// 用于分配/升级/分类这类「字段更新是主业务后置条件、状态变更仅是附带效果」的动作，
// 与 ticket_handler.assignTicket 保持同一语义：不因一次字段更新把事件状态改坏。
func statusAfterIncidentTransition(inc *ent.Incident, targetStatus string) (string, bool) {
	if common.IsValidIncidentStatusTransition(inc.Status, targetStatus) {
		return targetStatus, true
	}
	return inc.Status, false
}

// validateIncidentAssignee 校验处理人存在、同租户且启用（与 HTTP AssignIncident 同口径）。
func (h *IncidentServiceTaskHandler) validateIncidentAssignee(ctx context.Context, assigneeID, tenantID int, action string) error {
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

// updateIncidentWithCAS 以租户 + 软删 + 版本条件更新，递增 version 防止静默覆盖并发写。
func (h *IncidentServiceTaskHandler) updateIncidentWithCAS(ctx context.Context, inc *ent.Incident, action string, apply func(*ent.IncidentUpdate)) error {
	update := h.client.Incident.Update().
		Where(
			incident.IDEQ(inc.ID),
			incident.TenantIDEQ(inc.TenantID),
			incident.DeletedAtIsNil(),
			incident.VersionEQ(inc.Version),
		).
		SetVersion(inc.Version + 1).
		SetUpdatedAt(time.Now())
	apply(update)
	affected, err := update.Save(ctx)
	if err != nil {
		return fmt.Errorf("%s失败: %w", action, err)
	}
	if affected == 0 {
		return fmt.Errorf("%s失败: 事件 %d 版本冲突，请重试", action, inc.ID)
	}
	return nil
}

// createIncident 创建事件
func (h *IncidentServiceTaskHandler) createIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	title, _ := variables["title"].(string)
	description, _ := variables["description"].(string)
	incidentType, _ := variables["type"].(string)
	priority, _ := variables["priority"].(string)
	severity, _ := variables["severity"].(string)

	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		h.logger.Errorw("BPMN createIncident 缺少租户上下文", "error", err)
		return nil, fmt.Errorf("创建事件失败: %w", err)
	}

	if title == "" {
		return nil, fmt.Errorf("事件标题不能为空")
	}

	year, month, _ := time.Now().Date()
	number, err := h.generateNumber(ctx, year, int(month))
	if err != nil {
		return nil, fmt.Errorf("创建事件失败: %w", err)
	}

	create := h.client.Incident.Create().
		SetTitle(title).
		SetDescription(description).
		SetStatus(common.IncidentStatusNew).
		SetIncidentNumber(number).
		SetReporterID(GetIntFromVars(variables, "reporter_id")).
		SetTenantID(tenantID)
	// 空字符串不能覆盖 schema 默认值（priority/severity/type 有枚举校验）
	if incidentType != "" {
		create.SetType(incidentType)
	}
	if priority != "" {
		create.SetPriority(priority)
	}
	if severity != "" {
		create.SetSeverity(severity)
	}
	incident, err := create.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("创建事件失败: %w", err)
	}

	h.logger.Infow("Incident created via BPMN", "incident_id", incident.ID, "title", title, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success:    true,
		Message:    fmt.Sprintf("事件 %d 已创建", incident.ID),
		OutputVars: map[string]interface{}{"incident_id": incident.ID, "incident_number": incident.IncidentNumber, "tenant_id": tenantID},
	}, nil
}

// assignIncident 分配事件
//
// 与 ticket_handler.assignTicket 对齐：没有处理人就不能写库。
// 此前这里直接 SetAssigneeID(assigneeID)，而 assignee_id 在 incident schema 里是
// Optional 的普通 int 列——传 0 会真的把 assignee_id 写成 0（一个不存在的用户），
// 库不报错、页面上却显示「已分配给某人」，是比报错更难查的坏数据。
// 本代码库没有自动派单实现（无 auto-assign 服务），「自动分配」节点必须有外部
// 传入的 assignee_id 才能落地；拿不到就明确失败并指出缺哪个变量。
//
// 状态机守卫：终态事件拒绝改写；处理人必须同租户且启用；目标状态 assigned 仅在
// 状态机允许时写入，非法迁移保留当前状态（如 in_progress 不应回退为 assigned）；
// 写入走版本 CAS。
func (h *IncidentServiceTaskHandler) assignIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	const action = "assign_incident"
	incidentID := GetIntFromVars(variables, "incident_id")
	assigneeID := GetIntFromVars(variables, "assignee_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("分配事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "分配事件")
	if err != nil {
		return nil, err
	}

	// 没传处理人时沿用事件当前处理人（可能是受理时已指派的），仍然没有才失败。
	if assigneeID <= 0 && inc.AssigneeID > 0 {
		assigneeID = inc.AssigneeID
	}
	if assigneeID <= 0 {
		return nil, fmt.Errorf(
			"分配事件失败: 未指定处理人（incident_id=%d, tenant=%d）："+
				"请在触发流程时通过 variables.assignee_id 传入处理人，或改用 userTask 让人工分配",
			incidentID, tenantID,
		)
	}
	if err := h.validateIncidentAssignee(ctx, assigneeID, tenantID, "分配事件"); err != nil {
		return nil, err
	}

	targetStatus, changed := statusAfterIncidentTransition(inc, common.IncidentStatusAssigned)
	if !changed {
		h.logger.Infow("Incident assign keeps current status (illegal transition to assigned)",
			"incident_id", incidentID, "current_status", inc.Status, "tenant_id", tenantID)
	}
	if err := h.updateIncidentWithCAS(ctx, inc, "分配事件", func(u *ent.IncidentUpdate) {
		u.SetAssigneeID(assigneeID)
		if changed {
			u.SetStatus(targetStatus)
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident assigned via BPMN", "incident_id", incidentID, "assignee_id", assigneeID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已分配给用户 %d", incidentID, assigneeID),
	}, nil
}

// escalateIncident 升级事件
//
// 终态事件拒绝升级；升级级别必须严格递增；状态 escalated 仅在状态机允许时写入，
// 非法迁移（如 new）保留原状态但升级级别/时间仍真实落库（与 HTTP EscalateIncident 对齐），
// 写入走版本 CAS。
func (h *IncidentServiceTaskHandler) escalateIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	escalationLevel := GetIntFromVars(variables, "escalation_level")
	reason, _ := variables["escalation_reason"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("升级事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "升级事件")
	if err != nil {
		return nil, err
	}
	// 与 HTTP EscalateIncident 同口径：已解决事件视为不可升级，必须先重新打开。
	// 否则升级字段会在 resolved 事件上继续变化，与 HTTP 拒绝语义不一致。
	if inc.Status == common.IncidentStatusResolved {
		return nil, fmt.Errorf("升级事件失败: 事件 %d 已解决，禁止通过服务任务升级", incidentID)
	}

	newLevel := escalationLevel
	if newLevel <= 0 {
		newLevel = inc.EscalationLevel + 1
	}
	if newLevel <= inc.EscalationLevel {
		return nil, fmt.Errorf("升级事件失败: 升级级别 %d 必须大于当前级别 %d (incident=%d)", newLevel, inc.EscalationLevel, incidentID)
	}
	targetStatus, changed := statusAfterIncidentTransition(inc, common.IncidentStatusEscalated)
	if !changed {
		h.logger.Infow("Incident escalate keeps current status (illegal transition to escalated)",
			"incident_id", incidentID, "current_status", inc.Status, "tenant_id", tenantID)
	}

	now := time.Now()
	if err := h.updateIncidentWithCAS(ctx, inc, "升级事件", func(u *ent.IncidentUpdate) {
		u.SetEscalationLevel(newLevel).
			SetEscalatedAt(now).
			SetUpdatedAt(now)
		if changed {
			u.SetStatus(targetStatus)
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident escalated via BPMN",
		"incident_id", incidentID, "escalation_level", newLevel, "reason", reason, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已升级到第 %d 级", incidentID, newLevel),
	}, nil
}

// resolveIncident 解决事件
func (h *IncidentServiceTaskHandler) resolveIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	resolution, _ := variables["resolution"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("解决事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "解决事件")
	if err != nil {
		return nil, err
	}
	// 重放幂等：已 resolved 时不再改写 resolved_at / version。
	if inc.Status == common.IncidentStatusResolved {
		return &dto.ServiceTaskResult{
			Success: true,
			Message: fmt.Sprintf("事件 %d 已解决: %s", incidentID, resolution),
		}, nil
	}
	if err := validateIncidentStatusTransition(inc, common.IncidentStatusResolved, "解决事件"); err != nil {
		return nil, err
	}

	now := time.Now()
	if err := h.updateIncidentWithCAS(ctx, inc, "解决事件", func(u *ent.IncidentUpdate) {
		u.SetStatus(common.IncidentStatusResolved).SetResolvedAt(now)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident resolved via BPMN", "incident_id", incidentID, "resolution", resolution, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已解决: %s", incidentID, resolution),
	}, nil
}

// closeIncident 关闭事件
func (h *IncidentServiceTaskHandler) closeIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	feedback, _ := variables["feedback"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("关闭事件失败: %w", err)
	}

	inc, err := h.getIncidentByIDWithTenant(ctx, incidentID, tenantID)
	if err != nil {
		return nil, err
	}
	// 已关闭：幂等成功且不改写 closed_at / version；已取消：终态拒绝。
	if inc.Status == common.IncidentStatusClosed {
		return &dto.ServiceTaskResult{
			Success: true,
			Message: fmt.Sprintf("事件 %d 已关闭", incidentID),
		}, nil
	}
	if err := validateIncidentStatusTransition(inc, common.IncidentStatusClosed, "关闭事件"); err != nil {
		return nil, err
	}

	now := time.Now()
	if err := h.updateIncidentWithCAS(ctx, inc, "关闭事件", func(u *ent.IncidentUpdate) {
		u.SetStatus(common.IncidentStatusClosed).SetClosedAt(now)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident closed via BPMN", "incident_id", incidentID, "feedback", feedback, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已关闭", incidentID),
	}, nil
}

// updateIncident 更新事件
func (h *IncidentServiceTaskHandler) updateIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("更新事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "更新事件")
	if err != nil {
		return nil, err
	}

	status, _ := variables["status"].(string)
	if status != "" {
		if !common.StatusValueAllowed("incidents", "status", status) {
			return nil, fmt.Errorf("更新事件失败: 非法事件状态 %q (incident=%d)", status, incidentID)
		}
		if status != inc.Status {
			// 解决/关闭是生命周期动作（有必填凭据与专用时间戳），不能经通用更新绕过。
			if status == common.IncidentStatusResolved || status == common.IncidentStatusClosed {
				return nil, fmt.Errorf("更新事件失败: 状态 %s 必须通过专用生命周期动作完成 (incident=%d)", status, incidentID)
			}
			// 与 HTTP rejectLifecycleStatusViaUpdate 同口径：已解决事件必须走重新打开
			// 生命周期（有权限守卫、SLA 与审计），不能经通用更新直接改状态。
			if inc.Status == common.IncidentStatusResolved {
				return nil, fmt.Errorf("更新事件失败: 已解决事件请使用重新打开操作恢复处理，不能直接修改状态 (incident=%d)", incidentID)
			}
			if !common.IsValidIncidentStatusTransition(inc.Status, status) {
				return nil, fmt.Errorf("更新事件失败: 非法事件状态转换 %s -> %s (incident=%d)", inc.Status, status, incidentID)
			}
		}
	}

	if err := h.updateIncidentWithCAS(ctx, inc, "更新事件", func(u *ent.IncidentUpdate) {
		if title, ok := variables["title"].(string); ok && title != "" {
			u.SetTitle(title)
		}
		if description, ok := variables["description"].(string); ok && description != "" {
			u.SetDescription(description)
		}
		if priority, ok := variables["priority"].(string); ok && priority != "" {
			u.SetPriority(priority)
		}
		if severity, ok := variables["severity"].(string); ok && severity != "" {
			u.SetSeverity(severity)
		}
		if status != "" && status != inc.Status {
			u.SetStatus(status)
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident updated via BPMN", "incident_id", incidentID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已更新", incidentID),
	}, nil
}

// acknowledgeIncident 确认事件
func (h *IncidentServiceTaskHandler) acknowledgeIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("确认事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "确认事件")
	if err != nil {
		return nil, err
	}
	if inc.Status == common.IncidentStatusAcknowledged {
		return &dto.ServiceTaskResult{
			Success: true,
			Message: fmt.Sprintf("事件 %d 已确认", incidentID),
		}, nil
	}
	if err := validateIncidentStatusTransition(inc, common.IncidentStatusAcknowledged, "确认事件"); err != nil {
		return nil, err
	}

	if err := h.updateIncidentWithCAS(ctx, inc, "确认事件", func(u *ent.IncidentUpdate) {
		u.SetStatus(common.IncidentStatusAcknowledged)
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident acknowledged via BPMN", "incident_id", incidentID, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已确认", incidentID),
	}, nil
}

// categorizeIncident 分类事件
//
// 分类的业务后置条件是写入 category/subcategory；状态 triaged 仅在状态机允许时写入，
// 不得从终态或非法来源硬编码改写（旧实现无条件 SetStatus(triaged) 绕过状态机）。
func (h *IncidentServiceTaskHandler) categorizeIncident(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	incidentID := GetIntFromVars(variables, "incident_id")
	category, _ := variables["category"].(string)
	subcategory, _ := variables["subcategory"].(string)
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("分类事件失败: %w", err)
	}

	inc, err := h.getWritableIncidentByIDWithTenant(ctx, incidentID, tenantID, "分类事件")
	if err != nil {
		return nil, err
	}

	targetStatus, changed := statusAfterIncidentTransition(inc, common.IncidentStatusTriaged)
	if !changed {
		h.logger.Infow("Incident categorize keeps current status (illegal transition to triaged)",
			"incident_id", incidentID, "current_status", inc.Status, "tenant_id", tenantID)
	}
	if err := h.updateIncidentWithCAS(ctx, inc, "分类事件", func(u *ent.IncidentUpdate) {
		if category != "" {
			u.SetCategory(category)
		}
		if subcategory != "" {
			u.SetSubcategory(subcategory)
		}
		if changed {
			u.SetStatus(targetStatus)
		}
	}); err != nil {
		return nil, err
	}

	h.logger.Infow("Incident categorized via BPMN",
		"incident_id", incidentID, "category", category, "subcategory", subcategory, "tenant_id", tenantID)

	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("事件 %d 已分类: %s/%s", incidentID, category, subcategory),
	}, nil
}

// Ensure IncidentServiceTaskHandler implements ServiceTaskHandlerInterface
var _ ServiceTaskHandlerInterface = (*IncidentServiceTaskHandler)(nil)
