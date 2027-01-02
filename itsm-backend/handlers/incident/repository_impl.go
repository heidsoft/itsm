package incident

import (
	"context"
	"fmt"
	"math"
	"time"

	"itsm-backend/database"
	"itsm-backend/ent"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/incidentevent"
	"itsm-backend/ent/incidentrule"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/slaviolation"
	"itsm-backend/ent/user"
	"itsm-backend/internal/datascope"
)

type EntRepository struct {
	client *ent.Client
	stats  *incidentStatsRepository
	number *incidentNumberRepository
}

func NewEntRepository(client *ent.Client) *EntRepository {
	// 共享 *sql.DB：用于 stats 与 number 两个 PG 专用聚合/序列调用。
	// 经由 database.GetRawDB() 取值，便于 bootstrap 不传第二个参数；
	// 该 DB 仅在本仓库承担 PostgreSQL 序列与 FILTER 聚合表达。
	return &EntRepository{
		client: client,
		stats:  newIncidentStatsRepository(database.GetRawDB()),
		number: newIncidentNumberRepository(database.GetRawDB()),
	}
}

// optionalTime 保留 NULL 语义：ent 的 Optional 非 Nillable 时间字段把 DB NULL
// 读成零值，直接取地址会伪造出「指向 0001-01-01 的非 nil 指针」，写路径据 != nil
// 判断再把零值落库，从而不可逆地污染 resolved_at / closed_at。
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// optionalID 同理保留「未设置」语义，避免 NULL 外键被读成指向 0 的指针，
// 使「未分配」与「分配给用户 0」不可区分。
func optionalID(id int) *int {
	if id <= 0 {
		return nil
	}
	return &id
}

// linkedProblems 从预加载的 problems 边提取问题摘要。
// 边未预加载（Create/Update/List 路径）时返回空 slice 而非 nil，
// 保证 DTO 的 problems 恒为 JSON 数组，前端无需判 null。
func linkedProblems(e *ent.Incident) []*LinkedProblem {
	out := make([]*LinkedProblem, 0, len(e.Edges.Problems))
	for _, p := range e.Edges.Problems {
		out = append(out, &LinkedProblem{
			ID:     p.ID,
			Title:  p.Title,
			Status: p.Status,
			Number: p.ProblemNumber,
		})
	}
	return out
}

// toDomain converts ent.Incident to domain Incident
func (r *EntRepository) toDomain(e *ent.Incident) *Incident {
	if e == nil {
		return nil
	}
	return &Incident{
		ID:                    e.ID,
		Title:                 e.Title,
		Description:           e.Description,
		Status:                e.Status,
		Priority:              e.Priority,
		Severity:              e.Severity,
		Impact:                e.Impact,
		Urgency:               e.Urgency,
		IncidentNumber:        e.IncidentNumber,
		Problems:              linkedProblems(e),
		ReporterID:            e.ReporterID,
		AssigneeID:            optionalID(e.AssigneeID),
		ConfigurationItemID:   optionalID(e.ConfigurationItemID),
		Version:               e.Version,
		IsMajorIncident:       e.IsMajorIncident,
		Category:              e.Category,
		Subcategory:           e.Subcategory,
		ServiceType:           e.ServiceType,
		FailureType:           e.FailureType,
		ImpactAnalysis:        e.ImpactAnalysis,
		RootCause:             e.RootCause,
		ResolutionSteps:       e.ResolutionSteps,
		Metadata:              e.Metadata,
		DetectedAt:            e.DetectedAt,
		ResolvedAt:            optionalTime(e.ResolvedAt),
		SLADefinitionID:       optionalID(e.SLADefinitionID),
		SLAResponseDeadline:   optionalTime(e.SLAResponseDeadline),
		SLAResolutionDeadline: optionalTime(e.SLAResolutionDeadline),
		SLAFirstResponseAt:    optionalTime(e.SLAFirstResponseAt),
		SLAResolvedAt:         optionalTime(e.SLAResolvedAt),
		SLAStatus:             e.SLAStatus,
		SLAPausedAt:           optionalTime(e.SLAPausedAt),
		SLAPauseReason:        e.SLAPauseReason,
		ClosedAt:              optionalTime(e.ClosedAt),
		EscalatedAt:           optionalTime(e.EscalatedAt),
		EscalationLevel:       e.EscalationLevel,
		IsAutomated:           e.IsAutomated,
		Source:                e.Source,
		TenantID:              e.TenantID,
		CreatedAt:             e.CreatedAt,
		UpdatedAt:             e.UpdatedAt,
	}
}

// toDomainEvent converts ent.IncidentEvent to domain IncidentEvent
func (r *EntRepository) toDomainEvent(e *ent.IncidentEvent) *IncidentEvent {
	if e == nil {
		return nil
	}
	return &IncidentEvent{
		ID:          e.ID,
		IncidentID:  e.IncidentID,
		EventType:   e.EventType,
		EventName:   e.EventName,
		Description: e.Description,
		Status:      e.Status,
		Severity:    e.Severity,
		Data:        e.Data,
		OccurredAt:  e.OccurredAt,
		UserID:      e.UserID,
		Source:      e.Source,
		Metadata:    e.Metadata,
		TenantID:    e.TenantID,
		CreatedAt:   e.CreatedAt,
	}
}

// toDomainRule converts ent.IncidentRule to domain IncidentRule
func (r *EntRepository) toDomainRule(e *ent.IncidentRule) *IncidentRule {
	if e == nil {
		return nil
	}
	return &IncidentRule{
		ID:             e.ID,
		Name:           e.Name,
		Description:    e.Description,
		Conditions:     e.Conditions,
		Actions:        e.Actions,
		IsActive:       e.IsActive,
		Priority:       e.Priority, // Now string
		ExecutionCount: e.ExecutionCount,
		LastExecutedAt: &e.LastExecutedAt,
		TenantID:       e.TenantID,
		CreatedAt:      e.CreatedAt,
		UpdatedAt:      e.UpdatedAt,
	}
}

func (r *EntRepository) Create(ctx context.Context, i *Incident) (*Incident, error) {
	query := r.client.Incident.Create().
		SetTitle(i.Title).
		SetDescription(i.Description).
		SetStatus(i.Status).
		SetPriority(i.Priority).
		SetSeverity(i.Severity).
		SetIncidentNumber(i.IncidentNumber).
		SetReporterID(i.ReporterID).
		SetCategory(i.Category).
		SetSubcategory(i.Subcategory).
		SetImpactAnalysis(i.ImpactAnalysis).
		SetSource(i.Source).
		SetMetadata(i.Metadata).
		SetDetectedAt(i.DetectedAt).
		SetIsAutomated(i.IsAutomated).
		SetIsMajorIncident(i.IsMajorIncident).
		SetTenantID(i.TenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now())

	if i.AssigneeID != nil {
		query.SetAssigneeID(*i.AssigneeID)
	}
	if i.ConfigurationItemID != nil {
		query.SetConfigurationItemID(*i.ConfigurationItemID)
	}
	// ent schema 对 impact/urgency 的 Validate 拒绝空串，留空时必须让 Default("medium")
	// 生效，因此仅在调用方显式给出值时写入。
	if i.Impact != "" {
		query.SetImpact(i.Impact)
	}
	if i.Urgency != "" {
		query.SetUrgency(i.Urgency)
	}
	if i.ResolvedAt != nil {
		query.SetResolvedAt(*i.ResolvedAt)
	}
	if i.ClosedAt != nil {
		query.SetClosedAt(*i.ClosedAt)
	}
	if i.EscalatedAt != nil {
		query.SetEscalatedAt(*i.EscalatedAt)
	}

	saved, err := query.Save(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(saved), nil
}

func (r *EntRepository) Get(ctx context.Context, id int, tenantID int) (*Incident, error) {
	i, err := r.client.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID)).
		// 事件→问题闭环的事件侧可见性：复用 schema 已有的 incident.problems
		// 反向边。边查询再次按 problem.tenant_id 过滤（主查询已过滤事件租户），
		// 避免关联写路径被绕过时把异租户问题带进事件详情。
		WithProblems(func(q *ent.ProblemQuery) {
			q.Where(problem.TenantIDEQ(tenantID)).
				Select("id", "title", "status", "problem_number")
		}).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(i), nil
}

func (r *EntRepository) List(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}, dataScope datascope.DataScope, currentUserID int) ([]*Incident, int, error) {
	query := r.client.Incident.Query().Where(incident.TenantIDEQ(tenantID))

	if v, ok := filters["status"].(string); ok && v != "" {
		query = query.Where(incident.StatusEQ(v))
	}
	if v, ok := filters["priority"].(string); ok && v != "" {
		query = query.Where(incident.PriorityEQ(v))
	}
	if v, ok := filters["keyword"].(string); ok && v != "" {
		query = query.Where(incident.Or(
			incident.TitleContains(v),
			incident.DescriptionContains(v),
			incident.IncidentNumberContains(v),
		))
	}
	if v, ok := filters["source"].(string); ok && v != "" {
		query = query.Where(incident.Source(v))
	}
	if v, ok := filters["type"].(string); ok && v != "" {
		query = query.Where(incident.TypeEQ(v))
	}
	if v, ok := filters["category"].(string); ok && v != "" {
		query = query.Where(incident.Category(v))
	}
	// 布尔/整型只在 key 存在时过滤，避免把 false / 0 当成「不过滤」。
	if v, ok := filters["is_major_incident"].(bool); ok {
		query = query.Where(incident.IsMajorIncident(v))
	}
	if v, ok := filters["assignee_id"].(int); ok && v > 0 {
		query = query.Where(incident.AssigneeIDEQ(v))
	}
	if v, ok := filters["date_from"].(time.Time); ok && !v.IsZero() {
		query = query.Where(incident.CreatedAtGTE(v))
	}
	if v, ok := filters["date_to"].(time.Time); ok && !v.IsZero() {
		query = query.Where(incident.CreatedAtLTE(v))
	}

	// 行级数据权限（推广自 ticket DataScope 模式）：
	// OwnedOrAssigned 时强制追加 Or(ReporterIDEQ(uid), AssigneeIDEQ(uid))，
	// 使普通用户只能看到自己创建或分配给自己的事件单。
	// CurrentUserID<=0 时 fail-closed，返回空集而非全量。
	if dataScope == datascope.DataScopeOwnedOrAssigned {
		if currentUserID <= 0 {
			query = query.Where(incident.IDEQ(-1))
		} else {
			query = query.Where(incident.Or(
				incident.ReporterIDEQ(currentUserID),
				incident.AssigneeIDEQ(currentUserID),
			))
		}
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	list, err := query.
		Offset((page - 1) * size).
		Limit(size).
		Order(ent.Desc(incident.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}

	var result []*Incident
	for _, item := range list {
		result = append(result, r.toDomain(item))
	}
	return result, total, nil
}

func (r *EntRepository) Update(ctx context.Context, i *Incident) (*Incident, error) {
	// 写路径必须同时带租户谓词、软删守卫和版本条件：缺 TenantIDEQ / DeletedAtIsNil 时
	// 越权更新和覆盖软删记录都可能发生；不校验 Version 则陈旧客户端能静默覆盖他人写入，
	// lifecycle 的 CAS 也会失去意义。
	// impact/urgency 写回安全：entity 从 DB 加载时已带默认值（"medium"），
	// service 层仅在非空时覆盖，ent Validate 接受 low/medium/high/critical。
	// service_type/failure_type 为 Optional，空串也合法。
	u := r.client.Incident.UpdateOneID(i.ID).
		Where(
			incident.TenantIDEQ(i.TenantID),
			incident.DeletedAtIsNil(),
			incident.VersionEQ(i.Version),
		).
		SetUpdatedAt(time.Now()).
		AddVersion(1).
		SetTitle(i.Title).
		SetDescription(i.Description).
		SetStatus(i.Status).
		SetPriority(i.Priority).
		SetSeverity(i.Severity).
		SetCategory(i.Category).
		SetSubcategory(i.Subcategory).
		SetServiceType(i.ServiceType).
		SetFailureType(i.FailureType).
		SetImpact(i.Impact).
		SetUrgency(i.Urgency).
		SetImpactAnalysis(i.ImpactAnalysis).
		SetRootCause(i.RootCause).
		SetResolutionSteps(i.ResolutionSteps).
		SetMetadata(i.Metadata).
		SetEscalationLevel(i.EscalationLevel)

	if i.AssigneeID != nil {
		u.SetAssigneeID(*i.AssigneeID)
	}
	if i.ResolvedAt != nil {
		u.SetResolvedAt(*i.ResolvedAt)
	}
	if i.ClosedAt != nil {
		u.SetClosedAt(*i.ClosedAt)
	}
	if i.EscalatedAt != nil {
		u.SetEscalatedAt(*i.EscalatedAt)
	}

	saved, err := u.Save(ctx)
	if err != nil {
		// 调用方已先经 Get 校验过存在性与租户归属，此处未命中只可能是版本被并发
		// 推进或记录在读写之间被软删，两者都属于陈旧快照冲突而非资源不存在。
		if ent.IsNotFound(err) {
			return nil, ErrStaleVersion
		}
		return nil, err
	}
	return r.toDomain(saved), nil
}

func (r *EntRepository) Delete(ctx context.Context, id int, tenantID int) error {
	// 软删除：物理删除会让 CountByPeriod 计数回退、历史编号被复用，并使
	// incident_events / incident_metrics / problem↔incident 关联成为孤儿。
	// 读路径由全局拦截器自动过滤软删行。
	return r.client.Incident.UpdateOneID(id).
		Where(incident.TenantIDEQ(tenantID)).
		SetDeletedAt(time.Now()).
		Exec(ctx)
}

func (r *EntRepository) CountByPeriod(ctx context.Context, tenantID int, start, end time.Time) (int, error) {
	return r.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.CreatedAtGTE(start),
			incident.CreatedAtLT(end),
		).
		Count(ctx)
}

// GetStats 单次聚合查询返回租户全量标量。
// 已封装到 incidentStatsRepository：保留 PostgreSQL FILTER 聚合与 EXTRACT(EPOCH)
// 语法以便单查询完成多指标统计，调用方不再接触 SQL。
// 报表需要分布/趋势/窗口时请使用 GetReport，不要在这里加列。
func (r *EntRepository) GetStats(ctx context.Context, tenantID int) (*IncidentStats, error) {
	if r.stats == nil {
		return nil, fmt.Errorf("incident stats repository not initialised")
	}
	return r.stats.GetStats(ctx, tenantID)
}

// incidentCohortRow 是窗口内新建事件的投影行（只要分组与归日需要的三列）。
type incidentCohortRow struct {
	CreatedAt time.Time `json:"created_at"`
	Status    string    `json:"status"`
	Priority  string    `json:"priority"`
}

// incidentResolvedRow 是窗口内解决事件的投影行（平均时长与归日只需要两列）。
type incidentResolvedRow struct {
	CreatedAt  time.Time `json:"created_at"`
	ResolvedAt time.Time `json:"resolved_at"`
}

// GetReport 用两条投影查询返回事件趋势报表，行数由窗口长度界定，不加载完整实体。
//
// 口径：
//   - 队列（cohort）按 created_at 落在 [period.Start, period.End) 界定，
//     状态/优先级分布与每日新建都来自这一集合，因此分布之和恒等于 createdInWindow；
//   - 每日解决与平均解决时长按 resolved_at 落在同一窗口界定，
//     包含窗口之前创建、窗口内解决的事件，与 cohort 不是同一集合。
//
// 这里刻意只用 Ent 查询（GroupBy 之外的部分用 Select+Scan 投影），PostgreSQL 与 SQLite
// 都能执行，所以报表口径有 enttest 契约测试；PostgreSQL 专属的 FILTER/EXTRACT 聚合
// 只服务 GetStats 的既有标量，见 stats_repository.go。
func (r *EntRepository) GetReport(ctx context.Context, tenantID int, period ReportPeriod) (*IncidentReport, error) {
	if tenantID <= 0 {
		return nil, fmt.Errorf("incident report requires tenantID")
	}
	labels := period.DayLabels()
	if len(labels) == 0 {
		return nil, fmt.Errorf("incident report requires a non-empty window")
	}

	cohort := []incidentCohortRow{}
	if err := r.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.CreatedAtGTE(period.Start),
			incident.CreatedAtLT(period.End),
		).
		Select(incident.FieldCreatedAt, incident.FieldStatus, incident.FieldPriority).
		Scan(ctx, &cohort); err != nil {
		return nil, fmt.Errorf("scan incident cohort: %w", err)
	}

	resolved := []incidentResolvedRow{}
	if err := r.client.Incident.Query().
		Where(
			incident.TenantIDEQ(tenantID),
			incident.DeletedAtIsNil(),
			incident.StatusIn(incidentResolvedStatuses...),
			incident.ResolvedAtNotNil(),
			incident.ResolvedAtGTE(period.Start),
			incident.ResolvedAtLT(period.End),
		).
		Select(incident.FieldCreatedAt, incident.FieldResolvedAt).
		Scan(ctx, &resolved); err != nil {
		return nil, fmt.Errorf("scan incident resolved window: %w", err)
	}

	createdByDay := make(map[string]int, len(labels))
	statusCounts := make(map[string]int, len(labels))
	priorityCounts := make(map[string]int, len(labels))
	for _, row := range cohort {
		createdByDay[dayLabel(row.CreatedAt)]++
		statusCounts[row.Status]++
		priorityCounts[row.Priority]++
	}

	resolvedByDay := make(map[string]int, len(labels))
	var totalMinutes float64
	for _, row := range resolved {
		resolvedByDay[dayLabel(row.ResolvedAt)]++
		totalMinutes += row.ResolvedAt.Sub(row.CreatedAt).Minutes()
	}

	trend := make([]IncidentTrendPoint, 0, len(labels))
	for _, label := range labels {
		trend = append(trend, IncidentTrendPoint{
			Date:     label,
			Created:  createdByDay[label],
			Resolved: resolvedByDay[label],
		})
	}

	report := &IncidentReport{
		Window:           period.Window(),
		CreatedInWindow:  len(cohort),
		ResolvedInWindow: len(resolved),
		ByStatus:         orderedIncidentCounts(statusCounts, incidentStatusOrder),
		ByPriority:       orderedIncidentCounts(priorityCounts, incidentPriorityOrder),
		DailyTrend:       trend,
	}
	if len(resolved) > 0 {
		report.AvgResolutionMinutes = int(math.Round(totalMinutes / float64(len(resolved))))
	}
	return report, nil
}

func (r *EntRepository) GenerateIncidentNumber(ctx context.Context, tenantID int, year int, month int) (string, error) {
	// tenantID 入参保留以兼容 Repository 接口契约，但编号生成不依赖租户：
	// incident_number_seq 是全局序列，租户隔离由
	//   (tenant_id, incident_number) 唯一索引 与 service 层校验 兜底。
	if r.number == nil {
		return "", fmt.Errorf("incident number repository not initialised")
	}
	return r.number.Generate(ctx, year, month)
}

func (r *EntRepository) CreateEvent(ctx context.Context, e *IncidentEvent) (*IncidentEvent, error) {
	saved, err := r.client.IncidentEvent.Create().
		SetIncidentID(e.IncidentID).
		SetEventType(e.EventType).
		SetEventName(e.EventName).
		SetDescription(e.Description).
		SetStatus(e.Status).
		SetSeverity(e.Severity).
		SetData(e.Data).
		SetOccurredAt(e.OccurredAt).
		SetUserID(e.UserID).
		SetSource(e.Source).
		SetMetadata(e.Metadata).
		SetTenantID(e.TenantID).
		SetCreatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomainEvent(saved), nil
}

func (r *EntRepository) ListEvents(ctx context.Context, incidentID int, tenantID int) ([]*IncidentEvent, error) {
	list, err := r.client.IncidentEvent.Query().
		Where(
			incidentevent.IncidentIDEQ(incidentID),
			incidentevent.TenantIDEQ(tenantID),
		).
		Order(ent.Desc(incidentevent.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	var result []*IncidentEvent
	for _, item := range list {
		result = append(result, r.toDomainEvent(item))
	}
	return result, nil
}

func (r *EntRepository) ListActiveRules(ctx context.Context, tenantID int) ([]*IncidentRule, error) {
	list, err := r.client.IncidentRule.Query().
		Where(
			incidentrule.TenantIDEQ(tenantID),
			incidentrule.IsActiveEQ(true),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	var result []*IncidentRule
	for _, item := range list {
		result = append(result, r.toDomainRule(item))
	}
	return result, nil
}

func (r *EntRepository) UpdateRuleStats(ctx context.Context, ruleID int, count int, lastExecutedAt time.Time) error {
	return r.client.IncidentRule.UpdateOneID(ruleID).
		SetExecutionCount(count).
		SetLastExecutedAt(lastExecutedAt).
		Exec(ctx)
}

// GetIncidentWithEdges 按 id+tenant 加载 Incident 并带上指定 eager-loading 边。
// edges 取值："events" | "alerts" | "metrics"；未知值忽略。
func (r *EntRepository) GetIncidentWithEdges(ctx context.Context, id, tenantID int, edges ...string) (*ent.Incident, error) {
	query := r.client.Incident.Query().
		Where(incident.IDEQ(id), incident.TenantIDEQ(tenantID))
	for _, e := range edges {
		switch e {
		case "events":
			query = query.WithIncidentEvents()
		case "alerts":
			query = query.WithIncidentAlerts()
		case "metrics":
			query = query.WithIncidentMetrics()
		}
	}
	return query.Only(ctx)
}

// ListIncidentComments 返回 event_type=comment 的事件（即事件评论）。
func (r *EntRepository) ListIncidentComments(ctx context.Context, incidentID, tenantID int) ([]*ent.IncidentEvent, error) {
	return r.client.IncidentEvent.Query().
		Where(
			incidentevent.IncidentIDEQ(incidentID),
			incidentevent.TenantIDEQ(tenantID),
			incidentevent.EventType("comment"),
		).
		WithIncident().
		All(ctx)
}

// CreateIncidentCommentEvent 写入一条评论型 IncidentEvent。
func (r *EntRepository) CreateIncidentCommentEvent(ctx context.Context, event *ent.IncidentEvent) (*ent.IncidentEvent, error) {
	return r.client.IncidentEvent.Create().
		SetIncidentID(event.IncidentID).
		SetEventType(event.EventType).
		SetEventName(event.EventName).
		SetDescription(event.Description).
		SetStatus(event.Status).
		SetUserID(event.UserID).
		SetSource(event.Source).
		SetData(event.Data).
		SetTenantID(event.TenantID).
		SetOccurredAt(event.OccurredAt).
		Save(ctx)
}

// CountTenantSLAViolations 统计租户级事件域 SLA 违规数（供指标接口）。
// sla_violations 是 ticket/incident/problem 多态表，必须限定 ticket_type='incident'，
// 否则工单违约会被算进事件指标。
func (r *EntRepository) CountTenantSLAViolations(ctx context.Context, tenantID int) (int, error) {
	return r.client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tenantID),
			slaviolation.TicketTypeEQ("incident"),
		).
		Count(ctx)
}

// GetUserNamesByIDs 批量查询用户姓名（id → name）。租户隔离 + IN 一次查询。
// 查不到的用户不进 map（前端回退显示 ID）。
func (r *EntRepository) GetUserNamesByIDs(ctx context.Context, tenantID int, ids []int) (map[int]string, error) {
	names := make(map[int]string, len(ids))
	if len(ids) == 0 {
		return names, nil
	}
	rows, err := r.client.User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.IDIn(ids...),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("batch query user names: %w", err)
	}
	for _, u := range rows {
		names[u.ID] = u.Name
	}
	return names, nil
}
