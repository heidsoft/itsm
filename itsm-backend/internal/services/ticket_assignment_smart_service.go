package service

// test-coverage-guard: skip
// 分配推荐通过 handler 层集成测试覆盖（assignment_smart handler_test.go）。

import (
	"context"
	"fmt"
	"sort"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketassignmentrule"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

type TicketAssignmentSmartService struct {
	client            *ent.Client
	logger            *zap.SugaredLogger
	assignmentService *TicketAssignmentService
	ruleService       *TicketAssignmentRuleService
}

func NewTicketAssignmentSmartService(
	client *ent.Client,
	logger *zap.SugaredLogger,
	assignmentService *TicketAssignmentService,
	ruleService *TicketAssignmentRuleService,
) *TicketAssignmentSmartService {
	return &TicketAssignmentSmartService{
		client:            client,
		logger:            logger,
		assignmentService: assignmentService,
		ruleService:       ruleService,
	}
}

// validateRuleAssignee 校验规则动作解析出的被指派人是当前租户的激活用户。
//
// executeRuleAction 只从规则 actions.value 里取裸用户 ID（管理员可配置、也可能
// 是历史遗留或被篡改的脏数据），不带归属/激活语义。若不经校验直接写 assignee_id，
// 会把工单指派给跨租户或已停用账号——API 返回 200 + AssignedTo，但 DB 里是一条
// 悬空引用：本租处理人看不到、他租账号也查不到这张单，业务闭环断裂（QA-0336）。
// 校验口径与 ForwardTicket / AssignTicket 的接收人校验保持一致：
// id > 0 + user.ID + user.TenantIDEQ(tenantID) + user.Active(true)。
func (s *TicketAssignmentSmartService) validateRuleAssignee(ctx context.Context, tenantID, userID int) error {
	if userID <= 0 {
		return common.NewBusinessError(common.ParamErrorCode, "分配规则产出了无效的被指派人", "")
	}
	ok, err := s.client.User.Query().
		Where(user.ID(userID), user.TenantIDEQ(tenantID), user.Active(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验分配规则被指派人失败: %w", err)
	}
	if !ok {
		return common.NewBusinessError(common.ParamErrorCode, "分配规则指向的用户不存在、已停用或不属于当前租户", "")
	}
	return nil
}

// AutoAssign 自动分配工单
func (s *TicketAssignmentSmartService) AutoAssign(
	ctx context.Context,
	ticketID, tenantID int,
) (*dto.AutoAssignResponse, error) {
	s.logger.Infow("Auto assigning ticket", "ticket_id", ticketID, "tenant_id", tenantID)

	// 获取工单信息
	ticketEntity, err := s.client.Ticket.Get(ctx, ticketID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
		}
		return nil, fmt.Errorf("failed to get ticket: %w", err)
	}

	// 跨租户与「不存在」返回同一个 404 语义，探测者无法据此确认工单存在于别的租户。
	if ticketEntity.TenantID != tenantID {
		return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
	}

	// 1. 先尝试基于规则分配
	ruleAssigned, err := s.tryRuleBasedAssignment(ctx, ticketEntity, tenantID)
	if err == nil && ruleAssigned != nil {
		return ruleAssigned, nil
	}

	// 2. 如果没有匹配的规则，使用智能分配
	var categoryID *int
	if ticketEntity.CategoryID > 0 {
		categoryID = &ticketEntity.CategoryID
	}
	req := &AssignmentRequest{
		TicketID:   ticketID,
		CategoryID: categoryID,
		Priority:   ticketEntity.Priority,
		TenantID:   tenantID,
		AutoAssign: true,
	}

	assignment, err := s.assignmentService.AssignTicket(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to auto assign: %w", err)
	}

	return &dto.AutoAssignResponse{
		TicketID:       assignment.TicketID,
		AssignedTo:     assignment.AssignedTo,
		AssignmentType: assignment.AssignmentType,
		Reason:         assignment.Reason,
		Score:          assignment.Score,
	}, nil
}

// AutoAssignWithRule executes the exact tenant-owned rule bound to a TicketType.
func (s *TicketAssignmentSmartService) AutoAssignWithRule(ctx context.Context, ticketID, tenantID, ruleID int) (*dto.AutoAssignResponse, error) {
	ticketEntity, err := s.client.Ticket.Query().Where(ticket.IDEQ(ticketID), ticket.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}
	rule, err := s.client.TicketAssignmentRule.Query().Where(ticketassignmentrule.IDEQ(ruleID), ticketassignmentrule.TenantIDEQ(tenantID), ticketassignmentrule.IsActiveEQ(true)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("bound assignment rule is unavailable: %w", err)
	}
	matched, _ := s.ruleService.matchRule(ctx, rule, ticketEntity)
	if !matched {
		return nil, fmt.Errorf("bound assignment rule does not match ticket")
	}
	assignedTo, score, err := s.ruleService.executeRuleAction(ctx, rule, ticketEntity)
	if err != nil {
		return nil, err
	}
	if assignedTo == nil {
		return nil, fmt.Errorf("bound assignment rule matched but produced no assignee")
	}
	if err = s.validateRuleAssignee(ctx, tenantID, *assignedTo); err != nil {
		return nil, err
	}
	if err = s.applyRuleAssignment(ctx, ticketID, tenantID, rule.ID, *assignedTo); err != nil {
		return nil, err
	}
	return &dto.AutoAssignResponse{TicketID: ticketID, AssignedTo: assignedTo, AssignmentType: "ticket_type_rule", Reason: fmt.Sprintf("工单类型绑定规则 '%s'", rule.Name), Score: score}, nil
}

// GetAssignRecommendations 获取分配推荐
func (s *TicketAssignmentSmartService) GetAssignRecommendations(
	ctx context.Context,
	ticketID, tenantID int,
) ([]*dto.AssignmentRecommendation, error) {
	s.logger.Infow("Getting assignment recommendations", "ticket_id", ticketID, "tenant_id", tenantID)

	// 获取工单信息
	ticketEntity, err := s.client.Ticket.Get(ctx, ticketID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
		}
		return nil, fmt.Errorf("failed to get ticket: %w", err)
	}

	// 跨租户与「不存在」返回同一个 404 语义，探测者无法据此确认工单存在于别的租户。
	if ticketEntity.TenantID != tenantID {
		return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
	}

	// 构建分配请求
	var categoryID *int
	if ticketEntity.CategoryID > 0 {
		categoryID = &ticketEntity.CategoryID
	}
	req := &AssignmentRequest{
		TicketID:   ticketID,
		CategoryID: categoryID,
		Priority:   ticketEntity.Priority,
		TenantID:   tenantID,
		AutoAssign: false, // 不实际分配，只获取推荐
	}

	// 获取可用用户
	availableUsers, err := s.assignmentService.getAvailableUsers(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to get available users: %w", err)
	}

	// 计算每个用户的评分
	for i := range availableUsers {
		availableUsers[i].Score = s.assignmentService.calculateUserScore(ctx, &availableUsers[i], req)
	}

	// 按评分排序
	sort.Slice(availableUsers, func(i, j int) bool {
		return availableUsers[i].Score > availableUsers[j].Score
	})

	// 转换为推荐响应
	recommendations := make([]*dto.AssignmentRecommendation, 0, len(availableUsers))
	for _, user := range availableUsers {
		// 获取用户详细信息
		userEntity, err := s.client.User.Get(ctx, user.UserID)
		if err != nil {
			continue
		}

		// 生成推荐理由
		reason := s.generateRecommendationReason(&user, req)

		recommendations = append(recommendations, &dto.AssignmentRecommendation{
			UserID:     user.UserID,
			Username:   userEntity.Username,
			Name:       userEntity.Name,
			Email:      userEntity.Email,
			Score:      user.Score,
			Reason:     reason,
			Workload:   user.ActiveTickets,
			Skills:     user.Skills,
			Categories: user.Categories,
		})
	}

	return recommendations, nil
}

// tryRuleBasedAssignment 尝试基于规则分配
func (s *TicketAssignmentSmartService) tryRuleBasedAssignment(
	ctx context.Context,
	ticketEntity *ent.Ticket,
	tenantID int,
) (*dto.AutoAssignResponse, error) {
	// 获取所有激活的规则，按优先级排序
	rules, err := s.client.TicketAssignmentRule.Query().
		Where(
			ticketassignmentrule.TenantID(tenantID),
			ticketassignmentrule.IsActive(true),
		).
		Order(ent.Desc(ticketassignmentrule.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	// 遍历规则，找到第一个匹配的
	for _, rule := range rules {
		matched, _ := s.ruleService.matchRule(ctx, rule, ticketEntity)
		if matched {
			// 执行规则动作
			assignedTo, score, err := s.ruleService.executeRuleAction(ctx, rule, ticketEntity)
			if err != nil {
				s.logger.Warnw("Failed to execute rule action", "error", err, "rule_id", rule.ID)
				continue
			}
			// 规则动作产出的是裸用户 ID：必须校验其为本租激活用户后才可落库，
			// 否则跳过该规则，继续匹配下一条/降级到智能分配（QA-0336）。
			if verr := s.validateRuleAssignee(ctx, tenantID, *assignedTo); verr != nil {
				s.logger.Warnw("Assignment rule produced invalid assignee, skipping",
					"error", verr, "rule_id", rule.ID, "assignee_id", *assignedTo)
				continue
			}

			// 更新工单
			_, err = s.client.Ticket.UpdateOneID(ticketEntity.ID).
				Where(ticket.TenantIDEQ(tenantID)).
				SetAssigneeID(*assignedTo).
				Save(ctx)
			if err != nil {
				return nil, fmt.Errorf("failed to assign ticket: %w", err)
			}

			// 更新规则执行统计
			s.recordRuleExecution(ctx, tenantID, rule.ID)

			return &dto.AutoAssignResponse{
				TicketID:       ticketEntity.ID,
				AssignedTo:     assignedTo,
				AssignmentType: "rule",
				Reason:         fmt.Sprintf("基于规则 '%s' 自动分配", rule.Name),
				Score:          score,
			}, nil
		}
	}

	return nil, fmt.Errorf("no matching rule found")
}

// generateRecommendationReason 生成推荐理由
func (s *TicketAssignmentSmartService) generateRecommendationReason(
	user *UserWorkload,
	req *AssignmentRequest,
) string {
	reasons := []string{}

	if len(user.Skills) > 0 {
		reasons = append(reasons, fmt.Sprintf("具备相关技能（%d项）", len(user.Skills)))
	}

	if user.ActiveTickets == 0 {
		reasons = append(reasons, "当前无活跃工单")
	} else if user.ActiveTickets < 3 {
		reasons = append(reasons, fmt.Sprintf("工作负载较轻（%d个活跃工单）", user.ActiveTickets))
	}

	if len(user.Categories) > 0 && req.CategoryID != nil {
		for _, catID := range user.Categories {
			if catID == *req.CategoryID {
				reasons = append(reasons, "有该分类的处理经验")
				break
			}
		}
	}

	if user.AvgResolution > 0 && user.AvgResolution < 24*time.Hour {
		reasons = append(reasons, "平均解决时间较短")
	}

	if len(reasons) == 0 {
		return "符合基本分配条件"
	}

	return fmt.Sprintf("推荐理由: %s", joinStrings(reasons, "，"))
}

func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	if len(strs) == 1 {
		return strs[0]
	}
	result := strs[0]
	for i := 1; i < len(strs); i++ {
		result += sep + strs[i]
	}
	return result
}

// applyRuleAssignment 落库绑定规则的分派结果并记录规则执行统计（QA-0444）。
// 工单更新钉租户谓词；统计写入失败不阻断已落库的分派结果，仅告警留痕。
func (s *TicketAssignmentSmartService) applyRuleAssignment(ctx context.Context, ticketID, tenantID, ruleID, assigneeID int) error {
	if _, err := s.client.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantIDEQ(tenantID)).
		SetAssigneeID(assigneeID).
		Save(ctx); err != nil {
		return err
	}
	s.recordRuleExecution(ctx, tenantID, ruleID)
	return nil
}

// recordRuleExecution 记录规则真实执行统计（execution_count / last_executed_at）。
// 工单类型绑定规则入口（AutoAssignWithRule）与自动分配规则入口（tryRuleBasedAssignment）
// 共用同一份写入：此前绑定入口只写 assignee_id 不计数，导致 executionCount 恒 0、
// lastExecutedAt 为空，且 round_robin 依赖 ExecutionCount 轮转——不计数会让绑定到
// 工单类型的轮询规则永远命中第一个候选人（QA-0444）。
func (s *TicketAssignmentSmartService) recordRuleExecution(ctx context.Context, tenantID, ruleID int) {
	_, err := s.client.TicketAssignmentRule.UpdateOneID(ruleID).
		Where(ticketassignmentrule.TenantIDEQ(tenantID)).
		AddExecutionCount(1).
		SetLastExecutedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Warnw("Failed to update rule execution count", "error", err, "rule_id", ruleID)
	}
}
