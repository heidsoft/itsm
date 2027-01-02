package incident

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/datascope"
	"itsm-backend/service/sla"

	"go.uber.org/zap"
)

// ProcessTriggerServiceInterface 流程触发服务接口
type ProcessTriggerServiceInterface interface {
	TriggerProcess(ctx context.Context, req interface{}) (interface{}, error)
}

type Service struct {
	repo                  Repository
	client                *ent.Client
	productionService     IncidentProductionService
	monitoringService     IncidentMonitoringProvider
	alertingSvc           IncidentAlertingProvider
	rootCauseSvc          IncidentRootCauseService
	slaMonitor            IncidentSLAMonitor
	logger                *zap.SugaredLogger
	processTriggerService ProcessTriggerServiceInterface
}

// IncidentEventReadModel is the handler-facing projection for an incident event.
// Keeping this projection in the service prevents HTTP handlers from traversing
// Ent edges and accidentally depending on persistence implementation details.
type IncidentEventReadModel struct {
	ID          int
	IncidentID  int
	EventType   string
	EventName   string
	Description string
	OccurredAt  time.Time
	CreatedAt   time.Time
}

type IncidentAlertReadModel struct {
	ID          int
	IncidentID  int
	AlertName   string
	AlertType   string
	Severity    string
	Status      string
	TriggeredAt time.Time
}

type IncidentMetricsReadModel struct {
	ID           int
	CreatedAt    time.Time
	ResolvedAt   time.Time
	MetricsCount int
}

func NewService(repo Repository, client *ent.Client, productionSvc IncidentProductionService, monitoringSvc IncidentMonitoringProvider, alertingSvc IncidentAlertingProvider, rootCauseSvc IncidentRootCauseService, slaMonitor IncidentSLAMonitor, logger *zap.SugaredLogger) *Service {
	if logger == nil {
		// 兜底：审计事件写失败时要用 logger 报错，nil logger 会在错误路径上
		// 二次 panic，把「记录失败」变成「服务崩溃」。
		logger = zap.NewNop().Sugar()
	}
	return &Service{
		repo:              repo,
		client:            client,
		productionService: productionSvc,
		monitoringService: monitoringSvc,
		alertingSvc:       alertingSvc,
		rootCauseSvc:      rootCauseSvc,
		slaMonitor:        slaMonitor,
		logger:            logger,
	}
}

// acknowledgeGuard 是 ack/resolve/close/reopen 共用的行级守卫。
// 生命周期写操作与 Update/Delete 同属"操作他人单据"风险面，
// 写权限 ⊆ 读权限——普通角色仅可操作本人报告或受理的事件单。
func (s *Service) acknowledgeGuard(ctx context.Context, id, actorID int, actorRole string, tenantID int) error {
	current, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.ReporterID, current.AssigneeID) {
		return common.NewForbiddenError("无权限操作该事件单：仅报告人、受理人或管理员可执行生命周期操作")
	}
	return nil
}

func (s *Service) Acknowledge(ctx context.Context, id, userID, tenantID int, actorRole string) error {
	if err := s.acknowledgeGuard(ctx, id, userID, actorRole, tenantID); err != nil {
		return err
	}
	return lifecycleError(s.productionService.AcknowledgeIncident(ctx, id, userID, tenantID))
}

func (s *Service) Resolve(ctx context.Context, id, userID, tenantID int, resolution, rootCause, actorRole string) error {
	if err := s.acknowledgeGuard(ctx, id, userID, actorRole, tenantID); err != nil {
		return err
	}
	return lifecycleError(s.productionService.ResolveIncident(ctx, id, userID, tenantID, resolution, rootCause))
}

func (s *Service) Close(ctx context.Context, id, userID, tenantID int, closeNotes, actorRole string) error {
	if err := s.acknowledgeGuard(ctx, id, userID, actorRole, tenantID); err != nil {
		return err
	}
	return lifecycleError(s.productionService.CloseIncident(ctx, id, userID, tenantID, closeNotes))
}

func (s *Service) Reopen(ctx context.Context, id, userID, tenantID int, actorRole string) error {
	if err := s.acknowledgeGuard(ctx, id, userID, actorRole, tenantID); err != nil {
		return err
	}
	return lifecycleError(s.productionService.ReopenIncident(ctx, id, userID, tenantID))
}

// ConfirmRecovery 记录业务侧恢复确认，并通过权威生命周期解决+关闭事件。
//
// 这是物流故障协同的最后一环：告警已转成事件与跟进工单，工程师处置完成后，
// 业务人员确认「出库已恢复」再关闭事件。确认事实写进事件 metadata
// （确认人、时间、说明），不新增实体；关闭仍走 ResolveIncident/CloseIncident，
// 保留 SLA 计时收口、状态机校验与事件审计，不允许裸写终态。
//
// 行级权限沿用 acknowledgeGuard：管理角色或事件报告人/受理人可确认；
// 普通业务角色需要由租户管理员授予相应角色，不引入新的权限码与生成物。
func (s *Service) ConfirmRecovery(ctx context.Context, id, actorID, tenantID int, note, actorRole string) (*Incident, error) {
	if err := s.acknowledgeGuard(ctx, id, actorID, actorRole, tenantID); err != nil {
		return nil, err
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return nil, common.NewBusinessError(common.ParamErrorCode, "请填写业务恢复说明", "")
	}
	current, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, lifecycleError(err)
	}
	// 白名单从事件状态机单一事实源推导：只有能合法进入 resolved 的状态（如
	// in_progress）或已 resolved（IsValidIncidentStatusTransition 同态自反，
	// 用于重放补写确认事实）才允许确认。禁止手写状态字面量——曾因手写白名单
	// 误纳入 assigned（状态机不允许 assigned→resolved），导致先落 pending 意图
	// 再被权威生命周期拒绝，既残留意图又返回不一致的拒绝文案。
	switch {
	case current.Status == common.IncidentStatusClosed:
		// 只有「已登记确认意图、生命周期尚未收口」的关闭态才允许重放，补写确认事实；
		// 普通手工关闭事件不得被事后追认为业务恢复确认。
		if _, _, pending := recoveryPendingFrom(current.Metadata); !pending {
			return nil, common.NewBusinessError(common.ConflictCode, "当前事件状态不允许业务恢复确认", "")
		}
	case !common.IsValidIncidentStatusTransition(current.Status, common.IncidentStatusResolved):
		return nil, common.NewBusinessError(common.ConflictCode, "当前事件状态不允许业务恢复确认", "")
	}
	if confirmed, _ := current.Metadata["recoveryConfirmed"].(bool); confirmed {
		return nil, common.NewBusinessError(common.ConflictCode, "该事件已完成业务恢复确认", "")
	}
	if linkedTicketID(current.Metadata) <= 0 {
		return nil, common.NewBusinessError(common.UnprocessableEntityCode, "该事件未关联跟进工单，无法执行业务恢复确认", "")
	}

	// 两阶段确认：先落「待确认」意图（不置 recoveryConfirmed），再走权威生命周期。
	// 任一步失败后重放都可继续推进；只有全部成功才落正式确认事实。
	pendingBy, pendingNote, pending := recoveryPendingFrom(current.Metadata)
	if !pending {
		metadata := cloneMetadata(current.Metadata)
		metadata[recoveryPendingByKey] = actorID
		metadata[recoveryPendingAtKey] = time.Now().UTC().Format(time.RFC3339)
		metadata[recoveryPendingNoteKey] = note
		updated := *current
		updated.Metadata = metadata
		if _, err := s.repo.Update(ctx, &updated); err != nil {
			return nil, lifecycleError(err)
		}
		current, err = s.repo.Get(ctx, id, tenantID) // 取回 CAS 新版本，避免陈旧版本覆盖生命周期写入
		if err != nil {
			return nil, lifecycleError(err)
		}
		pendingBy, pendingNote = actorID, note
	}
	if pendingNote == "" {
		pendingNote = note
	}

	if current.Status != common.IncidentStatusResolved && current.Status != common.IncidentStatusClosed {
		if err := s.productionService.ResolveIncident(ctx, id, pendingBy, tenantID, "业务确认恢复："+pendingNote, "业务侧确认业务已恢复"); err != nil {
			return nil, lifecycleError(err)
		}
	}
	if current.Status != common.IncidentStatusClosed {
		if err := s.productionService.CloseIncident(ctx, id, pendingBy, tenantID, "业务确认恢复后关闭："+pendingNote); err != nil {
			return nil, lifecycleError(err)
		}
	}

	final, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, lifecycleError(err)
	}
	confirmedMetadata := cloneMetadata(final.Metadata)
	confirmedMetadata["recoveryConfirmed"] = true
	confirmedMetadata["recoveryConfirmedBy"] = pendingBy
	confirmedMetadata["recoveryConfirmedAt"] = time.Now().UTC().Format(time.RFC3339)
	confirmedMetadata["recoveryNote"] = pendingNote
	delete(confirmedMetadata, recoveryPendingByKey)
	delete(confirmedMetadata, recoveryPendingAtKey)
	delete(confirmedMetadata, recoveryPendingNoteKey)
	final.Metadata = confirmedMetadata
	if _, err := s.repo.Update(ctx, final); err != nil {
		return nil, lifecycleError(err)
	}
	return final, nil
}

const (
	recoveryPendingByKey   = "recoveryPendingBy"
	recoveryPendingAtKey   = "recoveryPendingAt"
	recoveryPendingNoteKey = "recoveryPendingNote"
)

func cloneMetadata(metadata map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(metadata)+4)
	for key, value := range metadata {
		cloned[key] = value
	}
	return cloned
}

// recoveryPendingFrom 兼容 Ent JSON 回读的 float64 与内存态的 int/int64。
func recoveryPendingFrom(metadata map[string]interface{}) (int, string, bool) {
	raw, ok := metadata[recoveryPendingByKey]
	if !ok {
		return 0, "", false
	}
	var actorID int
	switch value := raw.(type) {
	case int:
		actorID = value
	case int64:
		actorID = int(value)
	case float64:
		actorID = int(value)
	default:
		return 0, "", false
	}
	note, _ := metadata[recoveryPendingNoteKey].(string)
	return actorID, note, true
}

// linkedTicketID 读取告警提升时写入的 ticketId。Ent JSON 回读为 float64，
// 内存态可能是 int/int64，统一收口避免类型断言散落。
func linkedTicketID(metadata map[string]interface{}) int {
	switch value := metadata["ticketId"].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

// Assign 不纳入行级守卫：指派是"产生受理关系"的授权动作（受理人正是通过
// assign 产生，对其做 owner/assignee 校验会循环依赖），路由层已有专用
// incident:assign RBAC 门禁（见 router/incident_routes.go）。
func (s *Service) Assign(ctx context.Context, id, assigneeID, tenantID int) error {
	_, err := s.productionService.AssignIncident(ctx, id, assigneeID, tenantID)
	return err
}

func (s *Service) Delete(ctx context.Context, id, tenantID int, actorID int, actorRole string) error {
	// 删除前行级校验——写权限 ⊆ 读权限，普通角色仅可删除
	// 本人报告或受理的事件单。
	current, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.ReporterID, current.AssigneeID) {
		return common.NewForbiddenError("无权限删除该事件单：仅报告人、受理人或管理员可操作")
	}
	return lifecycleError(s.productionService.DeleteIncident(ctx, id, tenantID))
}

func (s *Service) PauseSLA(ctx context.Context, id, tenantID int) error {
	if s.slaMonitor == nil {
		return common.NewBusinessError(common.ServiceUnavailableCode, "SLA 计时服务未接入", "")
	}
	return s.slaMonitor.PauseSLA(ctx, tenantID, "incident", id, "事件SLA人工暂停")
}

func (s *Service) ResumeSLA(ctx context.Context, id, tenantID int) error {
	if s.slaMonitor == nil {
		return common.NewBusinessError(common.ServiceUnavailableCode, "SLA 计时服务未接入", "")
	}
	return s.slaMonitor.ResumeSLA(ctx, tenantID, "incident", id)
}

// GetIncidentSLA 返回事件的 SLA 读面（GET /api/v1/incidents/:id/sla，2026-12-08）。
//
// 事件域此前只有 pause/resume 写端点：值班人在事件详情里看不到剩余响应/解决
// 时间，只能靠「有没有被催」推断是否接近违约。工单与问题域都有读端点，
// 事件缺一条，能力在同一套 SLA 引擎上断掉。
//
// 口径与问题域严格一致：
//   - 事件不存在或跨租户 → 404（不暴露 ID 可枚举信号）；
//   - 无 sla_states 行 → bound=false + status=unbound（「没配 SLA」的如实回答，
//     绝不伪造成 active/ok，否则「能力没接」会被读成「服务达标」）；
//   - 有行 → 以 sla_states 为唯一事实源，实时状态只做 breached/warning 的收紧
//     （暂停中与已解决不做推导，直接信任存储态，与问题域同一实现）。
func (s *Service) GetIncidentSLA(ctx context.Context, id, tenantID int) (*dto.IncidentSLAResponse, error) {
	inc, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	resp := &dto.IncidentSLAResponse{
		IncidentID:     inc.ID,
		IncidentNumber: inc.IncidentNumber,
		Priority:       inc.Priority,
		Bound:          false,
		Status:         "unbound",
	}
	if s.slaMonitor == nil {
		// 未接入 SLA 计时服务：同样按「未绑定」如实回答，不编造 deadline。
		return resp, nil
	}

	state, stateErr := s.slaMonitor.GetSLAState(ctx, tenantID, "incident", id)
	if stateErr != nil || state == nil {
		// 无 sla_state 行 = 未绑定（租户没配 incident 定义，或优先级无匹配）。
		// 查询报错同样保守按未绑定处理：这里读不到 deadline 就不知道该催谁，
		// 编一个「active」比说实话风险大得多。
		return resp, nil
	}

	resp.Bound = true
	resp.SLADefinitionID = state.SLADefinitionID
	resp.Status = state.Status
	resp.PausedDurationSec = state.PausedDurationSeconds
	if !state.ResponseDeadline.IsZero() {
		t := state.ResponseDeadline
		resp.ResponseDeadline = &t
	}
	if !state.ResolutionDeadline.IsZero() {
		t := state.ResolutionDeadline
		resp.ResolutionDeadline = &t
	}
	if !state.FirstResponseAt.IsZero() {
		t := state.FirstResponseAt
		resp.FirstResponseAt = &t
	}
	if !state.ResolvedAt.IsZero() {
		t := state.ResolvedAt
		resp.ResolvedAt = &t
	}
	if !state.PausedAt.IsZero() {
		t := state.PausedAt
		resp.PausedAt = &t
	}
	resp.PauseReason = state.PauseReason

	// 剩余分钟与违约标记：按截止时间与当前时刻计算（暂停中按暂停时刻冻结）。
	now := time.Now()
	if state.Status == "paused" && !state.PausedAt.IsZero() {
		now = state.PausedAt
	}
	computeSLAWindow(resp, now, state.FirstResponseAt, state.ResolvedAt)

	// 实时状态收紧：暂停中与已解决都信任存储态，不重新推导。
	if state.Status != "paused" && state.ResolvedAt.IsZero() {
		derived := sla.SLAStatus(now,
			resp.ResponseDeadline, resp.ResolutionDeadline,
			state.FirstResponseAt, state.ResolvedAt)
		switch derived {
		case "breached":
			resp.Status = "breached"
		case "warning":
			if state.Status == "active" {
				resp.Status = "warning"
			}
		}
	}
	return resp, nil
}

// computeSLAWindow 按参考时刻填充剩余分钟数与违约标记。
//
// 与工单 TicketSLAInfo 的字段语义一致（前端可复用同一套展示组件）：
// 剩余分钟可为负（已超期），违约标记独立于剩余值（响应已超期但解决可能未超期）。
func computeSLAWindow(resp *dto.IncidentSLAResponse, now time.Time, firstResponseAt, resolvedAt time.Time) {
	if resp.ResponseDeadline != nil {
		resp.ResponseTimeLeft = minutesUntil(*resp.ResponseDeadline, now)
		// 响应违约：已超截止时间 + 尚未首次响应；或首次响应本身就晚于截止时间。
		switch {
		case firstResponseAt.IsZero() && now.After(*resp.ResponseDeadline):
			resp.IsResponseBreached = true
		case !firstResponseAt.IsZero() && firstResponseAt.After(*resp.ResponseDeadline):
			resp.IsResponseBreached = true
		}
	}
	if resp.ResolutionDeadline != nil {
		resp.ResolutionTimeLeft = minutesUntil(*resp.ResolutionDeadline, now)
		// 解决违约：已超截止时间 + 尚未解决；或解决本身晚于截止时间。
		switch {
		case resolvedAt.IsZero() && now.After(*resp.ResolutionDeadline):
			resp.IsResolutionBreached = true
		case !resolvedAt.IsZero() && resolvedAt.After(*resp.ResolutionDeadline):
			resp.IsResolutionBreached = true
		}
	}
}

// minutesUntil 返回 deadline - now 的分钟数（负数表示已超期）。
func minutesUntil(deadline, now time.Time) int {
	return int(deadline.Sub(now).Minutes())
}

func (s *Service) CreateIncidentEvent(ctx context.Context, req *dto.CreateIncidentEventRequest, tenantID int) (*dto.IncidentEventResponse, error) {
	return s.productionService.CreateIncidentEvent(ctx, req, tenantID)
}

// SetProcessTriggerService 设置流程触发服务
func (s *Service) SetProcessTriggerService(triggerService ProcessTriggerServiceInterface) {
	s.processTriggerService = triggerService
}

func (s *Service) Create(ctx context.Context, tenantID int, i *Incident) (*Incident, error) {
	s.logger.Infow("Creating incident", "title", i.Title, "tenant_id", tenantID)

	// 受指人来自客户端请求体，可指向任意租户的用户。Update 路径已有同租户校验
	// （见下方 Update），Create 此前完全没有——创建事件单时能把单据指派给别家
	// 租户的员工，形成跨租户信息暴露面。这里复用同一实现。
	//
	// 校验刻意排在编号生成之前：请求最终会被拒时不应消耗一个序列号，
	// 也不应在开了事务之后再回滚。
	//
	// s.productionService 为 nil 时跳过（与 Update 一致的约定）：生产装配阶段
	// 该依赖恒由 internal/bootstrap/app.go 注入，nil 只出现在单测里。
	if i.AssigneeID != nil && *i.AssigneeID > 0 && s.productionService != nil {
		if err := s.productionService.ValidateAssignee(ctx, *i.AssigneeID, tenantID); err != nil {
			return nil, fmt.Errorf("处理人不存在或不可用: %w", err)
		}
	}

	// Generate number
	year, month, _ := time.Now().Date()
	number, err := s.repo.GenerateIncidentNumber(ctx, tenantID, year, int(month))
	if err != nil {
		return nil, fmt.Errorf("failed to generate incident number: %w", err)
	}
	i.IncidentNumber = number
	i.TenantID = tenantID
	i.Status = "new" // default
	if strings.TrimSpace(i.Priority) == "" {
		i.Priority = inferIncidentPriority(i.Title, i.Description)
	}
	if i.DetectedAt.IsZero() {
		i.DetectedAt = time.Now()
	}

	// 使用事务保证工单创建与 command outbox 的原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}
	rollback := func(err error) (*Incident, error) {
		if rbErr := tx.Rollback(); rbErr != nil {
			return nil, fmt.Errorf("%v; rollback failed: %v", err, rbErr)
		}
		return nil, err
	}

	// 在事务内创建工单。
	//
	// 本路径为把事件创建与 command outbox 放进同一事务而复刻了一份建库语句，
	// 没有走 repository.Create。复刻的代价是字段会漂移：handler.Create 已把
	// metadata / source / subcategory / impact_analysis / is_automated 透传进
	// 领域对象，但这份语句长期漏掉它们，接口返回 200、库里却是 NULL/默认值。
	// metadata 是告警来源、CI 关联、跟进工单等执行证据的载体（r48 恢复确认
	// 就依赖其中的 ticketId/alertId），创建时丢失等于证据链从源头断裂。
	// 补齐时保留字段语义：source 空串交给 schema 的 manual 默认，metadata 与
	// impact_analysis 为 nil 时不写（Optional），避免臆造空对象。
	create := tx.Incident.Create().
		SetTenantID(i.TenantID).
		SetIncidentNumber(i.IncidentNumber).
		SetTitle(i.Title).
		SetDescription(i.Description).
		SetStatus(i.Status).
		SetPriority(i.Priority).
		SetSeverity(normalizeImpactField(i.Severity)).
		SetImpact(normalizeImpactField(i.Impact)).
		SetUrgency(normalizeImpactField(i.Urgency)).
		SetReporterID(i.ReporterID).
		SetNillableAssigneeID(i.AssigneeID).
		SetCategory(i.Category).
		SetSubcategory(i.Subcategory).
		SetIsAutomated(i.IsAutomated).
		SetDetectedAt(i.DetectedAt).
		SetNillableResolvedAt(i.ResolvedAt)
	if i.Source != "" {
		create.SetSource(i.Source)
	}
	if i.ImpactAnalysis != nil {
		create.SetImpactAnalysis(i.ImpactAnalysis)
	}
	if i.Metadata != nil {
		create.SetMetadata(i.Metadata)
	}
	createdEnt, err := create.Save(ctx)
	if err != nil {
		return rollback(fmt.Errorf("failed to create incident: %w", err))
	}

	// 转换为领域对象
	created := &Incident{
		ID:             createdEnt.ID,
		TenantID:       createdEnt.TenantID,
		IncidentNumber: createdEnt.IncidentNumber,
		Title:          createdEnt.Title,
		Description:    createdEnt.Description,
		Status:         createdEnt.Status,
		Priority:       createdEnt.Priority,
		Severity:       createdEnt.Severity,
		Impact:         createdEnt.Impact,
		Urgency:        createdEnt.Urgency,
		ReporterID:     createdEnt.ReporterID,
		AssigneeID:     i.AssigneeID,
		Category:       createdEnt.Category,
		Subcategory:    createdEnt.Subcategory,
		ImpactAnalysis: createdEnt.ImpactAnalysis,
		Source:         createdEnt.Source,
		Metadata:       createdEnt.Metadata,
		IsAutomated:    createdEnt.IsAutomated,
		DetectedAt:     createdEnt.DetectedAt,
		ResolvedAt:     i.ResolvedAt,
		CreatedAt:      createdEnt.CreatedAt,
		UpdatedAt:      createdEnt.UpdatedAt,
	}

	// Audit Log
	_, err = tx.IncidentEvent.Create().
		SetIncidentID(created.ID).
		SetEventType("creation").
		SetEventName("事件创建").
		SetDescription(fmt.Sprintf("事件 %s 已创建", number)).
		SetStatus("active").
		SetSeverity("info").
		SetSource("system").
		SetUserID(i.ReporterID).
		SetOccurredAt(time.Now()).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		return rollback(fmt.Errorf("failed to create audit event: %w", err))
	}

	// 在事务内 enqueue 规则执行命令，保证原子性
	_, err = commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
		TenantID:       tenantID,
		CommandType:    commandbus.CommandExecuteIncidentRules,
		AggregateType:  "incident",
		AggregateID:    created.ID,
		IdempotencyKey: fmt.Sprintf("incident:%d:rules:create", created.ID),
		Payload:        map[string]interface{}{"event": "created"},
	})
	if err != nil {
		return rollback(fmt.Errorf("failed to enqueue incident rules command: %w", err))
	}

	if err := tx.Commit(); err != nil {
		return rollback(fmt.Errorf("failed to commit transaction: %w", err))
	}

	return created, nil
}

// normalizeImpactField 归一 severity / impact / urgency 三个 ITIL 影响度字段。
//
// 为什么需要它（2026-10-24 本地生产栈实测）：Create 的 ent 建库语句此前完全没写
// 这三个字段，调用方传 high 也会被数据库默认值覆盖成 medium，而创建响应又回显
// 空串——「影响度矩阵」在创建这一刻就是错的，且没有任何报错。现在显式落库：
// 空值沿用 schema 的 medium 默认（写进实体，让响应与库一致，而不是靠 DB 默认
// 兜住一个领域对象里没有的值）；非空值只做大小写/空白归一，非法值仍交给 ent
// schema 的校验器报错，不做静默降级。
func normalizeImpactField(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return "medium"
	}
	return normalized
}

// inferIncidentPriority provides a deterministic fallback when an operator or
// integration does not specify priority. Explicit priorities are never
// overwritten; automation rules can still refine the result after creation.
func inferIncidentPriority(title, description string) string {
	content := strings.ToLower(title + " " + description)
	for _, keyword := range []string{"down", "outage", "critical", "production"} {
		if strings.Contains(content, keyword) {
			return "urgent"
		}
	}
	for _, keyword := range []string{"slow", "error", "issue"} {
		if strings.Contains(content, keyword) {
			return "medium"
		}
	}
	return "low"
}

func (s *Service) Get(ctx context.Context, id int, tenantID int) (*Incident, error) {
	return s.repo.Get(ctx, id, tenantID)
}

// GetSLAState 从 sla_states 表查询事件单的 SLA 状态。
func (s *Service) GetSLAState(ctx context.Context, tenantID int, incidentID int) (*ent.SLAState, error) {
	if s.slaMonitor == nil {
		return nil, nil
	}
	return s.slaMonitor.GetSLAState(ctx, tenantID, "incident", incidentID)
}

// BatchGetSLAStates 批量查询事件单的 SLA 状态，返回 map[incidentID]*SLAState。
func (s *Service) BatchGetSLAStates(ctx context.Context, tenantID int, incidentIDs []int) (map[int]*ent.SLAState, error) {
	if s.slaMonitor == nil {
		return map[int]*ent.SLAState{}, nil
	}
	return s.slaMonitor.BatchGetSLAStates(ctx, tenantID, "incident", incidentIDs)
}

// List 列出事件单。推广 ticket 的 DataScope 行级权限：
// 管理角色可见全租户，其余角色仅可见本人创建或分配给自己的事件单。
// currentUserID/currentRole 由 handler 从鉴权中间件注入的 user_id/role 取得。
func (s *Service) List(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}, currentUserID int, currentRole string) ([]*Incident, int, error) {
	dataScope := datascope.DataScopeAll
	if !datascope.IsDataScopeAllRole(currentRole) {
		dataScope = datascope.DataScopeOwnedOrAssigned
	}
	return s.repo.List(ctx, tenantID, page, size, filters, dataScope, currentUserID)
}

// GetUserNames 批量查询用户姓名（供列表响应回填 reporterName/assigneeName）。
func (s *Service) GetUserNames(ctx context.Context, tenantID int, ids []int) (map[int]string, error) {
	return s.repo.GetUserNamesByIDs(ctx, tenantID, ids)
}

// Update 更新事件单。写路径行级校验——写权限 ⊆ 读权限，
// 普通角色仅可修改本人报告或受理的事件单（datascope.CanWriteResource）。
//
// 所有错误在边界统一经 lifecycleError 归一化：handler 走 common.RespondError，
// 它只识别 *AppError 与 *BusinessError，裸的领域哨兵（非法状态迁移、版本冲突、
// ent not-found）会掉进 500 兜底。集中在一处归一化可避免漏掉某条 return 路径。
func (s *Service) Update(ctx context.Context, tenantID int, id int, updates *Incident, actorID int, actorRole string) (*Incident, error) {
	updated, err := s.updateIncident(ctx, tenantID, id, updates, actorID, actorRole)
	if err != nil {
		return nil, lifecycleError(err)
	}
	return updated, nil
}

func (s *Service) updateIncident(ctx context.Context, tenantID int, id int, updates *Incident, actorID int, actorRole string) (*Incident, error) {
	current, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.ReporterID, current.AssigneeID) {
		return nil, common.NewForbiddenError("无权限修改该事件单：仅报告人、受理人或管理员可操作")
	}

	// 客户端乐观锁：updates.Version 由 handler 从 UpdateIncidentRequest.Version 注入。
	// 该字段是指针语义的可选值，仅在客户端确实带了版本（>0）时校验；未带版本的旧
	// 调用方仍受仓储层 VersionEQ 条件更新保护，不会退化成静默覆盖。
	if updates.Version > 0 && updates.Version != current.Version {
		return nil, fmt.Errorf("%w: client=%d current=%d", dto.ErrIncidentVersionConflict, updates.Version, current.Version)
	}

	// Apply updates
	// Note: This logic depends on what 'updates' contains.
	// In a real separate domain, we might pass specific fields or a map.
	// For simplicity, we assume 'updates' has non-zero values for fields to change.

	if updates.Title != "" {
		current.Title = updates.Title
	}
	if updates.Description != "" {
		current.Description = updates.Description
	}
	if updates.Status != "" && updates.Status != current.Status {
		// QA-0340（codex 审计 P1-01）：解决/关闭/重开是生命周期动作，各有必填凭据
		// （解决方案 / 关闭说明）、SLA 权威回写（RecordResolutionInTx / ReopenInTx）、
		// BPMN 待办推进与专用审计事件。本入口（PUT /incidents/:id 与 /:id/status 共用）
		// 只写业务字段，不能替代专用动作，否则这些副作用全部失联（API 200 但
		// 事件已 resolved/closed 而 SLA 仍 active、流程待办仍悬挂）。
		if err := rejectLifecycleStatusViaUpdate(current.Status, updates.Status); err != nil {
			return nil, err
		}
		// 阻断6 修复：必须走事件状态机白名单校验，禁止裸写 SetStatus。
		// 旧逻辑允许终态（closed/cancelled）事件被任意改写回 active，
		// 也允许从 new 直接跳到 resolved 绕过处理流程。
		if !common.IsValidIncidentStatusTransition(current.Status, updates.Status) {
			return nil, fmt.Errorf("%w: from '%s' to '%s'", dto.ErrIncidentInvalidTransition, current.Status, updates.Status)
		}
		// QA-0517：cancelled 与 resolved/closed 同为生命周期动作，必须委托专用
		// 事务动作同收口 sla_states（resolved_at + met/breached）并写专用审计事件；
		// 此前 cancelled 裸写业务状态，SLA 权威表永久停留 active/paused（半截事实）。
		// 取消是纯状态动作，禁止与其他字段编辑混合提交（部分生效会撕裂审计事实）。
		if updates.Status == common.IncidentStatusCancelled {
			if incidentUpdateHasFieldEdits(updates) {
				return nil, common.NewBusinessError(common.ConflictCode,
					"取消事件是生命周期动作，请单独提交，不能与其他字段编辑混合", "")
			}
			if s.productionService == nil {
				// fail closed：没有生产服务就无法同事务收口 SLA，宁可拒绝也不留下半截事实。
				return nil, common.NewBusinessError(common.ConflictCode, "取消事件动作不可用", "")
			}
			if err := s.productionService.CancelIncident(ctx, id, actorID, tenantID); err != nil {
				return nil, err
			}
			return s.repo.Get(ctx, id, tenantID)
		}
		current.Status = updates.Status
	}
	if updates.Priority != "" {
		current.Priority = updates.Priority
	}
	if updates.Severity != "" {
		current.Severity = updates.Severity
	}
	if updates.AssigneeID != nil {
		// updates.AssigneeID 可指向任意租户的用户，必须由 productionService 做同租户校验。
		if s.productionService != nil {
			if err := s.productionService.ValidateAssignee(ctx, *updates.AssigneeID, current.TenantID); err != nil {
				return nil, err
			}
		}
		current.AssigneeID = updates.AssigneeID
	}
	// string 用真值判断（空串不清空）；map/slice 用 nil 判断，允许显式传空值清空。
	if updates.Category != "" {
		current.Category = updates.Category
	}
	if updates.Subcategory != "" {
		current.Subcategory = updates.Subcategory
	}
	if updates.ServiceType != "" {
		current.ServiceType = updates.ServiceType
	}
	if updates.FailureType != "" {
		current.FailureType = updates.FailureType
	}
	if updates.Urgency != "" {
		current.Urgency = updates.Urgency
	}
	if updates.Impact != "" {
		current.Impact = updates.Impact
	}
	if updates.Metadata != nil {
		current.Metadata = updates.Metadata
	}
	if updates.ImpactAnalysis != nil {
		current.ImpactAnalysis = updates.ImpactAnalysis
	}
	if updates.RootCause != nil {
		current.RootCause = updates.RootCause
	}
	if updates.ResolutionSteps != nil {
		current.ResolutionSteps = updates.ResolutionSteps
	}

	updated, err := s.repo.Update(ctx, current)
	if err != nil {
		return nil, err
	}

	// 审计事件尽力而为：上面的 Update 已生效，此处返回错误会让调用方误判
	// 整个操作失败（状态不一致）。改为记录日志让失败可见（gosec G104）。
	if _, err := s.repo.CreateEvent(ctx, &IncidentEvent{
		IncidentID:  id,
		EventType:   "update",
		EventName:   "事件更新",
		Description: "事件信息已更新",
		OccurredAt:  time.Now(),
		TenantID:    tenantID,
		Source:      "system",
	}); err != nil {
		s.logger.Errorw("记录事件更新审计事件失败", "incident_id", id, "tenant_id", tenantID, "error", err)
	}

	return updated, nil
}

// rejectLifecycleStatusViaUpdate 拒绝经通用更新入口执行的生命周期状态转换。
// 解决、关闭、重开必须走各自的专用动作（POST /incidents/:id/resolve | /close | /reopen），
// 由同一领域用例负责必填凭据、SLA 权威回写、BPMN 推进与审计事件。
// 状态未变化（编辑表单原样回传当前状态）不在此列——那只是普通字段更新。
func rejectLifecycleStatusViaUpdate(from, to string) error {
	if from == to {
		return nil
	}
	switch to {
	case common.IncidentStatusResolved:
		return common.NewBusinessError(common.ConflictCode,
			"解决事件请使用「解决事件」操作并填写解决方案，不能直接修改状态", "")
	case common.IncidentStatusClosed:
		return common.NewBusinessError(common.ConflictCode,
			"关闭事件请使用「关闭事件」操作并填写关闭说明，不能直接修改状态", "")
	}
	if from == common.IncidentStatusResolved || from == common.IncidentStatusClosed {
		return common.NewBusinessError(common.ConflictCode,
			"已解决或已关闭的事件请使用「重新打开」操作恢复处理，不能直接修改状态", "")
	}
	return nil
}

// incidentUpdateHasFieldEdits 判断除 status 外是否还有其他会被应用的字段修改
// （QA-0517：取消是纯状态生命周期动作，禁止混合编辑导致部分生效）。
func incidentUpdateHasFieldEdits(u *Incident) bool {
	return u.Title != "" || u.Description != "" || u.Priority != "" || u.Severity != "" ||
		u.Category != "" || u.Subcategory != "" || u.ServiceType != "" || u.FailureType != "" ||
		u.Urgency != "" || u.Impact != "" || u.AssigneeID != nil || u.Metadata != nil ||
		u.ImpactAnalysis != nil || u.RootCause != nil || u.ResolutionSteps != nil
}

// Escalate 升级事件。与 Update 同理，错误在边界统一经 lifecycleError 归一化，
// 避免行级守卫的 ent not-found 与仓储条件更新未命中退化成 500。
func (s *Service) Escalate(ctx context.Context, tenantID int, id int, level int, reason string, actorID int, actorRole string) (*Incident, error) {
	escalated, err := s.escalateIncident(ctx, tenantID, id, level, reason, actorID, actorRole)
	if err != nil {
		return nil, lifecycleError(err)
	}
	return escalated, nil
}

func (s *Service) escalateIncident(ctx context.Context, tenantID int, id int, level int, reason string, actorID int, actorRole string) (*Incident, error) {
	// 升级是生命周期写操作，与 ack/resolve/close/reopen 同风险面，
	// 行级校验对齐 acknowledgeGuard（写权限 ⊆ 读权限）。
	if err := s.acknowledgeGuard(ctx, id, actorID, actorRole, tenantID); err != nil {
		return nil, err
	}

	current, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	current.EscalationLevel = level
	now := time.Now()
	current.EscalatedAt = &now

	updated, err := s.repo.Update(ctx, current)
	if err != nil {
		return nil, err
	}

	// 同上：审计事件尽力而为，失败记日志而不阻断（gosec G104）。
	if _, err := s.repo.CreateEvent(ctx, &IncidentEvent{
		IncidentID:  id,
		EventType:   "escalation",
		EventName:   "事件升级",
		Description: fmt.Sprintf("事件升级到级别 %d: %s", level, reason),
		Data: map[string]interface{}{
			"level":  level,
			"reason": reason,
		},
		OccurredAt: time.Now(),
		TenantID:   tenantID,
		Source:     "system",
	}); err != nil {
		s.logger.Errorw("记录事件升级审计事件失败", "incident_id", id, "tenant_id", tenantID, "error", err)
	}

	return updated, nil
}

// GetStats 聚合事件统计（按 tenant 隔离）
// 该方法仅做租户透传，业务规则（如缓存、敏感字段脱敏）由调用层决定；
// 当前实现直接返回仓储聚合结果，后续若启用 Redis 缓存（见方案「不在本方案范围」）
// 可在此层加缓存读写与租户失效。
func (s *Service) GetStats(ctx context.Context, tenantID int) (*IncidentStats, error) {
	if tenantID <= 0 {
		return nil, fmt.Errorf("invalid tenant id: %d", tenantID)
	}
	return s.repo.GetStats(ctx, tenantID)
}

// ─── 子资源读模型（自 handler 下沉）────────────────────────────────

// GetIncidentEvents 返回事件的全部活动记录（按 Edge 加载）。
func (s *Service) GetIncidentEvents(ctx context.Context, id, tenantID int) ([]IncidentEventReadModel, error) {
	item, err := s.repo.GetIncidentWithEdges(ctx, id, tenantID, "events")
	if err != nil {
		return nil, err
	}
	result := make([]IncidentEventReadModel, 0, len(item.Edges.IncidentEvents))
	for _, event := range item.Edges.IncidentEvents {
		result = append(result, IncidentEventReadModel{ID: event.ID, IncidentID: event.IncidentID, EventType: event.EventType, EventName: event.EventName, Description: event.Description, OccurredAt: event.OccurredAt, CreatedAt: event.CreatedAt})
	}
	return result, nil
}

// GetIncidentAlerts 返回事件的全部告警（按 Edge 加载）。
func (s *Service) GetIncidentAlerts(ctx context.Context, id, tenantID int) ([]IncidentAlertReadModel, error) {
	item, err := s.repo.GetIncidentWithEdges(ctx, id, tenantID, "alerts")
	if err != nil {
		return nil, err
	}
	result := make([]IncidentAlertReadModel, 0, len(item.Edges.IncidentAlerts))
	for _, alert := range item.Edges.IncidentAlerts {
		result = append(result, IncidentAlertReadModel{ID: alert.ID, IncidentID: alert.IncidentID, AlertName: alert.AlertName, AlertType: alert.AlertType, Severity: alert.Severity, Status: alert.Status, TriggeredAt: alert.TriggeredAt})
	}
	return result, nil
}

// GetIncidentMetricsData 返回事件及其指标边，供指标计算。
func (s *Service) GetIncidentMetricsData(ctx context.Context, id, tenantID int) (*IncidentMetricsReadModel, error) {
	item, err := s.repo.GetIncidentWithEdges(ctx, id, tenantID, "metrics")
	if err != nil {
		return nil, err
	}
	return &IncidentMetricsReadModel{ID: item.ID, CreatedAt: item.CreatedAt, ResolvedAt: item.ResolvedAt, MetricsCount: len(item.Edges.IncidentMetrics)}, nil
}

// CountTenantSLAViolations 统计租户级 SLA 违规数（指标接口用）。
func (s *Service) CountTenantSLAViolations(ctx context.Context, tenantID int) int {
	count, err := s.repo.CountTenantSLAViolations(ctx, tenantID)
	if err != nil {
		s.logger.Errorw("GetIncidentMetrics: failed to count SLA violations", "error", err)
		return 0
	}
	return count
}

// ListIncidentComments 返回事件评论（event_type=comment 的 IncidentEvent）。
func (s *Service) ListIncidentComments(ctx context.Context, incidentID, tenantID int) ([]*ent.IncidentEvent, error) {
	return s.repo.ListIncidentComments(ctx, incidentID, tenantID)
}

// CreateIncidentComment 校验事件归属后写入一条评论。
func (s *Service) CreateIncidentComment(ctx context.Context, incidentID, tenantID, userID int, content string, isInternal bool) (*ent.IncidentEvent, error) {
	if _, err := s.repo.GetIncidentWithEdges(ctx, incidentID, tenantID); err != nil {
		return nil, err
	}
	return s.repo.CreateIncidentCommentEvent(ctx, &ent.IncidentEvent{
		IncidentID:  incidentID,
		EventType:   "comment",
		EventName:   "用户评论",
		Description: content,
		Status:      "active",
		UserID:      userID,
		Source:      "user",
		Data:        map[string]interface{}{"isInternal": isInternal},
		TenantID:    tenantID,
		OccurredAt:  time.Now(),
	})
}

// lifecycleError preserves domain failure semantics without exposing provider errors.
func lifecycleError(err error) error {
	switch {
	case errors.Is(err, dto.ErrIncidentInvalidTransition):
		return common.NewBusinessError(common.ConflictCode, "当前事件状态不允许此操作", "")
	case errors.Is(err, dto.ErrIncidentVersionConflict):
		return common.NewBusinessError(common.ConflictCode, "事件已被修改，请刷新后重试", "")
	case errors.Is(err, ErrStaleVersion):
		// 仓储条件更新未命中：读取快照后行已被并发写入推进。与客户端版本不符
		// 同属冲突语义，必须提示刷新重试而不是 500。
		return common.NewBusinessError(common.ConflictCode, "事件已被修改，请刷新后重试", "")
	case errors.Is(err, dto.ErrIncidentResolutionRequired):
		return common.NewBusinessError(common.ParamErrorCode, "请填写解决方案", "")
	case errors.Is(err, dto.ErrIncidentCloseNotesRequired):
		return common.NewBusinessError(common.ParamErrorCode, "请填写关闭说明", "")
	case errors.Is(err, dto.ErrIncidentNotFound):
		return common.NewBusinessError(common.NotFoundCode, "事件不存在", "")
	case ent.IsNotFound(err):
		// 仓储读/条件更新未命中：资源不存在或跨租户（fail closed 后同样表现为
		// 不存在）。必须映射成 404/4004，否则经 common.RespondError 的写路径
		//（Update/Escalate）会掉进 500 兜底，与 failIncidentOperation 不一致。
		return common.NewBusinessError(common.NotFoundCode, "事件不存在", "")
	default:
		return err
	}
}
