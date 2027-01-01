package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/sladefinition"
	"itsm-backend/ent/slastate"
	"itsm-backend/ent/ticket"
	"itsm-backend/service/sla"

	"go.uber.org/zap"
)

// QA-0387：SLA 策略接入统一域配置服务。
// 不新建 SLA 配置引擎：继承解析复用 ConfigInheritanceService，截止时间计算复用 service/sla.Engine。
const (
	SLAConfigType          = "sla_policy"
	slaResponseTimeField   = "response_time"
	slaResolutionTimeField = "resolution_time"
	slaBusinessHoursField  = "business_hours"
	defaultSLAResponseTime = 60           // 分钟：配置缺失/异常时的安全默认
	defaultSLAResolution   = 480          // 分钟：配置缺失/异常时的安全默认
	maxSLAConfigMinutes    = 30 * 24 * 60 // 防止脏配置产生无限期 SLA
)

type slaConfigDecision string

const (
	slaConfigApplied   slaConfigDecision = "applied"
	slaConfigDefault   slaConfigDecision = "default"
	slaConfigReadError slaConfigDecision = "config_read_error_fallback"
	slaConfigInvalid   slaConfigDecision = "invalid_config_fallback"
)

// slaConfigPolicyResult 是 SLA 域配置评估的内部结果；对外只暴露截止时间，
// 来源/版本/继承路径写入审计日志，避免扩大既有 DTO/API 契约。
type slaConfigPolicyResult struct {
	Decision       slaConfigDecision
	Reason         string
	ResponseTime   int
	ResolutionTime int
	BusinessHours  map[string]interface{}
	Field          *dto.ConfigFieldSource
	Resolved       *dto.ResolvedConfig
	Err            error
}

// TicketSLAServiceInterface 工单SLA服务接口
type TicketSLAServiceInterface interface {
	// GetTicketSLAInfo 获取工单SLA信息
	GetTicketSLAInfo(ctx context.Context, ticketID int, tenantID int) (*TicketSLAInfoResult, error)
	// GetOverdueTickets 获取逾期工单
	GetOverdueTickets(ctx context.Context, tenantID int) ([]*ent.Ticket, error)
	// GetTicketStats 获取工单统计
	GetTicketStats(ctx context.Context, tenantID int) (*TicketStats, error)
	// CalculateSLADeadline 计算SLA截止时间
	CalculateSLADeadline(ctx context.Context, tenantID int, ticketType, priority string) (*SLADeadlineResult, error)
	// CalculateSLADeadlineFromRequest 根据请求参数计算SLA截止时间（包含SLADefinitionID）
	CalculateSLADeadlineFromRequest(ctx context.Context, tenantID int, ticketType, priority string) (*SLADeadlineResult, error)
	// AdjustToBusinessHours 调整时间到工作时间
	AdjustToBusinessHours(t time.Time) time.Time
}

// TicketSLAInfoResult 工单SLA信息（计算结果）
type TicketSLAInfoResult struct {
	TicketID           int        `json:"ticketId"`
	TicketNumber       string     `json:"ticketNumber"`
	Priority           string     `json:"priority"`
	TicketType         string     `json:"ticketType"`
	ResponseDeadline   *time.Time `json:"responseDeadline"`
	ResolutionDeadline *time.Time `json:"resolutionDeadline"`
	ResponseTimeUsed   int        `json:"responseTimeUsed"`   // 分钟
	ResolutionTimeUsed int        `json:"resolutionTimeUsed"` // 分钟
	ResponseBreached   bool       `json:"responseBreached"`
	ResolutionBreached bool       `json:"resolutionBreached"`
	SLAStatus          string     `json:"slaStatus"` // ok, warning, breached
}

// SLADeadlineResult SLA截止时间计算结果
type SLADeadlineResult = dto.SLADeadlineResult

// TicketStats 工单统计
type TicketStats struct {
	TotalTickets      int `json:"totalTickets"`
	OpenTickets       int `json:"openTickets"`
	InProgressTickets int `json:"inProgressTickets"`
	ResolvedTickets   int `json:"resolvedTickets"`
	ClosedTickets     int `json:"closedTickets"`
	OverdueTickets    int `json:"overdueTickets"`
	BreachedTickets   int `json:"breachedTickets"`
}

// TicketSLAService 工单SLA服务
type TicketSLAService struct {
	client         *ent.Client
	logger         *zap.SugaredLogger
	nowFunc        func() time.Time
	slaStore       *sla.Store
	configResolver EffectiveConfigResolver
	engine         *sla.Engine
}

// NewTicketSLAService 创建工单SLA服务
func NewTicketSLAService(client *ent.Client, logger *zap.SugaredLogger) *TicketSLAService {
	// 与统一 SLA 引擎共用一套工作日历算法；租户时区解析与 timer_cron 同口径。
	engine := sla.NewEngine(func(ctx context.Context, tenantID int) *time.Location {
		return LoadTenantLocation(ctx, client, tenantID)
	})
	return &TicketSLAService{
		client:  client,
		logger:  logger,
		nowFunc: time.Now,
		engine:  engine,
	}
}

// SetConfigResolver 注入统一域配置服务，使 SLA 策略在运行时走 global → tenant →
// department → team 的继承解析。未注入时保持既有 SLA 定义/内置默认行为。
func (s *TicketSLAService) SetConfigResolver(resolver EffectiveConfigResolver) {
	s.configResolver = resolver
}

// SetSLAStore 注入统一 SLA 持久化 store（双写阶段）。
func (s *TicketSLAService) SetSLAStore(store *sla.Store) {
	s.slaStore = store
}

// SLAStore 返回注入的 SLA store，供调用方直接做双写。
func (s *TicketSLAService) SLAStore() *sla.Store {
	return s.slaStore
}

// withNowFunc overrides the clock used for deadline calculation. Intended for tests.
func (s *TicketSLAService) withNowFunc(f func() time.Time) *TicketSLAService {
	s.nowFunc = f
	return s
}

// GetTicketSLAInfo 获取工单SLA信息
func (s *TicketSLAService) GetTicketSLAInfo(ctx context.Context, ticketID int, tenantID int) (*TicketSLAInfoResult, error) {
	// 查询工单
	t, err := s.client.Ticket.Query().
		Where(ticket.IDEQ(ticketID), ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		s.logger.Errorw("Failed to find ticket", "ticketID", ticketID, "error", err)
		return nil, err
	}

	// 计算已用时间
	responseTimeUsed := int(time.Since(t.CreatedAt).Minutes())
	resolutionTimeUsed := int(time.Since(t.CreatedAt).Minutes())

	// 如果已有首次响应时间或解决时间，使用实际时间
	if !t.FirstResponseAt.IsZero() {
		responseTimeUsed = int(t.FirstResponseAt.Sub(t.CreatedAt).Minutes())
	}
	if !t.ResolvedAt.IsZero() {
		resolutionTimeUsed = int(t.ResolvedAt.Sub(t.CreatedAt).Minutes())
	}

	// 获取SLA定义
	slaDef, err := s.getSLADefinition(ctx, tenantID, t.Type, t.Priority)
	if err != nil {
		s.logger.Warnw("Failed to get SLA definition", "error", err)
		// 返回没有SLA信息的结果
		return &TicketSLAInfoResult{
			TicketID:           t.ID,
			TicketNumber:       t.TicketNumber,
			Priority:           t.Priority,
			TicketType:         t.Type,
			ResponseTimeUsed:   responseTimeUsed,
			ResolutionTimeUsed: resolutionTimeUsed,
			SLAStatus:          "unknown",
		}, nil
	}

	// 计算截止时间。
	// 统一读取 slaDef.BusinessHours 配置，与 CalculateSLADeadlineFromRequest
	// 使用同一口径，消除"建单落库调整 / 查询展示不调整"的两路径结论相反问题。
	var responseDeadline, resolutionDeadline *time.Time
	if slaDef.ResponseTime > 0 {
		respDeadline := s.calculateDeadlineWithBusinessHours(ctx, t.TenantID, t.CreatedAt, slaDef.ResponseTime, slaDef.BusinessHours)
		responseDeadline = &respDeadline
	}
	if slaDef.ResolutionTime > 0 {
		resDeadline := s.calculateDeadlineWithBusinessHours(ctx, t.TenantID, t.CreatedAt, slaDef.ResolutionTime, slaDef.BusinessHours)
		resolutionDeadline = &resDeadline
	}

	// 判断是否违规
	responseBreached := false
	resolutionBreached := false
	slaStatus := "ok"

	if responseDeadline != nil && time.Now().After(*responseDeadline) {
		responseBreached = true
		slaStatus = "breached"
	}

	if resolutionDeadline != nil && time.Now().After(*resolutionDeadline) {
		resolutionBreached = true
		slaStatus = "breached"
	}

	// 检查警告状态（默认30分钟警告）
	if !responseBreached && !resolutionBreached && responseDeadline != nil {
		timeLeft := time.Until(*responseDeadline)
		if timeLeft.Minutes() < 30 {
			slaStatus = "warning"
		}
	}

	return &TicketSLAInfoResult{
		TicketID:           t.ID,
		TicketNumber:       t.TicketNumber,
		Priority:           t.Priority,
		TicketType:         t.Type,
		ResponseDeadline:   responseDeadline,
		ResolutionDeadline: resolutionDeadline,
		ResponseTimeUsed:   responseTimeUsed,
		ResolutionTimeUsed: resolutionTimeUsed,
		ResponseBreached:   responseBreached,
		ResolutionBreached: resolutionBreached,
		SLAStatus:          slaStatus,
	}, nil
}

// GetOverdueTickets 获取逾期工单
func (s *TicketSLAService) GetOverdueTickets(ctx context.Context, tenantID int) ([]*ent.Ticket, error) {
	now := time.Now()

	// prefer sla_states table for overdue detection
	if s.slaStore != nil {
		overdueIDs, err := s.slaStore.FindOverdueAggregateIDs(ctx, tenantID, "ticket", now)
		if err != nil {
			s.logger.Errorw("Failed to find overdue aggregate IDs from sla_states", "error", err)
			// Fallback to inline query
			return s.getOverdueTicketsInline(ctx, tenantID, now)
		}
		if len(overdueIDs) == 0 {
			return []*ent.Ticket{}, nil
		}
		tickets, err := s.client.Ticket.Query().
			Where(
				ticket.TenantID(tenantID),
				ticket.DeletedAtIsNil(),
				ticket.StatusNEQ(common.TicketStatusClosed),
				ticket.StatusNEQ(common.TicketStatusResolved),
				ticket.IDIn(overdueIDs...),
			).
			All(ctx)
		if err != nil {
			s.logger.Errorw("Failed to query tickets by overdue IDs", "error", err)
			return nil, err
		}
		return tickets, nil
	}

	return s.getOverdueTicketsInline(ctx, tenantID, now)
}

// getOverdueTicketsInline 使用 sla_states 表查询逾期工单
func (s *TicketSLAService) getOverdueTicketsInline(ctx context.Context, tenantID int, now time.Time) ([]*ent.Ticket, error) {
	// Query sla_states for overdue ticket aggregates
	slaStates, err := s.client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.ResolutionDeadlineNotNil(),
			slastate.ResolutionDeadlineLT(now),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query sla_states for overdue tickets", "error", err)
		return nil, err
	}
	if len(slaStates) == 0 {
		return []*ent.Ticket{}, nil
	}

	// Extract aggregate IDs and filter tickets
	overdueIDs := make([]int, 0, len(slaStates))
	for _, ss := range slaStates {
		overdueIDs = append(overdueIDs, ss.AggregateID)
	}

	tickets, err := s.client.Ticket.Query().
		Where(
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
			ticket.StatusNEQ(common.TicketStatusClosed),
			ticket.StatusNEQ(common.TicketStatusResolved),
			ticket.IDIn(overdueIDs...),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query tickets by overdue IDs", "error", err)
		return nil, err
	}

	return tickets, nil
}

// GetTicketStats 获取工单统计
func (s *TicketSLAService) GetTicketStats(ctx context.Context, tenantID int) (*TicketStats, error) {
	stats := &TicketStats{}

	// 统计总数
	total, err := s.client.Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.TotalTickets = total

	// 统计各状态数量
	openCount, err := s.client.Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil(), ticket.Status(common.TicketStatusOpen)).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.OpenTickets = openCount

	inProgressCount, err := s.client.Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil(), ticket.Status(common.TicketStatusInProgress)).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.InProgressTickets = inProgressCount

	resolvedCount, err := s.client.Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil(), ticket.Status(common.TicketStatusResolved)).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.ResolvedTickets = resolvedCount

	closedCount, err := s.client.Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil(), ticket.Status(common.TicketStatusClosed)).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.ClosedTickets = closedCount

	// 统计逾期工单
	overdueTickets, err := s.GetOverdueTickets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	stats.OverdueTickets = len(overdueTickets)

	return stats, nil
}

// CalculateSLADeadline 计算SLA截止时间
func (s *TicketSLAService) CalculateSLADeadline(ctx context.Context, tenantID int, ticketType, priority string) (*SLADeadlineResult, error) {
	slaDef, err := s.getSLADefinition(ctx, tenantID, ticketType, priority)
	if err != nil {
		return nil, err
	}

	result := &SLADeadlineResult{}

	now := time.Now()

	if slaDef.ResponseTime > 0 {
		respDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, slaDef.ResponseTime, slaDef.BusinessHours)
		result.ResponseDeadline = &respDeadline
	}

	if slaDef.ResolutionTime > 0 {
		resDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, slaDef.ResolutionTime, slaDef.BusinessHours)
		result.ResolutionDeadline = &resDeadline
	}

	return result, nil
}

// getSLADefinition 获取SLA定义
func (s *TicketSLAService) getSLADefinition(ctx context.Context, tenantID int, ticketType, priority string) (*ent.SLADefinition, error) {
	// 尝试查找匹配的类型和优先级
	sla, err := s.client.SLADefinition.Query().
		Where(
			sladefinition.TenantID(tenantID),
			sladefinition.ServiceType(ticketType),
			sladefinition.Priority(priority),
			sladefinition.IsActive(true),
		).
		Only(ctx)
	if err == nil {
		return sla, nil
	}

	// 如果没有精确匹配，尝试只匹配类型
	sla, err = s.client.SLADefinition.Query().
		Where(
			sladefinition.TenantID(tenantID),
			sladefinition.ServiceType(ticketType),
			sladefinition.PriorityIsNil(),
			sladefinition.IsActive(true),
		).
		Only(ctx)
	if err == nil {
		return sla, nil
	}

	// 无优先级聚合根（service_request）走同一份确定性兜底判据，避免
	// 「计算截止时间」与「查询展示」两条 SLA 路径结论分叉（QA-0493）。
	prioritylessDef, err := findPrioritylessServiceDefinition(ctx, s.client.SLADefinition, tenantID, ticketType, priority)
	if err != nil {
		return nil, err
	}
	if prioritylessDef != nil {
		return prioritylessDef, nil
	}

	// 如果没有匹配的类型，返回默认SLA
	return &ent.SLADefinition{
		ResponseTime:   60,  // 默认1小时响应
		ResolutionTime: 480, // 默认8小时解决
	}, nil
}

// calculateDeadlineWithBusinessHours applies an SLA definition's configured
// business calendar. An empty calendar intentionally preserves 24x7 SLA time.
//
// loc 按租户时区注入（覆盖 SLA 配置里的 time_zone 缺省值），口径与
// timer_cron 的 LoadTenantLocation 一致；上下文不可用时回退 ResolveLocation("")=Asia/Shanghai。
func (s *TicketSLAService) calculateDeadlineWithBusinessHours(ctx context.Context, tenantID int, startTime time.Time, durationMinutes int, businessHours map[string]interface{}) time.Time {
	if len(businessHours) == 0 || durationMinutes <= 0 {
		return startTime.Add(time.Duration(durationMinutes) * time.Minute)
	}
	cfg := parseBusinessHoursConfig(businessHours)
	if cfg.loc == nil {
		cfg.loc = LoadTenantLocation(ctx, s.client, tenantID)
	}
	return addBusinessMinutes(startTime, durationMinutes, cfg)
}

// AdjustToBusinessHours 调整到工作时间（公开方法，供外部调用）。
// 阻断7 说明：此方法保留向后兼容，仅用于"把某个时刻对齐到最近的工作时段起点"，
// 不能用于计算 SLA 截止时间（截止时间必须用 calculateDeadline/addBusinessMinutes）。
func (s *TicketSLAService) AdjustToBusinessHours(t time.Time) time.Time {
	return adjustToBusinessHoursStart(t, defaultBusinessHoursConfig())
}

// businessHoursConfig 业务时间配置。
// 默认：周一至周五 9:00-18:00，无节假日。
type businessHoursConfig struct {
	workDays  map[time.Weekday]bool // 工作日集合
	startHour int                   // 工作时段起始小时（含），9 表示 09:00
	startMin  int                   // 工作时段起始分钟
	endHour   int                   // 工作时段结束小时（不含），18 表示 18:00
	endMin    int                   // 工作时段结束分钟
	holidays  map[string]bool       // 节假日集合，格式 "2006-01-02"
	is24x7    bool                  // 24×7 全天制：忽略工作日与起止时间，工时连续
	loc       *time.Location        // 时区：工作时间窗口按此时区计算；nil 时调用方补 LoadTenantLocation
}

// defaultBusinessHoursConfig 返回默认业务时间配置（周一至周五 9:00-18:00）。
// loc 故意留为 nil——上层 calculateDeadlineWithBusinessHours 会通过 LoadTenantLocation 补
// 租户时区，避免 time.Local 拖垮跨时区租户。
func defaultBusinessHoursConfig() businessHoursConfig {
	return businessHoursConfig{
		workDays: map[time.Weekday]bool{
			time.Monday: true, time.Tuesday: true, time.Wednesday: true,
			time.Thursday: true, time.Friday: true,
		},
		startHour: 9,
		endHour:   18,
		holidays:  map[string]bool{},
	}
}

// parseBusinessHoursConfig 从 SLADefinition.BusinessHours (map[string]interface{}) 解析配置。
// 配置格式参考 ent/schema/sla_policy.go 的 BusinessHoursConfig：
//
//	{ "work_days": [1,2,3,4,5], "start_time": "09:00", "end_time": "18:00",
//	  "time_zone": "Asia/Shanghai", "holiday_list": ["2026-01-01"],
//	  "is_24_7": false }
//
// 空或解析失败时返回默认配置（不阻断 SLA 计算）。
//
//  1. 兼容旧键名（workdays/work_hour_start/work_hour_end/timezone/is_24_7），
//     不破坏历史已安装的 SLA 配置；
//  2. is_24_7=true 时把 start/end 当作 00:00-23:59 跨天窗口，工作日集合忽略，
//     避免 P1 模板声明 24×7 但被解析器 fallback 到 9-18 工时；
//  3. loc 字段兜底为 ResolveLocation("")=Asia/Shanghai，与 timer_cron 一致，
//     避免 time.Local 跨时区租户违约整体偏移（理想是用租户 TZ，下方 calculateDeadlineWithBusinessHours
//     接受 tenantID 时会再用 LoadTenantLocation 覆盖）。
func parseBusinessHoursConfig(raw map[string]interface{}) businessHoursConfig {
	cfg := defaultBusinessHoursConfig()
	if len(raw) == 0 {
		return cfg
	}

	// is_24_7：兼容 bool 与字符串。is_24_7=true 时最后短路为 00:00-23:59 全天制，
	// 必须放在所有 start_time/end_time 解析之后，否则会被覆盖回 9-18。
	if v, ok := raw["is_24_7"].(bool); ok {
		cfg.is24x7 = v
	} else if v, ok := raw["is_24_7"].(string); ok {
		cfg.is24x7 = v == "true" || v == "1"
	}

	// work_days：兼容 workdays / work_days
	parseDays := func() {
		if days, ok := raw["work_days"].([]interface{}); ok && len(days) > 0 {
			cfg.workDays = map[time.Weekday]bool{}
			dayMap := map[int]time.Weekday{
				1: time.Monday, 2: time.Tuesday, 3: time.Wednesday,
				4: time.Thursday, 5: time.Friday, 6: time.Saturday, 7: time.Sunday,
			}
			for _, d := range days {
				if dv, ok := d.(float64); ok {
					if wd, ok := dayMap[int(dv)]; ok {
						cfg.workDays[wd] = true
					}
				}
			}
		} else if days, ok := raw["workdays"].([]interface{}); ok && len(days) > 0 {
			cfg.workDays = map[time.Weekday]bool{}
			dayMap := map[int]time.Weekday{
				1: time.Monday, 2: time.Tuesday, 3: time.Wednesday,
				4: time.Thursday, 5: time.Friday, 6: time.Saturday, 7: time.Sunday,
			}
			for _, d := range days {
				if dv, ok := d.(float64); ok {
					if wd, ok := dayMap[int(dv)]; ok {
						cfg.workDays[wd] = true
					}
				}
			}
		}
	}
	parseDays()

	parseHM := func(s string) (int, int) {
		parts := strings.Split(s, ":")
		if len(parts) != 2 {
			return -1, -1
		}
		h, e1 := strconv.Atoi(parts[0])
		m, e2 := strconv.Atoi(parts[1])
		if e1 != nil || e2 != nil {
			return -1, -1
		}
		return h, m
	}
	// start_time / end_time：兼容 work_hour_start/work_hour_end 与 start_hour/end_hour
	if st, ok := raw["start_time"].(string); ok {
		if h, m := parseHM(st); h >= 0 {
			cfg.startHour, cfg.startMin = h, m
		}
	} else if h, ok := raw["start_hour"].(float64); ok {
		cfg.startHour = int(h)
	} else if h, ok := raw["work_hour_start"].(float64); ok {
		cfg.startHour = int(h)
	}
	if et, ok := raw["end_time"].(string); ok {
		if h, m := parseHM(et); h >= 0 {
			cfg.endHour, cfg.endMin = h, m
		}
	} else if h, ok := raw["end_hour"].(float64); ok {
		cfg.endHour = int(h)
	} else if h, ok := raw["work_hour_end"].(float64); ok {
		cfg.endHour = int(h)
	}
	if holidays, ok := raw["holiday_list"].([]interface{}); ok {
		for _, h := range holidays {
			if hs, ok := h.(string); ok {
				cfg.holidays[hs] = true
			}
		}
	}
	// 时区：兼容 "time_zone"（文档约定）与 "timezone"（DTO/旧模板）。
	if tz, ok := raw["time_zone"].(string); ok && tz != "" {
		if loc, e := time.LoadLocation(tz); e == nil {
			cfg.loc = loc
		}
	} else if tz, ok := raw["timezone"].(string); ok && tz != "" {
		if loc, e := time.LoadLocation(tz); e == nil {
			cfg.loc = loc
		}
	}
	// is_24_7 短路：放在所有解析之后，覆盖 start/end 与 work_days，
	// 让 24×7 模板（P1 紧急事件 / change_emergency）正确生效全天工时制。
	if cfg.is24x7 {
		cfg.workDays = map[time.Weekday]bool{
			time.Monday: true, time.Tuesday: true, time.Wednesday: true,
			time.Thursday: true, time.Friday: true, time.Saturday: true, time.Sunday: true,
		}
		cfg.startHour, cfg.startMin = 0, 0
		cfg.endHour, cfg.endMin = 23, 59
	}
	// loc 兜底：始终保证 cfg.loc 非 nil，避免调用方在 cfg.loc==nil 时退化到 time.Local。
	// 上层 calculateDeadlineWithBusinessHours(ctx, tenantID, ...) 会用 LoadTenantLocation
	// 覆盖此处的兜底值（Asia/Shanghai）为租户 TZ。
	if cfg.loc == nil {
		cfg.loc = ResolveLocation("")
	}
	return cfg
}

// isHoliday 判断给定日期是否为节假日。
func (c businessHoursConfig) isHoliday(t time.Time) bool {
	return c.holidays[t.Format("2006-01-02")]
}

// isWorkDay 判断给定日期是否为工作日（工作日集合 + 非节假日）。
func (c businessHoursConfig) isWorkDay(t time.Time) bool {
	if c.isHoliday(t) {
		return false
	}
	return c.workDays[t.Weekday()]
}

// workDayStart 返回 t 所在工作日的工时开始时刻。
func (c businessHoursConfig) workDayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, c.startHour, c.startMin, 0, 0, t.Location())
}

// workDayEnd 返回 t 所在工作日的工时结束时刻。
func (c businessHoursConfig) workDayEnd(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, c.endHour, c.endMin, 0, 0, t.Location())
}

// nextWorkDayStart 返回 t 之后下一个工作日的工时开始时刻。
func (c businessHoursConfig) nextWorkDayStart(t time.Time) time.Time {
	next := t.AddDate(0, 0, 1)
	for !c.isWorkDay(next) {
		next = next.AddDate(0, 0, 1)
	}
	return c.workDayStart(next)
}

// adjustToBusinessHoursStart 把时刻 t 对齐到最近的工作时段起点。
// 若 t 已在工作时段内，返回 t；否则返回下一个工作时段起点。
func adjustToBusinessHoursStart(t time.Time, cfg businessHoursConfig) time.Time {
	// 跳过非工作日
	for !cfg.isWorkDay(t) {
		t = cfg.nextWorkDayStart(t)
	}
	dayStart := cfg.workDayStart(t)
	dayEnd := cfg.workDayEnd(t)
	if t.Before(dayStart) {
		return dayStart
	}
	if !t.Before(dayEnd) {
		// 当天工时已结束，跳到下一个工作日
		return cfg.nextWorkDayStart(t)
	}
	return t
}

// addBusinessMinutes 从 start 开始，只在工作时段内消耗 minutes 分钟，返回截止时刻。
// 正确排除非工作时段，而非把截止时刻平移到最近工时起点。
// 算法：
//  1. 若 start 在非工作时段，先把指针移到最近的工作时段起点。
//  2. 计算当天剩余工时；若 minutes <= 当天剩余工时，截止时刻 = 当前指针 + minutes。
//  3. 否则扣减当天剩余工时，跳到下一个工作日起点继续消耗，直到 minutes 耗尽。
func addBusinessMinutes(start time.Time, minutes int, cfg businessHoursConfig) time.Time {
	// is_24_7 时直接把 minutes 加到 start，不剔除任何时段（工时连续）。
	// 时区使用 cfg.loc 兜底为 ResolveLocation("") = Asia/Shanghai（与 timer_cron 一致），
	// 避免 time.Local 在跨时区容器里产生整体偏移。
	if cfg.is24x7 {
		loc := cfg.loc
		if loc == nil {
			loc = ResolveLocation("")
		}
		return start.In(loc).Add(time.Duration(minutes) * time.Minute)
	}
	remaining := time.Duration(minutes) * time.Minute
	loc := cfg.loc
	if loc == nil {
		loc = ResolveLocation("")
	}
	// 把起始时刻换算到配置时区后再计算工作窗口，
	// 否则 9:00-18:00 窗口会按宿主机/UTC 时区计算，跨时区租户违约整体偏移。
	cursor := adjustToBusinessHoursStart(start.In(loc), cfg)

	// 防御性上限：避免极端 minutes 导致死循环（最多循环 365 天）。
	for i := 0; i < 366 && remaining > 0; i++ {
		dayEnd := cfg.workDayEnd(cursor)
		available := dayEnd.Sub(cursor)
		if available <= 0 {
			// 理论上 adjustToBusinessHoursStart 已保证 cursor 在工时内，
			// 此分支仅为防御性兜底，避免死循环。
			cursor = cfg.nextWorkDayStart(cursor)
			continue
		}
		if remaining <= available {
			return cursor.Add(remaining)
		}
		remaining -= available
		cursor = cfg.nextWorkDayStart(cursor)
	}
	return cursor
}

// CalculateSLADeadlineForTicket 在工单生命周期中计算 SLA 截止时间。
// 组织作用域仅从已认证租户 + 库内工单归属解析；departmentID/teamID 入参仅为
// 兼容旧调用签名，刻意不信任外部传入值（QA-0386/0387 同一安全口径）。
func (s *TicketSLAService) CalculateSLADeadlineForTicket(
	ctx context.Context, tenantID, ticketID, departmentID, teamID, definitionID int,
	ticketType, priority string,
) (*SLADeadlineResult, error) {
	_ = departmentID
	_ = teamID
	return s.calculateSLADeadline(ctx, tenantID, ticketID, definitionID, ticketType, priority)
}

// CalculateSLADeadlineFromRequest 保持旧调用方兼容，同时让 incident/problem/
// service_request 等入口也消费统一域配置（作用域只有认证租户，没有组织上下文）。
func (s *TicketSLAService) CalculateSLADeadlineFromRequest(ctx context.Context, tenantID int, ticketType, priority string) (*SLADeadlineResult, error) {
	return s.calculateSLADeadline(ctx, tenantID, 0, 0, ticketType, priority)
}

// CalculateSLADeadlineByDefinition 保持旧调用方兼容；若域配置命中则优先于绑定定义。
func (s *TicketSLAService) CalculateSLADeadlineByDefinition(ctx context.Context, tenantID, definitionID int) (*SLADeadlineResult, error) {
	return s.calculateSLADeadline(ctx, tenantID, 0, definitionID, "", "")
}

func (s *TicketSLAService) calculateSLADeadline(
	ctx context.Context, tenantID, ticketID, definitionID int, ticketType, priority string,
) (*SLADeadlineResult, error) {
	configKey := normalizeSLAServiceType(ticketType)
	if definitionID > 0 && configKey == "" {
		def, err := s.client.SLADefinition.Query().
			Where(sladefinition.IDEQ(definitionID), sladefinition.TenantIDEQ(tenantID), sladefinition.IsActiveEQ(true)).
			Only(ctx)
		if err == nil {
			configKey = normalizeSLAServiceType(def.ServiceType)
		}
	}

	policy := s.resolveSLAConfigPolicy(ctx, tenantID, ticketID, configKey)
	var result *SLADeadlineResult
	var err error
	switch policy.Decision {
	case slaConfigApplied:
		now := s.nowFunc()
		computed := s.engine.ComputeDeadlines(ctx, sla.ComputeInput{
			TenantID:       tenantID,
			ResponseTime:   policy.ResponseTime,
			ResolutionTime: policy.ResolutionTime,
			BusinessHours:  policy.BusinessHours,
			StartTime:      now,
		})
		result = &SLADeadlineResult{
			InheritedPolicyApplied: true,
			ResponseDeadline:       computed.ResponseDeadline,
			ResolutionDeadline:     computed.ResolutionDeadline,
			BusinessHoursOnly:      len(policy.BusinessHours) > 0,
		}
	case slaConfigReadError, slaConfigInvalid:
		// 明确的安全策略：有限的自然时间默认值，绝不产生无限期 SLA，也不读跨租配置。
		now := s.nowFunc()
		result = &SLADeadlineResult{
			ResponseDeadline:   toPointer(now.Add(time.Duration(defaultSLAResponseTime) * time.Minute)),
			ResolutionDeadline: toPointer(now.Add(time.Duration(defaultSLAResolution) * time.Minute)),
		}
	default:
		if definitionID > 0 {
			result, err = s.legacySLADeadlineByDefinition(ctx, tenantID, definitionID)
		} else {
			result, err = s.legacySLADeadlineFromRequest(ctx, tenantID, ticketType, priority)
		}
	}
	if err != nil {
		return nil, err
	}
	s.recordSLAConfigAudit(ctx, tenantID, ticketID, configKey, policy, result)
	return result, nil
}

func normalizeSLAServiceType(ticketType string) string {
	switch strings.ToLower(strings.TrimSpace(ticketType)) {
	case "incident", "service_request", "change", "problem":
		return strings.ToLower(strings.TrimSpace(ticketType))
	case "":
		return ""
	default:
		return "incident"
	}
}

func slaConfigMinutes(raw interface{}) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), v == float64(int(v))
	case json.Number:
		n, err := v.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	default:
		return 0, false
	}
}

// slaFieldValue 优先使用字段级来源解释；兼容未提供 FieldSources 的自定义 resolver
// （此时不伪造来源 ID/版本，只消费最终值）。
func slaFieldValue(resolved *dto.ResolvedConfig, name string) (interface{}, *dto.ConfigFieldSource) {
	if field, ok := resolved.FieldSources[name]; ok {
		return field.Value, &field
	}
	if raw, ok := resolved.Value[name]; ok {
		return raw, nil
	}
	return nil, nil
}

func (s *TicketSLAService) resolveSLAConfigPolicy(
	ctx context.Context, tenantID, ticketID int, configKey string,
) slaConfigPolicyResult {
	if s == nil || s.configResolver == nil {
		return slaConfigPolicyResult{Decision: slaConfigDefault, Reason: "config_resolver_not_wired"}
	}
	if tenantID <= 0 {
		return slaConfigPolicyResult{Decision: slaConfigDefault, Reason: "missing_tenant_context"}
	}
	if configKey == "" {
		return slaConfigPolicyResult{Decision: slaConfigDefault, Reason: "missing_ticket_type"}
	}
	departmentID, err := ticketConfigDepartment(ctx, s.client, tenantID, ticketID, 0)
	if err != nil {
		return slaConfigPolicyResult{Decision: slaConfigReadError, Reason: "scope_read_error", Err: err}
	}
	resolved, err := s.configResolver.GetEffectiveConfig(ctx, tenantID, departmentID, 0, SLAConfigType, configKey)
	if err != nil {
		if errors.Is(err, dto.ErrConfigNotFound) {
			return slaConfigPolicyResult{Decision: slaConfigDefault, Reason: "no_config_matched"}
		}
		return slaConfigPolicyResult{Decision: slaConfigReadError, Reason: "config_read_error", Err: err}
	}
	if resolved == nil {
		return slaConfigPolicyResult{Decision: slaConfigDefault, Reason: "no_config_matched"}
	}

	respRaw, respField := slaFieldValue(resolved, slaResponseTimeField)
	resRaw, resField := slaFieldValue(resolved, slaResolutionTimeField)
	bhRaw, bhField := slaFieldValue(resolved, slaBusinessHoursField)
	resp, respOK := slaConfigMinutes(respRaw)
	res, resOK := slaConfigMinutes(resRaw)
	if !respOK || !resOK || resp <= 0 || res <= 0 || resp > maxSLAConfigMinutes || res > maxSLAConfigMinutes {
		return slaConfigPolicyResult{Decision: slaConfigInvalid, Reason: "sla_minutes_invalid", Resolved: resolved}
	}
	var businessHours map[string]interface{}
	if bhRaw != nil {
		parsed, ok := bhRaw.(map[string]interface{})
		if !ok {
			return slaConfigPolicyResult{Decision: slaConfigInvalid, Reason: "business_hours_not_object", Resolved: resolved}
		}
		businessHours = parsed
	}

	field := respField
	if field == nil {
		field = resField
	}
	if field == nil {
		field = bhField
	}
	if field == nil {
		sourceScope := scopeKind(resolved.Source)
		field = &dto.ConfigFieldSource{
			SourceScope:     sourceScope,
			SourceVersion:   resolved.Version,
			InheritancePath: []string{resolved.Source},
		}
	}
	return slaConfigPolicyResult{
		Decision:       slaConfigApplied,
		Reason:         "effective_sla_config",
		ResponseTime:   resp,
		ResolutionTime: res,
		BusinessHours:  businessHours,
		Field:          field,
		Resolved:       resolved,
	}
}

func (s *TicketSLAService) recordSLAConfigAudit(
	ctx context.Context, tenantID, ticketID int, configKey string,
	policy slaConfigPolicyResult, result *SLADeadlineResult,
) {
	if s == nil || s.client == nil || policy.Reason == "config_resolver_not_wired" {
		return
	}
	resource := "sla:" + configKey
	if ticketID > 0 {
		resource = fmt.Sprintf("ticket:%d", ticketID)
	}
	payload := map[string]interface{}{
		"tenantId":        tenantID,
		"ticketId":        ticketID,
		"ticketType":      configKey,
		"configType":      SLAConfigType,
		"configKey":       configKey,
		"decision":        string(policy.Decision),
		"reason":          policy.Reason,
		"sourceScope":     "default",
		"sourceConfigId":  0,
		"sourceVersion":   0,
		"inherited":       false,
		"overridden":      false,
		"inheritancePath": []string{"default"},
	}
	if policy.Field != nil {
		payload["sourceScope"] = policy.Field.SourceScope
		payload["sourceConfigId"] = policy.Field.SourceConfigID
		payload["sourceVersion"] = policy.Field.SourceVersion
		payload["inherited"] = policy.Field.Inherited
		payload["overridden"] = policy.Field.Overridden
		if len(policy.Field.InheritancePath) > 0 {
			payload["inheritancePath"] = policy.Field.InheritancePath
		}
	}
	if policy.Resolved != nil {
		payload["configSource"] = policy.Resolved.Source
		payload["configInheritMode"] = policy.Resolved.InheritMode
		payload["configVersion"] = policy.Resolved.Version
	}
	if policy.Err != nil {
		payload["error"] = policy.Err.Error()
	}
	if result != nil {
		payload["responseDeadline"] = result.ResponseDeadline
		payload["resolutionDeadline"] = result.ResolutionDeadline
		payload["businessHoursOnly"] = result.BusinessHoursOnly
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.logger.Warnw("序列化 SLA 配置审计失败", "error", err, "ticket_id", ticketID)
		return
	}
	bodyStr := string(body)
	_, err = s.client.AuditLog.Create().
		SetTenantID(tenantID).
		SetUserID(0).
		SetResource(resource).
		SetAction("sla_config_evaluated").
		SetPath(fmt.Sprintf("service://tickets/%d/sla-config-policy", ticketID)).
		SetMethod("DOMAIN").
		SetStatusCode(0).
		SetNillableRequestBody(&bodyStr).
		Save(ctx)
	if err != nil {
		s.logger.Warnw("记录 SLA 配置审计失败", "error", err, "ticket_id", ticketID)
	}
}

// unconfiguredSLADeadline 是该租户无可匹配档位时的兜底目标（60 分钟响应 / 480 分钟解决）。
// 刻意返回 SLADefinitionID=0：下游据此报「SLA 未配置」而不是「已合规」。
func (s *TicketSLAService) unconfiguredSLADeadline(ctx context.Context, tenantID int, now time.Time) *SLADeadlineResult {
	return &SLADeadlineResult{
		SLADefinitionID:    0,
		ResponseDeadline:   toPointer(s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, 60, nil)),
		ResolutionDeadline: toPointer(s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, 480, nil)),
		BusinessHoursOnly:  false,
	}
}

// slaPriorityCandidates 返回 SLA 档位的匹配顺序（QA-0449）。
//
// urgent 与 critical 在存量配置里共用档位：内置 seed 只发 urgent 不发 critical
// （config/seed/default.json 的 sla_definitions），而升级阶梯会把工单推到 critical。
// 两个方向都允许退化，否则「修掉静默改写」会让存量租户升级后反而失去 SLA 绑定。
func slaPriorityCandidates(priority string) []string {
	normalized := strings.ToLower(strings.TrimSpace(priority))
	switch normalized {
	case "":
		return nil
	case "urgent":
		return []string{"urgent", "critical"}
	case "critical":
		return []string{"critical", "urgent"}
	default:
		return []string{normalized}
	}
}

// findSLADefinitionByTier 按档位顺序挑当前租户、同服务类型的有效 SLA 定义。
// 每步都 ORDER BY id，使同档多候选下的选择可复现（QA-0450）。
// 返回 (nil, nil) 表示没有该档位的定义，由调用方决定降级口径。
func findSLADefinitionByTier(
	ctx context.Context, defs *ent.SLADefinitionClient, tenantID int, serviceType, priority string,
) (*ent.SLADefinition, error) {
	for _, candidate := range slaPriorityCandidates(priority) {
		def, err := defs.Query().
			Where(
				sladefinition.TenantID(tenantID),
				sladefinition.ServiceType(serviceType),
				sladefinition.Priority(candidate),
				sladefinition.IsActive(true),
			).
			Order(ent.Asc(sladefinition.FieldID)).
			First(ctx)
		if err == nil {
			return def, nil
		}
		if !ent.IsNotFound(err) {
			return nil, err
		}
	}
	return nil, nil
}

// findUntaggedSLADefinition 取未标优先级的通用定义，只在档位查询落空后使用。
// 不得回落到「该服务类型的任意定义」：实测会让 critical 工单绑到 low 档的 1440 分钟目标。
func findUntaggedSLADefinition(
	ctx context.Context, defs *ent.SLADefinitionClient, tenantID int, serviceType string,
) (*ent.SLADefinition, error) {
	def, err := defs.Query().
		Where(
			sladefinition.TenantID(tenantID),
			sladefinition.ServiceType(serviceType),
			sladefinition.PriorityIsNil(),
			sladefinition.IsActive(true),
		).
		Order(ent.Asc(sladefinition.FieldID)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return def, nil
}

// findPrioritylessServiceDefinition 为没有 priority 字段的聚合根提供确定性 SLA 兜底。
//
// 服务请求（service_request）没有优先级字段，bindSLAOnCreate 以空优先级调用
// CalculateSLADeadlineFromRequest("service_request", "")；而空卷 seeder 与
// sql/init_sla.sql 为 service_request 建立的标准 SLA 定义带名义档位 priority='medium'。
// 若匹配链只接受 priority IS NULL，默认安装下所有服务请求都会静默 unbound
// （sla_states 0 行、bound=false），既不记录首响与解决时限，也不进入逾期检测。
//
// 严格限定 serviceType == "service_request" 且 priority == ""：
// 有优先级域（incident/change/problem/ticket）仍保持 QA-0449/0450 的档位隔离，
// 绝不回落到「该服务类型的任意定义」。多条同类型定义时按 ID 升序取首条，
// 保证不同数据库/查询计划下绑定结果确定。
func findPrioritylessServiceDefinition(
	ctx context.Context, defs *ent.SLADefinitionClient, tenantID int, serviceType, priority string,
) (*ent.SLADefinition, error) {
	if serviceType != "service_request" || strings.TrimSpace(priority) != "" {
		return nil, nil
	}
	def, err := defs.Query().
		Where(
			sladefinition.TenantID(tenantID),
			sladefinition.ServiceType(serviceType),
			sladefinition.IsActive(true),
		).
		Order(ent.Asc(sladefinition.FieldID)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return def, nil
}

// CalculateSLADeadlineFromRequest 根据请求参数计算SLA截止时间（包含SLADefinitionID）
func (s *TicketSLAService) legacySLADeadlineFromRequest(ctx context.Context, tenantID int, ticketType, priority string) (*SLADeadlineResult, error) {
	now := s.nowFunc()

	// 确定service_type
	var serviceType string
	switch ticketType {
	case "incident":
		serviceType = "incident"
	case "service_request":
		serviceType = "service_request"
	case "change":
		serviceType = "change"
	case "problem":
		// 2026-10-21：问题域接入 SLA 引擎（GA 阻断项落地）。
		// 此前 problem 落入 default 按 incident 口径查定义，租户为问题单
		// 单独配的响应/解决时限永远匹配不上。
		serviceType = "problem"
	default:
		// 默认为incident类型
		serviceType = "incident"
	}

	// 档位匹配（QA-0449 / QA-0450）：精确档位 → urgent↔critical 共用档位退化 →
	// 未标优先级的通用定义。旧实现先无条件把 urgent 改写成 critical，使升到 urgent
	// 的工单拿到 critical 的 60 分钟目标；兜底又不带优先级谓词与 ORDER BY，
	// 使 critical 工单捞到任意其它档位（实测 low 的 1440 分钟）。
	sla, err := findSLADefinitionByTier(ctx, s.client.SLADefinition, tenantID, serviceType, priority)
	if err != nil {
		s.logger.Warnw("SLA definition lookup failed, using defaults",
			"service_type", serviceType, "priority", priority, "error", err)
		return s.unconfiguredSLADeadline(ctx, tenantID, now), nil
	}
	if sla == nil {
		sla, err = findUntaggedSLADefinition(ctx, s.client.SLADefinition, tenantID, serviceType)
		if err != nil {
			s.logger.Warnw("SLA definition lookup failed, using defaults",
				"service_type", serviceType, "priority", priority, "error", err)
			return s.unconfiguredSLADeadline(ctx, tenantID, now), nil
		}
	}
	if sla == nil {
		sla, err = findPrioritylessServiceDefinition(ctx, s.client.SLADefinition, tenantID, serviceType, priority)
		if err != nil {
			s.logger.Warnw("SLA definition lookup failed, using defaults",
				"service_type", serviceType, "priority", priority, "error", err)
			return s.unconfiguredSLADeadline(ctx, tenantID, now), nil
		}
	}
	if sla == nil {
		s.logger.Warnw("No SLA definition found, using defaults", "service_type", serviceType, "priority", priority)
		return s.unconfiguredSLADeadline(ctx, tenantID, now), nil
	}

	// 计算截止时间（单位是分钟）。
	// 统一走 SLA 配置的工作日历。
	// 旧逻辑用 AdjustToBusinessHours 平移截止时刻，导致非工作时段被当作顺延而非排除，
	// 且与 GetTicketSLAInfo 路径使用不同口径，造成同一工单"是否违规"两路径结论相反。
	businessHoursOnly := len(sla.BusinessHours) > 0
	responseDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, sla.ResponseTime, sla.BusinessHours)
	resolutionDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, sla.ResolutionTime, sla.BusinessHours)

	return &SLADeadlineResult{
		SLADefinitionID:    sla.ID,
		ResponseDeadline:   &responseDeadline,
		ResolutionDeadline: &resolutionDeadline,
		BusinessHoursOnly:  businessHoursOnly,
	}, nil
}

// CalculateSLADeadlineByDefinition applies the exact tenant-owned SLA bound to a TicketType.
func (s *TicketSLAService) legacySLADeadlineByDefinition(ctx context.Context, tenantID, definitionID int) (*SLADeadlineResult, error) {
	sla, err := s.client.SLADefinition.Query().Where(sladefinition.IDEQ(definitionID), sladefinition.TenantIDEQ(tenantID), sladefinition.IsActiveEQ(true)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("bound SLA definition is unavailable: %w", err)
	}
	now := s.nowFunc()
	responseDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, sla.ResponseTime, sla.BusinessHours)
	resolutionDeadline := s.calculateDeadlineWithBusinessHours(ctx, tenantID, now, sla.ResolutionTime, sla.BusinessHours)
	return &SLADeadlineResult{SLADefinitionID: sla.ID, ResponseDeadline: &responseDeadline, ResolutionDeadline: &resolutionDeadline, BusinessHoursOnly: len(sla.BusinessHours) > 0}, nil
}

// toPointer 返回指针（辅助函数）
func toPointer[T any](v T) *T {
	return &v
}
