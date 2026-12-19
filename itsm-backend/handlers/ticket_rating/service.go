// 工单评分领域的业务逻辑。
// 2026-11-07 从 service/ticket_rating_service.go 迁入（批次 1 第三批），保持导出符号与行为不变。
package ticket_rating

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	entcategory "itsm-backend/ent/ticketcategory"
	entuser "itsm-backend/ent/user"

	"go.uber.org/zap"
)

// ratingDateLayout 是评分统计日期参数的唯一格式（与 DTO binding 的
// `datetime=2006-01-02` 必须保持一致）。两处若分歧，会出现「HTTP 层放行、
// service 层又拒掉」的诡异组合。
const ratingDateLayout = "2006-01-02"

// NotificationService 是评分域对通知能力的最小依赖（依赖倒置）。
// 具体实现由 internal/bootstrap 注入，域包不再依赖 service/。
type NotificationService interface {
	SendNotification(ctx context.Context, ticketID int, req *dto.SendTicketNotificationRequest, tenantID int) error
}

type TicketRatingService struct {
	client              *ent.Client
	logger              *zap.SugaredLogger
	notificationService NotificationService // 可选的通知服务（由组合根注入）
}

func NewTicketRatingService(client *ent.Client, logger *zap.SugaredLogger) *TicketRatingService {
	return &TicketRatingService{
		client: client,
		logger: logger,
	}
}

// SetNotificationService 设置通知服务（用于依赖注入）
func (s *TicketRatingService) SetNotificationService(notificationService NotificationService) {
	s.notificationService = notificationService
}

// SubmitRating 提交工单评分
func (s *TicketRatingService) SubmitRating(
	ctx context.Context,
	ticketID int,
	req *dto.SubmitTicketRatingRequest,
	ratedBy int,
	tenantID int,
) (*dto.TicketRatingResponse, error) {
	s.logger.Infow("Submitting ticket rating", "ticket_id", ticketID, "rating", req.Rating, "rated_by", ratedBy)

	// 验证工单是否存在且属于当前租户
	ticketEntity, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}

	// 验证工单状态（只有已解决或已关闭的工单才能评分）
	if ticketEntity.Status != "resolved" && ticketEntity.Status != "closed" {
		return nil, common.NewBusinessError(common.ParamErrorCode, "只能对已解决或已关闭的工单进行评分", "")
	}

	// 验证评分人是否为申请人
	if ticketEntity.RequesterID != ratedBy {
		return nil, common.NewBusinessError(common.ForbiddenCode, "只有申请人可以评分", "")
	}

	// 检查是否已经评分过
	if ticketEntity.Rating > 0 {
		return nil, common.NewBusinessError(common.ConflictCode, "该工单已经评分过了", "")
	}

	// 更新工单评分。评分字段用条件更新（未评：rating IS NULL 或 =0）完成
	// 「读取时未评 → 写入时仍未评」的原子保证：check-then-write 的窗口内
	// 第二个并发请求在条件更新 0 行命中时被拒绝，而不是静默覆盖第一次评分。
	// Save 返回受影响行数（非实体），命中后按 id+tenant 重读权威状态组装响应。
	now := time.Now()
	affected, err := s.client.Ticket.Update().
		Where(
			ticket.ID(ticketID),
			ticket.TenantIDEQ(tenantID),
			ticket.Or(
				ticket.RatingIsNil(),
				ticket.RatingEQ(0),
			),
		).
		SetRating(req.Rating).
		SetNillableRatingComment(&req.Comment).
		SetNillableRatedAt(&now).
		SetRatedBy(ratedBy).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to submit rating", "error", err)
		return nil, fmt.Errorf("failed to submit rating: %w", err)
	}
	if affected == 0 {
		// 并发竞态：读取时未评分，写入时已被第一个请求评过（或工单在此间隙
		// 被删）→ 不静默覆盖，统一按「已评分」业务冲突处理。
		return nil, common.NewBusinessError(common.ConflictCode, "该工单已经评分过了", "")
	}

	// 重读评分后的权威状态（条件更新只返回受影响行数）。
	updatedTicket, err := s.client.Ticket.Query().
		Where(ticket.ID(ticketID), ticket.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to reload rated ticket", "error", err)
		return nil, fmt.Errorf("reload rated ticket: %w", err)
	}

	// 获取评分人信息
	ratedByUser, _ := s.client.User.Query().
		Where(entuser.ID(ratedBy), entuser.TenantIDEQ(tenantID)).
		First(ctx)

	// 发送通知给处理人
	if s.notificationService != nil && updatedTicket.AssigneeID > 0 {
		content := fmt.Sprintf("工单 #%s 收到了 %d 星评分", updatedTicket.TicketNumber, req.Rating)
		if req.Comment != "" {
			content += fmt.Sprintf("，评论：%s", req.Comment)
		}
		if err := s.notificationService.SendNotification(ctx, ticketID, &dto.SendTicketNotificationRequest{
			UserIDs: []int{updatedTicket.AssigneeID},
			Type:    "rating",
			Channel: "in_app",
			Content: content,
		}, tenantID); err != nil {
			s.logger.Warnw("Failed to send rating notification", "error", err)
		}
	}

	var ratedAt *time.Time
	if !updatedTicket.RatedAt.IsZero() {
		ratedAt = &updatedTicket.RatedAt
	}
	response := &dto.TicketRatingResponse{
		Rating:  updatedTicket.Rating,
		Comment: updatedTicket.RatingComment,
		RatedAt: ratedAt,
		RatedBy: updatedTicket.RatedBy,
	}
	if ratedByUser != nil {
		response.RatedByName = ratedByUser.Name
	}

	return response, nil
}

// GetRating 获取工单评分
func (s *TicketRatingService) GetRating(
	ctx context.Context,
	ticketID int,
	tenantID int,
) (*dto.TicketRatingResponse, error) {
	ticketEntity, err := s.client.Ticket.Query().
		Where(
			ticket.ID(ticketID),
			ticket.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticket not found: %w", err)
	}

	if ticketEntity.Rating == 0 {
		return nil, nil // 未评分
	}

	// 获取评分人信息：必须限定在工单所属租户内。ticket.rated_by 是无 FK edge
	// 的裸整数字段，历史跨租写入 bug 可在租户 A 工单上留下指向他租用户的
	// rated_by；用仅主键的 User.Get 会把他租真实姓名回显给本租读者（QA-0371
	// 读面身份泄漏）。查不到即留空，与「引用对象已不存在/不可见」的既有降级
	// 口径一致，不抛错、不放大信息。
	var ratedByName string
	if ticketEntity.RatedBy > 0 {
		ratedByUser, err := s.client.User.Query().
			Where(entuser.ID(ticketEntity.RatedBy), entuser.TenantIDEQ(tenantID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			s.logger.Warnw("Failed to resolve rating rater", "error", err,
				"rated_by", ticketEntity.RatedBy, "tenant_id", tenantID)
		}
		if ratedByUser != nil {
			ratedByName = ratedByUser.Name
		}
	}

	var ratedAt *time.Time
	if !ticketEntity.RatedAt.IsZero() {
		ratedAt = &ticketEntity.RatedAt
	}

	return &dto.TicketRatingResponse{
		Rating:      ticketEntity.Rating,
		Comment:     ticketEntity.RatingComment,
		RatedAt:     ratedAt,
		RatedBy:     ticketEntity.RatedBy,
		RatedByName: ratedByName,
	}, nil
}

// GetRatingStats 获取评分统计
func (s *TicketRatingService) GetRatingStats(
	ctx context.Context,
	req *dto.GetRatingStatsRequest,
) (*dto.RatingStatsResponse, error) {
	query := s.client.Ticket.Query().
		Where(
			ticket.TenantID(req.TenantID),
			ticket.RatingGT(0), // 只统计已评分的工单
		)

	// 添加筛选条件
	if req.AssigneeID != nil {
		query = query.Where(ticket.AssigneeID(*req.AssigneeID))
	}
	if req.CategoryID != nil {
		query = query.Where(ticket.CategoryID(*req.CategoryID))
	}
	// 日期筛选：解析失败必须报错，不得静默丢弃。
	//
	// 旧实现是 `if err == nil { query = query.Where(...) }` —— 没有 else 分支。
	// 传 `startDate=abc` 时该筛选条件直接消失，查询退化为「全历史评分」，
	// 而响应里没有任何字段能暴露「筛选没生效」；使用者拿着一份标注了日期区间、
	// 内容却是全历史的报表去做决策。DTO 层已有 binding 兜住 HTTP 入口，
	// 这里是第二道：service 也可能被定时报表、导出任务等非 HTTP 入口直接调用。
	if req.StartDate != nil {
		startDate, err := time.Parse(ratingDateLayout, *req.StartDate)
		if err != nil {
			return nil, common.NewBusinessError(common.ParamErrorCode,
				"开始日期格式错误，应为 YYYY-MM-DD", "")
		}
		query = query.Where(ticket.RatedAtGTE(startDate))
	}
	if req.EndDate != nil {
		endDate, err := time.Parse(ratingDateLayout, *req.EndDate)
		if err != nil {
			return nil, common.NewBusinessError(common.ParamErrorCode,
				"结束日期格式错误，应为 YYYY-MM-DD", "")
		}
		// 结束日期应该是当天的23:59:59，否则「截至今天」会把今天的评分漏掉。
		endDate = endDate.Add(24*time.Hour - time.Second)
		query = query.Where(ticket.RatedAtLTE(endDate))
	}

	// 获取所有已评分的工单
	ratedTickets, err := query.All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get rated tickets", "error", err)
		return nil, fmt.Errorf("failed to get rated tickets: %w", err)
	}

	// 计算统计信息
	totalRatings := len(ratedTickets)
	if totalRatings == 0 {
		return &dto.RatingStatsResponse{
			TotalRatings:       0,
			AverageRating:      0,
			RatingDistribution: make(map[int]int),
		}, nil
	}

	// 计算总分和平均分
	totalScore := 0
	ratingDistribution := make(map[int]int)
	for _, t := range ratedTickets {
		totalScore += t.Rating
		ratingDistribution[t.Rating]++
	}
	averageRating := float64(totalScore) / float64(totalRatings)

	// 按处理人统计
	assigneeStats := make(map[int]*dto.AssigneeRatingStats)
	assigneeScores := make(map[int][]int) // assigneeID -> []ratings

	for _, t := range ratedTickets {
		if t.AssigneeID > 0 {
			assigneeScores[t.AssigneeID] = append(assigneeScores[t.AssigneeID], t.Rating)
		}
	}

	for assigneeID, ratings := range assigneeScores {
		total := 0
		for _, r := range ratings {
			total += r
		}
		avg := float64(total) / float64(len(ratings))

		// 获取处理人姓名：必须限定在报表所属租户内。历史跨租写入 bug 可能在
		// 本租工单上留下指向他租用户的 assignee_id；用仅主键的 User.Get 会把
		// 他租真实姓名显示进本租报表（QA-0346 读面身份泄漏）。查不到即留空，
		// 与「引用对象已不存在/不可见」的既有降级口径一致，不抛错、不放大信息。
		assigneeName := ""
		assignee, err := s.client.User.Query().
			Where(entuser.ID(assigneeID), entuser.TenantIDEQ(req.TenantID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			s.logger.Warnw("Failed to resolve rating assignee", "error", err,
				"assignee_id", assigneeID, "tenant_id", req.TenantID)
		}
		if assignee != nil {
			assigneeName = assignee.Name
		}

		assigneeStats[assigneeID] = &dto.AssigneeRatingStats{
			AssigneeID:    assigneeID,
			AssigneeName:  assigneeName,
			TotalRatings:  len(ratings),
			AverageRating: avg,
		}
	}

	// 按分类统计
	categoryStats := make(map[int]*dto.CategoryRatingStats)
	categoryScores := make(map[int][]int) // categoryID -> []ratings

	for _, t := range ratedTickets {
		if t.CategoryID > 0 {
			categoryScores[t.CategoryID] = append(categoryScores[t.CategoryID], t.Rating)
		}
	}

	for categoryID, ratings := range categoryScores {
		total := 0
		for _, r := range ratings {
			total += r
		}
		avg := float64(total) / float64(len(ratings))

		// 获取分类名称：同样限定报表租户，防止他租分类名经本租报表外泄（QA-0346）。
		categoryName := ""
		category, err := s.client.TicketCategory.Query().
			Where(entcategory.ID(categoryID), entcategory.TenantIDEQ(req.TenantID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			s.logger.Warnw("Failed to resolve rating category", "error", err,
				"category_id", categoryID, "tenant_id", req.TenantID)
		}
		if category != nil {
			categoryName = category.Name
		}

		categoryStats[categoryID] = &dto.CategoryRatingStats{
			CategoryID:    categoryID,
			CategoryName:  categoryName,
			TotalRatings:  len(ratings),
			AverageRating: avg,
		}
	}

	return &dto.RatingStatsResponse{
		TotalRatings:       totalRatings,
		AverageRating:      averageRating,
		RatingDistribution: ratingDistribution,
		ByAssignee:         assigneeStats,
		ByCategory:         categoryStats,
	}, nil
}
