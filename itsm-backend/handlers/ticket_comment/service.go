// 工单评论领域的业务逻辑。
// 2026-11-07 从 service/ticket_comment_service.go 迁入（批次 1 第三批），保持导出符号与行为不变。
package ticket_comment

import (
	"context"
	"fmt"
	"strings"

	"itsm-backend/common"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketattachment"
	"itsm-backend/ent/ticketcomment"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

// NotificationService 是评论域对通知能力的最小依赖（依赖倒置）。
// 2026-11-07 迁入本域前直接持有 *service.TicketNotificationService；
// 改为域内接口后由 internal/bootstrap 注入具体实现，域包不再依赖 service/。
type NotificationService interface {
	NotifyTicketCommented(ctx context.Context, ticketID, commenterID int, mentionedUserIDs []int, tenantID int) error
}

type TicketCommentService struct {
	client              *ent.Client
	logger              *zap.SugaredLogger
	notificationService NotificationService // 可选的通知服务（由组合根注入）
}

func NewTicketCommentService(client *ent.Client, logger *zap.SugaredLogger) *TicketCommentService {
	return &TicketCommentService{
		client: client,
		logger: logger,
	}
}

// SetNotificationService 设置通知服务（用于依赖注入）
func (s *TicketCommentService) SetNotificationService(notificationService NotificationService) {
	s.notificationService = notificationService
}

// CreateTicketComment 创建工单评论
func (s *TicketCommentService) CreateTicketComment(ctx context.Context, ticketID int, req *dto.CreateTicketCommentRequest, userID, tenantID int) (*dto.TicketCommentResponse, error) {
	s.logger.Infow("Creating ticket comment", "ticket_id", ticketID, "user_id", userID)

	// 验证工单是否存在且属于当前租户
	ticketExists, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Exist(ctx)
	if err != nil {
		s.logger.Errorw("Failed to check ticket existence", "error", err)
		return nil, fmt.Errorf("failed to check ticket existence: %w", err)
	}
	if !ticketExists {
		// BusinessError 让 FailWithErr 稳定映射 404；裸 `ticket not found`
		// 会被 classifyError 兜底成 5001，跨租户探测就表现为 5xx 毛刺。
		return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在或已被删除", "")
	}
	req.Content = strings.TrimSpace(req.Content)
	if req.Content == "" {
		return nil, common.NewBusinessError(common.ValidationError, "评论内容不能为空", "")
	}
	privileged, err := s.canManageInternalComments(ctx, userID, tenantID)
	if err != nil {
		return nil, err
	}
	if req.IsInternal && !privileged {
		return nil, common.NewBusinessError(common.ForbiddenCode, "内部备注仅支持角色可用", "")
	}
	if err := s.validateCommentReferences(ctx, ticketID, tenantID, req.Mentions, req.Attachments); err != nil {
		return nil, err
	}

	// 创建评论
	comment, err := s.client.TicketComment.Create().
		SetTicketID(ticketID).
		SetUserID(userID).
		SetContent(req.Content).
		SetIsInternal(req.IsInternal).
		SetTenantID(tenantID).
		SetMentions(req.Mentions).
		SetAttachments(req.Attachments).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create ticket comment", "error", err)
		return nil, fmt.Errorf("failed to create ticket comment: %w", err)
	}

	// 查询用户信息。评论作者是认证用户（与 tenantID 同源），但仍按租户收窄：
	// User 是主键反查，若 token 身份与 tenant 上下文错配，不能回显他租身份。
	user, err := s.client.User.Query().Where(user.ID(userID), user.TenantID(tenantID)).Only(ctx)
	if err != nil {
		s.logger.Warnw("Failed to get user", "error", err, "user_id", userID, "tenant_id", tenantID)
		// 用户信息获取失败不影响评论创建
		user = nil
	}

	// 发送评论通知
	if s.notificationService != nil {
		mentionedUserIDs := req.Mentions
		if err := s.notificationService.NotifyTicketCommented(ctx, ticketID, userID, mentionedUserIDs, tenantID); err != nil {
			s.logger.Warnw("Failed to send comment notification", "error", err)
		}
	}

	return dto.ToTicketCommentResponse(comment, user), nil
}

// ListTicketComments 获取工单评论列表
func (s *TicketCommentService) ListTicketComments(ctx context.Context, ticketID, tenantID int, currentUserID int) ([]*dto.TicketCommentResponse, error) {
	s.logger.Infow("Listing ticket comments", "ticket_id", ticketID)

	// 验证工单是否存在且属于当前租户
	ticketExists, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Exist(ctx)
	if err != nil {
		s.logger.Errorw("Failed to check ticket existence", "error", err)
		return nil, fmt.Errorf("failed to check ticket existence: %w", err)
	}
	if !ticketExists {
		return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在或已被删除", "")
	}

	// 查询工单信息，判断当前用户是否有权限查看内部备注
	ticketInfo, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get ticket", "error", err)
		return nil, fmt.Errorf("failed to get ticket: %w", err)
	}

	// 查询评论（按时间倒序）
	comments, err := s.client.TicketComment.Query().
		Where(
			ticketcomment.TicketID(ticketID),
			ticketcomment.TenantID(tenantID),
		).
		Order(ent.Desc(ticketcomment.FieldCreatedAt)).
		WithUser(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) }).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list ticket comments", "error", err)
		return nil, fmt.Errorf("failed to list ticket comments: %w", err)
	}

	// 判断当前用户是否有权限查看内部备注
	// 内部备注只对处理人员和具备支持角色的用户可见，申请人不能因是创建者而查看内部备注。
	privileged, privilegeErr := s.canManageInternalComments(ctx, currentUserID, tenantID)
	if privilegeErr != nil {
		return nil, privilegeErr
	}
	canViewInternal := privileged || (currentUserID == ticketInfo.AssigneeID && ticketInfo.AssigneeID > 0)

	// 转换为 DTO
	responses := make([]*dto.TicketCommentResponse, 0, len(comments))
	for _, comment := range comments {
		// 如果是内部备注，检查权限
		if comment.IsInternal && !canViewInternal {
			continue
		}

		var userEntity *ent.User
		if comment.Edges.User != nil {
			userEntity = comment.Edges.User
		} else {
			// 兜底反查同样限定请求租户：user_id 是指向 User 主键的 FK，
			// 只保证用户存在、不保证与评论同租，裸 Get 会把跨租身份显示出来。
			userEntity, _ = s.client.User.Query().Where(user.ID(comment.UserID), user.TenantID(tenantID)).Only(ctx)
		}

		responses = append(responses, dto.ToTicketCommentResponse(comment, userEntity))
	}

	return responses, nil
}

// UpdateTicketComment 更新工单评论
func (s *TicketCommentService) UpdateTicketComment(ctx context.Context, ticketID, commentID int, req *dto.UpdateTicketCommentRequest, userID, tenantID int) (*dto.TicketCommentResponse, error) {
	s.logger.Infow("Updating ticket comment", "ticket_id", ticketID, "comment_id", commentID, "user_id", userID)

	// 查询评论
	comment, err := s.client.TicketComment.Query().
		Where(
			ticketcomment.ID(commentID),
			ticketcomment.TicketID(ticketID),
			ticketcomment.TenantID(tenantID),
		).
		WithUser(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) }).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get ticket comment", "error", err)
		return nil, fmt.Errorf("ticket comment not found: %w", err)
	}

	// 权限检查：只有评论作者或工单处理人可以编辑
	ticketInfo, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get ticket", "error", err)
		return nil, fmt.Errorf("failed to get ticket: %w", err)
	}

	canEdit := comment.UserID == userID ||
		(ticketInfo.AssigneeID > 0 && ticketInfo.AssigneeID == userID)
	if !canEdit {
		return nil, common.NewBusinessError(common.ForbiddenCode, "只有评论作者或工单处理人可以编辑", "")
	}

	// 更新评论
	update := s.client.TicketComment.UpdateOneID(commentID).
		Where(
			ticketcomment.TicketID(ticketID),
			ticketcomment.TenantID(tenantID),
		)
	if req.Content != "" {
		update = update.SetContent(req.Content)
	}
	if req.IsInternal != nil {
		if *req.IsInternal {
			privileged, privilegeErr := s.canManageInternalComments(ctx, userID, tenantID)
			if privilegeErr != nil {
				return nil, privilegeErr
			}
			if !privileged {
				return nil, common.NewBusinessError(common.ForbiddenCode, "内部备注仅支持角色可用", "")
			}
		}
		update = update.SetIsInternal(*req.IsInternal)
	}
	if req.Mentions != nil {
		if err := s.validateCommentReferences(ctx, ticketID, tenantID, req.Mentions, nil); err != nil {
			return nil, err
		}
		update = update.SetMentions(req.Mentions)
	}

	updatedComment, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update ticket comment", "error", err)
		return nil, fmt.Errorf("failed to update ticket comment: %w", err)
	}

	// 重新加载用户信息（限定请求租户，避免跨租身份回显）
	var userEntity *ent.User
	if comment.Edges.User != nil {
		userEntity = comment.Edges.User
	} else {
		userEntity, _ = s.client.User.Query().Where(user.ID(updatedComment.UserID), user.TenantID(tenantID)).Only(ctx)
	}

	return dto.ToTicketCommentResponse(updatedComment, userEntity), nil
}

func (s *TicketCommentService) canManageInternalComments(ctx context.Context, userID, tenantID int) (bool, error) {
	u, err := s.client.User.Query().Where(user.ID(userID), user.TenantID(tenantID), user.Active(true)).Only(ctx)
	if err != nil {
		return false, fmt.Errorf("authenticated user not found")
	}
	switch string(u.Role) {
	case domainrole.SuperAdmin, domainrole.Admin, domainrole.Manager,
		domainrole.Agent, domainrole.Technician, domainrole.SecurityAdmin:
		return true, nil
	}
	return false, nil
}

func (s *TicketCommentService) validateCommentReferences(ctx context.Context, ticketID, tenantID int, mentions, attachments []int) error {
	seen := make(map[int]struct{}, len(mentions))
	for _, id := range mentions {
		if id <= 0 {
			return common.NewBusinessError(common.ParamErrorCode, "无效的提及用户", "")
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		exists, err := s.client.User.Query().Where(user.ID(id), user.TenantID(tenantID), user.Active(true)).Exist(ctx)
		if err != nil || !exists {
			return common.NewBusinessError(common.ParamErrorCode, fmt.Sprintf("提及的用户 %d 不存在或未激活", id), "")
		}
	}
	for _, id := range attachments {
		exists, err := s.client.TicketAttachment.Query().Where(ticketattachment.ID(id), ticketattachment.TicketID(ticketID), ticketattachment.TenantID(tenantID)).Exist(ctx)
		if err != nil || !exists {
			return common.NewBusinessError(common.ParamErrorCode, fmt.Sprintf("附件 %d 不属于该工单", id), "")
		}
	}
	return nil
}

// DeleteTicketComment 删除工单评论
func (s *TicketCommentService) DeleteTicketComment(ctx context.Context, ticketID, commentID int, userID, tenantID int) error {
	s.logger.Infow("Deleting ticket comment", "ticket_id", ticketID, "comment_id", commentID, "user_id", userID)

	// 查询评论
	comment, err := s.client.TicketComment.Query().
		Where(
			ticketcomment.ID(commentID),
			ticketcomment.TicketID(ticketID),
			ticketcomment.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get ticket comment", "error", err)
		return fmt.Errorf("ticket comment not found: %w", err)
	}

	// 权限检查：只有评论作者或工单处理人可以删除
	ticketInfo, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get ticket", "error", err)
		return fmt.Errorf("failed to get ticket: %w", err)
	}

	canDelete := comment.UserID == userID ||
		(ticketInfo.AssigneeID > 0 && ticketInfo.AssigneeID == userID)
	if !canDelete {
		return common.NewBusinessError(common.ForbiddenCode, "只有评论作者或工单处理人可以删除", "")
	}

	// 删除评论
	err = s.client.TicketComment.DeleteOneID(commentID).
		Where(
			ticketcomment.TicketID(ticketID),
			ticketcomment.TenantID(tenantID),
		).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete ticket comment", "error", err)
		return fmt.Errorf("failed to delete ticket comment: %w", err)
	}

	return nil
}
