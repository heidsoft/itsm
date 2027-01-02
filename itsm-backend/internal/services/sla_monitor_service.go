package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/sladefinition"
	"itsm-backend/ent/slastate"
	"itsm-backend/ent/slaviolation"
	"itsm-backend/ent/ticket"
	"itsm-backend/service/sla"

	"entgo.io/ent/dialect/sql/sqlgraph"
	"go.uber.org/zap"
)

type SLAMonitorService struct {
	client          *ent.Client
	logger          *zap.SugaredLogger
	alertService    *SLAAlertService
	notificationSvc *TicketNotificationService
	slaStore        *sla.Store
}

// 定义已下沉到 dto.SLAMonitorMetrics（与 dto.SLAMetrics 仪表盘视图不是同一结构）。
// 别名是同一类型而非新定义，CalculateSLAMetrics 的返回契约不变。
type SLAMetrics = dto.SLAMonitorMetrics

func NewSLAMonitorService(client *ent.Client, logger *zap.SugaredLogger) *SLAMonitorService {
	return &SLAMonitorService{
		client: client,
		logger: logger,
	}
}

// SetAlertService 设置告警服务
func (s *SLAMonitorService) SetAlertService(alertService *SLAAlertService) {
	s.alertService = alertService
}

// SetNotificationService 设置通知服务
func (s *SLAMonitorService) SetNotificationService(notificationSvc *TicketNotificationService) {
	s.notificationSvc = notificationSvc
}

// SetSLAStore 注入统一 SLA 持久化 store（双写阶段）。
func (s *SLAMonitorService) SetSLAStore(store *sla.Store) {
	s.slaStore = store
}

// slaTerminalTicketStatuses 是「业务已终结、不再计入 SLA 计时」的工单状态。
// resolved 由解决事务收口（resolved_at 非空），closed 继承 resolved 的收口；
// cancelled / rejected 不写 resolved_at，是扫描口径必须显式排除的两个终态。
// 单一事实源：扫描过滤与终态收口（SettleTerminalTx）共用同一词表。
var slaTerminalTicketStatuses = []string{
	common.TicketStatusResolved,
	common.TicketStatusClosed,
	common.TicketStatusCancelled,
	common.TicketStatusRejected,
}

// RecordResolutionTx 在调用方事务内记录 ticket 解决时间，供 handlers/ticket
// 把「工单状态置 resolved」与「SLA 权威状态收口」放进同一事务。
func (s *SLAMonitorService) RecordResolutionTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, at time.Time) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	return s.slaStore.RecordResolutionInTx(ctx, tx, tenantID, "ticket", ticketID, at)
}

// SettleTerminalTx 在调用方事务内收口进入终态（cancelled / rejected / closed）
// 的工单 SLA：写入 resolved_at 并按权威 deadline 判定 met/breached（暂停中的
// 工单以暂停时刻为有效判定点），同时清掉工单内联暂停标记，避免「工单已终结、
// sla_states 仍 active/paused」的半截事实。幂等：已收口（resolved_at 非空）直接返回。
// 只接受事务绑定的 client（tx.Client()），传独立 client 会脱离调用方事务。
func (s *SLAMonitorService) SettleTerminalTx(ctx context.Context, txc *ent.Client, tenantID, ticketID int, at time.Time) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	if err := s.slaStore.RecordResolutionOnClient(ctx, txc, tenantID, "ticket", ticketID, at); err != nil {
		return err
	}
	// 内联字段与权威表同事务对齐：终态不再保留 paused 标记（与正常 resolved 工单
	// 内联 sla_status=active 的口径一致）。
	return txc.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetSLAStatus("active").
		ClearSLAPausedAt().
		ClearSLAPauseReason().
		Exec(ctx)
}

// ReopenTx 在调用方事务内重新激活 ticket 的 SLA 权威状态，供 handlers/ticket
// 把「工单状态置回 open/in_progress」与「SLA 恢复计时」放进同一事务。
// 与 RecordResolutionTx 对称，共用 sla.Store.ReopenInTx 的幂等与 CAS 语义。
func (s *SLAMonitorService) ReopenTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	return s.slaStore.ReopenInTx(ctx, tx, tenantID, "ticket", ticketID)
}

// PendingAutoPauseReason 是进入 pending 时自动暂停 SLA 的权威原因标记。
// 退出 pending 只解除该原因的自动暂停，避免提前解除人工暂停。
const PendingAutoPauseReason = "auto:pending"

// PausePendingTx 在工单状态写入同一事务内自动暂停 SLA（QA-0442 / D2-A）。
// 幂等：已暂停（含人工暂停）与已收口状态不动；无 sla_states 行合法跳过。
// 权威 sla_states 与工单内嵌 SLA 字段同事务双写，杜绝显示与计时分叉。
func (s *SLAMonitorService) PausePendingTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, reason string) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	state, err := tx.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType("ticket"),
			slastate.AggregateID(ticketID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return err
	}
	if state.Status != "active" {
		return nil
	}
	now := time.Now()
	if err := s.slaStore.PauseInTx(ctx, tx, tenantID, "ticket", ticketID, reason, now); err != nil {
		return err
	}
	return tx.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetSLAStatus("paused").
		SetSLAPausedAt(now).
		SetSLAPauseReason(reason).
		Exec(ctx)
}

// ResumePendingTx 在退出 pending 的同一事务内恢复由 pending 自动暂停的 SLA。
// 只恢复 PauseReason == reason 的自动暂停；人工暂停保持不动，终态不复活。
// 自动暂停元数据缺失（PausedAt 零值）时返回 409，整笔状态变更回滚。
func (s *SLAMonitorService) ResumePendingTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, reason string) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	state, err := tx.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType("ticket"),
			slastate.AggregateID(ticketID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return err
	}
	if state.Status != "paused" || state.PauseReason != reason {
		return nil
	}
	if state.PausedAt.IsZero() {
		return common.NewBusinessError(common.ConflictCode, "工单 SLA 自动暂停元数据缺失，无法恢复计时", "")
	}
	now := time.Now()
	respDeadline, resDeadline, err := s.slaStore.ResumeInTx(ctx, tx, tenantID, "ticket", ticketID, now)
	if err != nil {
		return err
	}
	upd := tx.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetSLAStatus("active").
		ClearSLAPausedAt().
		ClearSLAPauseReason()
	if !respDeadline.IsZero() {
		upd.SetSLAResponseDeadline(respDeadline)
	}
	if !resDeadline.IsZero() {
		upd.SetSLAResolutionDeadline(resDeadline)
	}
	return upd.Exec(ctx)
}

// EscalateRepriceTx 在升级事务内按新优先级重算 SLA（QA-0441 / D1-A）。
// 从工单原始 created_at 起算，保留已累计暂停时长与首次响应记录；不重置暂停状态。
// 未找到目标优先级的有效 SLA 定义时保持原截止时间，仅处理重开复活。
func (s *SLAMonitorService) EscalateRepriceTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, escalatedPriority, ticketType string, reopen bool) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	state, err := tx.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType("ticket"),
			slastate.AggregateID(ticketID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return err
	}
	if reopen {
		if err := s.slaStore.ReopenInTx(ctx, tx, tenantID, "ticket", ticketID); err != nil {
			return err
		}
		// 重新读取以取得清掉 resolved_at 后的权威状态。
		state, err = tx.SLAState.Get(ctx, state.ID)
		if err != nil {
			return err
		}
	}
	// 已收口（met/breached 且 resolved_at 有值）的计时为历史事实，不被升级改写。
	if !state.ResolvedAt.IsZero() || state.Status == "breached" {
		return nil
	}
	def, err := s.findEscalationSLADefinition(ctx, tx, tenantID, ticketType, escalatedPriority)
	if err != nil || def == nil {
		return err
	}
	tkt, err := tx.Ticket.Query().
		Where(ticket.ID(ticketID), ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return err
	}
	start := tkt.CreatedAt
	if start.IsZero() {
		start = tkt.UpdatedAt
	}
	paused := time.Duration(state.PausedDurationSeconds) * time.Second
	var respDeadline, resDeadline time.Time
	if def.ResponseTime > 0 {
		respDeadline = start.Add(time.Duration(def.ResponseTime)*time.Minute + paused)
	}
	if def.ResolutionTime > 0 {
		resDeadline = start.Add(time.Duration(def.ResolutionTime)*time.Minute + paused)
	}
	upd := tx.SLAState.UpdateOneID(state.ID).
		SetSLADefinitionID(def.ID)
	if !respDeadline.IsZero() {
		upd.SetResponseDeadline(respDeadline)
	}
	if !resDeadline.IsZero() {
		upd.SetResolutionDeadline(resDeadline)
	}
	if state.Status == "paused" {
		// 暂停中的工单升级后仍保持暂停，升级不提前恢复计时。
		// 其余非收口状态统一回到 active（覆盖 met 但无 resolved_at 的历史行）。
	} else {
		upd.SetStatus("active")
	}
	if err := upd.Exec(ctx); err != nil {
		return err
	}
	tktUpd := tx.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetSLADefinitionID(def.ID)
	if !respDeadline.IsZero() {
		tktUpd.SetSLAResponseDeadline(respDeadline)
	}
	if !resDeadline.IsZero() {
		tktUpd.SetSLAResolutionDeadline(resDeadline)
	}
	return tktUpd.Exec(ctx)
}

// findEscalationSLADefinition 按升级后的优先级匹配当前租户、同服务类型的有效 SLA 定义。
// 档位口径与建单路径共用 slaPriorityCandidates（QA-0449）：先精确命中新档位，只有该档位
// 确实没配置时才退化到与之共用档位的相邻级别，不再无条件把 urgent 判成 critical。
// 未命中时返回 (nil, nil)，由调用方保持原截止时间。
func (s *SLAMonitorService) findEscalationSLADefinition(ctx context.Context, tx *ent.Tx, tenantID int, ticketType, priority string) (*ent.SLADefinition, error) {
	serviceType := "incident"
	switch strings.ToLower(strings.TrimSpace(ticketType)) {
	case "service_request", "change", "problem":
		serviceType = strings.ToLower(strings.TrimSpace(ticketType))
	}
	return findSLADefinitionByTier(ctx, tx.SLADefinition, tenantID, serviceType, priority)
}

// requireSLAStore 校验 sla_states 读依赖已注入。
// slaStore 是 NewSLAMonitorService 之后由 internal/bootstrap/app.go 通过 SetSLAStore 注入的依赖，
// 漏注入会让 *sla.Store 方法在 nil receiver 上解引用 client 并 panic，直接终止 SLA watcher goroutine。
// 依赖缺失属于运维配置不可用，按 fail closed 返回可映射 503 的业务错误，不得伪装成空检查结果。
func (s *SLAMonitorService) requireSLAStore() error {
	if s.slaStore == nil {
		return common.NewBusinessError(common.ServiceUnavailableCode, "SLA 状态存储未注入，无法执行 SLA 检查", "")
	}
	return nil
}

// GetSLAState 查询聚合根的 SLA 状态。
func (s *SLAMonitorService) GetSLAState(ctx context.Context, tenantID int, aggregateType string, aggregateID int) (*ent.SLAState, error) {
	return s.client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType(aggregateType),
			slastate.AggregateID(aggregateID),
		).
		Only(ctx)
}

// BatchGetSLAStates 批量查询聚合根的 SLA 状态，返回 map[aggregateID]*SLAState。
func (s *SLAMonitorService) BatchGetSLAStates(ctx context.Context, tenantID int, aggregateType string, aggregateIDs []int) (map[int]*ent.SLAState, error) {
	if len(aggregateIDs) == 0 {
		return map[int]*ent.SLAState{}, nil
	}
	states, err := s.client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType(aggregateType),
			slastate.AggregateIDIn(aggregateIDs...),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[int]*ent.SLAState, len(states))
	for _, st := range states {
		result[st.AggregateID] = st
	}
	return result, nil
}

type SLACheckStats struct {
	TotalChecked       int `json:"totalChecked"`       // 检查的工单总数
	NewViolations      int `json:"newViolations"`      // 新创建的违规数
	ExistingViolations int `json:"existingViolations"` // 已存在的违规数
	WarningsTriggered  int `json:"warningsTriggered"`  // 触发的预警数
	AlertsTriggered    int `json:"alertsTriggered"`    // 触发的告警数
}

// CheckSLAViolations 检查所有工单的SLA违规情况
func (s *SLAMonitorService) CheckSLAViolations(ctx context.Context, tenantID int) (*SLACheckStats, error) {
	if err := s.requireSLAStore(); err != nil {
		return nil, err
	}

	s.logger.Infow("Starting SLA violation check", "tenant_id", tenantID)

	now := time.Now()

	// 批量获取所有活跃工单（增加分页避免内存问题）
	stats := &SLACheckStats{}
	pageSize := 100
	offset := 0

	// 预加载该租户所有未解决的工单类 SLA 违规，避免N+1查询。
	// 必须限定 ticket_type='ticket'：ticket_id 是多态列，事件/问题违约可能
	// 与工单同 ID，混入工单 map 会让工单违约被误判为「已存在」而漏记。
	existingViolations, err := s.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("ticket"),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query existing violations: %w", err)
	}

	// 构建违规map快速查找: map[ticketID]map[violationType]bool
	existingViolationMap := make(map[int]map[string]bool)
	for _, v := range existingViolations {
		if existingViolationMap[v.TicketID] == nil {
			existingViolationMap[v.TicketID] = make(map[string]bool)
		}
		existingViolationMap[v.TicketID][v.ViolationType] = true
	}

	// 批量获取SLA定义
	slaDefinitions, err := s.client.SLADefinition.Query().
		Where(sladefinition.TenantIDEQ(tenantID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query SLA definitions: %w", err)
	}
	slaDefMap := make(map[int]string)
	for _, sd := range slaDefinitions {
		slaDefMap[sd.ID] = sd.Name
	}

	// 从 sla_states 获取绑定了 SLA 的 ticket ID
	slaBoundTicketIDs, err := s.slaStore.FindWithSLABound(ctx, tenantID, "ticket")
	if err != nil {
		s.logger.Errorw("Failed to query SLA-bound ticket IDs", "error", err)
		return nil, fmt.Errorf("failed to query SLA-bound tickets: %w", err)
	}
	if len(slaBoundTicketIDs) == 0 {
		// 无 SLA 绑定的工单，跳过 ticket 检查
		incidentStats := s.checkIncidentSLAViolations(ctx, tenantID, now, slaDefMap)
		stats.TotalChecked += incidentStats.TotalChecked
		stats.NewViolations += incidentStats.NewViolations
		stats.ExistingViolations += incidentStats.ExistingViolations
		// 问题域同样要走一遍（2026-10-21）：没有问题绑 SLA 时提前返回，
		// 否则「只配了 problem SLA 定义」的租户永远等不到违规扫描。
		problemStats := s.checkProblemSLAViolations(ctx, tenantID, now, slaDefMap)
		stats.TotalChecked += problemStats.TotalChecked
		stats.NewViolations += problemStats.NewViolations
		stats.ExistingViolations += problemStats.ExistingViolations
		s.logger.Infow("SLA violation check completed (no SLA-bound tickets)", "tenant_id", tenantID)
		return stats, nil
	}

	for {
		// 终态工单（cancelled / rejected / closed）不再计时：业务已终结，
		// 继续按原 deadline 判违约会把用户主动取消/拒绝的工单记成 SLA 违约
		// 并推送「SLA 已超时」通知。resolved_at 过滤不足以覆盖 cancelled /
		// rejected（终态迁移不写 resolved_at），必须显式按状态排除。
		tickets, err := s.client.Ticket.Query().
			Where(
				ticket.TenantIDEQ(tenantID),
				ticket.IDIn(slaBoundTicketIDs...),
				ticket.ResolvedAtIsNil(),
				ticket.DeletedAtIsNil(),
				ticket.StatusNotIn(slaTerminalTicketStatuses...),
			).
			Limit(pageSize).
			Offset(offset).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query tickets: %w", err)
		}

		if len(tickets) == 0 {
			break
		}

		stats.TotalChecked += len(tickets)

		// 批量加载本页工单的 SLA 状态
		ticketIDs := make([]int, len(tickets))
		for i, t := range tickets {
			ticketIDs[i] = t.ID
		}
		slaStateMap, err := s.slaStore.BatchGetStates(ctx, tenantID, "ticket", ticketIDs)
		if err != nil {
			s.logger.Errorw("Failed to batch load SLA states for tickets", "error", err)
			slaStateMap = map[int]*ent.SLAState{}
		}

		for _, t := range tickets {
			slState := slaStateMap[t.ID]

			// paused 工单计时冻结：deadline 尚未经 ResumeSLA 延长，此时按
			// 原 deadline 判定会误判违例/预警（暂停语义 = 不计时）。
			// 恢复后由 ResumeSLA 按延长后的 deadline 回收违规。
			if t.SLAStatus == "paused" {
				continue
			}

			// 检查是否需要发送预警（在SLA截止前）
			if s.alertService != nil {
				if warned := s.checkAndTriggerWarning(ctx, t, slState, now); warned {
					stats.WarningsTriggered++
				}
			}

			// 检查响应时间SLA
			if slState != nil && slState.FirstResponseAt.IsZero() && !slState.ResponseDeadline.IsZero() && now.After(slState.ResponseDeadline) {
				existingMap := existingViolationMap[t.ID]
				if existingMap == nil || !existingMap["response_time"] {
					created, cErr := s.createViolation(ctx, t, "response_time", slState.ResponseDeadline, slState.SLADefinitionID, slaDefMap)
					if cErr != nil {
						s.logger.Errorw("Failed to create response violation", "ticket_id", t.ID, "error", cErr)
					} else if created {
						stats.NewViolations++
						s.logger.Warnw("Ticket violated response SLA (new)", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
					} else {
						stats.ExistingViolations++
						s.logger.Debugw("Ticket response SLA violation already exists, suppressed duplicate", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
					}
				} else {
					stats.ExistingViolations++
					s.logger.Debugw("Ticket already has response SLA violation", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
				}
			}

			// 检查解决时间SLA
			if slState != nil && !slState.ResolutionDeadline.IsZero() && now.After(slState.ResolutionDeadline) {
				existingMap := existingViolationMap[t.ID]
				if existingMap == nil || !existingMap["resolution_time"] {
					created, cErr := s.createViolation(ctx, t, "resolution_time", slState.ResolutionDeadline, slState.SLADefinitionID, slaDefMap)
					if cErr != nil {
						s.logger.Errorw("Failed to create resolution violation", "ticket_id", t.ID, "error", cErr)
					} else if created {
						stats.NewViolations++
						s.logger.Warnw("Ticket violated resolution SLA (new)", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
					} else {
						stats.ExistingViolations++
						s.logger.Debugw("Ticket resolution SLA violation already exists, suppressed duplicate", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
					}
				} else {
					stats.ExistingViolations++
					s.logger.Debugw("Ticket already has resolution SLA violation", "ticket_id", t.ID, "ticket_number", t.TicketNumber)
				}
			}

			// 检查告警阈值，触发告警
			if s.alertService != nil {
				if alerted, err := s.alertService.CheckAndTriggerAlerts(ctx, t.ID, tenantID); err != nil {
					s.logger.Errorw("Failed to trigger alerts", "ticket_id", t.ID, "error", err)
				} else if alerted {
					stats.AlertsTriggered++
				}
			}
		}

		offset += pageSize

		// 如果获取的记录少于pageSize，说明已经处理完毕
		if len(tickets) < pageSize {
			break
		}
	}

	// Incident SLA 违规检查
	incidentStats := s.checkIncidentSLAViolations(ctx, tenantID, now, slaDefMap)
	stats.TotalChecked += incidentStats.TotalChecked
	stats.NewViolations += incidentStats.NewViolations
	stats.ExistingViolations += incidentStats.ExistingViolations

	// Problem SLA 违规检查（2026-10-21 问题域 GA 阻断项落地）
	problemStats := s.checkProblemSLAViolations(ctx, tenantID, now, slaDefMap)
	stats.TotalChecked += problemStats.TotalChecked
	stats.NewViolations += problemStats.NewViolations
	stats.ExistingViolations += problemStats.ExistingViolations

	s.logger.Infow("SLA violation check completed", "tenant_id", tenantID,
		"total_checked", stats.TotalChecked,
		"new_violations", stats.NewViolations,
		"existing_violations", stats.ExistingViolations,
		"warnings", stats.WarningsTriggered,
		"alerts", stats.AlertsTriggered)
	return stats, nil
}

// checkIncidentSLAViolations 检查所有活跃 Incident 的 SLA 违规情况
func (s *SLAMonitorService) checkIncidentSLAViolations(ctx context.Context, tenantID int, now time.Time, slaDefMap map[int]string) *SLACheckStats {
	stats := &SLACheckStats{}

	// 预加载该租户 Incident 未解决的 SLA 违规
	existingViolations, err := s.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("incident"),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query existing incident violations", "error", err)
		return stats
	}

	existingViolationMap := make(map[int]map[string]bool)
	for _, v := range existingViolations {
		if existingViolationMap[v.TicketID] == nil {
			existingViolationMap[v.TicketID] = make(map[string]bool)
		}
		existingViolationMap[v.TicketID][v.ViolationType] = true
	}

	// 从 sla_states 获取绑定了 SLA 的 incident ID
	slaBoundIncidentIDs, err := s.slaStore.FindWithSLABound(ctx, tenantID, "incident")
	if err != nil {
		s.logger.Errorw("Failed to query SLA-bound incident IDs", "error", err)
		return stats
	}
	if len(slaBoundIncidentIDs) == 0 {
		return stats
	}

	incidents, err := s.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.IDIn(slaBoundIncidentIDs...),
			incident.ResolvedAtIsNil(),
			incident.DeletedAtIsNil(),
			// 终态事件（resolved / closed / cancelled）不再计时：与工单同口径，
			// 取消/关闭不写 resolved_at，必须显式按状态排除。
			incident.StatusNotIn(
				common.IncidentStatusResolved,
				common.IncidentStatusClosed,
				common.IncidentStatusCancelled,
			),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query incidents for SLA check", "error", err)
		return stats
	}

	stats.TotalChecked = len(incidents)

	// 批量加载 SLA 状态
	incidentIDs := make([]int, len(incidents))
	for i, inc := range incidents {
		incidentIDs[i] = inc.ID
	}
	slaStateMap, err := s.slaStore.BatchGetStates(ctx, tenantID, "incident", incidentIDs)
	if err != nil {
		s.logger.Errorw("Failed to batch load SLA states for incidents", "error", err)
		slaStateMap = map[int]*ent.SLAState{}
	}

	for _, inc := range incidents {
		slState := slaStateMap[inc.ID]

		// paused 事件计时冻结：同工单逻辑，跳过违例判定，恢复后回收。
		if inc.SLAStatus == "paused" {
			continue
		}

		// 响应时间 SLA
		if slState != nil && slState.FirstResponseAt.IsZero() && !slState.ResponseDeadline.IsZero() && now.After(slState.ResponseDeadline) {
			existingMap := existingViolationMap[inc.ID]
			if existingMap == nil || !existingMap["response_time"] {
				if created, cErr := s.createIncidentViolation(ctx, inc, "response_time", slState.ResponseDeadline, slState.SLADefinitionID, slaDefMap); cErr != nil {
					s.logger.Errorw("Failed to create incident response violation", "incident_id", inc.ID, "error", cErr)
				} else if created {
					stats.NewViolations++
				} else {
					stats.ExistingViolations++
				}
			} else {
				stats.ExistingViolations++
			}
		}

		// 解决时间 SLA
		if slState != nil && !slState.ResolutionDeadline.IsZero() && now.After(slState.ResolutionDeadline) {
			existingMap := existingViolationMap[inc.ID]
			if existingMap == nil || !existingMap["resolution_time"] {
				if created, cErr := s.createIncidentViolation(ctx, inc, "resolution_time", slState.ResolutionDeadline, slState.SLADefinitionID, slaDefMap); cErr != nil {
					s.logger.Errorw("Failed to create incident resolution violation", "incident_id", inc.ID, "error", cErr)
				} else if created {
					stats.NewViolations++
				} else {
					stats.ExistingViolations++
				}
			} else {
				stats.ExistingViolations++
			}
		}
	}

	return stats
}

// createIncidentViolation 为 Incident 创建 SLA 违规记录
func (s *SLAMonitorService) createIncidentViolation(ctx context.Context, inc *ent.Incident, violationType string, deadline time.Time, slaDefinitionID int, slaDefMap map[int]string) (bool, error) {
	exceededMinutes := time.Since(deadline).Minutes()
	if exceededMinutes < 0 {
		exceededMinutes = 0
	}

	description := fmt.Sprintf("事件 %s 违反SLA (%s): 超过截止时间 %.1f 分钟",
		inc.IncidentNumber, violationType, exceededMinutes)

	severity := "low"
	if exceededMinutes > 60 {
		severity = "medium"
	}
	if exceededMinutes > 240 {
		severity = "high"
	}
	if exceededMinutes > 480 {
		severity = "critical"
	}

	now := time.Now()
	if slaDefinitionID == 0 {
		return false, nil
	}

	slaName := slaDefMap[slaDefinitionID]
	if slaName == "" {
		slaName = "Default SLA"
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return false, fmt.Errorf("begin incident SLA violation tx: %w", err)
	}

	// 幂等检查
	exists, err := tx.SLAViolation.Query().
		Where(
			slaviolation.TicketIDEQ(inc.ID),
			slaviolation.TenantIDEQ(inc.TenantID),
			slaviolation.ViolationTypeEQ(violationType),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("incident"),
		).
		Exist(ctx)
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		return false, fmt.Errorf("check existing incident violation: %w", err)
	}
	if exists {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		return false, nil
	}

	_, err = tx.SLAViolation.Create().
		SetCreatedBy(0).
		SetTicketID(inc.ID).
		SetTicketType("incident").
		SetSLADefinitionID(slaDefinitionID).
		SetSLAName(slaName).
		SetViolationType(violationType).
		// 同 createViolation：口径锚定 deadline（权威违约时刻）。
		SetViolationTime(deadline).
		SetViolationOccurredAt(deadline).
		SetDescription(description).
		SetSeverity(severity).
		SetIsResolved(false).
		SetTenantID(inc.TenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx)
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		// 只有「未解决唯一索引」的并发重复才可当作幂等跳过；外键/非空等
		// 其它约束错误必须向上返回，不能被吞成 (false, nil) 伪报成「已存在违约」。
		if sqlgraph.IsUniqueConstraintError(err) {
			return false, nil
		}
		return false, fmt.Errorf("create incident SLA violation: %w", err)
	}

	// QA-0516：违约落库与通知入箱必须同生同死（INV-02）。事件违约此前只落库
	// 不通知（工单域同事务入箱，事件/问题域缺位，孤儿 ProcessSLAViolationAlerts
	// 无生产调用方且收件人硬编码）。收件人按域内真实业务上下文解析（reporter +
	// assignee），通知只在首插事务内产生，重扫/并发扫描天然不重复（INV-03/04）。
	if s.notificationSvc != nil {
		if err := s.enqueueAggregateSLABreachNotifyTx(ctx, tx, "incident", inc.ID, inc.TenantID,
			uniquePositiveRecipients(inc.ReporterID, inc.AssigneeID),
			fmt.Sprintf("【SLA违规】事件 #%s 的%s已违反SLA，超时 %.1f 分钟",
				inc.IncidentNumber, slaViolationTypeName(violationType), exceededMinutes),
			violationType); err != nil {
			if rbErr := tx.Rollback(); rbErr != nil {
				s.logger.Errorw("failed to rollback incident SLA violation tx after notify enqueue failure", "error", rbErr)
			}
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit incident SLA violation: %w", err)
	}

	s.logger.Infow("Incident SLA violation created", "incident_id", inc.ID,
		"violation_type", violationType, "exceeded_minutes", exceededMinutes)
	return true, nil
}

// checkProblemSLAViolations 检查所有活跃 Problem 的 SLA 违规情况
// （2026-10-21 问题域 GA 阻断项落地：问题创建即写 sla_states，
// aggregate_type="problem"，与 ticket/incident 同一 Store 同一多态表）。
//
// 结构对齐 checkIncidentSLAViolations：预加载未解决违规 → 查 SLA 绑定的问题 →
// 批量取状态 → 逐条判定响应/解决两类违例。问题无 SLAStatus 内联字段
// （那是工单/事件的遗留列），暂停语义暂不适用于问题域。
func (s *SLAMonitorService) checkProblemSLAViolations(ctx context.Context, tenantID int, now time.Time, slaDefMap map[int]string) *SLACheckStats {
	stats := &SLACheckStats{}

	// 预加载该租户 Problem 未解决的 SLA 违规。
	// sla_violations 用 ticket_id + ticket_type 多态定位聚合根，问题记
	// ticket_type="problem"——与工单/事件同一张表，靠类型列区分。
	existingViolations, err := s.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("problem"),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query existing problem violations", "error", err)
		return stats
	}

	existingViolationMap := make(map[int]map[string]bool)
	for _, v := range existingViolations {
		if existingViolationMap[v.TicketID] == nil {
			existingViolationMap[v.TicketID] = make(map[string]bool)
		}
		existingViolationMap[v.TicketID][v.ViolationType] = true
	}

	slaBoundProblemIDs, err := s.slaStore.FindWithSLABound(ctx, tenantID, "problem")
	if err != nil {
		s.logger.Errorw("Failed to query SLA-bound problem IDs", "error", err)
		return stats
	}
	if len(slaBoundProblemIDs) == 0 {
		return stats
	}

	// 未解决（resolved_at 为空）且未删除的问题才参与计时；
	// closed 的问题同样排除——关闭即视为处理完毕，不再产生新违例。
	problems, err := s.client.Problem.Query().
		Where(
			problem.TenantIDEQ(tenantID),
			problem.IDIn(slaBoundProblemIDs...),
			problem.ResolvedAtIsNil(),
			problem.DeletedAtIsNil(),
			// 注释口径必须落到查询上：closed 即使 resolved_at 为空也不再计时。
			problem.StatusNotIn(common.ProblemStatusResolved, common.ProblemStatusClosed),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query problems for SLA check", "error", err)
		return stats
	}

	stats.TotalChecked = len(problems)

	problemIDs := make([]int, len(problems))
	for i, pr := range problems {
		problemIDs[i] = pr.ID
	}
	slaStateMap, err := s.slaStore.BatchGetStates(ctx, tenantID, "problem", problemIDs)
	if err != nil {
		s.logger.Errorw("Failed to batch load SLA states for problems", "error", err)
		slaStateMap = map[int]*ent.SLAState{}
	}

	for _, pr := range problems {
		slState := slaStateMap[pr.ID]
		if slState == nil {
			continue
		}

		// 响应时间 SLA：首次响应未发生且已过响应截止
		if slState.FirstResponseAt.IsZero() && !slState.ResponseDeadline.IsZero() && now.After(slState.ResponseDeadline) {
			existingMap := existingViolationMap[pr.ID]
			if existingMap == nil || !existingMap["response_time"] {
				if created, cErr := s.createProblemViolation(ctx, pr, "response_time", slState.ResponseDeadline, slState.SLADefinitionID, slaDefMap); cErr != nil {
					s.logger.Errorw("Failed to create problem response violation", "problem_id", pr.ID, "error", cErr)
				} else if created {
					stats.NewViolations++
				} else {
					stats.ExistingViolations++
				}
			} else {
				stats.ExistingViolations++
			}
		}

		// 解决时间 SLA：已过解决截止（问题尚未 resolved——上面已过滤）
		if !slState.ResolutionDeadline.IsZero() && now.After(slState.ResolutionDeadline) {
			existingMap := existingViolationMap[pr.ID]
			if existingMap == nil || !existingMap["resolution_time"] {
				if created, cErr := s.createProblemViolation(ctx, pr, "resolution_time", slState.ResolutionDeadline, slState.SLADefinitionID, slaDefMap); cErr != nil {
					s.logger.Errorw("Failed to create problem resolution violation", "problem_id", pr.ID, "error", cErr)
				} else if created {
					stats.NewViolations++
				} else {
					stats.ExistingViolations++
				}
			} else {
				stats.ExistingViolations++
			}
		}
	}

	return stats
}

// createProblemViolation 为 Problem 创建 SLA 违规记录。
// 幂等与竞态口径同 createIncidentViolation：事务内再查一次 +
// 部分唯一索引 (tenant_id, ticket_type, ticket_id, violation_type) WHERE is_resolved = false。
func (s *SLAMonitorService) createProblemViolation(ctx context.Context, pr *ent.Problem, violationType string, deadline time.Time, slaDefinitionID int, slaDefMap map[int]string) (bool, error) {
	exceededMinutes := time.Since(deadline).Minutes()
	if exceededMinutes < 0 {
		exceededMinutes = 0
	}

	number := pr.ProblemNumber
	if number == "" {
		number = fmt.Sprintf("#%d", pr.ID)
	}
	description := fmt.Sprintf("问题 %s 违反SLA (%s): 超过截止时间 %.1f 分钟",
		number, violationType, exceededMinutes)

	severity := "low"
	if exceededMinutes > 60 {
		severity = "medium"
	}
	if exceededMinutes > 240 {
		severity = "high"
	}
	if exceededMinutes > 480 {
		severity = "critical"
	}

	now := time.Now()
	if slaDefinitionID == 0 {
		return false, nil
	}

	slaName := slaDefMap[slaDefinitionID]
	if slaName == "" {
		slaName = "Default SLA"
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return false, fmt.Errorf("begin problem SLA violation tx: %w", err)
	}

	// 幂等检查：同一问题同一类型未解决的违规只记一次
	exists, err := tx.SLAViolation.Query().
		Where(
			slaviolation.TicketIDEQ(pr.ID),
			slaviolation.TenantIDEQ(pr.TenantID),
			slaviolation.ViolationTypeEQ(violationType),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("problem"),
		).
		Exist(ctx)
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		return false, fmt.Errorf("check existing problem violation: %w", err)
	}
	if exists {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		return false, nil
	}

	_, err = tx.SLAViolation.Create().
		SetCreatedBy(0).
		SetTicketID(pr.ID).
		SetTicketType("problem").
		SetSLADefinitionID(slaDefinitionID).
		SetSLAName(slaName).
		SetViolationType(violationType).
		// 口径锚定 deadline（权威违约时刻），与工单/事件一致。
		SetViolationTime(deadline).
		SetViolationOccurredAt(deadline).
		SetDescription(description).
		SetSeverity(severity).
		SetIsResolved(false).
		SetTenantID(pr.TenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx)
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			s.logger.Errorw("failed to rollback tx", "error", rbErr)
		}
		// 同 createIncidentViolation：只把未解决唯一索引冲突当幂等跳过，
		// 其它约束错误必须显式返回，不得静默吞掉违约写入失败。
		if sqlgraph.IsUniqueConstraintError(err) {
			return false, nil
		}
		return false, fmt.Errorf("create problem SLA violation: %w", err)
	}

	// QA-0516：同 createIncidentViolation——违约落库与通知入箱同生同死（INV-02）。
	// 收件人按域内真实业务上下文解析（创建人 + 受理人），不硬编码（INV-05）。
	if s.notificationSvc != nil {
		if err := s.enqueueAggregateSLABreachNotifyTx(ctx, tx, "problem", pr.ID, pr.TenantID,
			uniquePositiveRecipients(pr.CreatedBy, pr.AssigneeID),
			fmt.Sprintf("【SLA违规】问题 #%s 的%s已违反SLA，超时 %.1f 分钟",
				pr.ProblemNumber, slaViolationTypeName(violationType), exceededMinutes),
			violationType); err != nil {
			if rbErr := tx.Rollback(); rbErr != nil {
				s.logger.Errorw("failed to rollback problem SLA violation tx after notify enqueue failure", "error", rbErr)
			}
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit problem SLA violation: %w", err)
	}

	s.logger.Infow("Problem SLA violation created", "problem_id", pr.ID,
		"violation_type", violationType, "exceeded_minutes", exceededMinutes)
	return true, nil
}

// slaViolationTypeName 违约类型的中文展示名（与工单域通知文案口径一致）。
func slaViolationTypeName(violationType string) string {
	switch violationType {
	case "response_time":
		return "响应时间"
	case "resolution_time":
		return "解决时间"
	}
	return violationType
}

// enqueueAggregateSLABreachNotifyTx 把 incident/problem 域的 SLA 违约通知按资源型
// 命令入箱（QA-0516）。复用既有 Transactional Outbox（enqueueResourceNotificationCommandTx，
// 与变更/服务请求同一条 operational_commands 通道），不新增消息设施。
//
// occurrenceKey 不含超时分钟数——分钟数随扫描时刻漂移（time.Since(deadline)），
// 进键会把同一次业务违约在重扫时变成新的通知任务（INV-03/INV-04）。通知只在
// 违约行「首次插入成功」的事务内产生：违约行由 (tenant_id, ticket_type, ticket_id,
// violation_type) WHERE is_resolved=false 的开放唯一行 1:1 标识一次业务违约事件，
// 因此逻辑通知任务天然唯一；重复路径（存在即跳过 / 唯一冲突幂等跳过）不会入箱。
// 收件人由调用方按域内真实业务上下文解析（INV-05），此处不做硬编码兜底；
// 无有效收件人时告警留痕（可诊断）但不入箱，与工单域 len==0 语义一致。
func (s *SLAMonitorService) enqueueAggregateSLABreachNotifyTx(ctx context.Context, tx *ent.Tx, resourceType string, resourceID, tenantID int, recipientIDs []int, content, violationType string) error {
	if len(recipientIDs) == 0 {
		s.logger.Warnw("SLA breach notification skipped: no valid recipients",
			"resource_type", resourceType, "resource_id", resourceID,
			"tenant_id", tenantID, "violation_type", violationType)
		return nil
	}
	occurrenceKey := fmt.Sprintf("sla_breached:%s:%d:%s", resourceType, resourceID, violationType)
	for _, recipientID := range recipientIDs {
		if err := enqueueResourceNotificationCommandTx(ctx, tx, tenantID, resourceType, resourceID, recipientID, "sla_breached", "in_app", content, occurrenceKey); err != nil {
			return fmt.Errorf("enqueue %s SLA breach notification: %w", resourceType, err)
		}
	}
	return nil
}

// createViolation 创建SLA违规记录
// 跨实例竞态保护（issue #85）：
// CheckSLAViolations 内部预加载 existingViolationMap 仅是"乐观检查"；真正
// 的互斥由以下两层保证：
//  1. 事务内"再查一次"，保证普通重试幂等
//  2. 数据库上的部分唯一索引
//     (tenant_id, ticket_type, ticket_id, violation_type) WHERE is_resolved = false，
//     收口跨实例竞态（必须按 ticket_type 区分：ticket/incident/problem 共用 ticket_id 列）
//
// 同时，本函数会明确区分「插入成功」与「重复跳过」两种结果，仅在插入成功时才
// 提交事务 + 发送通知，重复路径下会主动中止事务以避免重复入箱。
func (s *SLAMonitorService) createViolation(ctx context.Context, t *ent.Ticket, violationType string, deadline time.Time, slaDefinitionID int, slaDefMap map[int]string) (created bool, err error) {
	// 计算超时时间（分钟）：从 deadline 到当前时间的差值
	// response_time / resolution_time 的差异在于 deadline 语义不同，
	// 由调用方决定传入哪种 deadline；这里的超时时间计算逻辑一致。
	exceededMinutes := time.Since(deadline).Minutes()
	if exceededMinutes < 0 {
		exceededMinutes = 0
	}
	_ = violationType // 保留以便日志中区分

	// 描述信息
	description := fmt.Sprintf("工单 %s 违反SLA (%s): 超过截止时间 %.1f 分钟",
		t.TicketNumber, violationType, exceededMinutes)

	// 根据超时时间设置严重程度
	severity := "low"
	if exceededMinutes > 60 {
		severity = "medium"
	}
	if exceededMinutes > 240 {
		severity = "high"
	}
	if exceededMinutes > 480 {
		severity = "critical"
	}

	now := time.Now()
	if slaDefinitionID == 0 {
		return false, nil
	}

	slaName := slaDefMap[slaDefinitionID]
	if slaName == "" {
		slaName = "Default SLA"
	}

	// 在事务中创建违规与入箱通知，以保证同生同死。
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return false, fmt.Errorf("begin SLA violation transaction: %w", err)
	}
	commitAndNotify := func() (bool, error) {
		if s.notificationSvc != nil {
			if err := s.notificationSvc.NotifySLABreachedTx(ctx, tx, t.ID, violationType, exceededMinutes, t.TenantID); err != nil {
				if rollbackErr := tx.Rollback(); rollbackErr != nil {
					s.logger.Errorw("failed to rollback SLA violation transaction", "error", rollbackErr)
				}
				return false, fmt.Errorf("enqueue SLA breach notification: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				s.logger.Errorw("failed to rollback SLA violation transaction", "error", rollbackErr)
			}
			return false, fmt.Errorf("commit SLA violation notification transaction: %w", err)
		}
		return true, nil
	}

	// 违规记录和通知必须共用同一个 Ent 事务。不能借用全局 rawDB 插入，
	// 否则通知入箱失败时违规记录无法回滚，会破坏 outbox 的原子性。
	exists, err := tx.SLAViolation.Query().
		Where(
			slaviolation.TicketIDEQ(t.ID),
			slaviolation.TenantIDEQ(t.TenantID),
			slaviolation.ViolationTypeEQ(violationType),
			slaviolation.IsResolvedEQ(false),
			slaviolation.TicketTypeEQ("ticket"),
		).
		Exist(ctx)
	if err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			s.logger.Errorw("failed to rollback SLA violation transaction", "error", rollbackErr)
		}
		return false, fmt.Errorf("check existing SLA violation in tx: %w", err)
	}
	if exists {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			s.logger.Errorw("failed to rollback SLA violation transaction", "error", rollbackErr)
		}
		s.logger.Infow("SLA violation already exists, skipped duplicate insert (tx path)",
			"ticket_id", t.ID, "violation_type", violationType)
		return false, nil
	}

	if _, err := tx.SLAViolation.Create().
		SetCreatedBy(0).
		SetTicketID(t.ID).
		SetTicketType("ticket").
		SetSLADefinitionID(slaDefinitionID).
		SetSLAName(slaName).
		SetViolationType(violationType).
		// 违规口径锚定权威时间戳：真正违约发生在 deadline 被突破的瞬间，
		// 而不是后台扫描把违例发现的时刻（扫描周期波动会让口径漂移）。
		SetViolationTime(deadline).
		SetViolationOccurredAt(deadline).
		SetDescription(description).
		SetSeverity(severity).
		SetIsResolved(false).
		SetTenantID(t.TenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			s.logger.Errorw("failed to rollback SLA violation transaction", "error", rollbackErr)
		}
		// 同 createIncidentViolation：只把未解决唯一索引冲突当幂等跳过。
		if sqlgraph.IsUniqueConstraintError(err) {
			return false, nil
		}
		return false, fmt.Errorf("create SLA violation: %w", err)
	}

	if committed, cErr := commitAndNotify(); !committed {
		return false, cErr
	}

	s.logger.Infow("SLA violation created and notification enqueued", "ticket_id", t.ID,
		"violation_type", violationType, "exceeded_minutes", exceededMinutes)

	return true, nil
}

// checkAndTriggerWarning 检查是否需要发送SLA预警（在截止时间前触发）
// 返回是否发送了预警
func (s *SLAMonitorService) checkAndTriggerWarning(ctx context.Context, t *ent.Ticket, slState *ent.SLAState, now time.Time) bool {
	if slState == nil {
		return false
	}

	warningThreshold := 0.8
	sentWarning := false

	if slState.FirstResponseAt.IsZero() && !slState.ResponseDeadline.IsZero() {
		totalDuration := slState.ResponseDeadline.Sub(t.CreatedAt)
		elapsed := now.Sub(t.CreatedAt)
		progress := elapsed.Seconds() / totalDuration.Seconds()

		if progress >= warningThreshold && now.Before(slState.ResponseDeadline) {
			if s.alertService != nil {
				if warned, _ := s.alertService.TriggerSLAWarning(ctx, t.ID, "response_time", t.TenantID); warned {
					sentWarning = true
					s.logger.Infow("SLA response warning sent", "ticket_id", t.ID, "ticket_number", t.TicketNumber,
						"deadline", slState.ResponseDeadline)
				}
			}
		}
	}

	if !slState.ResolutionDeadline.IsZero() {
		totalDuration := slState.ResolutionDeadline.Sub(t.CreatedAt)
		elapsed := now.Sub(t.CreatedAt)
		progress := elapsed.Seconds() / totalDuration.Seconds()

		if progress >= warningThreshold && now.Before(slState.ResolutionDeadline) {
			if s.alertService != nil {
				if warned, _ := s.alertService.TriggerSLAWarning(ctx, t.ID, "resolution_time", t.TenantID); warned {
					sentWarning = true
					s.logger.Infow("SLA resolution warning sent", "ticket_id", t.ID, "ticket_number", t.TicketNumber,
						"deadline", slState.ResolutionDeadline)
				}
			}
		}
	}

	return sentWarning
}

// CalculateSLAMetrics 计算SLA指标
func (s *SLAMonitorService) CalculateSLAMetrics(ctx context.Context, tenantID int, startTime, endTime time.Time) (*SLAMetrics, error) {
	s.logger.Infow("Calculating SLA metrics", "tenant_id", tenantID, "start_time", startTime, "end_time", endTime)

	metrics := &SLAMetrics{}

	// 获取时间范围内的工单
	tickets, err := s.client.Ticket.Query().
		Where(
			ticket.TenantIDEQ(tenantID),
			ticket.CreatedAtGTE(startTime),
			ticket.CreatedAtLTE(endTime),
			ticket.DeletedAtIsNil(),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query tickets: %w", err)
	}

	metrics.TotalTickets = len(tickets)

	var totalResponseMinutes float64
	var totalResolutionHours float64
	responseCount := 0
	resolutionCount := 0
	violatedCount := 0

	for _, t := range tickets {
		// 计算首次响应时间
		if !t.FirstResponseAt.IsZero() {
			responseMinutes := t.FirstResponseAt.Sub(t.CreatedAt).Minutes()
			totalResponseMinutes += responseMinutes
			responseCount++
		}

		// 计算解决时间
		if !t.ResolvedAt.IsZero() {
			resolutionHours := t.ResolvedAt.Sub(t.CreatedAt).Hours()
			totalResolutionHours += resolutionHours
			resolutionCount++

			// 检查是否违反SLA（工单已解决，但只要有违规记录即算违规，不要求违规记录未解决）。
			// 资源身份必须由 (tenant_id, ticket_type, ticket_id) 三元组确定：
			// sla_violations 是多态表，缺 ticket_type 会把同 ID 的事件/问题违约
			// 串号到工单上（INV-01/INV-08）；查询错误必须上抛，不得静默按「无违约」
			// 计算，否则数据库故障会被读成 100% 达标（INV-05）。
			hasViolation, err := s.client.SLAViolation.Query().
				Where(
					slaviolation.TicketID(t.ID),
					slaviolation.TicketTypeEQ("ticket"),
					slaviolation.TenantIDEQ(tenantID),
				).
				Exist(ctx)
			if err != nil {
				return nil, fmt.Errorf("failed to query SLA violations for ticket %d: %w", t.ID, err)
			}
			if hasViolation {
				violatedCount++
			}
		}
	}

	// 计算平均值
	if responseCount > 0 {
		metrics.AvgResponseMinutes = totalResponseMinutes / float64(responseCount)
	}
	if resolutionCount > 0 {
		metrics.AvgResolutionHours = totalResolutionHours / float64(resolutionCount)
	}

	// 计算SLA达成率
	if metrics.TotalTickets > 0 {
		metrics.SLACompliance = float64(metrics.TotalTickets-violatedCount) / float64(metrics.TotalTickets) * 100
	}

	metrics.ViolatedTickets = violatedCount

	s.logger.Infow("SLA metrics calculated",
		"tenant_id", tenantID,
		"compliance", metrics.SLACompliance,
		"avg_response", metrics.AvgResponseMinutes,
		"avg_resolution", metrics.AvgResolutionHours)

	return metrics, nil
}

// GetSLAComplianceByDefinition 获取按SLA定义的合规率统计
func (s *SLAMonitorService) GetSLAComplianceByDefinition(ctx context.Context, tenantID int) ([]*SLAComplianceStat, error) {
	slas, err := s.client.SLADefinition.Query().
		Where(sladefinition.TenantIDEQ(tenantID)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	var stats []*SLAComplianceStat
	for _, sla := range slas {
		// 从 sla_states 查询绑定该 SLA 定义的聚合根
		boundStates, err := s.client.SLAState.Query().
			Where(
				slastate.TenantIDEQ(tenantID),
				slastate.AggregateTypeEQ("ticket"),
				slastate.SLADefinitionIDEQ(sla.ID),
			).
			All(ctx)
		if err != nil || len(boundStates) == 0 {
			continue
		}

		boundTicketIDs := make([]int, len(boundStates))
		for i, bs := range boundStates {
			boundTicketIDs[i] = bs.AggregateID
		}

		total, err := s.client.Ticket.Query().
			Where(
				ticket.TenantIDEQ(tenantID),
				ticket.IDIn(boundTicketIDs...),
				ticket.DeletedAtIsNil(),
			).
			Count(ctx)
		if err != nil || total == 0 {
			continue
		}

		violated, _ := s.client.SLAViolation.Query().
			Where(
				slaviolation.SLADefinitionID(sla.ID),
				slaviolation.TenantIDEQ(tenantID),
			).
			Select(slaviolation.FieldTicketID).
			Unique(true).
			Count(ctx)
		stats = append(stats, &SLAComplianceStat{
			SLADefinitionID:   sla.ID,
			SLADefinitionName: sla.Name,
			TotalTickets:      total,
			ViolatedTickets:   violated,
			ComplianceRate:    float64(total-violated) / float64(total) * 100,
		})
	}

	return stats, nil
}

type SLAComplianceStat struct {
	SLADefinitionID   int     `json:"slaDefinitionId"`
	SLADefinitionName string  `json:"slaDefinitionName"`
	TotalTickets      int     `json:"totalTickets"`
	ViolatedTickets   int     `json:"violatedTickets"`
	ComplianceRate    float64 `json:"complianceRate"`
}

// StartSLAWatcher 启动SLA定时检查任务
// interval: 检查间隔，默认5分钟
//
// RLS 说明：本 watcher 需扫描全租户 tenant 表并逐租户 CheckSLAViolations。
// 顶层 loop 用 SystemContext 豁免（枚举 tenant 是跨租户操作），
// 但每个租户的实际 SLA 检查会用 WithTenantID(ctx, tenant.ID) 收窄到该租户。
func (s *SLAMonitorService) StartSLAWatcher(ctx context.Context, interval time.Duration) {
	if interval == 0 {
		interval = 5 * time.Minute // 默认5分钟检查一次
	}

	s.logger.Infow("Starting SLA watcher", "interval", interval.String())

	// RLS：顶层 goroutine 明确标注为 system operation
	ctx = tenantctx.SystemContext(ctx, "sla_monitor:watch",
		"scan all tenants for SLA violations at tick interval")

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("SLA watcher stopped")
			return
		case <-ticker.C:
			// 获取所有租户并检查SLA（bypass 已生效，可跨租户查 tenants）
			tenants, err := s.client.Tenant.Query().All(ctx)
			if err != nil {
				s.logger.Errorw("Failed to query tenants", "error", err)
				continue
			}

			for _, tenant := range tenants {
				// RLS：切到具体租户上下文，走 policy 正常过滤
				tenantCtx := tenantctx.WithTenantID(ctx, tenant.ID)
				if _, err := s.CheckSLAViolations(tenantCtx, tenant.ID); err != nil {
					s.logger.Errorw("Failed to check SLA violations", "tenant_id", tenant.ID, "error", err)
				}
			}

			s.logger.Info("SLA watcher completed one round")
		}
	}
}

// slaLookupError 把暂停/恢复入口的实体查询错误收敛成哨兵语义：
// 不存在是业务拒绝（404），其余为内部错误交由 handler 兜底。
func slaLookupError(entity string, err error) error {
	if ent.IsNotFound(err) {
		return common.NewBusinessError(common.NotFoundCode, entity+"不存在", "")
	}
	return fmt.Errorf("查询%s失败: %w", entity, err)
}

// PauseSLA 暂停工单/事件的SLA计时。
// sla_states（权威）与领域实体内嵌字段在同一事务提交：此前先写实体再 warn-only
// 双写 store，store 失败会让实体显示 paused 而权威表仍 active，ResumeSLA 据权威表
// 判定「未暂停」永久 409，监控也继续按 active 判违规。
func (s *SLAMonitorService) PauseSLA(ctx context.Context, tenantID int, entityType string, entityID int, reason string) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	now := time.Now()

	switch entityType {
	case "ticket":
		_, err := s.client.Ticket.Query().
			Where(ticket.IDEQ(entityID), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			return slaLookupError("工单", err)
		}
		slState, err := s.client.SLAState.Query().
			Where(
				slastate.TenantIDEQ(tenantID),
				slastate.AggregateTypeEQ("ticket"),
				slastate.AggregateIDEQ(entityID),
			).
			Only(ctx)
		if err != nil || slState == nil {
			return common.NewBusinessError(common.ConflictCode, "工单SLA状态不存在", "")
		}
		if slState.Status == "paused" {
			return common.NewBusinessError(common.ConflictCode, "工单SLA已处于暂停状态", "")
		}
		tx, err := s.client.Tx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := s.slaStore.PauseInTx(ctx, tx, tenantID, entityType, entityID, reason, now); err != nil {
			return err
		}
		if err := tx.Ticket.UpdateOneID(entityID).
			SetSLAStatus("paused").
			SetSLAPausedAt(now).
			SetSLAPauseReason(reason).
			Exec(ctx); err != nil {
			return err
		}
		return tx.Commit()

	case "incident":
		_, err := s.client.Incident.Query().
			Where(incident.IDEQ(entityID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			return slaLookupError("事件", err)
		}
		slState, err := s.client.SLAState.Query().
			Where(
				slastate.TenantIDEQ(tenantID),
				slastate.AggregateTypeEQ("incident"),
				slastate.AggregateIDEQ(entityID),
			).
			Only(ctx)
		if err != nil || slState == nil {
			return common.NewBusinessError(common.ConflictCode, "事件SLA状态不存在", "")
		}
		if slState.Status == "paused" {
			return common.NewBusinessError(common.ConflictCode, "事件SLA已处于暂停状态", "")
		}
		tx, err := s.client.Tx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := s.slaStore.PauseInTx(ctx, tx, tenantID, entityType, entityID, reason, now); err != nil {
			return err
		}
		if err := tx.Incident.UpdateOneID(entityID).
			SetSLAStatus("paused").
			SetSLAPausedAt(now).
			SetSLAPauseReason(reason).
			Exec(ctx); err != nil {
			return err
		}
		return tx.Commit()

	default:
		return fmt.Errorf("不支持的实体类型: %s", entityType)
	}
}

// recycleResolvedViolations SLA 计时恢复后，对未 resolved 的违规按延长后的
// deadline 重新判定：deadline 不再被突破 → 标记 resolved（自动回收）。
// 不回收会让陈旧违规永久留存，误导 MTTR/超时统计与升级决策；口径锚定
// ResumeSLA 的 now（服务端权威时钟）与延长后的 deadline。
func (s *SLAMonitorService) recycleResolvedViolations(ctx context.Context, tenantID int, entityType string, entityID int, respDeadline, resDeadline time.Time) error {
	now := time.Now()
	type recycledViolation struct {
		violationType string
		deadline      time.Time
	}
	var candidates []recycledViolation
	if !respDeadline.IsZero() && !now.After(respDeadline) {
		candidates = append(candidates, recycledViolation{"response_time", respDeadline})
	}
	if !resDeadline.IsZero() && !now.After(resDeadline) {
		candidates = append(candidates, recycledViolation{"resolution_time", resDeadline})
	}
	for _, c := range candidates {
		affected, err := s.client.SLAViolation.Update().
			Where(
				slaviolation.TenantIDEQ(tenantID),
				slaviolation.TicketIDEQ(entityID),
				slaviolation.TicketTypeEQ(entityType),
				slaviolation.ViolationTypeEQ(c.violationType),
				slaviolation.IsResolvedEQ(false),
			).
			SetIsResolved(true).
			SetResolvedAt(now).
			SetResolutionNotes("SLA 自动回收：计时恢复后 deadline 已延长，原违规不再成立").
			Save(ctx)
		if err != nil {
			return err
		}
		if affected > 0 {
			s.logger.Infow("Recycled SLA violation after resume",
				"entity_type", entityType, "entity_id", entityID,
				"violation_type", c.violationType, "affected", affected, "tenant_id", tenantID)
		}
	}
	return nil
}

// ResumeSLA 恢复工单/事件的SLA计时，将暂停时长追加到deadline。
// 权威 deadline 的延长由 slaStore.ResumeInTx 单点计算并返回，领域实体用同一值双写，
// 二者同事务提交，杜绝 sla_states 与内嵌字段口径漂移导致的恢复后再违规循环。
func (s *SLAMonitorService) ResumeSLA(ctx context.Context, tenantID int, entityType string, entityID int) error {
	if err := s.requireSLAStore(); err != nil {
		return err
	}
	now := time.Now()

	switch entityType {
	case "ticket":
		tkt, err := s.client.Ticket.Query().
			Where(ticket.IDEQ(entityID), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			return slaLookupError("工单", err)
		}
		slState, err := s.client.SLAState.Query().
			Where(
				slastate.TenantIDEQ(tenantID),
				slastate.AggregateTypeEQ("ticket"),
				slastate.AggregateIDEQ(entityID),
			).
			Only(ctx)
		if err != nil || slState == nil {
			return common.NewBusinessError(common.ConflictCode, "工单SLA状态不存在", "")
		}
		if slState.Status != "paused" {
			return common.NewBusinessError(common.ConflictCode, "工单SLA未处于暂停状态", "")
		}
		if tkt.Status == common.TicketStatusClosed || tkt.Status == common.TicketStatusCancelled {
			return common.NewBusinessError(common.ConflictCode, "工单已处于终态，无法恢复SLA计时", "")
		}
		// QA-0461：只有工单当前确实处于 pending 等待态时才由状态机自动恢复；
		// 工单已离开等待态（如修复前升级遗留的孤立自动暂停）时允许人工恢复，
		// 不再用与工单状态相反的「工单处于等待态」文案拒绝。
		if slState.PauseReason == PendingAutoPauseReason && tkt.Status == common.TicketStatusPending {
			return common.NewBusinessError(common.ConflictCode, "工单处于等待态，SLA 由状态机自动恢复，无需手动恢复", "")
		}

		tx, err := s.client.Tx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		extendedResp, extendedRes, err := s.slaStore.ResumeInTx(ctx, tx, tenantID, entityType, entityID, now)
		if err != nil {
			return err
		}
		updater := tx.Ticket.UpdateOneID(entityID).
			SetSLAStatus("active").
			ClearSLAPausedAt().
			ClearSLAPauseReason()
		if !extendedResp.IsZero() {
			updater.SetSLAResponseDeadline(extendedResp)
		}
		if !extendedRes.IsZero() {
			updater.SetSLAResolutionDeadline(extendedRes)
		}
		if err := updater.Exec(ctx); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		// 回收：resume 已把暂停时长并入 deadline，原违例可能不再成立。
		if recycleErr := s.recycleResolvedViolations(ctx, tenantID, entityType, entityID, extendedResp, extendedRes); recycleErr != nil {
			s.logger.Warnw("Failed to recycle SLA violations after ticket resume", "ticket_id", entityID, "error", recycleErr)
		}
		return nil

	case "incident":
		_, err := s.client.Incident.Query().
			Where(incident.IDEQ(entityID), incident.TenantIDEQ(tenantID), incident.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			return slaLookupError("事件", err)
		}
		slState, err := s.client.SLAState.Query().
			Where(
				slastate.TenantIDEQ(tenantID),
				slastate.AggregateTypeEQ("incident"),
				slastate.AggregateIDEQ(entityID),
			).
			Only(ctx)
		if err != nil || slState == nil {
			return common.NewBusinessError(common.ConflictCode, "事件SLA状态不存在", "")
		}
		if slState.Status != "paused" {
			return common.NewBusinessError(common.ConflictCode, "事件SLA未处于暂停状态", "")
		}

		tx, err := s.client.Tx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		extendedResp, extendedRes, err := s.slaStore.ResumeInTx(ctx, tx, tenantID, entityType, entityID, now)
		if err != nil {
			return err
		}
		updater := tx.Incident.UpdateOneID(entityID).
			SetSLAStatus("active").
			ClearSLAPausedAt().
			ClearSLAPauseReason()
		if !extendedResp.IsZero() {
			updater.SetSLAResponseDeadline(extendedResp)
		}
		if !extendedRes.IsZero() {
			updater.SetSLAResolutionDeadline(extendedRes)
		}
		if err := updater.Exec(ctx); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		// 回收：resume 已把暂停时长并入 deadline，原违例可能不再成立。
		if recycleErr := s.recycleResolvedViolations(ctx, tenantID, entityType, entityID, extendedResp, extendedRes); recycleErr != nil {
			s.logger.Warnw("Failed to recycle SLA violations after incident resume", "incident_id", entityID, "error", recycleErr)
		}
		return nil

	default:
		return fmt.Errorf("不支持的实体类型: %s", entityType)
	}
}

// CheckAllTenantsSLA 检查所有租户的SLA（用于定时任务调用）
//
// RLS 说明：入口是跨租户操作，必须 system-bypass。逐租户执行时切回 tenant 上下文。
func (s *SLAMonitorService) CheckAllTenantsSLA(ctx context.Context) error {
	ctx = tenantctx.SystemContext(ctx, "sla_monitor:check_all",
		"one-shot SLA violation scan across all tenants")

	tenants, err := s.client.Tenant.Query().All(ctx)
	if err != nil {
		return fmt.Errorf("failed to query tenants: %w", err)
	}

	var errs []error
	for _, tenant := range tenants {
		tenantCtx := tenantctx.WithTenantID(ctx, tenant.ID)
		if _, err := s.CheckSLAViolations(tenantCtx, tenant.ID); err != nil {
			s.logger.Errorw("Failed to check SLA violations", "tenant_id", tenant.ID, "error", err)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// GetDashboardMetrics 获取SLA监控仪表板完整指标
func (s *SLAMonitorService) GetDashboardMetrics(ctx context.Context, tenantID int) (*dto.SLAMonitoringDashboard, error) {
	if err := s.requireSLAStore(); err != nil {
		return nil, err
	}

	s.logger.Infow("Getting SLA dashboard metrics", "tenant_id", tenantID)

	now := time.Now()
	dashboard := &dto.SLAMonitoringDashboard{
		UpcomingDeadlines: make([]dto.SLADeadline, 0),
		TopViolations:     make([]dto.SLAViolationItem, 0),
		SLAByPriority:     make(map[string]float64),
		TrendData:         make([]dto.SLATrendPoint, 0),
	}

	// 从 sla_states 获取绑定了 SLA 的 ticket ID
	slaBoundTicketIDs, err := s.slaStore.FindWithSLABound(ctx, tenantID, "ticket")
	if err != nil {
		return nil, fmt.Errorf("failed to query SLA-bound tickets: %w", err)
	}

	var tickets []*ent.Ticket
	if len(slaBoundTicketIDs) > 0 {
		tickets, err = s.client.Ticket.Query().
			Where(
				ticket.TenantIDEQ(tenantID),
				ticket.IDIn(slaBoundTicketIDs...),
				ticket.DeletedAtIsNil(),
			).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query tickets: %w", err)
		}
	}

	dashboard.TotalTickets = len(tickets)

	// 批量加载 SLA 状态
	ticketIDs := make([]int, len(tickets))
	for i, t := range tickets {
		ticketIDs[i] = t.ID
	}
	slaStateMap, err := s.slaStore.BatchGetStates(ctx, tenantID, "ticket", ticketIDs)
	if err != nil {
		s.logger.Errorw("Failed to batch load SLA states for dashboard", "error", err)
		slaStateMap = map[int]*ent.SLAState{}
	}

	// 获取未解决的违规
	violations, err := s.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.ResolvedAtIsNil(),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query violations: %w", err)
	}

	violationMap := make(map[int][]*ent.SLAViolation)
	for _, v := range violations {
		violationMap[v.TicketID] = append(violationMap[v.TicketID], v)
	}

	// 遍历工单进行分类统计
	atRiskCount := 0
	breachedCount := 0
	priorityMap := make(map[string]int)
	priorityViolationMap := make(map[string]int)

	for _, t := range tickets {
		ticketViolations := violationMap[t.ID]
		hasViolation := len(ticketViolations) > 0
		slState := slaStateMap[t.ID]

		// 按优先级统计
		priority := t.Priority
		if priority == "" {
			priority = "unknown"
		}
		priorityMap[priority]++

		if hasViolation {
			breachedCount++
			priorityViolationMap[priority]++
		} else if slState != nil {
			// 检查是否处于风险中（接近SLA截止时间）
			if slState.FirstResponseAt.IsZero() && !slState.ResponseDeadline.IsZero() && now.Before(slState.ResponseDeadline) {
				timeLeft := slState.ResponseDeadline.Sub(now)
				if timeLeft <= 30*time.Minute {
					atRiskCount++
				}
			}
			if !slState.ResolutionDeadline.IsZero() && now.Before(slState.ResolutionDeadline) {
				timeLeft := slState.ResolutionDeadline.Sub(now)
				if timeLeft <= 30*time.Minute {
					atRiskCount++
				}
			}
		}
	}

	dashboard.AtRiskTickets = atRiskCount
	dashboard.BreachedTickets = breachedCount

	// 计算合规率和违规率
	if dashboard.TotalTickets > 0 {
		compliantCount := dashboard.TotalTickets - breachedCount
		dashboard.ComplianceRate = float64(compliantCount) / float64(dashboard.TotalTickets) * 100
		dashboard.ViolationRate = float64(breachedCount) / float64(dashboard.TotalTickets) * 100
	}

	// 按优先级计算SLA达成率
	for priority, total := range priorityMap {
		violated := priorityViolationMap[priority]
		if total > 0 {
			dashboard.SLAByPriority[priority] = float64(total-violated) / float64(total) * 100
		}
	}

	// 未来 24 小时内到期的工单，截止时间以 sla_states 为权威来源
	upcomingDeadline := now.Add(24 * time.Hour)
	upcomingSLAStates, err := s.client.SLAState.Query().
		Where(
			slastate.TenantIDEQ(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.ResolutionDeadlineGT(now),
			slastate.ResolutionDeadlineLT(upcomingDeadline),
		).
		All(ctx)
	if err == nil {
		for _, slState := range upcomingSLAStates {
			t, err := s.client.Ticket.Get(ctx, slState.AggregateID)
			if err != nil || t == nil {
				continue
			}

			timeLeft := time.Until(slState.ResolutionDeadline)
			timeLeftStr := formatDuration(timeLeft)

			slaName := "Default SLA"
			if slState.SLADefinitionID != 0 {
				slaDef, err := s.client.SLADefinition.Get(ctx, slState.SLADefinitionID)
				if err == nil && slaDef != nil {
					slaName = slaDef.Name
				}
			}

			dashboard.UpcomingDeadlines = append(dashboard.UpcomingDeadlines, dto.SLADeadline{
				TicketID:    t.ID,
				TicketTitle: t.Title,
				Deadline:    slState.ResolutionDeadline,
				SLAPolicy:   slaName,
				TimeLeft:    timeLeftStr,
			})
		}
	}

	// 获取最新的违规记录作为Top Violations
	recentViolations, err := s.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.ResolvedAtIsNil(),
		).
		Order(ent.Desc(slaviolation.FieldViolationTime)).
		Limit(10).
		All(ctx)
	if err == nil {
		for _, v := range recentViolations {
			ticket, err := s.client.Ticket.Get(ctx, v.TicketID)
			ticketTitle := fmt.Sprintf("Ticket #%d", v.TicketID)
			if err == nil && ticket != nil {
				ticketTitle = ticket.Title
			}

			// 计算延迟分钟数
			delayMinutes := 0
			if !v.ViolationTime.IsZero() {
				delayMinutes = int(time.Since(v.ViolationTime).Minutes())
			}

			dashboard.TopViolations = append(dashboard.TopViolations, dto.SLAViolationItem{
				TicketID:    v.TicketID,
				TicketTitle: ticketTitle,
				SLAPolicy:   v.SLAName,
				ViolatedAt:  v.ViolationTime.Format(time.RFC3339),
				Delay:       delayMinutes,
			})
		}
	}

	// 生成趋势数据（最近7天）
	for i := 6; i >= 0; i-- {
		day := now.AddDate(0, 0, -i)
		startOfDay := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
		endOfDay := startOfDay.Add(24 * time.Hour)

		dayTickets, err := s.client.Ticket.Query().
			Where(
				ticket.TenantIDEQ(tenantID),
				ticket.CreatedAtGTE(startOfDay),
				ticket.CreatedAtLT(endOfDay),
			).
			All(ctx)
		if err != nil {
			continue
		}

		dayViolations, _ := s.client.SLAViolation.Query().
			Where(
				slaviolation.TenantIDEQ(tenantID),
				slaviolation.ViolationTimeGTE(startOfDay),
				slaviolation.ViolationTimeLT(endOfDay),
			).
			Count(ctx)

		ticketCount := len(dayTickets)
		complianceRate := 100.0
		if ticketCount > 0 {
			compliant := ticketCount - dayViolations
			complianceRate = float64(compliant) / float64(ticketCount) * 100
		}

		dashboard.TrendData = append(dashboard.TrendData, dto.SLATrendPoint{
			Date:           startOfDay.Format("2006-01-02"),
			ComplianceRate: complianceRate,
			TicketCount:    ticketCount,
		})
	}

	s.logger.Infow("SLA dashboard metrics generated",
		"tenant_id", tenantID,
		"total_tickets", dashboard.TotalTickets,
		"compliance_rate", dashboard.ComplianceRate,
		"breached_tickets", dashboard.BreachedTickets)

	return dashboard, nil
}

// formatDuration 格式化时间间隔为可读字符串
func formatDuration(d time.Duration) string {
	if d < 0 {
		return "overdue"
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}
