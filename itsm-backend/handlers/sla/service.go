package sla

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"go.uber.org/zap"

	"itsm-backend/common"
	"itsm-backend/dto"
	ticketrepo "itsm-backend/repository/ticket"
)

// 监控/绩效查询的失败语义。handler 据此映射 HTTP status 与业务 code，
// 不得把参数错误、缺少租户和内部故障一律返回 500。
var (
	// ErrTenantRequired 缺少租户上下文时 fail closed，禁止回退到默认租户。
	ErrTenantRequired = errors.New("sla: tenant context is required")
	// ErrInvalidWindow 统计窗口非法（结束时间必须晚于开始时间）。
	ErrInvalidWindow = errors.New("sla: invalid monitoring window")
	// ErrInvalidDimension 绩效分组维度不受支持。
	ErrInvalidDimension = errors.New("sla: unsupported performance dimension")
)

// DefaultMonitoringWindow 未显式传入统计窗口时沿用历史默认值：最近 30 天。
const DefaultMonitoringWindow = 30 * 24 * time.Hour

type Service struct {
	repo   Repository
	logger *zap.SugaredLogger
}

func NewService(repo Repository, logger *zap.SugaredLogger) *Service {
	return &Service{
		repo:   repo,
		logger: logger,
	}
}

// SLADefinition CRUD

// definitionPriorityValues 是 SLA 定义允许写入的优先级词表，取自工单域枚举
// repository/ticket，与 dto/ticket_dto.go 的 oneof=low medium high critical urgent
// 同源。ent/schema/sladefinition.go 的 priority 是无约束自由字符串，而匹配引擎
// （internal/services/ticket_sla_service.go getSLADefinition）拿工单的 priority
// 原样按该列精确查询，词表只能由应用层在写面守住。
func definitionPriorityValues() []string {
	return []string{
		string(ticketrepo.PriorityLow),
		string(ticketrepo.PriorityMedium),
		string(ticketrepo.PriorityHigh),
		string(ticketrepo.PriorityUrgent),
		string(ticketrepo.PriorityCritical),
	}
}

// validateDefinitionPriority 空值表示「不限优先级」的通用定义，存储层落 NULL，
// 由匹配引擎的 PriorityIsNil 兜底命中；其余必须精确命中词表。大小写不敏感在这里
// 不成立：查询侧就是精确匹配，"URGENT" 与 "urgent " 都只会得到一条永远用不上的定义。
func validateDefinitionPriority(priority string) error {
	if priority == "" {
		return nil
	}
	for _, allowed := range definitionPriorityValues() {
		if priority == allowed {
			return nil
		}
	}
	return common.NewBadRequestError(
		fmt.Sprintf("SLA 定义的优先级 %q 不在可用词表内，可用档位：%s；留空表示不限优先级",
			priority, strings.Join(definitionPriorityValues(), "/")),
		nil,
	)
}

func (s *Service) CreateDefinition(ctx context.Context, def *SLADefinition) (*SLADefinition, error) {
	if err := validateDefinitionPriority(def.Priority); err != nil {
		return nil, err
	}
	s.logger.Infow("Creating SLA Definition", "name", def.Name)
	return s.repo.CreateDefinition(ctx, def)
}

func (s *Service) GetDefinition(ctx context.Context, id int, tenantID int) (*SLADefinition, error) {
	return s.repo.GetDefinition(ctx, id, tenantID)
}

func (s *Service) ListDefinitions(ctx context.Context, tenantID int, page, size int) ([]*SLADefinition, int, error) {
	return s.repo.ListDefinitions(ctx, tenantID, page, size)
}

func (s *Service) UpdateDefinition(ctx context.Context, def *SLADefinition) (*SLADefinition, error) {
	if err := validateDefinitionPriority(def.Priority); err != nil {
		return nil, err
	}
	s.logger.Infow("Updating SLA Definition", "id", def.ID)
	return s.repo.UpdateDefinition(ctx, def)
}

func (s *Service) DeleteDefinition(ctx context.Context, id int, tenantID int) error {
	s.logger.Infow("Deleting SLA Definition", "id", id)
	return s.repo.DeleteDefinition(ctx, id, tenantID)
}

// SLA Compliance and Monitoring

// SLAComplianceResult 返回值
//
// Bound 的语义（2026-12-08 新增）：本工单是否绑定了 SLA（即可算出任何 deadline）。
//
// 为什么必须单独给一个字段，而不是靠 Compliant=true 的工单里「message 看着不对」：
// 原实现在两个 deadline 都是零值时把 responseCompliant / resolutionCompliant
// 保持默认 true，于是**未配置 SLA 的工单被判定为「合规」**。对一个运维管理台
// 来说这是最坏的一类错误——「SLA 合规率 100%」既可能意味着「服务真的达标」，
// 也可能意味着「压根没配 SLA」，而这两种情况在报表上长得一模一样，管理者
// 据此做的决定方向相反。事件域的读面（GET /incidents/:id/sla）已按
// bound=false 如实回答，工单域长期缺同一口径。
//
// 判定口径（与事件域对齐）：
//   - 两个 deadline 都为零 → Bound=false、Status="unbound"，Compliant 置 false
//     但 Message 明确说明「未配置」，调用方据 Bound 而非 Compliant 做展示决策；
//   - 至少一个 deadline 非零 → Bound=true，Compliant 按实际比对结果。
type SLAComplianceResult struct {
	TicketID                int        `json:"ticketId"`
	TenantID                int        `json:"tenantId"`
	Found                   bool       `json:"found"`
	Bound                   bool       `json:"bound"`
	Status                  string     `json:"status"`
	CreatedAt               *time.Time `json:"createdAt,omitempty"`
	FirstResponseAt         *time.Time `json:"firstResponseAt,omitempty"`
	ResolvedAt              *time.Time `json:"resolvedAt,omitempty"`
	ActualResponseMinutes   float64    `json:"actualResponseMinutes"`
	ActualResolutionMinutes float64    `json:"actualResolutionMinutes"`
	Compliant               bool       `json:"compliant"`
	Message                 string     `json:"message"`
}

// CheckSLACompliance 真正计算 actual_response_minutes。
// 合规判定必须基于 SLA 截止时间，而非"是否已首次响应"。
// 旧逻辑 `res.Compliant = !firstResponseAt.IsZero()` 把"已响应"等同于"合规"，
// 导致超时响应的工单仍被判为合规；同时未解决工单永远判为"不合规"，
// 与 SLA 定义中"未到截止时间即合规"的语义相悖。
func (s *Service) CheckSLACompliance(ctx context.Context, ticketID int, tenantID int) (*SLAComplianceResult, error) {
	s.logger.Infow("Checking SLA Compliance", "ticketID", ticketID)
	createdAt, firstResponseAt, resolvedAt, slaResponseDeadline, slaResolutionDeadline, found, err := s.repo.GetTicketSLA(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	res := &SLAComplianceResult{
		TicketID: ticketID,
		TenantID: tenantID,
		Found:    found,
		Status:   "unbound",
	}
	if !found {
		res.Message = "工单不存在或不属于该租户"
		return res, nil
	}
	res.CreatedAt = &createdAt
	if !firstResponseAt.IsZero() {
		t := firstResponseAt
		res.FirstResponseAt = &t
		res.ActualResponseMinutes = firstResponseAt.Sub(createdAt).Minutes()
	}
	if !resolvedAt.IsZero() {
		t := resolvedAt
		res.ResolvedAt = &t
		res.ActualResolutionMinutes = resolvedAt.Sub(createdAt).Minutes()
	}

	// 未绑定 SLA 必须如实回答，不能落进下面的「合规」分支（2026-12-08）。
	//
	// 触发条件：两个 deadline 都为零。此时下面的两个 if 都不进，两个
	// responseCompliant / resolutionCompliant 会保持初值 true，最终
	// Compliant=true —— 这正是「SLA 未配置被报成合规」的缺陷本体。
	//
	// 处置选择（为什么不直接让它算成不合规就算了）：
	//   - Compliant 置 false 是必须的：合规与否是一个只有「配了 SLA」才存在的
	//     判断，未配时给 true 是伪造成绩，给 false 而不说明同样会被读成
	//     「全员违规」——两个方向的错都会污染管理报表；
	//   - 因此同时给 Bound=false + Status="unbound" + 显式 Message，
	//     让调用方能区分三种状态：没配 SLA / 配了且达标 / 配了且违规。
	//   - 早退而不是继续往下算：没有 deadline 就没有「实际响应分钟数」之外的
	//     任何合规语义，继续算只会得到更精致的假答案。
	if slaResponseDeadline.IsZero() && slaResolutionDeadline.IsZero() {
		res.Bound = false
		res.Compliant = false
		res.Message = "该工单未绑定 SLA（响应/解决截止时间均未配置），合规与否不适用"
		return res, nil
	}
	res.Bound = true
	res.Status = "active"

	// 合规判定（走到这里的工单**至少有一个** deadline 非零，两个都为零的
	// 已在上面按 bound=false 早退，不会再落进来）：
	// 1) 响应合规：已首次响应 且 响应时间 <= slaResponseDeadline
	// 2) 解决合规：已解决 且 解决时间 <= slaResolutionDeadline
	// 3) 仍处于处理中（未解决）：若当前时间未超过 slaResolutionDeadline，则视为临时合规
	// 单侧未配置时该侧保持初值 true，表示「这一侧不约束」——这是有意的：
	// 只配响应时限的租户不应因「没配解决时限」被报违规。整体是否绑定义由
	// Bound 字段表达，不再由 Compliant 兼任。
	responseCompliant := true
	resolutionCompliant := true

	if !slaResponseDeadline.IsZero() {
		// 已配置响应截止时间
		if firstResponseAt.IsZero() {
			// 尚未响应：截止时间已过则违规
			responseCompliant = time.Now().Before(slaResponseDeadline)
		} else {
			// 已响应：比对响应时间与截止时间
			responseCompliant = !firstResponseAt.After(slaResponseDeadline)
		}
	}

	if !slaResolutionDeadline.IsZero() {
		// 已配置解决截止时间
		if resolvedAt.IsZero() {
			// 尚未解决：截止时间已过则违规
			resolutionCompliant = time.Now().Before(slaResolutionDeadline)
		} else {
			// 已解决：比对解决时间与截止时间
			resolutionCompliant = !resolvedAt.After(slaResolutionDeadline)
		}
	}

	res.Compliant = responseCompliant && resolutionCompliant
	switch {
	case !res.Compliant:
		res.Message = fmt.Sprintf("SLA 违规：响应合规=%v 解决合规=%v", responseCompliant, resolutionCompliant)
	case !firstResponseAt.IsZero() && !resolvedAt.IsZero():
		res.Message = fmt.Sprintf("SLA 计时正常，首次响应 %.1f 分钟，解决 %.1f 分钟",
			res.ActualResponseMinutes, res.ActualResolutionMinutes)
	case !firstResponseAt.IsZero():
		res.Message = fmt.Sprintf("SLA 计时正常，首次响应 %.1f 分钟，待解决",
			res.ActualResponseMinutes)
	default:
		res.Message = "SLA 计时正常，等待首次响应"
	}

	// 判定出的违规必须落库：过去这里只做纯计算，导致 /sla/violations 恒为 0、
	// stats/monitoring 始终报 100% 合规，监控大屏对真实超时完全无感。
	// 写入失败只记日志，不覆盖已经算出的 compliant=false 判定结果。
	if !res.Compliant {
		persister, ok := s.repo.(interface {
			PersistComplianceViolations(ctx context.Context, tenantID, ticketID int,
				responseCompliant, resolutionCompliant bool,
				responseDeadline, resolutionDeadline time.Time, message string) (int, error)
		})
		if ok {
			created, persistErr := persister.PersistComplianceViolations(ctx, tenantID, ticketID,
				responseCompliant, resolutionCompliant,
				slaResponseDeadline, slaResolutionDeadline, res.Message)
			if persistErr != nil {
				s.logger.Warnw("persist SLA compliance violations failed",
					"ticketID", ticketID, "tenantID", tenantID, "error", persistErr)
			} else if created > 0 {
				res.Message = fmt.Sprintf("%s；已登记 %d 条 SLA 违规", res.Message, created)
			}
		}
	}
	return res, nil
}

// Violations

func (s *Service) GetSLAViolations(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}) ([]*SLAViolation, int, error) {
	return s.repo.ListViolations(ctx, tenantID, page, size, filters)
}

func (s *Service) UpdateSLAViolationStatus(ctx context.Context, id int, isResolved bool, notes string, tenantID int) (*SLAViolation, error) {
	s.logger.Infow("Updating SLA Violation status", "id", id, "isResolved", isResolved)
	err := s.repo.UpdateViolationStatus(ctx, id, isResolved, notes, tenantID)
	if err != nil {
		return nil, err
	}
	// Return updated violation - fetch from repo
	violations, _, err := s.repo.ListViolations(ctx, tenantID, 1, 1, map[string]interface{}{"id": id})
	if err != nil || len(violations) == 0 {
		return nil, err
	}
	return violations[0], nil
}

// Metrics

func (s *Service) GetSLAMonitoring(ctx context.Context, tenantID int, start, end time.Time) (*SLAMonitoringData, error) {
	if tenantID <= 0 {
		return nil, ErrTenantRequired
	}
	if end.IsZero() {
		end = time.Now().UTC()
	}
	if start.IsZero() {
		start = end.Add(-DefaultMonitoringWindow)
	}
	if !end.After(start) {
		return nil, ErrInvalidWindow
	}

	res, err := s.repo.GetSLAMonitoring(ctx, tenantID, start, end)
	if err != nil {
		// 原始错误只进结构化日志，响应体不得携带 SQL/驱动细节。
		s.logger.Errorw("failed to load SLA monitoring data",
			"tenantId", tenantID,
			"startTime", start,
			"endTime", end,
			"error", err,
		)
		return nil, err
	}
	return res, nil
}

// SLAPerformanceQuery 是按维度聚合绩效的查询条件。
type SLAPerformanceQuery struct {
	Dimension   string
	Start       time.Time
	End         time.Time
	ServiceType string
	Priority    string
	Page        int
	PageSize    int
}

// SLAPerformanceResult 是分页后的绩效结果。Total 是符合过滤条件的分组行数；
// Truncated 为 true 表示窗口内工单数命中扫描上限，分组结果不完整。
type SLAPerformanceResult struct {
	Items     []*SLAPerformanceRow
	Total     int
	Page      int
	PageSize  int
	Truncated bool
}

// ListSLAPerformance 校验维度与窗口，聚合后做服务端分页。
func (s *Service) ListSLAPerformance(ctx context.Context, tenantID int, q SLAPerformanceQuery) (*SLAPerformanceResult, error) {
	if tenantID <= 0 {
		return nil, ErrTenantRequired
	}
	if q.Dimension != SLADimensionServiceType && q.Dimension != SLADimensionPriority {
		return nil, ErrInvalidDimension
	}
	if q.End.IsZero() {
		q.End = time.Now().UTC()
	}
	if q.Start.IsZero() {
		q.Start = q.End.Add(-DefaultMonitoringWindow)
	}
	if !q.End.After(q.Start) {
		return nil, ErrInvalidWindow
	}

	// 页长的权威所有者是 HTTP 入口的 common.GetPaginationFromQuery。
	// 这里只兜非 HTTP 调用方（私有 >200→200 是第三套界，
	// 与平台 MaxPageSize=100 分家）。
	page, pageSize := common.ValidatePagination(q.Page, q.PageSize)

	rows, truncated, err := s.repo.ListSLAPerformance(ctx, tenantID, q.Dimension, q.Start, q.End, q.ServiceType, q.Priority)
	if err != nil {
		s.logger.Errorw("failed to load SLA performance rows",
			"tenantId", tenantID,
			"dimension", q.Dimension,
			"error", err,
		)
		return nil, err
	}

	total := len(rows)
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}

	return &SLAPerformanceResult{
		Items:     rows[start:end],
		Total:     total,
		Page:      page,
		PageSize:  pageSize,
		Truncated: truncated,
	}, nil
}

// Alert Rules

func (s *Service) CreateAlertRule(ctx context.Context, rule *SLAAlertRule) (*SLAAlertRule, error) {
	// 关联 ID 必须属于同一租户：不校验会允许通过 slaDefinitionId 注入跨租户引用。
	if _, err := s.repo.GetDefinition(ctx, rule.SLADefinitionID, rule.TenantID); err != nil {
		return nil, common.NewBadRequestError("SLA 定义不存在或不属于当前租户", err)
	}
	return s.repo.CreateAlertRule(ctx, rule)
}

func (s *Service) GetAlertRule(ctx context.Context, id int, tenantID int) (*SLAAlertRule, error) {
	return s.repo.GetAlertRule(ctx, id, tenantID)
}

func (s *Service) ListAlertRules(ctx context.Context, tenantID int, filters map[string]interface{}) ([]*SLAAlertRule, error) {
	return s.repo.ListAlertRules(ctx, tenantID, filters)
}

func (s *Service) UpdateAlertRule(ctx context.Context, rule *SLAAlertRule) (*SLAAlertRule, error) {
	return s.repo.UpdateAlertRule(ctx, rule)
}

func (s *Service) DeleteAlertRule(ctx context.Context, id int, tenantID int) error {
	return s.repo.DeleteAlertRule(ctx, id, tenantID)
}

// SLAAlertHistoryDefaultCooldownMinutes DDD 层默认告警抑制间隔（分钟）
//
// 与 service.SLAAlertService 的 defaultAlertCooldownMinutes 保持一致。
// 同一 (ticket_id, alert_rule_id) 在窗口内只保留一条未解决告警。
const SLAAlertHistoryDefaultCooldownMinutes = 15

func (s *Service) GetAlertHistory(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}) ([]*SLAAlertHistory, int, error) {
	histories, total, err := s.repo.ListAlertHistory(ctx, tenantID, page, size, filters)
	if err != nil {
		return nil, 0, err
	}
	// 为每条 history 计算 cooldown 字段（未解决的告警仍处于冷却窗口时返回剩余秒数）
	now := time.Now()
	for _, h := range histories {
		h.CooldownMinutes = SLAAlertHistoryDefaultCooldownMinutes
		if h.ResolvedAt == nil {
			elapsed := now.Sub(h.CreatedAt)
			cooldownDur := time.Duration(SLAAlertHistoryDefaultCooldownMinutes) * time.Minute
			if elapsed < cooldownDur {
				remaining := cooldownDur - elapsed
				h.CooldownRemainingSeconds = int(remaining.Seconds())
				h.SuppressedByCooldown = true
			} else {
				h.CooldownRemainingSeconds = 0
				h.SuppressedByCooldown = false
			}
		} else {
			h.CooldownRemainingSeconds = 0
			h.SuppressedByCooldown = false
		}
	}
	return histories, total, nil
}

// GetSLAStats 获取SLA统计信息。
// 字段名是 camelCase 契约；计数走 Count 查询而不是对分页列表取 len，
// 否则定义/违规超过 1000 条的租户永远看到 1000。
func (s *Service) GetSLAStats(ctx context.Context, tenantID int) (*dto.SLAStatsResponse, error) {
	totalDefinitions, err := s.repo.CountDefinitions(ctx, tenantID, nil)
	if err != nil {
		return nil, fmt.Errorf("统计 SLA 定义失败: %w", err)
	}
	active := true
	activeDefinitions, err := s.repo.CountDefinitions(ctx, tenantID, &active)
	if err != nil {
		return nil, fmt.Errorf("统计启用的 SLA 定义失败: %w", err)
	}

	totalViolations, err := s.repo.CountViolations(ctx, tenantID, nil)
	if err != nil {
		return nil, fmt.Errorf("统计 SLA 违规失败: %w", err)
	}
	unresolved := false
	openViolations, err := s.repo.CountViolations(ctx, tenantID, &unresolved)
	if err != nil {
		return nil, fmt.Errorf("统计未处理 SLA 违规失败: %w", err)
	}

	// 合规率基于总工单数与达标工单数。工单统计失败不能被当作
	// 「没有样本」降级成 0：那会把一次查询故障伪装成「全员不合规」。
	var complianceRate float64
	totalTickets, metSLA, err := s.repo.GetTicketStats(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("统计工单达标情况失败: %w", err)
	}
	// hasData 标记合规率是否有可解释样本，供调用方区分「无样本」与「真实 0% 合规」。
	// 规范 §5.5：无样本不得展示为 0% 达成率；单靠 complianceRate=0 无法区分两者。
	hasData := totalTickets > 0 || totalViolations > 0
	if totalTickets > 0 {
		complianceRate = float64(metSLA) / float64(totalTickets) * 100
	} else if totalViolations > 0 {
		// 完全没有工单样本但存在历史违规时，按违规处理率给出可解释的读数；
		// 两者都为 0 则诚实返回 0（HasData=false = 暂无数据），不伪装成 100% 合规。
		complianceRate = float64(totalViolations-openViolations) / float64(totalViolations) * 100
	}
	// 保留一位小数，避免前端展示原始浮点噪声
	complianceRate = math.Round(complianceRate*10) / 10

	return &dto.SLAStatsResponse{
		TotalDefinitions:      totalDefinitions,
		ActiveDefinitions:     activeDefinitions,
		TotalViolations:       totalViolations,
		OpenViolations:        openViolations,
		OverallComplianceRate: complianceRate,
		HasData:               hasData,
	}, nil
}

// GetComplianceReport generates SLA compliance report for a date range
func (s *Service) GetComplianceReport(ctx context.Context, tenantID int, startDate, endDate time.Time) (*dto.SLAComplianceReport, error) {
	s.logger.Infow("Generating SLA compliance report", "tenantID", tenantID, "startDate", startDate, "endDate", endDate)

	total, met, violated, avgResp, avgRes, err := s.repo.GetComplianceReportData(ctx, tenantID, startDate, endDate)
	if err != nil {
		return nil, err
	}

	complianceRate := 0.0
	if total > 0 {
		complianceRate = float64(met) / float64(total) * 100
	}

	return &dto.SLAComplianceReport{
		TotalTickets:      total,
		MetSLA:            met,
		ViolatedSLA:       violated,
		ComplianceRate:    complianceRate,
		AvgResponseTime:   avgResp,
		AvgResolutionTime: avgRes,
		ReportPeriod: dto.SLAReportPeriod{
			StartDate: startDate.Format(time.RFC3339),
			EndDate:   endDate.Format(time.RFC3339),
		},
	}, nil
}
