package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketassignmentrule"

	"go.uber.org/zap"
)

// 规则域稳定错误语义（handler 据 sentinel 映射，修复 B9 Z1/Z2/Z3 钉点）：
//   - ErrAssignmentRuleNotFound：按租户谓词查不到规则（不存在或跨租户），
//     handler 映射 404/4004 —— 条件删除 0 行不再假装成功。
//   - ErrTestTicketNotFound：试运行时工单不存在或跨租户，handler 映射 404/4004
//     —— 此前 ticket.Get 无租户谓词，他租工单可被读取做匹配并回显动作。
//
// 定义已下沉到 dto 包；此处保留变量别名，使 service 公开 API 不变，
// 且 handler 与 service 判定的仍是同一个 error 实例（errors.Is 可命中包装链）。
var (
	ErrAssignmentRuleNotFound = dto.ErrAssignmentRuleNotFound
	ErrTestTicketNotFound     = dto.ErrTestTicketNotFound
)

// QA-0335：actions 是管理员经 HTTP 直接提交的 JSON，必须是可执行的固定形态。
// 写面校验与执行侧共用这一份判据，避免「保存 200、执行 panic」与两处口径漂移。
func validateAssignmentRuleActions(actions map[string]interface{}) error {
	const hint = "请修正规则动作配置后重试"
	actionType, _ := actions["type"].(string)
	value, exists := actions["value"]
	if !exists {
		return common.NewValidationError("分派规则动作配置无效：缺少 value；"+hint, nil)
	}
	switch actionType {
	case "user":
		if id, ok := ruleActionInt(value); !ok || id <= 0 {
			return common.NewValidationError("分派规则动作配置无效：value 必须是正整数用户 ID；"+hint, nil)
		}
	case "round_robin", "load_balance":
		ids, ok := ruleActionIntSlice(value)
		if !ok || len(ids) == 0 {
			return common.NewValidationError("分派规则动作配置无效：value 必须是非空的用户 ID 数组（如 [12,34]）；"+hint, nil)
		}
	default:
		return common.NewValidationError("分派规则动作配置无效：type 必须是 user / round_robin / load_balance 之一；"+hint, nil)
	}
	return nil
}

// ruleActionInt 接受 JSON 解码出来的 float64 与 Go 侧直接构造的 int，
// 同时拒绝小数（会静默截断工单责任人）与 JSON.Number 形式的脏值。
func ruleActionInt(value interface{}) (int, bool) {
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func ruleActionIntSlice(value interface{}) ([]int, bool) {
	raw, ok := value.([]interface{})
	if !ok {
		return nil, false
	}
	ids := make([]int, 0, len(raw))
	for _, item := range raw {
		id, ok := ruleActionInt(item)
		if !ok || id <= 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

type TicketAssignmentRuleService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

func NewTicketAssignmentRuleService(client *ent.Client, logger *zap.SugaredLogger) *TicketAssignmentRuleService {
	return &TicketAssignmentRuleService{
		client: client,
		logger: logger,
	}
}

// ListAssignmentRules 获取分配规则列表
func (s *TicketAssignmentRuleService) ListAssignmentRules(
	ctx context.Context,
	tenantID int,
) ([]*dto.AssignmentRuleResponse, error) {
	rules, err := s.client.TicketAssignmentRule.Query().
		Where(ticketassignmentrule.TenantID(tenantID)).
		Order(ent.Desc(ticketassignmentrule.FieldPriority)).
		Order(ent.Desc(ticketassignmentrule.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list assignment rules", "error", err)
		return nil, fmt.Errorf("failed to list assignment rules: %w", err)
	}

	responses := make([]*dto.AssignmentRuleResponse, 0, len(rules))
	for _, rule := range rules {
		responses = append(responses, s.toAssignmentRuleResponse(rule))
	}

	return responses, nil
}

// GetAssignmentRule 获取分配规则详情
func (s *TicketAssignmentRuleService) GetAssignmentRule(
	ctx context.Context,
	ruleID, tenantID int,
) (*dto.AssignmentRuleResponse, error) {
	rule, err := s.client.TicketAssignmentRule.Query().
		Where(
			ticketassignmentrule.ID(ruleID),
			ticketassignmentrule.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("assignment rule not found: %w", err)
	}

	return s.toAssignmentRuleResponse(rule), nil
}

// CreateAssignmentRule 创建分配规则
func (s *TicketAssignmentRuleService) CreateAssignmentRule(
	ctx context.Context,
	req *dto.CreateAssignmentRuleRequest,
	tenantID int,
) (*dto.AssignmentRuleResponse, error) {
	if err := validateAssignmentRuleActions(req.Actions); err != nil {
		return nil, err
	}
	rule, err := s.client.TicketAssignmentRule.Create().
		SetName(req.Name).
		SetNillableDescription(&req.Description).
		SetPriority(req.Priority).
		SetConditions(req.Conditions).
		SetActions(req.Actions).
		SetIsActive(req.IsActive).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create assignment rule", "error", err)
		return nil, fmt.Errorf("failed to create assignment rule: %w", err)
	}

	return s.toAssignmentRuleResponse(rule), nil
}

// UpdateAssignmentRule 更新分配规则
func (s *TicketAssignmentRuleService) UpdateAssignmentRule(
	ctx context.Context,
	ruleID int,
	req *dto.UpdateAssignmentRuleRequest,
	tenantID int,
) (*dto.AssignmentRuleResponse, error) {
	updateQuery := s.client.TicketAssignmentRule.UpdateOneID(ruleID).
		Where(ticketassignmentrule.TenantID(tenantID))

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
		if err := validateAssignmentRuleActions(req.Actions); err != nil {
			return nil, err
		}
		updateQuery.SetActions(req.Actions)
	}
	if req.IsActive != nil {
		updateQuery.SetIsActive(*req.IsActive)
	}

	rule, err := updateQuery.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update assignment rule", "error", err)
		return nil, fmt.Errorf("failed to update assignment rule: %w", err)
	}

	return s.toAssignmentRuleResponse(rule), nil
}

// DeleteAssignmentRule 删除分配规则
func (s *TicketAssignmentRuleService) DeleteAssignmentRule(
	ctx context.Context,
	ruleID, tenantID int,
) error {
	deleted, err := s.client.TicketAssignmentRule.Delete().
		Where(
			ticketassignmentrule.ID(ruleID),
			ticketassignmentrule.TenantID(tenantID),
		).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete assignment rule", "error", err)
		return fmt.Errorf("failed to delete assignment rule: %w", err)
	}
	// 条件删除影响行数为 0 视为 not-found，不得静默假装成功。
	if deleted == 0 {
		return ErrAssignmentRuleNotFound
	}

	return nil
}

// TestAssignmentRule 测试分配规则
func (s *TicketAssignmentRuleService) TestAssignmentRule(
	ctx context.Context,
	req *dto.TestAssignmentRuleRequest,
	tenantID int,
) (*dto.TestAssignmentRuleResponse, error) {
	// 获取规则（带租户谓词：跨租户与不存在同形 404，不读对端配置）
	rule, err := s.client.TicketAssignmentRule.Query().
		Where(
			ticketassignmentrule.ID(req.RuleID),
			ticketassignmentrule.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrAssignmentRuleNotFound
		}
		return nil, fmt.Errorf("get assignment rule: %w", err)
	}

	// 获取工单（带租户谓词：此前他租工单可被读取做匹配并回显动作回显面）
	ticketEntity, err := s.client.Ticket.Query().
		Where(
			ticket.ID(req.TicketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrTestTicketNotFound
		}
		return nil, fmt.Errorf("get ticket: %w", err)
	}

	// 检查规则是否匹配
	matched, reason := s.matchRule(ctx, rule, ticketEntity)
	if !matched {
		return &dto.TestAssignmentRuleResponse{
			Matched: false,
			Reason:  reason,
		}, nil
	}

	// 执行规则动作
	assignedTo, score, err := s.executeRuleAction(ctx, rule, ticketEntity)
	if err != nil {
		return &dto.TestAssignmentRuleResponse{
			Matched: true,
			Reason:  fmt.Sprintf("规则匹配，但执行失败: %v", err),
		}, nil
	}

	return &dto.TestAssignmentRuleResponse{
		Matched:    true,
		AssignedTo: assignedTo,
		Reason:     fmt.Sprintf("规则匹配成功，将分配给用户ID: %d", *assignedTo),
		Score:      score,
	}, nil
}

// matchRule 检查规则是否匹配工单
func (s *TicketAssignmentRuleService) matchRule(
	ctx context.Context,
	rule *ent.TicketAssignmentRule,
	ticketEntity *ent.Ticket,
) (bool, string) {
	if len(rule.Conditions) == 0 {
		return true, "无匹配条件，默认匹配"
	}

	for _, condition := range rule.Conditions {
		field, _ := condition["field"].(string)
		operator, _ := condition["operator"].(string)
		value := condition["value"]

		matched := false
		switch field {
		case "category_id":
			if ticketEntity.CategoryID > 0 {
				matched = s.compareValue(ticketEntity.CategoryID, operator, value)
			}
		case "priority":
			matched = s.compareValue(ticketEntity.Priority, operator, value)
		case "status":
			matched = s.compareValue(ticketEntity.Status, operator, value)
		case "department_id":
			if ticketEntity.DepartmentID > 0 {
				matched = s.compareValue(ticketEntity.DepartmentID, operator, value)
			}
		}

		if !matched {
			return false, fmt.Sprintf("条件不匹配: %s %s %v", field, operator, value)
		}
	}

	return true, "所有条件匹配"
}

// compareValue 比较值。
// conditions 经 JSON 解码，数字为 float64，而工单字段是 int / string；
// 直接 interface == 会因动态类型不同（int 3 != float64 3）恒为 false，
// 导致 category_id / department_id 的 equals 永不命中、not_equals 反向误判（QA-0499）。
// 数值先按数值比较（与 greater_than/less_than 共用 toFloat64 口径），其余按文本比较。
func (s *TicketAssignmentRuleService) compareValue(actual interface{}, operator string, expected interface{}) bool {
	switch operator {
	case "equals":
		return ruleConditionValuesEqual(actual, expected)
	case "not_equals":
		return !ruleConditionValuesEqual(actual, expected)
	case "contains":
		actualStr := fmt.Sprintf("%v", actual)
		expectedStr := fmt.Sprintf("%v", expected)
		return containsStringInRule(actualStr, expectedStr)
	case "greater_than":
		return compareNumbers(actual, expected) > 0
	case "less_than":
		return compareNumbers(actual, expected) < 0
	default:
		return false
	}
}

func ruleConditionValuesEqual(actual, expected interface{}) bool {
	if actual == nil || expected == nil {
		return actual == nil && expected == nil
	}
	if af, ok := toFloat64(actual); ok {
		if bf, ok2 := toFloat64(expected); ok2 {
			return af == bf
		}
	}
	return fmt.Sprintf("%v", actual) == fmt.Sprintf("%v", expected)
}

// ExecuteRuleAction 执行规则动作（公开方法）
func (s *TicketAssignmentRuleService) ExecuteRuleAction(
	ctx context.Context,
	rule *ent.TicketAssignmentRule,
	ticketEntity *ent.Ticket,
) (*int, float64, error) {
	return s.executeRuleAction(ctx, rule, ticketEntity)
}

// executeRuleAction 执行规则动作
func (s *TicketAssignmentRuleService) executeRuleAction(
	ctx context.Context,
	rule *ent.TicketAssignmentRule,
	ticketEntity *ent.Ticket,
) (*int, float64, error) {
	// 历史库里可能已有写面校验引入之前的坏配置：这里再校验一次，
	// 让试运行/自动分派返回可操作原因，而不是 panic 终止请求（QA-0335）。
	if err := validateAssignmentRuleActions(rule.Actions); err != nil {
		return nil, 0, err
	}
	actionType, _ := rule.Actions["type"].(string)
	actionValue := rule.Actions["value"]

	switch actionType {
	case "user":
		uid, _ := ruleActionInt(actionValue)
		return &uid, 1.0, nil
	case "round_robin":
		users, _ := ruleActionIntSlice(actionValue)
		// 轮询分配：以规则执行次数取模；写入侧已保证非空且全为正整数。
		idx := rule.ExecutionCount % len(users)
		uid := users[idx]
		return &uid, 1.0, nil
	case "load_balance":
		users, _ := ruleActionIntSlice(actionValue)
		// 模拟负载均衡：以时间取模（实际应查询用户当前负载）。
		idx := time.Now().Unix() % int64(len(users))
		uid := users[idx]
		return &uid, 1.0, nil
	default:
		return nil, 0, fmt.Errorf("unknown action type: %s", actionType)
	}
}

// toAssignmentRuleResponse 转换为响应DTO
func (s *TicketAssignmentRuleService) toAssignmentRuleResponse(rule *ent.TicketAssignmentRule) *dto.AssignmentRuleResponse {
	resp := &dto.AssignmentRuleResponse{
		ID:             rule.ID,
		Name:           rule.Name,
		Description:    rule.Description,
		Priority:       rule.Priority,
		Conditions:     rule.Conditions,
		Actions:        rule.Actions,
		IsActive:       rule.IsActive,
		ExecutionCount: rule.ExecutionCount,
		CreatedAt:      rule.CreatedAt.Format(time.RFC3339),
		UpdatedAt:      rule.UpdatedAt.Format(time.RFC3339),
	}

	if !rule.LastExecutedAt.IsZero() {
		lastExecutedAt := rule.LastExecutedAt.Format(time.RFC3339)
		resp.LastExecutedAt = &lastExecutedAt
	}

	return resp
}

// 辅助函数
func containsStringInRule(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 || containsHelperInRule(s, substr))
}

func containsHelperInRule(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func compareNumbers(a, b interface{}) int {
	af, ok1 := toFloat64(a)
	bf, ok2 := toFloat64(b)
	if !ok1 || !ok2 {
		return 0
	}
	if af > bf {
		return 1
	} else if af < bf {
		return -1
	}
	return 0
}

func toFloat64(v interface{}) (float64, bool) {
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
