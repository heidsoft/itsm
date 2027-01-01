package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/slaviolation"
	"itsm-backend/ent/ticket"
	"itsm-backend/internal/datascope"
	ticketrepo "itsm-backend/repository/ticket"

	"go.uber.org/zap"
)

type AnalyticsService struct {
	client       *ent.Client
	logger       *zap.SugaredLogger
	reportExport *ReportExportService
}

func NewAnalyticsService(client *ent.Client, logger *zap.SugaredLogger) *AnalyticsService {
	return &AnalyticsService{
		client:       client,
		logger:       logger,
		reportExport: NewReportExportService(),
	}
}

// 报表读面统一边界（R9）。此前 GetDeepAnalytics / GetTrendPrediction / 工单导出
// 都是 `.All(ctx)` 无上限：一次跨 100 年的 timeRange 会把整张 tickets 表
// 拉进进程内存，handler 的 60s 超时只影响响应、回收不了已分配的内存。
// 与 handlers/incident/report.go 的 366 天窗口上限保持同一口径。
const (
	maxReportWindowDays = 366
	maxReportTickets    = datascope.MaxReportTickets
)

// validateReportWindow 拒绝倒挂与超长窗口，并明确返回 400（AppError）。
// 裸 fmt.Errorf 会被 classifyError 兜底成 500「操作失败」，把调用方参数错误
// 表现成服务端故障（2026-10-18 P1-5 同类问题）。
func validateReportWindow(start, end time.Time) error {
	if !end.After(start) {
		return common.NewBadRequestError("timeRange 结束日期必须晚于起始日期", nil)
	}
	if end.Sub(start) > maxReportWindowDays*24*time.Hour {
		return common.NewBadRequestError(
			fmt.Sprintf("统计窗口不得超过 %d 天，请缩小 timeRange", maxReportWindowDays), nil)
	}
	return nil
}

// GetDeepAnalytics 获取深度分析数据。
//
// R1/R7：此前只有 TenantID 一个谓词——非管理角色能读到/导出全租户工单量、
// 分布、满意度与时长，且分母含已软删工单，与工作台「本人口径」直接矛盾。
// 现在与 /tickets 列表、/tickets/export 共用 repository/ticket.DataScopePredicates
// 与 DeletedAtIsNil，viewer 由认证上下文构造，缺失身份按空集收窄。
func (s *AnalyticsService) GetDeepAnalytics(ctx context.Context, req *dto.DeepAnalyticsRequest, tenantID int, viewer DashboardViewer) (*dto.DeepAnalyticsResponse, error) {
	return s.getDeepAnalytics(ctx, req, tenantID, viewer, nil)
}

func (s *AnalyticsService) getDeepAnalytics(ctx context.Context, req *dto.DeepAnalyticsRequest, tenantID int, viewer DashboardViewer, artifact *reportArtifact) (*dto.DeepAnalyticsResponse, error) {
	s.logger.Infow("Getting deep analytics", "tenant_id", tenantID, "dimensions", req.Dimensions, "scope", scopeKey(viewer))

	// 解析时间范围
	//
	// 这三处是**调用方参数错误**，必须返回 400 而不是 500（2026-10-18 缺陷 P1-5）。
	// 原先返回 fmt.Errorf，经 handler 的 common.FailWithErr 兜底成 500 操作失败，
	// 把「你没传 timeRange」表现为「服务端故障」。改用 AppError 后
	// classifyError 会按 HTTPStatus 归类为 400。
	if len(req.TimeRange) != 2 {
		return nil, common.NewBadRequestError("timeRange 必须恰好包含起止两个日期（YYYY-MM-DD）", nil)
	}
	startTime, err := time.Parse("2006-01-02", req.TimeRange[0])
	if err != nil {
		return nil, common.NewBadRequestError("timeRange 起始日期格式非法，应为 YYYY-MM-DD", err)
	}
	endTime, err := time.Parse("2006-01-02", req.TimeRange[1])
	if err != nil {
		return nil, common.NewBadRequestError("timeRange 结束日期格式非法，应为 YYYY-MM-DD", err)
	}
	endTime = endTime.Add(24 * time.Hour) // 包含结束日期
	if err := validateReportWindow(startTime, endTime); err != nil {
		return nil, err
	}

	// 构建查询：租户 + 软删 + 行级范围 + 窗口，四者与列表/导出同源。
	query := s.client.Ticket.Query().
		Where(
			ticket.TenantIDEQ(tenantID),
			ticket.DeletedAtIsNil(),
			ticket.CreatedAtGTE(startTime),
			ticket.CreatedAtLT(endTime),
		).
		Where(ticketrepo.DataScopePredicates(ticketScope(viewer), viewer.UserID)...)

	// 应用过滤器
	if req.Filters != nil {
		if status, ok := req.Filters["status"].(string); ok && status != "" {
			query = query.Where(ticket.StatusEQ(status))
		}
		if priority, ok := req.Filters["priority"].(string); ok && priority != "" {
			query = query.Where(ticket.PriorityEQ(priority))
		}
		assigneeValue, ok := req.Filters["assigneeId"]
		if !ok {
			// 兼容历史调用方；新 API 契约统一使用 camelCase。
			assigneeValue = req.Filters["assignee_id"]
		}
		if assigneeID, ok := assigneeValue.(float64); ok {
			query = query.Where(ticket.AssigneeIDEQ(int(assigneeID)))
		}
	}

	// 取上限+1 行用于显式拒绝：静默截断会让报表数字"看起来完整"，
	// 这正是本项目最危险的「假成功」缺陷类（见扩展审查 R8）。
	allTickets, err := query.Order(ent.Asc(ticket.FieldID)).Limit(maxReportTickets + 1).All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get tickets", "error", err)
		return nil, fmt.Errorf("failed to get tickets: %w", err)
	}
	if len(allTickets) > maxReportTickets {
		return nil, common.NewBadRequestError(
			fmt.Sprintf("统计范围内工单数超过 %d 条，请缩小时间范围或增加筛选条件", maxReportTickets), nil)
	}

	// 按维度分组统计
	dataPoints := s.analyzeByDimensions(allTickets, req.Dimensions, req.Metrics, req.GroupBy)

	// 计算汇总数据
	summary, err := s.calculateSummary(ctx, tenantID, allTickets)
	if err != nil {
		s.logger.Errorw("Failed to calculate analytics summary", "error", err)
		return nil, fmt.Errorf("failed to calculate summary: %w", err)
	}

	response := &dto.DeepAnalyticsResponse{
		Data:        dataPoints,
		Summary:     summary,
		GeneratedAt: time.Now(),
		// 显式标注口径：tenant=全租户，own=本人创建或受理。
		// 前端「本人口径」与「全租户口径」的数字必须能区分。
		Scope: scopeKey(viewer),
	}

	if artifact != nil {
		artifact.WindowStart = startTime.UTC()
		artifact.WindowEnd = endTime.UTC()
		artifact.EndInclusive = false
		artifact.Scope = response.Scope
		artifact.SourceCount = len(allTickets)
		artifact.RowCount = len(response.Data)
	}
	return response, nil
}

// analyzeByDimensions 按维度分析数据
func (s *AnalyticsService) analyzeByDimensions(tickets []*ent.Ticket, dimensions []string, metrics []string, groupBy *string) []dto.AnalyticsDataPoint {
	dataPoints := make([]dto.AnalyticsDataPoint, 0)

	// 如果指定了groupBy，按该维度分组
	if groupBy != nil && *groupBy != "" {
		groups := make(map[string][]*ent.Ticket)
		for _, t := range tickets {
			key := s.getDimensionValue(t, *groupBy)
			groups[key] = append(groups[key], t)
		}

		for key, groupTickets := range groups {
			point := dto.AnalyticsDataPoint{
				Name: key,
			}
			point = s.calculateMetrics(point, groupTickets, metrics)
			dataPoints = append(dataPoints, point)
		}
	} else {
		// 按第一个维度分组
		if len(dimensions) > 0 {
			groups := make(map[string][]*ent.Ticket)
			for _, t := range tickets {
				key := s.getDimensionValue(t, dimensions[0])
				groups[key] = append(groups[key], t)
			}

			for key, groupTickets := range groups {
				point := dto.AnalyticsDataPoint{
					Name: key,
				}
				point = s.calculateMetrics(point, groupTickets, metrics)
				dataPoints = append(dataPoints, point)
			}
		}
	}

	return dataPoints
}

// getDimensionValue 获取维度值
func (s *AnalyticsService) getDimensionValue(t *ent.Ticket, dimension string) string {
	switch dimension {
	case "status":
		return t.Status
	case "priority":
		return t.Priority
	case "assignee":
		if t.AssigneeID > 0 {
			return fmt.Sprintf("用户%d", t.AssigneeID)
		}
		return "未分配"
	case "category":
		if t.CategoryID > 0 {
			return fmt.Sprintf("分类%d", t.CategoryID)
		}
		return "未分类"
	default:
		return "未知"
	}
}

// calculateMetrics 计算指标
func (s *AnalyticsService) calculateMetrics(point dto.AnalyticsDataPoint, tickets []*ent.Ticket, metrics []string) dto.AnalyticsDataPoint {
	point.Count = len(tickets)

	for _, metric := range metrics {
		switch metric {
		case "count":
			point.Value = float64(len(tickets))
		case "response_time":
			// 计算平均响应时间（如果有首次响应时间）
			var totalMinutes float64
			var count int
			for _, t := range tickets {
				if !t.FirstResponseAt.IsZero() && !t.CreatedAt.IsZero() {
					minutes := t.FirstResponseAt.Sub(t.CreatedAt).Minutes()
					totalMinutes += minutes
					count++
				}
			}
			if count > 0 {
				avg := totalMinutes / float64(count)
				point.AvgTime = &avg
			}
		case "resolution_time":
			// 计算平均解决时间
			var totalMinutes float64
			var count int
			for _, t := range tickets {
				if !t.ResolvedAt.IsZero() && !t.CreatedAt.IsZero() {
					minutes := t.ResolvedAt.Sub(t.CreatedAt).Minutes()
					totalMinutes += minutes
					count++
				}
			}
			if count > 0 {
				avg := totalMinutes / float64(count)
				point.AvgTime = &avg
			}
		}
	}

	return point
}

// calculateSummary 计算汇总数据
func (s *AnalyticsService) calculateSummary(ctx context.Context, tenantID int, tickets []*ent.Ticket) (dto.AnalyticsSummary, error) {
	summary := dto.AnalyticsSummary{
		Total: len(tickets),
	}

	var resolvedCount int
	var totalResponseTime, totalResolutionTime float64
	var responseCount, resolutionCount int

	for _, t := range tickets {
		if t.Status == "resolved" || t.Status == "closed" {
			resolvedCount++
		}

		if !t.FirstResponseAt.IsZero() && !t.CreatedAt.IsZero() {
			totalResponseTime += t.FirstResponseAt.Sub(t.CreatedAt).Minutes()
			responseCount++
		}

		if !t.ResolvedAt.IsZero() && !t.CreatedAt.IsZero() {
			totalResolutionTime += t.ResolvedAt.Sub(t.CreatedAt).Minutes()
			resolutionCount++
		}
	}

	summary.Resolved = resolvedCount

	if responseCount > 0 {
		summary.AvgResponseTime = totalResponseTime / float64(responseCount)
	}
	if resolutionCount > 0 {
		summary.AvgResolutionTime = totalResolutionTime / float64(resolutionCount)
	}

	// SLA 合规率：权威事实是 SLAViolation 记录（由 SLA 监控域写入），
	// 有违规记录的工单即不合规，合规率 = (总数 - 有违规的工单数) / 总数。
	// 不能用解决率冒充——已解决可能超时违规，未解决也可能仍在 SLA 内。
	// 查询失败上抛，不伪造数字（与 Dashboard 口径一致：按 ticket_id 去重）。
	if len(tickets) > 0 {
		ids := make([]int, 0, len(tickets))
		for _, t := range tickets {
			ids = append(ids, t.ID)
		}
		violations, err := s.client.SLAViolation.Query().
			Where(
				slaviolation.TenantIDEQ(tenantID),
				// 多态 ticket_id：只认工单域违约，事件/问题同号记录不得拉低工单合规率。
				slaviolation.TicketTypeEQ("ticket"),
				slaviolation.TicketIDIn(ids...),
			).
			All(ctx)
		if err != nil {
			return dto.AnalyticsSummary{}, fmt.Errorf("query sla violations for analytics summary: %w", err)
		}
		breached := make(map[int]struct{}, len(violations))
		for _, v := range violations {
			breached[v.TicketID] = struct{}{}
		}
		summary.SLACompliance = float64(len(tickets)-len(breached)) / float64(len(tickets)) * 100
	}

	// 计算客户满意度（基于评分）
	var totalRating float64
	var ratingCount int
	for _, t := range tickets {
		if t.Rating > 0 {
			totalRating += float64(t.Rating)
			ratingCount++
		}
	}
	if ratingCount > 0 {
		summary.CustomerSatisfaction = totalRating / float64(ratingCount)
	}

	return summary, nil
}

// ExportAnalytics 导出分析数据
func (s *AnalyticsService) ExportAnalytics(ctx context.Context, req *dto.DeepAnalyticsRequest, format string, tenantID int, viewer DashboardViewer) ([]byte, string, error) {
	if format != "csv" && format != "excel" {
		return nil, "", common.NewBadRequestError("unsupported format: 仅支持 CSV 和 Excel", nil)
	}
	if viewer.UserID <= 0 || tenantID <= 0 {
		return nil, "", common.NewUnauthorizedError("导出需要有效的租户和用户身份")
	}
	artifact := reportArtifact{Format: format}
	response, err := s.getDeepAnalytics(ctx, req, tenantID, viewer, &artifact)
	if err != nil {
		return nil, "", err
	}
	var content []byte
	var name string
	if format == "csv" {
		content, name, err = s.exportToCSV(response)
	} else {
		content, name, err = s.reportExport.ExportToExcel(ctx, response)
	}
	if err != nil {
		return nil, "", err
	}
	if err = artifact.record(ctx, s.client, tenantID, viewer.UserID, "analytics", content); err != nil {
		return nil, "", err
	}
	return content, name, nil
}

// exportToCSV 导出为CSV格式
func (s *AnalyticsService) exportToCSV(response *dto.DeepAnalyticsResponse) ([]byte, string, error) {
	var csvData bytes.Buffer
	csvData.WriteString("\xEF\xBB\xBF")
	w := csv.NewWriter(&csvData)
	if err := w.Write([]string{"名称", "数值", "数量", "平均时间"}); err != nil {
		return nil, "", err
	}

	// 数据行
	for _, point := range response.Data {
		avgTime := ""
		if point.AvgTime != nil {
			avgTime = fmt.Sprintf("%.2f", *point.AvgTime)
		}
		if err := w.Write([]string{neutralizeSpreadsheetFormula(point.Name), fmt.Sprintf("%.2f", point.Value), fmt.Sprint(point.Count), avgTime}); err != nil {
			return nil, "", err
		}
	}

	// 添加汇总信息
	_ = w.Write([]string{})
	_ = w.Write([]string{"汇总信息"})
	_ = w.Write([]string{"总计", fmt.Sprint(response.Summary.Total)})
	_ = w.Write([]string{"已解决", fmt.Sprint(response.Summary.Resolved)})
	_ = w.Write([]string{"平均响应时间", fmt.Sprintf("%.2f", response.Summary.AvgResponseTime)})
	_ = w.Write([]string{"平均解决时间", fmt.Sprintf("%.2f", response.Summary.AvgResolutionTime)})
	_ = w.Write([]string{"SLA合规率", fmt.Sprintf("%.2f%%", response.Summary.SLACompliance)})
	_ = w.Write([]string{"客户满意度", fmt.Sprintf("%.2f", response.Summary.CustomerSatisfaction)})
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, "", err
	}

	filename := fmt.Sprintf("analytics_%s.csv", time.Now().Format("20060102_150405"))
	return csvData.Bytes(), filename, nil
}

// GetTicketStats 获取工单分析概览（轻量聚合，/api/v1/analytics/tickets 用）
func (s *AnalyticsService) GetTicketStats(ctx context.Context, tenantID int) (*dto.AnalyticsTicketStatsResponse, error) {
	// 1. 按状态分组
	// 必须初始化为空切片：Ent 的 GroupBy().Scan() 在零行时不会写入目标切片，
	// 用 var 声明会留下 nil → JSON 序列化为 null → 统一服务质量视图的
	// ServiceQualityOverview 直接 .map(statusGroups) 会整页崩溃。
	// 与问题域 ToStatsResponse / 变更域 ToStatsDTO 的空数组归一保持同一契约：
	// 「块未装配」用块缺省（null）表达，「已装配但无数据」用空数组（[]）表达。
	statusGroups := make([]dto.TicketStatusGroup, 0)
	err := s.client.Ticket.Query().
		Where(ticket.TenantIDEQ(tenantID)).
		GroupBy(ticket.FieldStatus).
		Aggregate(ent.Count()).
		Scan(ctx, &statusGroups)
	if err != nil {
		return nil, fmt.Errorf("failed to group by status: %w", err)
	}

	// 2. 总数
	total, err := s.client.Ticket.Query().
		Where(ticket.TenantIDEQ(tenantID)).
		Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to count tickets: %w", err)
	}

	// 3. 30 天趋势（按天）
	thirtyDaysAgo := time.Now().AddDate(0, 0, -30)
	rawDB, err := s.client.Ticket.Query().
		Where(ticket.TenantIDEQ(tenantID)).
		Where(ticket.CreatedAtGTE(thirtyDaysAgo)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query trend: %w", err)
	}
	trendMap := make(map[string]int)
	for _, t := range rawDB {
		day := t.CreatedAt.Format("2006-01-02")
		trendMap[day]++
	}
	trendSlice := make([]dto.TicketTrendPoint, 0, len(trendMap))
	for day, cnt := range trendMap {
		trendSlice = append(trendSlice, dto.TicketTrendPoint{Date: day, Count: cnt})
	}

	// 4. 按优先级（同状态分组：零行时必须是空数组而非 null）
	priorityGroups := make([]dto.TicketPriorityGroup, 0)
	err = s.client.Ticket.Query().
		Where(ticket.TenantIDEQ(tenantID)).
		GroupBy(ticket.FieldPriority).
		Aggregate(ent.Count()).
		Scan(ctx, &priorityGroups)
	if err != nil {
		return nil, fmt.Errorf("failed to group by priority: %w", err)
	}

	return &dto.AnalyticsTicketStatsResponse{
		Total:          total,
		StatusGroups:   statusGroups,
		PriorityGroups: priorityGroups,
		Trend30d:       trendSlice,
		GeneratedAt:    time.Now().Format(time.RFC3339),
	}, nil
}
