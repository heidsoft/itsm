package escalation_matrix

import (
	"context"
	"errors"
	"fmt"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	entrole "itsm-backend/ent/role"
	"itsm-backend/ent/slaalerthistory"
	"itsm-backend/ent/slaalertrule"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

type EscalationService struct {
	client          *ent.Client
	logger          *zap.SugaredLogger
	notificationSvc NotificationSender
	matrixSvc       *EscalationMatrixService
}

func NewEscalationService(client *ent.Client, logger *zap.SugaredLogger) *EscalationService {
	return &EscalationService{
		client:    client,
		logger:    logger,
		matrixSvc: NewEscalationMatrixService(logger),
	}
}

// SetNotificationService 设置通知服务
func (e *EscalationService) SetNotificationService(notificationSvc NotificationSender) {
	e.notificationSvc = notificationSvc
}

// SetMatrixService 设置升级矩阵服务（供注入自定义矩阵/测试）
func (e *EscalationService) SetMatrixService(matrixSvc *EscalationMatrixService) {
	if matrixSvc != nil {
		e.matrixSvc = matrixSvc
	}
}

// MatrixService 返回内部升级矩阵服务（用于测试与调用方访问）
func (e *EscalationService) MatrixService() *EscalationMatrixService {
	return e.matrixSvc
}

// ProcessEscalations 处理所有升级任务
func (e *EscalationService) ProcessEscalations(ctx context.Context, tenantID int) error {
	e.logger.Infow("Processing escalations", "tenant_id", tenantID)

	var errs []error
	// 1. 检查SLA预警规则中的升级配置
	if err := e.processSLAEscalations(ctx, tenantID); err != nil {
		e.logger.Errorw("Failed to process SLA escalations", "tenant_id", tenantID, "error", err)
		errs = append(errs, err)
	}

	// 2. 检查长时间未解决的工单
	if err := e.processLongPendingTickets(ctx, tenantID); err != nil {
		e.logger.Errorw("Failed to process long pending tickets", "tenant_id", tenantID, "error", err)
		errs = append(errs, err)
	}

	// 3. 检查未分配工单
	if err := e.processUnassignedTickets(ctx, tenantID); err != nil {
		e.logger.Errorw("Failed to process unassigned tickets", "tenant_id", tenantID, "error", err)
		errs = append(errs, err)
	}

	e.logger.Infow("Escalation processing completed", "tenant_id", tenantID)
	return errors.Join(errs...)
}

// processSLAEscalations 处理SLA预警规则中的升级
//
// 升级策略：
//  1. 取工单的 Priority 字段
//  2. 调用 EscalationMatrixService.FindNextEscalationLevel 获取下一个应触发的升级级别
//  3. 若存在则升级（多级连续升级：若 elapsed 同时跨多级，每级都会记录一次）
func (e *EscalationService) processSLAEscalations(ctx context.Context, tenantID int) error {
	// 获取所有启用升级的预警规则
	alertRules, err := e.client.SLAAlertRule.Query().
		Where(
			slaalertrule.TenantIDEQ(tenantID),
			slaalertrule.IsActiveEQ(true),
			slaalertrule.EscalationEnabledEQ(true),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to query alert rules: %w", err)
	}

	for _, rule := range alertRules {
		// 检查是否有未处理的预警
		pendingAlerts, err := e.client.SLAAlertHistory.Query().
			Where(
				slaalerthistory.AlertRuleIDEQ(rule.ID),
				slaalerthistory.ResolvedAtIsNil(),
			).
			All(ctx)
		if err != nil {
			e.logger.Errorw("Failed to query pending alerts", "rule_id", rule.ID, "tenant_id", tenantID, "error", err)
			continue
		}

		for _, alert := range pendingAlerts {
			// 计算已过去的时间（分钟）
			elapsedMinutes := int(time.Since(alert.CreatedAt).Minutes())

			// 取工单优先级（限定租户，防止跨租户读取）
			priority := e.resolveTicketPriority(ctx, alert.TicketID, tenantID)
			if priority == "" {
				priority = "medium" // 默认值
			}

			// 使用升级矩阵查下一个升级级别
			// 多级连续升级：while 循环，逐级推进
			currentMax := alert.EscalationLevel
			for {
				nextLevel := e.matrixSvc.FindNextEscalationLevel(ctx, tenantID, priority, elapsedMinutes, currentMax)
				if nextLevel == nil {
					break
				}
				if err := e.escalateToLevelByMatrix(ctx, alert, rule, nextLevel, tenantID, priority); err != nil {
					if errors.Is(err, ErrEscalationLevelClaimed) {
						// 级别已被并发扫描者推进，通知权归对方，跳过即可
						e.logger.Infow("Alert escalation skipped (claimed by concurrent scan)",
							"alert_id", alert.ID,
							"level", nextLevel.Level)
						break
					}
					e.logger.Errorw("Failed to escalate alert",
						"alert_id", alert.ID,
						"level", nextLevel.Level,
						"error", err)
					break
				}
				// escalateToLevelByMatrix 的 claim-once CAS 以 alert.EscalationLevel
				// 作为期望值。推进成功后必须同步这个内存快照，否则下一次迭代的
				// CAS 仍用旧级别，0 行命中 → ErrEscalationLevelClaimed → 循环提前
				// 中断，多级升级永远停在 L1。只在本副本已拿到推进权后更新，
				// 不影响落败副本的跳过语义。
				alert.EscalationLevel = nextLevel.Level
				currentMax = nextLevel.Level
				e.logger.Infow(
					"Alert escalated via matrix",
					"alert_id", alert.ID,
					"ticket_number", alert.TicketNumber,
					"priority", priority,
					"level", nextLevel.Level,
					"elapsed_minutes", elapsedMinutes,
					"notify_roles", nextLevel.NotifyRoles,
				)
			}
		}
	}

	return nil
}

// resolveTicketPriority 从工单查询优先级（带租户过滤，fail-closed）
func (e *EscalationService) resolveTicketPriority(ctx context.Context, ticketID int, tenantID int) string {
	if ticketID <= 0 || tenantID <= 0 || e.client == nil {
		return ""
	}
	t, err := e.client.Ticket.Query().
		Where(
			ticket.IDEQ(ticketID),
			ticket.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil || t == nil {
		return ""
	}
	return string(t.Priority)
}

// ErrEscalationLevelClaimed 表示该告警的升级级别已被并发扫描者推进（claim-once 落败）。
// 多副本部署时各副本的 ticker 都会扫描，CAS 落败方必须跳过通知，避免同一告警
// 同一级别被升级两次、收件人收到双份升级通知。
var ErrEscalationLevelClaimed = errors.New("escalation level already advanced by concurrent scan")

// escalateToLevelByMatrix 按矩阵级别升级
func (e *EscalationService) escalateToLevelByMatrix(
	ctx context.Context,
	alert *ent.SLAAlertHistory,
	rule *ent.SLAAlertRule,
	level *EscalationLevel,
	tenantID int,
	priority string,
) error {
	// 1. 更新告警的 escalation level。条件更新即 claim-once：仅当级别仍是快照值时
	// 才允许推进并继续发通知，抢到唯一推进权的副本负责通知。
	claimed, err := e.client.SLAAlertHistory.Update().
		Where(
			slaalerthistory.IDEQ(alert.ID),
			slaalerthistory.EscalationLevelEQ(alert.EscalationLevel),
		).
		SetEscalationLevel(level.Level).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to update escalation level: %w", err)
	}
	if claimed == 0 {
		return ErrEscalationLevelClaimed
	}

	// 2. 解析 notify_user_ids（按角色名→具体用户）
	notifyUsers := e.resolveNotifyUsers(ctx, level, tenantID)

	// 3. 发送通知
	if e.notificationSvc != nil && len(notifyUsers) > 0 {
		content := fmt.Sprintf("【SLA矩阵升级】工单 #%s (%s) [优先级 %s] 已升级至 L%d：%s",
			alert.TicketNumber, alert.TicketTitle, priority, level.Level, level.Description)
		for _, userID := range notifyUsers {
			err := e.notificationSvc.SendNotification(ctx, alert.TicketID, &dto.SendTicketNotificationRequest{
				UserIDs: []int{userID},
				Type:    "sla_escalated",
				Channel: "in_app",
				Content: content,
			}, tenantID)
			if err != nil {
				e.logger.Errorw("Failed to send SLA escalation notification",
					"user_id", userID, "error", err)
			}
		}
	}

	e.logger.Infow(
		"Matrix-based escalation completed",
		"alert_id", alert.ID,
		"level", level.Level,
		"notify_users_count", len(notifyUsers),
	)
	return nil
}

// resolveNotifyUsers 解析升级级别的通知用户
//
// 输入：
//   - level: 矩阵级别配置（含 NotifyRoles 和 NotifyUserIDs）
//   - tenantID: 租户 ID
//
// 输出：合并后的 userIDs（先去 NotifyUserIDs，再按 NotifyRoles 查询）
func (e *EscalationService) resolveNotifyUsers(ctx context.Context, level *EscalationLevel, tenantID int) []int {
	if level == nil {
		return nil
	}
	seen := make(map[int]bool)
	var out []int
	for _, uid := range level.NotifyUserIDs {
		if !seen[uid] {
			out = append(out, uid)
			seen[uid] = true
		}
	}
	// 按角色码查人：主角色枚举 ∪ user_roles M2M 边，与 BPMN 审批候选人解析
	// （bpmn.GroupResolver.resolveRoleUsers）保持同一语义，否则 ITIL 实践角色
	// （change_manager 等只落在 user_roles）永远收不到升级通知。
	if e.client != nil {
		for _, code := range level.NotifyRoles {
			ids := e.userIDsByRoleCode(ctx, tenantID, code)
			for _, uid := range ids {
				if !seen[uid] {
					out = append(out, uid)
					seen[uid] = true
				}
			}
		}
	}
	return out
}

// userIDsByRoleCode 返回租户内拥有指定角色码的用户 ID；角色行不存在时返回空。
func (e *EscalationService) userIDsByRoleCode(ctx context.Context, tenantID int, code string) []int {
	roleEntity, err := e.client.Role.Query().
		Where(entrole.CodeEQ(code), entrole.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		return nil
	}
	ids, err := e.client.User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.Or(
				user.HasRolesWith(entrole.IDEQ(roleEntity.ID)),
				user.RoleEQ(user.Role(code)),
			),
		).
		IDs(ctx)
	if err != nil {
		return nil
	}
	return ids
}

// getEscalationNotifyUsers 获取指定升级级别的通知用户（admin 兜底查询必须限定租户）
func (e *EscalationService) getEscalationNotifyUsers(ctx context.Context, level int, rule *ent.SLAAlertRule, tenantID int) []int {
	var userIDs []int

	// 从预警规则获取通知用户
	if len(rule.EscalationLevels) > 0 {
		for _, levelConfig := range rule.EscalationLevels {
			if lvl, ok := levelConfig["level"].(float64); ok && int(lvl) == level {
				if users, ok := levelConfig["notify_users"].([]interface{}); ok {
					for _, u := range users {
						if uid, ok := u.(float64); ok {
							userIDs = append(userIDs, int(uid))
						}
					}
				}
			}
		}
	}

	// 如果没有配置，查找该SLA定义的管理员（仅限当前租户，禁止跨租户通知）
	if len(userIDs) == 0 {
		if tenantID <= 0 {
			return nil
		}
		admins, err := e.client.User.Query().
			Where(
				user.TenantIDEQ(tenantID),
				user.RoleEQ(user.RoleAdmin),
			).
			IDs(ctx)
		if err != nil {
			e.logger.Errorw("Failed to query admins for escalation notification",
				"tenant_id", tenantID, "error", err)
		}
		userIDs = append(userIDs, admins...)
	}

	return userIDs
}

// processLongPendingTickets 处理长时间未解决的工单
func (e *EscalationService) processLongPendingTickets(ctx context.Context, tenantID int) error {
	// 查找超过24小时未解决的工单
	threshold := time.Now().Add(-24 * time.Hour)

	tickets, err := e.client.Ticket.Query().
		Where(
			ticket.TenantIDEQ(tenantID),
			ticket.ResolvedAtIsNil(),
			ticket.CreatedAtLTE(threshold),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to query long pending tickets: %w", err)
	}

	if len(tickets) == 0 {
		return nil
	}

	// 批量加载已有的长等待预警记录，避免N+1查询
	ticketIDs := make([]int, len(tickets))
	for i, t := range tickets {
		ticketIDs[i] = t.ID
	}
	existingAlerts, err := e.client.SLAAlertHistory.Query().
		Where(
			slaalerthistory.TicketIDIn(ticketIDs...),
			slaalerthistory.AlertLevelEQ("long_pending"),
			slaalerthistory.ResolvedAtIsNil(),
		).
		All(ctx)
	if err != nil {
		// 查询失败时按"全部未提醒"处理：outbox 幂等键仍兜底去重，不会重复投递
		e.logger.Errorw("Failed to query existing long-pending alerts, in-memory dedup disabled",
			"tenant_id", tenantID, "error", err)
	}

	// 构建已发送预警的工单集合
	alertedTickets := make(map[int]bool)
	for _, alert := range existingAlerts {
		alertedTickets[alert.TicketID] = true
	}

	for _, t := range tickets {
		// 检查是否已发送过长时间未解决通知
		if alertedTickets[t.ID] {
			continue
		}

		if e.notificationSvc != nil {
			// 获取该工单的处理人或创建人
			userIDs := []int{t.RequesterID}
			if t.AssigneeID > 0 {
				userIDs = append(userIDs, t.AssigneeID)
			}

			content := fmt.Sprintf("【超时提醒】工单 #%s (%s) 已超过24小时未解决，请及时处理！",
				t.TicketNumber, t.Title)

			for _, userID := range userIDs {
				if userID <= 0 {
					continue
				}
				if err := e.notificationSvc.SendNotification(ctx, t.ID, &dto.SendTicketNotificationRequest{
					UserIDs:        []int{userID},
					Type:           "long_pending",
					Channel:        "in_app",
					Content:        content,
					IdempotencyKey: fmt.Sprintf("long_pending:%d", t.ID),
				}, tenantID); err != nil {
					e.logger.Errorw("Failed to send long pending notification", "ticket_id", t.ID, "user_id", userID, "error", err)
				}
			}

			// 通知管理员（仅限当前租户）
			admins, err := e.client.User.Query().
				Where(
					user.TenantIDEQ(tenantID),
					user.RoleEQ(user.RoleAdmin),
				).
				IDs(ctx)
			if err != nil {
				e.logger.Errorw("Failed to query admins for long-pending notification",
					"ticket_id", t.ID, "tenant_id", tenantID, "error", err)
			}

			for _, adminID := range admins {
				if err := e.notificationSvc.SendNotification(ctx, t.ID, &dto.SendTicketNotificationRequest{
					UserIDs:        []int{adminID},
					Type:           "long_pending_admin",
					Channel:        "in_app",
					Content:        content,
					IdempotencyKey: fmt.Sprintf("long_pending_admin:%d", t.ID),
				}, tenantID); err != nil {
					e.logger.Errorw("Failed to send long pending admin notification", "ticket_id", t.ID, "admin_id", adminID, "error", err)
				}
			}

			e.logger.Infow("Long pending ticket notification sent", "ticket_id", t.ID, "ticket_number", t.TicketNumber)

			// 去重说明：历史上这里会在通知后写一条 SLAAlertHistory 作为"已提醒"标记，
			// 但 SLAAlertHistory.alert_rule_id 是指向 sla_alert_rules 的必填外键，
			// 系统自动升级（24h 未解决）并不对应任何预警规则，该 Create 永远以
			// `ent: missing required field "SLAAlertHistory.alert_rule_id"` 失败，
			// 导致去重失效、通知每 5 分钟重复发送一次。
			// 现改为由 outbox 的幂等键（long_pending:<ticketID>）承担去重：
			// 同一工单的超时提醒只会入箱一次，重复调用撞唯一索引即安全跳过。
		}
	}

	return nil
}

// processUnassignedTickets 处理未分配的工单
func (e *EscalationService) processUnassignedTickets(ctx context.Context, tenantID int) error {
	// 查找超过2小时未分配的工单
	threshold := time.Now().Add(-2 * time.Hour)

	tickets, err := e.client.Ticket.Query().
		Where(
			ticket.TenantIDEQ(tenantID),
			ticket.AssigneeIDIsNil(),
			ticket.StatusNEQ("closed"),
			ticket.CreatedAtLTE(threshold),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to query unassigned tickets: %w", err)
	}

	if len(tickets) == 0 {
		return nil
	}

	// 批量加载已有的未分配预警记录，避免N+1查询
	ticketIDs := make([]int, len(tickets))
	for i, t := range tickets {
		ticketIDs[i] = t.ID
	}
	existingAlerts, err := e.client.SLAAlertHistory.Query().
		Where(
			slaalerthistory.TicketIDIn(ticketIDs...),
			slaalerthistory.AlertLevelEQ("unassigned"),
			slaalerthistory.ResolvedAtIsNil(),
		).
		All(ctx)
	if err != nil {
		// 查询失败时按"全部未提醒"处理：outbox 幂等键仍兜底去重，不会重复投递
		e.logger.Errorw("Failed to query existing unassigned alerts, in-memory dedup disabled",
			"tenant_id", tenantID, "error", err)
	}

	// 构建已发送预警的工单集合
	alertedTickets := make(map[int]bool)
	for _, alert := range existingAlerts {
		alertedTickets[alert.TicketID] = true
	}

	// 通知管理员（仅限当前租户，防止跨租户信息泄漏）
	admins, err := e.client.User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.RoleEQ(user.RoleAdmin),
		).
		IDs(ctx)
	if err != nil {
		e.logger.Errorw("Failed to query admins for unassigned notification",
			"tenant_id", tenantID, "error", err)
	}

	for _, t := range tickets {
		// 检查是否已发送过未分配通知
		if alertedTickets[t.ID] {
			continue
		}

		if e.notificationSvc != nil && len(admins) > 0 {
			content := fmt.Sprintf("【未分配提醒】工单 #%s (%s) 已超过2小时未分配，请及时处理！",
				t.TicketNumber, t.Title)

			for _, adminID := range admins {
				if err := e.notificationSvc.SendNotification(ctx, t.ID, &dto.SendTicketNotificationRequest{
					UserIDs:        []int{adminID},
					Type:           "unassigned",
					Channel:        "in_app",
					Content:        content,
					IdempotencyKey: fmt.Sprintf("unassigned:%d", t.ID),
				}, tenantID); err != nil {
					e.logger.Errorw("Failed to send unassigned notification", "ticket_id", t.ID, "admin_id", adminID, "error", err)
				}
			}

			e.logger.Infow("Unassigned ticket notification sent", "ticket_id", t.ID, "ticket_number", t.TicketNumber)

			// 去重由 outbox 幂等键（unassigned:<ticketID>）承担，原因同 processLongPendingTickets：
			// 系统自动告警无法提供必填的 alert_rule_id，写 SLAAlertHistory 必然失败。
		}
	}

	return nil
}

// EscalateTicket 手动升级工单（租户隔离：工单必须属于当前租户）
func (e *EscalationService) EscalateTicket(ctx context.Context, ticketID int, reason string, notifyUsers []int, tenantID int) error {
	if tenantID <= 0 {
		return fmt.Errorf("invalid tenant id: %d", tenantID)
	}
	ticket, err := e.client.Ticket.Query().
		Where(
			ticket.IDEQ(ticketID),
			ticket.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("failed to get ticket: %w", err)
	}

	// 创建升级记录（尽力而为）。
	// alert_rule_id 是指向 sla_alert_rules 的必填外键，手动升级并不对应任何预警规则，
	// 因此这里不再伪造一个 0 值（会被 Positive() 校验器拒绝），
	// 改为：写入失败时留痕但不阻断通知，避免"升级已发生但无人知晓"。
	if _, err := e.client.SLAAlertHistory.Create().
		SetTicketID(ticketID).
		SetTicketNumber(ticket.TicketNumber).
		SetTicketTitle(ticket.Title).
		SetAlertRuleName("Manual Escalation").
		SetAlertLevel("manual").
		SetThresholdPercentage(0).
		SetActualPercentage(0).
		SetNotificationSent(true).
		SetEscalationLevel(1).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		Save(ctx); err != nil {
		e.logger.Warnw("Manual escalation alert history not persisted (no alert rule attached)",
			"ticket_id", ticketID, "error", err)
	}

	// 发送通知（升级动作本身已生效，通知失败不影响返回）
	if e.notificationSvc != nil && len(notifyUsers) > 0 {
		content := fmt.Sprintf("【工单升级】#%s (%s) 已被手动升级，原因：%s",
			ticket.TicketNumber, ticket.Title, reason)

		for _, userID := range notifyUsers {
			if userID <= 0 {
				continue
			}
			if err := e.notificationSvc.SendNotification(ctx, ticketID, &dto.SendTicketNotificationRequest{
				UserIDs:        []int{userID},
				Type:           "manual_escalation",
				Channel:        "in_app",
				Content:        content,
				IdempotencyKey: fmt.Sprintf("manual_escalation:%d", ticketID),
			}, tenantID); err != nil {
				e.logger.Errorw("Failed to send manual escalation notification", "ticket_id", ticketID, "user_id", userID, "error", err)
			}
		}
	}

	e.logger.Infow("Ticket manually escalated", "ticket_id", ticketID, "ticket_number", ticket.TicketNumber, "reason", reason)
	return nil
}
