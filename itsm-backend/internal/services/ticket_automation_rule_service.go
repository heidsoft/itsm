package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketautomationrule"
	"itsm-backend/ent/ticketcategory"
	"itsm-backend/ent/user"
	ticketrepo "itsm-backend/repository/ticket"

	"go.uber.org/zap"
)

type TicketAutomationRuleService struct {
	client              *ent.Client
	logger              *zap.SugaredLogger
	ticketService       *TicketService
	assignmentService   *TicketAssignmentService
	notificationService *TicketNotificationService
}

func NewTicketAutomationRuleService(
	client *ent.Client,
	logger *zap.SugaredLogger,
) *TicketAutomationRuleService {
	return &TicketAutomationRuleService{
		client: client,
		logger: logger,
	}
}

// 创建和更新响应使用与列表相同的租户、软删除条件。
func (s *TicketAutomationRuleService) scopedCreator(ctx context.Context, creatorID, tenantID int) (*ent.User, error) {
	if creatorID <= 0 || tenantID <= 0 {
		return nil, nil
	}
	u, err := s.client.User.Query().Where(user.ID(creatorID), user.TenantID(tenantID), user.DeletedAtIsNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return u, err
}

// SetTicketService 设置工单服务（用于依赖注入）
func (s *TicketAutomationRuleService) SetTicketService(ticketService *TicketService) {
	s.ticketService = ticketService
}

// SetAssignmentService 设置分配服务（用于依赖注入）
func (s *TicketAutomationRuleService) SetAssignmentService(assignmentService *TicketAssignmentService) {
	s.assignmentService = assignmentService
}

// SetNotificationService 设置通知服务（用于依赖注入）
func (s *TicketAutomationRuleService) SetNotificationService(notificationService *TicketNotificationService) {
	s.notificationService = notificationService
}

// ListAutomationRules 获取自动化规则列表
func (s *TicketAutomationRuleService) ListAutomationRules(
	ctx context.Context,
	tenantID int,
) ([]*dto.AutomationRuleResponse, error) {
	if tenantID <= 0 {
		return nil, common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	rules, err := s.client.TicketAutomationRule.Query().
		Where(ticketautomationrule.TenantID(tenantID)).
		Order(ent.Desc(ticketautomationrule.FieldPriority)).
		Order(ent.Desc(ticketautomationrule.FieldCreatedAt)).
		WithCreator(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID), user.DeletedAtIsNil()) }).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list automation rules", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to list automation rules: %w", err)
	}

	responses := make([]*dto.AutomationRuleResponse, 0, len(rules))
	for _, rule := range rules {
		responses = append(responses, dto.ToAutomationRuleResponse(rule, rule.Edges.Creator))
	}

	return responses, nil
}

// GetAutomationRule 获取自动化规则详情
func (s *TicketAutomationRuleService) GetAutomationRule(
	ctx context.Context,
	ruleID, tenantID int,
) (*dto.AutomationRuleResponse, error) {
	if tenantID <= 0 {
		return nil, common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	rule, err := s.client.TicketAutomationRule.Query().
		Where(
			ticketautomationrule.ID(ruleID),
			ticketautomationrule.TenantID(tenantID),
		).
		WithCreator(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID), user.DeletedAtIsNil()) }).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("automation rule not found: %w", err)
	}

	return dto.ToAutomationRuleResponse(rule, rule.Edges.Creator), nil
}

// CreateAutomationRule 创建自动化规则
func (s *TicketAutomationRuleService) CreateAutomationRule(
	ctx context.Context,
	req *dto.CreateAutomationRuleRequest,
	userID, tenantID int,
) (*dto.AutomationRuleResponse, error) {
	if tenantID <= 0 {
		return nil, common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	s.logger.Infow("Creating automation rule", "name", req.Name, "user_id", userID, "tenant_id", tenantID)

	if err := validateAutomationActionParams(req.Actions); err != nil {
		return nil, err
	}

	creator, err := s.scopedCreator(ctx, userID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("resolve automation creator: %w", err)
	}
	if creator == nil || !creator.Active {
		return nil, common.NewBusinessError(common.ForbiddenCode, "当前用户无权在此租户创建规则", "")
	}

	rule, err := s.client.TicketAutomationRule.Create().
		SetName(req.Name).
		SetNillableDescription(req.Description).
		SetPriority(req.Priority).
		SetConditions(req.Conditions).
		SetActions(req.Actions).
		SetIsActive(req.IsActive).
		SetCreatedBy(userID).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create automation rule", "error", err)
		return nil, fmt.Errorf("failed to create automation rule: %w", err)
	}

	return dto.ToAutomationRuleResponse(rule, creator), nil
}

// UpdateAutomationRule 更新自动化规则
func (s *TicketAutomationRuleService) UpdateAutomationRule(
	ctx context.Context,
	ruleID int,
	req *dto.UpdateAutomationRuleRequest,
	tenantID int,
) (*dto.AutomationRuleResponse, error) {
	if tenantID <= 0 {
		return nil, common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	s.logger.Infow("Updating automation rule", "rule_id", ruleID, "tenant_id", tenantID)

	if req.Actions != nil {
		if err := validateAutomationActionParams(req.Actions); err != nil {
			return nil, err
		}
	}

	updateQuery := s.client.TicketAutomationRule.UpdateOneID(ruleID).
		Where(ticketautomationrule.TenantID(tenantID))

	if req.Name != nil {
		updateQuery.SetName(*req.Name)
	}
	if req.Description != nil {
		updateQuery.SetNillableDescription(req.Description)
	}
	if req.Priority != nil {
		updateQuery.SetPriority(*req.Priority)
	}
	if req.Conditions != nil {
		updateQuery.SetConditions(req.Conditions)
	}
	if req.Actions != nil {
		updateQuery.SetActions(req.Actions)
	}
	if req.IsActive != nil {
		updateQuery.SetIsActive(*req.IsActive)
	}

	updateQuery.SetUpdatedAt(time.Now())

	updatedRule, err := updateQuery.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update automation rule", "error", err)
		return nil, fmt.Errorf("failed to update automation rule: %w", err)
	}

	creator, lookupErr := s.scopedCreator(ctx, updatedRule.CreatedBy, tenantID)
	if lookupErr != nil {
		s.logger.Warnw("failed to resolve creator after update", "tenant_id", tenantID, "error", lookupErr)
	}
	return dto.ToAutomationRuleResponse(updatedRule, creator), nil
}

// DeleteAutomationRule 删除自动化规则
func (s *TicketAutomationRuleService) DeleteAutomationRule(
	ctx context.Context,
	ruleID, tenantID int,
) error {
	if tenantID <= 0 {
		return common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	s.logger.Infow("Deleting automation rule", "rule_id", ruleID, "tenant_id", tenantID)

	err := s.client.TicketAutomationRule.DeleteOneID(ruleID).
		Where(ticketautomationrule.TenantID(tenantID)).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete automation rule", "error", err)
		return fmt.Errorf("failed to delete automation rule: %w", err)
	}

	return nil
}

// TestAutomationRule 测试自动化规则
func (s *TicketAutomationRuleService) TestAutomationRule(
	ctx context.Context,
	req *dto.TestAutomationRuleRequest,
	tenantID int,
) (*dto.TestAutomationRuleResponse, error) {
	if tenantID <= 0 {
		return nil, common.NewBusinessError(common.AuthFailedCode, "缺少有效租户上下文", "")
	}
	s.logger.Infow("Testing automation rule", "rule_id", req.RuleID, "ticket_id", req.TicketID)

	// 获取规则
	rule, err := s.client.TicketAutomationRule.Query().
		Where(
			ticketautomationrule.ID(req.RuleID),
			ticketautomationrule.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("automation rule not found: %w", err)
	}

	// 获取工单
	ticketEntity, err := s.client.Ticket.Query().
		Where(
			ticket.ID(req.TicketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}

	// 评估条件
	matched, reason := s.evaluateConditions(ctx, rule.Conditions, ticketEntity)
	if !matched {
		return &dto.TestAutomationRuleResponse{
			Matched: false,
			Reason:  reason,
		}, nil
	}

	// 如果匹配，返回将执行的动作
	actionDescriptions := s.getActionDescriptions(rule.Actions)
	return &dto.TestAutomationRuleResponse{
		Matched: true,
		Actions: actionDescriptions,
		Reason:  "规则条件匹配，将执行以下动作",
	}, nil
}

// ExecuteRulesForTicket 为工单执行所有适用的规则
func (s *TicketAutomationRuleService) ExecuteRulesForTicket(
	ctx context.Context,
	ticketID, tenantID int,
) error {
	s.logger.Infow("Executing automation rules for ticket", "ticket_id", ticketID, "tenant_id", tenantID)

	// 获取工单
	ticketEntity, err := s.client.Ticket.Get(ctx, ticketID)
	if err != nil {
		return fmt.Errorf("ticket not found: %w", err)
	}

	if ticketEntity.TenantID != tenantID {
		return fmt.Errorf("ticket not found")
	}

	// 获取所有激活的规则，按优先级排序
	rules, err := s.client.TicketAutomationRule.Query().
		Where(
			ticketautomationrule.TenantID(tenantID),
			ticketautomationrule.IsActive(true),
		).
		Order(ent.Desc(ticketautomationrule.FieldPriority)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get automation rules", "error", err)
		return fmt.Errorf("failed to get automation rules: %w", err)
	}

	// 执行每个规则
	// 单条规则动作失败不得伪装成功：不累计执行次数、不打印已执行日志，
	// 但继续执行其他规则，最终把失败规则汇总为错误上抛。
	var ruleErrs []error
	for _, rule := range rules {
		matched, _ := s.evaluateConditions(ctx, rule.Conditions, ticketEntity)
		if matched {
			if err := s.executeActions(ctx, rule, ticketEntity); err != nil {
				s.logger.Warnw("Failed to execute rule actions", "error", err, "rule_id", rule.ID)
				ruleErrs = append(ruleErrs, fmt.Errorf("rule %d (%s): %w", rule.ID, rule.Name, err))
				// 继续执行其他规则，不中断
				continue
			}

			// 更新规则执行统计
			now := time.Now()
			_, err = s.client.TicketAutomationRule.UpdateOneID(rule.ID).
				AddExecutionCount(1).
				SetLastExecutedAt(now).
				Save(ctx)
			if err != nil {
				s.logger.Warnw("Failed to update rule execution count", "error", err)
			}

			// 记录执行日志
			s.logger.Infow("Automation rule executed", "rule_id", rule.ID, "rule_name", rule.Name, "ticket_id", ticketID)

			// 重载工单：本条规则可能已改变状态/优先级/处理人，
			// 后续规则的条件评估必须基于最新数据而不是过期快照。
			if refreshed, rerr := s.client.Ticket.Query().
				Where(
					ticket.ID(ticketID),
					ticket.TenantIDEQ(tenantID),
					ticket.DeletedAtIsNil(),
				).
				Only(ctx); rerr == nil {
				ticketEntity = refreshed
			} else {
				s.logger.Warnw("Failed to reload ticket after rule execution", "error", rerr, "ticket_id", ticketID)
			}
		}
	}

	return errors.Join(ruleErrs...)
}

// evaluateConditions 评估规则条件
func (s *TicketAutomationRuleService) evaluateConditions(
	ctx context.Context,
	conditions []map[string]interface{},
	ticketEntity *ent.Ticket,
) (bool, string) {
	if len(conditions) == 0 {
		return true, "无条件（总是匹配）"
	}

	for _, condition := range conditions {
		field, ok := condition["field"].(string)
		if !ok {
			continue
		}

		operator, _ := condition["operator"].(string)
		value := condition["value"]

		matched := s.evaluateCondition(field, operator, value, ticketEntity)
		if !matched {
			return false, fmt.Sprintf("条件不匹配: %s %s %v", field, operator, value)
		}
	}

	return true, "所有条件匹配"
}

// evaluateCondition 评估单个条件
func (s *TicketAutomationRuleService) evaluateCondition(
	field, operator string,
	value interface{},
	ticketEntity *ent.Ticket,
) bool {
	var fieldValue interface{}

	switch field {
	case "status":
		fieldValue = ticketEntity.Status
	case "priority":
		fieldValue = ticketEntity.Priority
	case "category_id":
		fieldValue = ticketEntity.CategoryID
	case "department_id":
		fieldValue = ticketEntity.DepartmentID
	case "requester_id":
		fieldValue = ticketEntity.RequesterID
	case "assignee_id":
		fieldValue = ticketEntity.AssigneeID
	default:
		return false
	}

	return s.compareValues(fieldValue, operator, value)
}

// compareValues 比较值
func (s *TicketAutomationRuleService) compareValues(fieldValue interface{}, operator string, conditionValue interface{}) bool {
	switch operator {
	case "equals":
		return fmt.Sprintf("%v", fieldValue) == fmt.Sprintf("%v", conditionValue)
	case "not_equals":
		return fmt.Sprintf("%v", fieldValue) != fmt.Sprintf("%v", conditionValue)
	case "contains":
		fieldStr := fmt.Sprintf("%v", fieldValue)
		valueStr := fmt.Sprintf("%v", conditionValue)
		return strings.Contains(fieldStr, valueStr)
	case "in":
		if arr, ok := conditionValue.([]interface{}); ok {
			for _, v := range arr {
				if fmt.Sprintf("%v", fieldValue) == fmt.Sprintf("%v", v) {
					return true
				}
			}
		}
		return false
	case "not_in":
		if arr, ok := conditionValue.([]interface{}); ok {
			for _, v := range arr {
				if fmt.Sprintf("%v", fieldValue) == fmt.Sprintf("%v", v) {
					return false
				}
			}
		}
		return true
	case "greater_than":
		return s.compareNumbersAuto(fieldValue, conditionValue) > 0
	case "less_than":
		return s.compareNumbersAuto(fieldValue, conditionValue) < 0
	default:
		return false
	}
}

// executeActions 执行规则动作
func (s *TicketAutomationRuleService) executeActions(
	ctx context.Context,
	rule *ent.TicketAutomationRule,
	ticketEntity *ent.Ticket,
) error {
	var actionErrs []error
	for _, action := range rule.Actions {
		actionType, ok := action["type"].(string)
		if !ok {
			continue
		}

		switch actionType {
		case "set_category":
			// 分类归属以工单租户为权威：跨租分类、悬空主键、非法动作值一律拒绝写入，
			// 并作为动作失败上抛（不得静默成功、不得计入规则执行次数）。
			categoryID, ok := automationActionInt(action["category_id"])
			if !ok || categoryID <= 0 {
				s.logger.Warnw("Skip automation set_category: invalid category id",
					"errorClass", "invalid_category",
					"rule_id", rule.ID, "ticket_id", ticketEntity.ID,
					"category_id", action["category_id"])
				actionErrs = append(actionErrs, common.NewTerminalError(fmt.Errorf("set_category 动作缺少合法 category_id")))
				continue
			}
			exists, err := s.client.TicketCategory.Query().
				Where(
					ticketcategory.IDEQ(categoryID),
					ticketcategory.TenantIDEQ(ticketEntity.TenantID),
				).
				Exist(ctx)
			if err != nil {
				actionErrs = append(actionErrs, fmt.Errorf("校验分类 %d 归属失败: %w", categoryID, err))
				continue
			}
			if !exists {
				s.logger.Warnw("Skip automation set_category: category not in tenant",
					"errorClass", "invalid_category",
					"rule_id", rule.ID, "ticket_id", ticketEntity.ID,
					"category_id", categoryID, "tenant_id", ticketEntity.TenantID)
				actionErrs = append(actionErrs, common.NewTerminalError(fmt.Errorf("分类 %d 不存在或不属于租户 %d", categoryID, ticketEntity.TenantID)))
				continue
			}
			affected, err := s.client.Ticket.Update().
				Where(
					ticket.ID(ticketEntity.ID),
					ticket.TenantIDEQ(ticketEntity.TenantID),
					ticket.DeletedAtIsNil(),
				).
				SetCategoryID(categoryID).
				Save(ctx)
			if err != nil {
				actionErrs = append(actionErrs, fmt.Errorf("更新工单分类失败: %w", err))
				continue
			}
			if affected == 0 {
				actionErrs = append(actionErrs, fmt.Errorf("工单 %d 不存在或不属于租户 %d", ticketEntity.ID, ticketEntity.TenantID))
			}

		case "set_priority":
			// 优先级是 SLA 档位绑定与升档阶梯的输入，词表外取值必须拒绝写入并作为动作
			// 失败上抛（与 set_category 同口径）：不得静默成功、不得计入执行次数。
			priority, ok := action["priority"].(string)
			if !ok || !isAutomationPriority(priority) {
				s.logger.Warnw("Skip automation set_priority: invalid priority",
					"errorClass", "invalid_priority",
					"rule_id", rule.ID, "ticket_id", ticketEntity.ID,
					"priority", action["priority"])
				actionErrs = append(actionErrs, common.NewTerminalError(automationPriorityError()))
				continue
			}
			affected, err := s.client.Ticket.Update().
				Where(
					ticket.ID(ticketEntity.ID),
					ticket.TenantIDEQ(ticketEntity.TenantID),
					ticket.DeletedAtIsNil(),
				).
				SetPriority(priority).
				Save(ctx)
			if err != nil {
				actionErrs = append(actionErrs, fmt.Errorf("更新工单优先级失败: %w", err))
				continue
			}
			if affected == 0 {
				actionErrs = append(actionErrs, fmt.Errorf("工单 %d 不存在或不属于租户 %d", ticketEntity.ID, ticketEntity.TenantID))
			}

		case "assign":
			if userID, ok := action["user_id"].(float64); ok {
				targetID := int(userID)
				// 目标必须存在、属于同一租户且活跃：跨租户/停用账号不得被指派。
				exists, err := s.client.User.Query().
					Where(
						user.IDEQ(targetID),
						user.TenantIDEQ(ticketEntity.TenantID),
						user.ActiveEQ(true),
					).
					Exist(ctx)
				if err != nil {
					s.logger.Warnw("Failed to validate assign target", "error", err,
						"ticket_id", ticketEntity.ID, "target_user_id", targetID)
					continue
				}
				if !exists {
					s.logger.Warnw("Skip automation assign: target user invalid",
						"errorClass", "invalid_assignee",
						"ticket_id", ticketEntity.ID, "target_user_id", targetID,
						"tenant_id", ticketEntity.TenantID)
					continue
				}
				_, err = s.client.Ticket.UpdateOneID(ticketEntity.ID).
					SetAssigneeID(targetID).
					Save(ctx)
				if err != nil {
					s.logger.Warnw("Failed to assign ticket", "error", err)
				}
			}

		case "auto_assign":
			if s.assignmentService != nil {
				var categoryID *int
				if ticketEntity.CategoryID > 0 {
					categoryID = &ticketEntity.CategoryID
				}
				_, err := s.assignmentService.AssignTicket(ctx, &AssignmentRequest{
					TicketID:   ticketEntity.ID,
					CategoryID: categoryID,
					Priority:   ticketEntity.Priority,
					TenantID:   ticketEntity.TenantID,
					AutoAssign: true,
				})
				if err != nil {
					s.logger.Warnw("Failed to auto assign ticket", "error", err)
				}
			}

		case "escalate":
			// 升级优先级
			priorityMap := map[string]string{
				"low":    "medium",
				"medium": "high",
				"high":   "urgent",
				"urgent": "urgent",
			}
			if newPriority, ok := priorityMap[ticketEntity.Priority]; ok {
				_, err := s.client.Ticket.UpdateOneID(ticketEntity.ID).
					SetPriority(newPriority).
					Save(ctx)
				if err != nil {
					s.logger.Warnw("Failed to escalate ticket", "error", err)
				}
			}

		case "send_notification":
			if s.notificationService != nil {
				content, _ := action["content"].(string)
				userIDs := []int{ticketEntity.RequesterID}
				if ticketEntity.AssigneeID > 0 {
					userIDs = append(userIDs, ticketEntity.AssigneeID)
				}
				if err := s.notificationService.SendNotification(ctx, ticketEntity.ID, &dto.SendTicketNotificationRequest{
					UserIDs:        userIDs,
					Type:           "automation",
					Channel:        "in_app",
					Content:        content,
					IdempotencyKey: fmt.Sprintf("ticket:%d:automation-rule:%d", ticketEntity.ID, rule.ID),
				}, ticketEntity.TenantID); err != nil {
					s.logger.Warnw("failed to send automation notification", "error", err, "ticket_id", ticketEntity.ID)
				}
			}

		case "set_status":
			if status, ok := action["status"].(string); ok {
				if err := s.applyStatusAction(ctx, rule, ticketEntity.ID, ticketEntity.TenantID, status); err != nil {
					s.logger.Warnw("Failed to apply automation status action", "error", err,
						"rule_id", rule.ID, "ticket_id", ticketEntity.ID, "target_status", status)
				}
			}
		}
	}

	return errors.Join(actionErrs...)
}

// automationPriorityValues 是自动化动作允许写入的工单优先级词表，取自领域枚举
// repository/ticket 的 Priority 常量，与 dto/ticket_dto.go 的
// oneof=low medium high critical urgent 一致。ent/schema/ticket.go 的 priority 是
// 自由字符串（无枚举约束），因此词表只能由应用层守住。
func automationPriorityValues() []string {
	return []string{
		string(ticketrepo.PriorityLow),
		string(ticketrepo.PriorityMedium),
		string(ticketrepo.PriorityHigh),
		string(ticketrepo.PriorityUrgent),
		string(ticketrepo.PriorityCritical),
	}
}

func isAutomationPriority(v string) bool {
	for _, allowed := range automationPriorityValues() {
		if v == allowed {
			return true
		}
	}
	return false
}

func automationPriorityError() error {
	return fmt.Errorf("自动化动作 set_priority 的 priority 取值非法，可用值：%s",
		strings.Join(automationPriorityValues(), "/"))
}

// validateAutomationActionParams 是写面与执行面共用的唯一判据：落库前拒绝执行侧
// 无法兑现的动作参数，否则坏规则会以 200 存下、在执行期静默失效。
// 只校验执行侧已实现的参数，未知动作类型保持既有行为（不在此缺陷范围）。
func validateAutomationActionParams(actions []map[string]interface{}) error {
	for _, action := range actions {
		actionType, ok := action["type"].(string)
		if !ok || actionType != "set_priority" {
			continue
		}
		priority, ok := action["priority"].(string)
		if !ok || !isAutomationPriority(priority) {
			return common.NewBadRequestError(automationPriorityError().Error(), nil)
		}
	}
	return nil
}

// automationActionInt 解析规则动作中的整数参数（JSON 解码为 float64，代码构造可能为 int）。
func automationActionInt(v interface{}) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// applyStatusAction 自动化 set_status 必须走与人工流转相同的权威状态机：
// 非法迁移拒绝、resolved 必须携带解决方案、同状态幂等跳过、乐观锁 CAS
// 与完整时间戳语义（前端禁用按钮不是状态机）。全部业务拒绝记 Warn 并
// 中止该动作（不中断其它规则）；仅真实 DB 故障返回 error。
func (s *TicketAutomationRuleService) applyStatusAction(
	ctx context.Context,
	rule *ent.TicketAutomationRule,
	ticketID, tenantID int,
	status string,
) error {
	current, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantIDEQ(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("加载工单失败: %w", err)
	}

	if !common.IsValidTicketStatusTransition(current.Status, status) {
		s.logger.Warnw("Skip automation set_status: illegal transition",
			"errorClass", "invalid_status_transition",
			"rule_id", rule.ID, "ticket_id", ticketID,
			"current_status", current.Status, "target_status", status)
		return nil
	}
	if status == common.TicketStatusResolved && strings.TrimSpace(current.Resolution) == "" {
		s.logger.Warnw("Skip automation set_status: resolution required",
			"errorClass", "resolution_required",
			"rule_id", rule.ID, "ticket_id", ticketID)
		return nil
	}
	if current.Status == status {
		return nil
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	updater := tx.Ticket.Update().
		Where(
			ticket.ID(ticketID),
			ticket.TenantIDEQ(tenantID),
			ticket.DeletedAtIsNil(),
			ticket.VersionEQ(current.Version),
		).
		SetStatus(status).
		SetVersion(current.Version + 1).
		SetUpdatedAt(time.Now())
	switch status {
	case common.TicketStatusResolved:
		updater = updater.SetResolvedAt(time.Now()).ClearClosedAt()
	case common.TicketStatusClosed:
		updater = updater.SetClosedAt(time.Now())
	default:
		updater = updater.ClearResolvedAt().ClearClosedAt()
	}
	affected, err := updater.Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		s.logger.Warnw("Skip automation set_status: version conflict",
			"errorClass", "version_conflict",
			"rule_id", rule.ID, "ticket_id", ticketID)
		return nil
	}

	auditBody, _ := json.Marshal(map[string]interface{}{
		"ruleId":         rule.ID,
		"ruleName":       rule.Name,
		"ticketId":       ticketID,
		"previousStatus": current.Status,
		"newStatus":      status,
	})
	body := string(auditBody)
	if _, err := tx.AuditLog.Create().
		SetTenantID(tenantID).
		SetUserID(rule.CreatedBy).
		SetResource(fmt.Sprintf("ticket:%d", ticketID)).
		SetAction("automation_set_status").
		SetPath(fmt.Sprintf("service://tickets/%d/automation-status", ticketID)).
		SetMethod("DOMAIN").
		SetStatusCode(0).
		SetNillableRequestBody(&body).
		Save(ctx); err != nil {
		return fmt.Errorf("记录自动化状态变更审计失败: %w", err)
	}

	return tx.Commit()
}

// getActionDescriptions 获取动作描述
func (s *TicketAutomationRuleService) getActionDescriptions(actions []map[string]interface{}) []string {
	descriptions := make([]string, 0, len(actions))
	for _, action := range actions {
		actionType, _ := action["type"].(string)
		switch actionType {
		case "set_category":
			descriptions = append(descriptions, "设置分类")
		case "set_priority":
			descriptions = append(descriptions, "设置优先级")
		case "assign":
			descriptions = append(descriptions, "分配给用户")
		case "auto_assign":
			descriptions = append(descriptions, "自动分配")
		case "escalate":
			descriptions = append(descriptions, "升级优先级")
		case "send_notification":
			descriptions = append(descriptions, "发送通知")
		case "set_status":
			descriptions = append(descriptions, "设置状态")
		default:
			descriptions = append(descriptions, fmt.Sprintf("执行动作: %s", actionType))
		}
	}
	return descriptions
}

// compareNumbersAuto 比较数字
func (s *TicketAutomationRuleService) compareNumbersAuto(a, b interface{}) int {
	af, ok1 := s.toFloat64Auto(a)
	bf, ok2 := s.toFloat64Auto(b)
	if !ok1 || !ok2 {
		return 0
	}
	if af > bf {
		return 1
	}
	if af < bf {
		return -1
	}
	return 0
}

// toFloat64Auto 转换为float64
func (s *TicketAutomationRuleService) toFloat64Auto(v interface{}) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case float32:
		return float64(val), true
	case int:
		return float64(val), true
	case int32:
		return float64(val), true
	case int64:
		return float64(val), true
	default:
		return 0, false
	}
}
