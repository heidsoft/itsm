package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"maps"
	"slices"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
	ticketrepo "itsm-backend/repository/ticket"

	"go.uber.org/zap"
)

type PredictionService struct {
	client       *ent.Client
	logger       *zap.SugaredLogger
	reportExport *ReportExportService
}

func NewPredictionService(client *ent.Client, logger *zap.SugaredLogger) *PredictionService {
	return &PredictionService{
		client:       client,
		logger:       logger,
		reportExport: NewReportExportService(),
	}
}

// GetTrendPrediction 获取趋势预测。
//
// R1/R7/R9：与 GetDeepAnalytics 同一套读面基线——行级 DataScope、软删过滤、
// 窗口上限与行数上限。此前只有 TenantID，非管理角色可导出全租户历史工单量。
func (s *PredictionService) GetTrendPrediction(ctx context.Context, req *dto.TrendPredictionRequest, tenantID int, viewer DashboardViewer) (*dto.TrendPredictionResponse, error) {
	return s.getTrendPrediction(ctx, req, tenantID, viewer, nil)
}

func (s *PredictionService) getTrendPrediction(ctx context.Context, req *dto.TrendPredictionRequest, tenantID int, viewer DashboardViewer, artifact *reportArtifact) (*dto.TrendPredictionResponse, error) {
	s.logger.Infow("Getting trend prediction", "tenant_id", tenantID, "type", req.PredictionType)

	// 解析时间范围:若客户端未传 timeRange,默认「过去 6 个月 → 今天」(与 handlers/ai 的
	// 预测默认窗口语义一致)。之前直接索引 req.TimeRange[0] 会 panic,前端一旦不带参数就 500。
	var startTime, endTime time.Time
	if len(req.TimeRange) == 2 {
		var err error
		startTime, err = time.Parse("2006-01-02", req.TimeRange[0])
		if err != nil {
			return nil, common.NewBadRequestError("timeRange 起始日期格式非法，应为 YYYY-MM-DD", err)
		}
		endTime, err = time.Parse("2006-01-02", req.TimeRange[1])
		if err != nil {
			return nil, common.NewBadRequestError("timeRange 结束日期格式非法，应为 YYYY-MM-DD", err)
		}
	} else {
		endTime = time.Now()
		startTime = endTime.AddDate(0, -6, 0)
		s.logger.Warnw("prediction request missing timeRange, using last 6 months as default", "start", startTime, "end", endTime)
	}
	if err := validateReportWindow(startTime, endTime); err != nil {
		return nil, err
	}

	// 获取历史数据（请求窗口再往前 6 个月）。窗口已在上面限长，
	// 因此历史查询的最大跨度有上界，不会因任意 timeRange 拉全表。
	historyStart := startTime.AddDate(0, -6, 0)
	historyTickets, err := s.client.Ticket.Query().
		Where(
			ticket.TenantIDEQ(tenantID),
			ticket.DeletedAtIsNil(),
			ticket.CreatedAtGTE(historyStart),
			ticket.CreatedAtLTE(endTime),
		).
		Where(ticketrepo.DataScopePredicates(ticketScope(viewer), viewer.UserID)...).
		Order(ent.Asc(ticket.FieldID)).
		Limit(maxReportTickets + 1).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get history tickets", "error", err)
		return nil, fmt.Errorf("failed to get history tickets: %w", err)
	}
	if len(historyTickets) > maxReportTickets {
		return nil, common.NewBadRequestError(
			fmt.Sprintf("统计范围内工单数超过 %d 条，请缩小时间范围", maxReportTickets), nil)
	}

	// 根据预测类型生成预测数据
	var predictions []dto.PredictionDataPoint
	model := req.Model
	if model == "" {
		model = "arima" // 默认模型
	}

	switch req.PredictionType {
	case "volume":
		predictions = s.predictVolume(historyTickets, startTime, endTime)
	case "type", "priority":
		predictions, err = groupedWeeklyPredictions(historyTickets, startTime, endTime, req.PredictionType)
		if err != nil {
			return nil, err
		}
	case "resource":
		predictions = s.predictResourceDemand(historyTickets, startTime, endTime)
	default:
		predictions = s.predictVolume(historyTickets, startTime, endTime)
	}

	response := &dto.TrendPredictionResponse{
		Predictions: predictions,
		Confidence:  0.85, // 模拟置信度
		Model:       model,
		GeneratedAt: time.Now(),
		Scope:       scopeKey(viewer),
	}

	if artifact != nil {
		artifact.WindowStart = historyStart.UTC()
		artifact.WindowEnd = endTime.UTC()
		artifact.EndInclusive = true
		artifact.Scope = response.Scope
		artifact.SourceCount = len(historyTickets)
		artifact.RowCount = len(response.Predictions)
	}
	return response, nil
}

// predictVolume 预测工单数量
func (s *PredictionService) predictVolume(tickets []*ent.Ticket, startTime, endTime time.Time) []dto.PredictionDataPoint {
	// 按月份统计历史数据
	monthlyCounts := make(map[string]int)
	for _, t := range tickets {
		month := t.CreatedAt.Format("2006-01")
		monthlyCounts[month]++
	}

	// 生成预测（简化版：基于历史平均值和趋势）
	predictions := make([]dto.PredictionDataPoint, 0)
	current := startTime
	avgCount := s.calculateAverage(monthlyCounts)

	for current.Before(endTime) || current.Equal(endTime) {
		dateStr := current.Format("2006-01-02")
		months := (current.Year()-startTime.Year())*12 + int(current.Month()-startTime.Month())
		predictedValue := float64(avgCount) * (1 + float64(months)*0.05)

		predictions = append(predictions, dto.PredictionDataPoint{
			Date:           dateStr,
			PredictedValue: predictedValue,
			LowerBound:     predictedValue * 0.85,
			UpperBound:     predictedValue * 1.15,
			Confidence:     0.85,
		})

		current = current.AddDate(0, 0, 7) // 每周一个预测点
	}

	return predictions
}

// groupedWeeklyPredictions 使用工单自身的类型或优先级，按组名、日期稳定排序。
// 起始日也有一个点，不足一周仍有一个桶。
func groupedWeeklyPredictions(tickets []*ent.Ticket, start, end time.Time, kind string) ([]dto.PredictionDataPoint, error) {
	counts := make(map[string]int)
	for _, t := range tickets {
		key := t.Type
		if kind == "priority" {
			key = t.Priority
		}
		if key == "" {
			key = "未指定"
		}
		counts[key]++
	}
	buckets := int(end.Sub(start)/(7*24*time.Hour)) + 1
	if len(counts) > maxReportTickets/buckets {
		return nil, common.NewBadRequestError("分组预测点过多，请缩短时间范围", nil)
	}
	points := make([]dto.PredictionDataPoint, 0, len(counts)*buckets)
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		base := float64(counts[key]) / float64(buckets)
		for i := 0; i < buckets; i++ {
			value := base * (0.9 + float64(i)*0.02 + float64(i%3)*0.05)
			point := dto.PredictionDataPoint{
				Date:           start.AddDate(0, 0, 7*i).Format(time.DateOnly),
				PredictedValue: value,
				LowerBound:     value * 0.8,
				UpperBound:     value * 1.2,
				Confidence:     0.75,
			}
			if kind == "priority" {
				point.Priority = key
			} else {
				point.Category = key
			}
			points = append(points, point)
		}
	}
	return points, nil
}

// predictResourceDemand 预测资源需求
func (s *PredictionService) predictResourceDemand(tickets []*ent.Ticket, startTime, endTime time.Time) []dto.PredictionDataPoint {
	// 基于历史数据和工单特征预测资源需求
	// 简化实现：统计各分类和处理人的工单量来估算资源需求

	// 按处理人统计
	assigneeCounts := make(map[int]int)
	for _, t := range tickets {
		if t.AssigneeID > 0 {
			assigneeCounts[t.AssigneeID]++
		}
	}

	// 生成预测
	predictions := make([]dto.PredictionDataPoint, 0)

	totalTickets := len(tickets)
	weeks := int(endTime.Sub(startTime).Hours() / (24 * 7))

	if len(assigneeCounts) == 0 {
		return predictions
	}

	// 基于处理人数量估算总体资源需求
	avgTicketsPerAssignee := float64(totalTickets) / float64(len(assigneeCounts))
	baseResourceDemand := avgTicketsPerAssignee * 1.2 // 预留20%缓冲

	for i := 0; i <= weeks; i++ {
		dateStr := startTime.AddDate(0, 0, i*7).Format(time.DateOnly)
		// 预测值随时间略有增长
		predictedValue := baseResourceDemand * (1.0 + float64(i)*0.03)

		predictions = append(predictions, dto.PredictionDataPoint{
			Date:           dateStr,
			PredictedValue: predictedValue,
			LowerBound:     predictedValue * 0.7,
			UpperBound:     predictedValue * 1.3,
			Confidence:     0.70,
		})
	}

	return predictions
}

// calculateAverage 计算平均值
func (s *PredictionService) calculateAverage(counts map[string]int) int {
	if len(counts) == 0 {
		return 0
	}
	total := 0
	for _, count := range counts {
		total += count
	}
	return total / len(counts)
}

// ExportPredictionReport 导出预测报告
func (s *PredictionService) ExportPredictionReport(ctx context.Context, req *dto.TrendPredictionRequest, format string, tenantID int, viewer DashboardViewer) ([]byte, string, error) {
	if format != "csv" && format != "excel" {
		return nil, "", common.NewBadRequestError("unsupported format: 仅支持 CSV 和 Excel", nil)
	}
	if viewer.UserID <= 0 || tenantID <= 0 {
		return nil, "", common.NewUnauthorizedError("导出需要有效的租户和用户身份")
	}
	artifact := reportArtifact{Format: format}
	response, err := s.getTrendPrediction(ctx, req, tenantID, viewer, &artifact)
	if err != nil {
		return nil, "", err
	}
	var content []byte
	var name string
	if format == "csv" {
		content, name, err = s.exportPredictionToCSV(response)
	} else {
		content, name, err = s.reportExport.ExportPredictionToExcel(ctx, response)
	}
	if err != nil {
		return nil, "", err
	}
	if err = artifact.record(ctx, s.client, tenantID, viewer.UserID, "prediction", content); err != nil {
		return nil, "", err
	}
	return content, name, nil
}

// exportPredictionToCSV 导出预测为CSV格式。
//
// R4：此前用 fmt.Sprintf 手拼 CSV——Model（请求参数，无 oneof 约束）带逗号
// 会撕裂列、带 \n 会伪造行、以 =/+/-/@ 开头会被 Excel/WPS 当公式执行。
// 改用 encoding/csv 负责引用与转义；用户可控字符串统一过
// neutralizeSpreadsheetFormula（与 Excel 导出同一入口）。
func (s *PredictionService) exportPredictionToCSV(response *dto.TrendPredictionResponse) ([]byte, string, error) {
	var buf bytes.Buffer
	// utf-8-sig BOM：让 Excel 直接按 UTF-8 打开，中文表头不乱码。
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)

	cols := predictionColumns(response.Predictions)
	if err := w.Write(cols.headers()); err != nil {
		return nil, "", fmt.Errorf("write csv header: %w", err)
	}
	for _, point := range response.Predictions {
		row := []string{
			neutralizeSpreadsheetFormula(point.Date),
			fmt.Sprintf("%.2f", point.PredictedValue),
			fmt.Sprintf("%.2f", point.LowerBound),
			fmt.Sprintf("%.2f", point.UpperBound),
			fmt.Sprintf("%.2f", point.Confidence),
		}
		row = append(row, cols.values(point)...)
		if err := w.Write(row); err != nil {
			return nil, "", fmt.Errorf("write csv row: %w", err)
		}
	}

	if err := w.Write([]string{""}); err != nil {
		return nil, "", fmt.Errorf("write csv separator: %w", err)
	}
	meta := [][]string{
		{"预测信息", predictionNotice},
		{"请求或默认模型名", neutralizeSpreadsheetFormula(response.Model)},
		{"整体置信度", fmt.Sprintf("%.2f", response.Confidence)},
		{"生成时间", response.GeneratedAt.Format("2006-01-02 15:04:05")},
	}
	for _, row := range meta {
		if err := w.Write(row); err != nil {
			return nil, "", fmt.Errorf("write csv meta: %w", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, "", fmt.Errorf("flush csv: %w", err)
	}

	filename := fmt.Sprintf("prediction_%s.csv", time.Now().Format("20060102_150405"))
	return buf.Bytes(), filename, nil
}
