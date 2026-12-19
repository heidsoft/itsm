// 工单视图领域的业务逻辑。
// 2026-11-07 从 service/ticket_view_service.go 迁入（批次 1 续），保持导出符号与行为不变。
package ticket_view

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticketview"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

type TicketViewService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

func NewTicketViewService(client *ent.Client, logger *zap.SugaredLogger) *TicketViewService {
	return &TicketViewService{
		client: client,
		logger: logger,
	}
}

// scopedCreator 按请求租户解析视图创建人，用于展示用的 creator 富化。
// created_by 是指向 User 主键的裸 FK，只保证用户存在、不保证与视图同租；
// 历史跨租写入、主键复用或身份上下文错配可留下指向他租用户的引用。
// 因此所有展示富化一律带请求租户谓词：查不到（跨租/已删除）返回 nil 并告警，
// 由 DTO 的 omitempty 省略 creator，而数值字段 CreatedBy 口径保持不变。
func (s *TicketViewService) scopedCreator(ctx context.Context, creatorID, tenantID int) *ent.User {
	creator, err := s.client.User.Query().
		Where(user.ID(creatorID), user.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		s.logger.Warnw("Failed to resolve ticket view creator in tenant",
			"error", err, "creator_id", creatorID, "tenant_id", tenantID)
		return nil
	}
	return creator
}

// ListTicketViews 获取工单视图列表
func (s *TicketViewService) ListTicketViews(
	ctx context.Context,
	tenantID int,
	userID *int,
) ([]*dto.TicketViewResponse, error) {
	query := s.client.TicketView.Query().
		Where(ticketview.TenantID(tenantID))

	// 如果指定了用户ID，只返回该用户创建的或共享的视图
	if userID != nil {
		query = query.Where(
			ticketview.Or(
				ticketview.CreatedBy(*userID),
				ticketview.IsShared(true),
			),
		)
	}

	views, err := query.
		Order(ent.Desc(ticketview.FieldCreatedAt)).
		// creator 富化限定请求租户：created_by 是指向 User 主键的裸 FK，
		// 只保证用户存在、不保证与视图同租。裸 eager-load 会回显他租身份。
		WithCreator(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) }).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list ticket views", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to list ticket views: %w", err)
	}

	responses := make([]*dto.TicketViewResponse, 0, len(views))
	for _, view := range views {
		var creator *ent.User
		if view.Edges.Creator != nil {
			creator = view.Edges.Creator
		} else {
			// 兜底反查同样限定请求租户，查不到（跨租/已删除）留空，仅告警。
			creator = s.scopedCreator(ctx, view.CreatedBy, tenantID)
		}
		responses = append(responses, dto.ToTicketViewResponse(view, creator))
	}

	return responses, nil
}

// GetTicketView 获取工单视图详情。
// 与 ListTicketViews 必须同口径：非共享视图只有创建人可读，避免猜 ID 绕过列表过滤。
func (s *TicketViewService) GetTicketView(
	ctx context.Context,
	viewID, tenantID, userID int,
) (*dto.TicketViewResponse, error) {
	view, err := s.client.TicketView.Query().
		Where(
			ticketview.ID(viewID),
			ticketview.TenantID(tenantID),
			ticketview.Or(
				ticketview.CreatedBy(userID),
				ticketview.IsShared(true),
			),
		).
		WithCreator(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) }).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket view not found: %w", err)
	}

	var creator *ent.User
	if view.Edges.Creator != nil {
		creator = view.Edges.Creator
	} else {
		creator = s.scopedCreator(ctx, view.CreatedBy, tenantID)
	}

	return dto.ToTicketViewResponse(view, creator), nil
}

// CreateTicketView 创建工单视图
func (s *TicketViewService) CreateTicketView(
	ctx context.Context,
	req *dto.CreateTicketViewRequest,
	userID, tenantID int,
) (*dto.TicketViewResponse, error) {
	s.logger.Infow("Creating ticket view", "name", req.Name, "user_id", userID, "tenant_id", tenantID)

	view, err := s.client.TicketView.Create().
		SetName(req.Name).
		SetNillableDescription(req.Description).
		SetFilters(req.Filters).
		SetColumns(req.Columns).
		SetSortConfig(req.SortConfig).
		SetGroupConfig(req.GroupConfig).
		SetIsShared(req.IsShared).
		SetCreatedBy(userID).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create ticket view", "error", err)
		return nil, fmt.Errorf("failed to create ticket view: %w", err)
	}

	// 获取创建人信息（userID 来自认证上下文，仍按请求租户收窄，防身份上下文错配）
	creator := s.scopedCreator(ctx, userID, tenantID)

	return dto.ToTicketViewResponse(view, creator), nil
}

// UpdateTicketView 更新工单视图
func (s *TicketViewService) UpdateTicketView(
	ctx context.Context,
	viewID int,
	req *dto.UpdateTicketViewRequest,
	userID, tenantID int,
) (*dto.TicketViewResponse, error) {
	s.logger.Infow("Updating ticket view", "view_id", viewID, "user_id", userID, "tenant_id", tenantID)

	// 验证视图是否存在且属于当前租户
	view, err := s.client.TicketView.Query().
		Where(
			ticketview.ID(viewID),
			ticketview.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket view not found: %w", err)
	}

	// 验证权限：只有创建人可以更新，或者管理员可以更新共享视图
	if view.CreatedBy != userID {
		return nil, fmt.Errorf("permission denied: only creator can update this view")
	}

	updateQuery := s.client.TicketView.UpdateOneID(viewID).
		Where(ticketview.TenantID(tenantID))

	if req.Name != nil {
		updateQuery.SetName(*req.Name)
	}
	if req.Description != nil {
		updateQuery.SetNillableDescription(req.Description)
	}
	if req.Filters != nil {
		updateQuery.SetFilters(req.Filters)
	}
	if req.Columns != nil {
		updateQuery.SetColumns(req.Columns)
	}
	if req.SortConfig != nil {
		updateQuery.SetSortConfig(req.SortConfig)
	}
	if req.GroupConfig != nil {
		updateQuery.SetGroupConfig(req.GroupConfig)
	}
	if req.IsShared != nil {
		updateQuery.SetIsShared(*req.IsShared)
	}

	updateQuery.SetUpdatedAt(time.Now())

	updatedView, err := updateQuery.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update ticket view", "error", err)
		return nil, fmt.Errorf("failed to update ticket view: %w", err)
	}

	// 获取创建人信息（限定请求租户，避免跨租身份回显）
	creator := s.scopedCreator(ctx, updatedView.CreatedBy, tenantID)

	return dto.ToTicketViewResponse(updatedView, creator), nil
}

// DeleteTicketView 删除工单视图
func (s *TicketViewService) DeleteTicketView(
	ctx context.Context,
	viewID, userID, tenantID int,
) error {
	s.logger.Infow("Deleting ticket view", "view_id", viewID, "user_id", userID, "tenant_id", tenantID)

	// 验证视图是否存在且属于当前租户
	view, err := s.client.TicketView.Query().
		Where(
			ticketview.ID(viewID),
			ticketview.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("ticket view not found: %w", err)
	}

	// 验证权限：只有创建人可以删除
	if view.CreatedBy != userID {
		return fmt.Errorf("permission denied: only creator can delete this view")
	}

	err = s.client.TicketView.DeleteOneID(viewID).
		Where(ticketview.TenantID(tenantID)).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete ticket view", "error", err)
		return fmt.Errorf("failed to delete ticket view: %w", err)
	}

	return nil
}

// ShareTicketView 共享工单视图
func (s *TicketViewService) ShareTicketView(
	ctx context.Context,
	viewID int,
	req *dto.ShareTicketViewRequest,
	userID, tenantID int,
) error {
	s.logger.Infow("Sharing ticket view", "view_id", viewID, "user_id", userID, "tenant_id", tenantID)

	// 验证视图是否存在且属于当前租户
	view, err := s.client.TicketView.Query().
		Where(
			ticketview.ID(viewID),
			ticketview.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("ticket view not found: %w", err)
	}

	// 验证权限：只有创建人可以共享
	if view.CreatedBy != userID {
		return fmt.Errorf("permission denied: only creator can share this view")
	}

	// 更新共享状态
	_, err = s.client.TicketView.UpdateOneID(viewID).
		Where(ticketview.TenantID(tenantID)).
		SetIsShared(true).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to share ticket view", "error", err)
		return fmt.Errorf("failed to share ticket view: %w", err)
	}

	// 注意：团队共享需要创建 ticket_view_team 表来记录共享关系
	// 当前实现仅标记为共享，未来版本可完善

	return nil
}
