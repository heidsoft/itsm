package ticket

import (
	"context"
	"fmt"
	"sort"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/sladefinition"
	"itsm-backend/ent/user"
	"itsm-backend/internal/datascope"
	"itsm-backend/repository/base"
	"itsm-backend/repository/ticket"
)

// EntRepository wraps the existing repository/ticket implementation.
// All DB operations go through the shared repository to respect tenant isolation
// and existing business logic.
type EntRepository struct {
	repo ticket.Repository
	// client 只用于 users 表的只读投影（响应里的处理人/报障人姓名）；
	// 工单行的读写仍全部走 repo。
	client *ent.Client
}

// NewEntRepository creates a handlers/ticket EntRepository backed by the shared repository/ticket implementation.
func NewEntRepository(repo ticket.Repository, client *ent.Client) *EntRepository {
	return &EntRepository{repo: repo, client: client}
}

// toDomain converts repository/ticket.Ticket to handlers/ticket.Ticket
func (r *EntRepository) toDomain(t *ticket.Ticket) *Ticket {
	if t == nil {
		return nil
	}
	return &Ticket{
		ID:                    t.ID,
		TicketNumber:          t.TicketNumber,
		Title:                 t.Title,
		Description:           t.Description,
		Status:                string(t.Status),
		Priority:              string(t.Priority),
		Type:                  string(t.Type),
		TicketTypeID:          t.TicketTypeID,
		TicketTypeCode:        t.TicketTypeCode,
		TicketTypeName:        t.TicketTypeName,
		FormFields:            t.FormFields,
		RequesterID:           t.RequesterID,
		AssigneeID:            t.AssigneeID,
		TenantID:              t.TenantID,
		TemplateID:            t.TemplateID,
		CategoryID:            t.CategoryID,
		DepartmentID:          t.DepartmentID,
		ParentTicketID:        t.ParentTicketID,
		SLADefinitionID:       t.SLADefinitionID,
		SLAResponseDeadline:   t.SLAResponseDeadline,
		SLAResolutionDeadline: t.SLAResolutionDeadline,
		FirstResponseAt:       t.FirstResponseAt,
		ResolvedAt:            t.ResolvedAt,
		ClosedAt:              t.ClosedAt,
		Resolution:            t.Resolution,
		Rating:                t.Rating,
		RatingComment:         t.RatingComment,
		RatedAt:               t.RatedAt,
		RatedBy:               t.RatedBy,
		Version:               t.Version,
		IsManagedByMSP:        t.IsManagedByMSP,
		MSPProviderID:         t.MSPProviderID,
		ManagedByUserID:       t.ManagedByUserID,
		MSPTicketID:           t.MSPTicketID,
		CreatedAt:             t.CreatedAt,
		UpdatedAt:             t.UpdatedAt,
		DeletedAt:             t.DeletedAt,
	}
}

// toRepoCreateParams converts handlers/ticket CreateParams to repository/ticket CreateParams
func toRepoCreateParams(p *CreateParams) *ticket.CreateParams {
	if p == nil {
		return nil
	}
	return &ticket.CreateParams{
		Title:          p.Title,
		Description:    p.Description,
		Type:           ticket.Type(p.Type),
		Priority:       ticket.Priority(p.Priority),
		RequesterID:    p.RequesterID,
		AssigneeID:     p.AssigneeID,
		TicketTypeID:   p.TicketTypeID,
		TicketTypeCode: p.TicketTypeCode,
		TicketTypeName: p.TicketTypeName,
		CategoryID:     p.CategoryID,
		TemplateID:     p.TemplateID,
		ParentTicketID: p.ParentTicketID,
		FormFields:     p.FormFields,
		TagIDs:         p.TagIDs,
	}
}

// toRepoUpdateParams converts handlers/ticket UpdateParams to repository/ticket UpdateParams
func toRepoUpdateParams(p *UpdateParams) *ticket.UpdateParams {
	if p == nil {
		return nil
	}
	rp := &ticket.UpdateParams{
		Title:       p.Title,
		Description: p.Description,
		AssigneeID:  p.AssigneeID,
		CategoryID:  p.CategoryID,
		Resolution:  p.Resolution,
		FormFields:  p.FormFields,
		Version:     p.Version,
		ReplaceTags: p.ReplaceTags,
		TagIDs:      p.TagIDs,
	}
	if p.Status != nil {
		s := ticket.Status(*p.Status)
		rp.Status = &s
	}
	if p.Type != nil {
		t := ticket.Type(*p.Type)
		rp.Type = &t
	}
	if p.Priority != nil {
		pr := ticket.Priority(*p.Priority)
		rp.Priority = &pr
	}
	return rp
}

// toDomainList converts a list of repository/ticket.Ticket to handlers/ticket.Ticket
func (r *EntRepository) toDomainList(ts []*ticket.Ticket) []*Ticket {
	result := make([]*Ticket, 0, len(ts))
	for _, t := range ts {
		result = append(result, r.toDomain(t))
	}
	return result
}

func (r *EntRepository) Create(ctx context.Context, params *CreateParams, tenantID int) (*Ticket, error) {
	t, err := r.repo.Create(ctx, toRepoCreateParams(params), tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) GetByID(ctx context.Context, id int, tenantID int) (*Ticket, error) {
	t, err := r.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) GetByNumber(ctx context.Context, ticketNumber string, tenantID int) (*Ticket, error) {
	t, err := r.repo.GetByNumber(ctx, ticketNumber, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) Update(ctx context.Context, id int, params *UpdateParams, tenantID int) (*Ticket, error) {
	t, err := r.repo.Update(ctx, id, toRepoUpdateParams(params), tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) Delete(ctx context.Context, id int, tenantID int) error {
	return r.repo.Delete(ctx, id, tenantID)
}

func (r *EntRepository) List(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}, dataScope datascope.DataScope, currentUserID int) ([]*Ticket, int, error) {
	fp := &ticket.FilterParams{}
	if filters != nil {
		if v, ok := filters["status"].(string); ok && v != "" {
			s := ticket.Status(v)
			fp.Status = &s
		}
		if v, ok := filters["priority"].(string); ok && v != "" {
			pt := ticket.Priority(v)
			fp.Priority = &pt
		}
		if v, ok := filters["type"].(string); ok && v != "" {
			t := ticket.Type(v)
			fp.Type = &t
		}
		if v, ok := filters["assignee_id"].(int); ok && v > 0 {
			fp.AssigneeID = &v
		}
		if v, ok := filters["requester_id"].(int); ok && v > 0 {
			fp.RequesterID = &v
		}
		if v, ok := filters["category_id"].(int); ok && v > 0 {
			fp.CategoryID = &v
		}
		if v, ok := filters["parent_ticket_id"].(int); ok && v > 0 {
			fp.ParentTicketID = &v
		}
		if v, ok := filters["template_id"].(int); ok && v > 0 {
			fp.TemplateID = &v
		}
		if v, ok := filters["is_overdue"].(bool); ok {
			fp.IsOverdue = v
		}
		if v, ok := filters["unassigned"].(bool); ok {
			fp.Unassigned = v
		}
		if v, ok := filters["keyword"].(string); ok {
			fp.Keyword = v
		}
	}

	// 排序：白名单校验，非法字段由 toEntField 回退到 created_at
	orderBy := "created_at"
	orderDir := "desc"
	if filters != nil {
		if v, ok := filters["sortBy"].(string); ok && v != "" {
			switch v {
			case "created_at", "updated_at", "title", "status", "priority", "ticket_number":
				orderBy = v
			}
		}
		if v, ok := filters["sortOrder"].(string); ok && v == "asc" {
			orderDir = "asc"
		}
	}
	// 两个包的 DataScope 是各自独立的枚举，不能数值转换：
	// datascope 有 Department 档使 OwnedOrAssigned=2，仓储层只有两档(OwnedOrAssigned=1)。
	// ticket.DataScope(dataScope) 会把 2 原样传下去，仓储层的行级谓词永不命中，
	// 普通角色因此读到全租户工单。
	// 未知档位一律按最窄档处理，保证新增枚举值时不会静默放宽权限。
	//
	// 这里必须**显式列出**每一档，不能用 `if All else 最窄` 的二分：新增
	// OwnedOrAssignedOrUnclaimed（坐席待领取队列，2026-12-08）时若继续按二分，
	// 它会静默落进最窄档，缺了档位的可见性却看不出来——列表照常 200、只是永远
	// 少一批单子，属于最难发现的一类失效。
	switch dataScope {
	case datascope.DataScopeAll:
		fp.DataScope = datascope.DataScopeAll
	case datascope.DataScopeOwnedOrAssignedOrUnclaimed:
		fp.DataScope = datascope.DataScopeOwnedOrAssignedOrUnclaimed
	default:
		// Department 与任何未知档位：仓储层不支持部门树收窄，
		// 按最窄档（本人创建/本人受理）处理，宁可少看不可多看。
		fp.DataScope = datascope.DataScopeOwnedOrAssigned
	}
	fp.CurrentUserID = currentUserID

	result, err := r.repo.List(ctx, tenantID, fp, &base.QueryParams{Page: page, PageSize: size, OrderBy: orderBy, OrderDir: orderDir})
	if err != nil {
		return nil, 0, err
	}
	return r.toDomainList(result.Data), result.Total, nil
}

func (r *EntRepository) BatchDelete(ctx context.Context, ids []int, tenantID int) error {
	return r.repo.BatchDelete(ctx, ids, tenantID)
}

// BatchDeleteWithCount 透传影响行数，供 Service.BatchDelete 校验
// 「请求 N 条、实际删除 M 条」是否一致（QA-0322）。
func (r *EntRepository) BatchDeleteWithCount(ctx context.Context, ids []int, tenantID int) (int, error) {
	return r.repo.BatchDeleteWithCount(ctx, ids, tenantID)
}

func (r *EntRepository) Exists(ctx context.Context, id int, tenantID int) (bool, error) {
	return r.repo.Exists(ctx, id, tenantID)
}

func (r *EntRepository) FindByAssignee(ctx context.Context, assigneeID int, tenantID int) ([]*Ticket, error) {
	ts, err := r.repo.FindByAssignee(ctx, assigneeID, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomainList(ts), nil
}

func (r *EntRepository) FindOverdue(ctx context.Context, tenantID int, page, size int, scope datascope.DataScope, viewerID int) ([]*Ticket, int, error) {
	ts, total, err := r.repo.FindOverduePage(ctx, tenantID, page, size, scope, viewerID)
	if err != nil {
		return nil, 0, err
	}
	return r.toDomainList(ts), total, nil
}

func (r *EntRepository) Search(ctx context.Context, keyword string, tenantID int, page, size int, scope datascope.DataScope, viewerID int) ([]*Ticket, int, error) {
	// 关键字只是多了一个过滤条件，行级范围必须与 List 一致，
	// 否则 /tickets/search 会成为绕过 DataScope 的后门。
	fp := &ticket.FilterParams{Keyword: keyword, DataScope: scope, CurrentUserID: viewerID}
	result, err := r.repo.List(ctx, tenantID, fp, &base.QueryParams{Page: page, PageSize: size})
	if err != nil {
		return nil, 0, err
	}
	return r.toDomainList(result.Data), result.Total, nil
}

// 分布输出的词表基准顺序（itsm-backend/common/constants.go 工单状态机 +
// repository/ticket/model.go 优先级）。按此顺序输出前端才能稳定对齐标签与颜色；
// 词表外的存量取值按字母序追加，既不丢计数，也不静默并进别的桶。
var ticketStatusOrder = []string{
	"new", "open", "assigned", "in_progress", "pending",
	"resolved", "closed", "cancelled", "approved", "rejected",
}

var ticketPriorityOrder = []string{"low", "medium", "high", "urgent", "critical"}

// orderedNames 保留真实存在的取值（count>0），先按基准顺序，再追加词表外值。
func orderedNames(counts map[string]int, order []string) []string {
	out := make([]string, 0, len(counts))
	inOrder := make(map[string]bool, len(order))
	for _, name := range order {
		inOrder[name] = true
		if counts[name] > 0 {
			out = append(out, name)
		}
	}
	extra := make([]string, 0, len(counts))
	for name, count := range counts {
		if count > 0 && !inOrder[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

func orderTicketStatuses(counts map[ticket.Status]int) []StatusCount {
	flat := make(map[string]int, len(counts))
	for status, count := range counts {
		flat[string(status)] = count
	}
	out := []StatusCount{}
	for _, name := range orderedNames(flat, ticketStatusOrder) {
		out = append(out, StatusCount{Status: name, Count: flat[name]})
	}
	return out
}

func orderTicketPriorities(counts map[ticket.Priority]int) []PriorityCount {
	flat := make(map[string]int, len(counts))
	for priority, count := range counts {
		flat[string(priority)] = count
	}
	out := []PriorityCount{}
	for _, name := range orderedNames(flat, ticketPriorityOrder) {
		out = append(out, PriorityCount{Priority: name, Count: flat[name]})
	}
	return out
}

// GetStats 汇总工单统计。window 为 nil 时保持原语义（可见范围内全量、无趋势）；
// 非 nil 时计数、超期与趋势都按同一个 created_at 窗口收窄，三者口径必须一致，
// 否则同一屏 KPI 卡片和趋势图会读出两批不同的工单。
func (r *EntRepository) GetStats(ctx context.Context, tenantID int, scope datascope.DataScope, viewerID int, window *ticket.StatsWindow) (*TicketStats, error) {
	statusCounts, err := r.repo.CountByStatus(ctx, tenantID, scope, viewerID, window)
	if err != nil {
		return nil, fmt.Errorf("get status counts: %w", err)
	}
	priorityCounts, err := r.repo.CountByPriority(ctx, tenantID, scope, viewerID, window)
	if err != nil {
		return nil, fmt.Errorf("get priority counts: %w", err)
	}

	// Reuse the authoritative overdue filter without loading the full backlog.
	overdueFilters := &ticket.FilterParams{IsOverdue: true, DataScope: scope, CurrentUserID: viewerID}
	if window != nil {
		overdueFilters.DateFrom = &window.From
		overdueFilters.DateTo = &window.To
	}
	overdue, err := r.repo.List(ctx, tenantID, overdueFilters, &base.QueryParams{Page: 1, PageSize: 1})
	if err != nil {
		return nil, fmt.Errorf("get overdue count: %w", err)
	}
	stats := &TicketStats{OverdueTickets: overdue.Total}
	for status, count := range statusCounts {
		stats.TotalTickets += count
		switch status {
		case ticket.StatusNew, ticket.StatusOpen:
			stats.OpenTickets += count
		case ticket.StatusInProgress:
			stats.InProgressTickets += count
		case ticket.StatusPending:
			stats.PendingTickets += count
		case ticket.StatusResolved:
			stats.ResolvedTickets += count
		case ticket.StatusClosed:
			stats.ClosedTickets += count
		}
	}
	for priority, count := range priorityCounts {
		switch priority {
		case ticket.PriorityCritical:
			stats.CriticalTickets += count
		case ticket.PriorityHigh:
			stats.HighTickets += count
		}
	}
	stats.ByStatus = orderTicketStatuses(statusCounts)
	stats.ByPriority = orderTicketPriorities(priorityCounts)
	if window != nil {
		trend, err := r.repo.TrendByDay(ctx, tenantID, scope, viewerID, *window)
		if err != nil {
			return nil, fmt.Errorf("get daily trend: %w", err)
		}
		stats.DailyTrend = make([]DailyTrendPoint, 0, len(trend))
		for _, point := range trend {
			stats.DailyTrend = append(stats.DailyTrend, DailyTrendPoint{
				Date:     point.Date,
				Created:  point.Created,
				Resolved: point.Resolved,
			})
		}
	}
	return stats, nil
}

func (r *EntRepository) GenerateTicketNumber(ctx context.Context, tenantID int) (string, error) {
	return r.repo.GenerateTicketNumber(ctx, tenantID)
}

func (r *EntRepository) UpdateStatus(ctx context.Context, id int, status string, tenantID int) (*Ticket, error) {
	t, err := r.repo.UpdateStatus(ctx, id, ticket.Status(status), tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) AssignTicket(ctx context.Context, id int, assigneeID int, tenantID int) (*Ticket, error) {
	t, err := r.repo.AssignTicket(ctx, id, assigneeID, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

func (r *EntRepository) ResolveTicket(ctx context.Context, id int, resolution string, tenantID int) (*Ticket, error) {
	current, err := r.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	params := &ticket.UpdateParams{
		Status:     ptrTicketStatus(ticket.StatusResolved),
		Resolution: &resolution,
		Version:    current.Version,
	}
	t, err := r.repo.Update(ctx, id, params, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

// ResolveTicketWithTxHook 以 CAS 把工单置为 resolved，并在同一事务内执行 hook。
// hook 失败回滚整个状态写入；SLA 收口等权威副作用必须走这里而非提交后补写。
func (r *EntRepository) ResolveTicketWithTxHook(
	ctx context.Context, ticketID int, version int, tenantID int, resolution string, hook TxTicketResolutionHook,
) (*Ticket, error) {
	updater, ok := r.repo.(ticket.TransactionalUpdater)
	if !ok {
		return nil, ErrTxCloserUnavailable
	}
	resolved := ticket.StatusResolved
	params := &ticket.UpdateParams{Status: &resolved, Resolution: &resolution, Version: version}
	updated, err := updater.UpdateWithTxHook(ctx, ticketID, params, tenantID,
		func(tx *ent.Tx, t *ticket.Ticket) error {
			if hook == nil {
				return nil
			}
			return hook(ctx, tx, r.toDomain(t))
		})
	if err != nil {
		return nil, err
	}
	return r.toDomain(updated), nil
}

// ReopenTicketWithTxHook 以 CAS 把工单写成重开态（清空解决/关闭时间戳），并在同一事务内执行 hook。
//
// 与 ResolveTicketWithTxHook 对称：重开是「恢复计时」，权威 sla_states 的重新激活
// 必须与工单状态写入共用同一事务。hook 失败回滚整个状态写入，绝不留下
// 「工单已重开但 SLA 仍 met/breached 且 resolved_at 未清」的半截事实。
func (r *EntRepository) ReopenTicketWithTxHook(
	ctx context.Context, ticketID int, version int, tenantID int, status string, hook TxTicketReopenHook,
) (*Ticket, error) {
	updater, ok := r.repo.(ticket.TransactionalUpdater)
	if !ok {
		return nil, ErrTxCloserUnavailable
	}
	st := ticket.Status(status)
	params := &ticket.UpdateParams{Status: &st, Version: version}
	updated, err := updater.UpdateWithTxHook(ctx, ticketID, params, tenantID,
		func(tx *ent.Tx, t *ticket.Ticket) error {
			if hook == nil {
				return nil
			}
			return hook(ctx, tx, r.toDomain(t))
		})
	if err != nil {
		return nil, err
	}
	return r.toDomain(updated), nil
}

func (r *EntRepository) CloseTicket(ctx context.Context, id int, tenantID int) (*Ticket, error) {
	t, err := r.repo.UpdateStatus(ctx, id, ticket.StatusClosed, tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

// UpdateTicketWithTxHook 在一个事务内按完整 UpdateParams 更新工单并执行 hook。
// 供 PUT /tickets/:id 的生命周期分派使用：保全同请求提交的全部字段
// （title/priority/description/…随 status 一起），CAS 用客户端提交的 version。
func (r *EntRepository) UpdateTicketWithTxHook(
	ctx context.Context, id int, params *UpdateParams, tenantID int, hook TxTicketLifecycleHook,
) (*Ticket, error) {
	updater, ok := r.repo.(ticket.TransactionalUpdater)
	if !ok {
		return nil, ErrTxCloserUnavailable
	}
	updated, err := updater.UpdateWithTxHook(ctx, id, toRepoUpdateParams(params), tenantID,
		func(tx *ent.Tx, t *ticket.Ticket) error {
			if hook == nil {
				return nil
			}
			return hook(ctx, tx, r.toDomain(t))
		})
	if err != nil {
		return nil, err
	}
	return r.toDomain(updated), nil
}

// CloseTicketWithTxHook 以 CAS 把工单置为 closed，并在同一事务内执行 hook。
//
// 走底层 TransactionalUpdater（repository/ticket 已具备），而不是自己开事务：
// 事务边界与版本冲突语义只有一处所有者，本包不该复制第二份。
//
// 底层仓储不支持 UpdateWithTxHook 时返回 ErrTxCloserUnavailable，而不是悄悄降级成
// 「只改状态」——静默降级正是 F1 的成因（列表页关闭看起来成功了，流程却还在跑）。
var ErrTxCloserUnavailable = fmt.Errorf("ticket repository does not support transactional close")

func (r *EntRepository) CloseTicketWithTxHook(
	ctx context.Context, ticketID int, version int, tenantID int, hook TxCloseHook,
) (*Ticket, error) {
	updater, ok := r.repo.(ticket.TransactionalUpdater)
	if !ok {
		return nil, ErrTxCloserUnavailable
	}
	closed := ticket.StatusClosed
	params := &ticket.UpdateParams{Status: &closed, Version: version}
	updated, err := updater.UpdateWithTxHook(ctx, ticketID, params, tenantID,
		func(tx *ent.Tx, _ *ticket.Ticket) error {
			if hook == nil {
				return nil
			}
			// 把事务的 ent client 交给终止器：它必须在这同一个事务里读写流程实例，
			// 否则「工单状态回滚、实例已终止」会变成反方向的脏状态。
			return hook(ctx, tx.Client())
		})
	if err != nil {
		return nil, err
	}
	return r.toDomain(updated), nil
}

// 升级必须改变优先级：接口契约写的是「升级到更高优先级/处理层级」，只翻状态会让
// 服务台以为已经升了级、SLA 却仍按原优先级计时。critical 封顶后不再上抬，
// 词表外的存量取值原样保留，避免升级凭空造出一个非法优先级。
func escalatePriorityLadder(current string) string {
	switch current {
	case "low":
		return "medium"
	case "medium":
		return "high"
	case "high":
		return "urgent"
	case "urgent":
		return "critical"
	default:
		return current
	}
}

// escalateUpdateParams 是升级写库的唯一字段源：状态固定 in_progress（对已解决工单
// 即隐式重开）、CAS 用刚读到的 version、优先级沿阶梯抬档。
// 两条入口（普通升级 / 带钩子升级）共用，避免阶梯在仓储里出现第二份实现。
func escalateUpdateParams(current *ticket.Ticket) *ticket.UpdateParams {
	escalated := ticket.StatusInProgress
	params := &ticket.UpdateParams{Status: &escalated, Version: current.Version}
	if next := escalatePriorityLadder(string(current.Priority)); next != string(current.Priority) {
		priority := ticket.Priority(next)
		params.Priority = &priority
	}
	return params
}

func (r *EntRepository) EscalateTicket(ctx context.Context, id int, reason string, tenantID int, escalatedBy int) (*Ticket, error) {
	current, err := r.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	t, err := r.repo.Update(ctx, id, escalateUpdateParams(current), tenantID)
	if err != nil {
		return nil, err
	}
	return r.toDomain(t), nil
}

// EscalateTicketWithTxHook 与 EscalateTicket 写完全相同的字段，但把工单写入与
// hook 收进同一个事务，供「升级即重开」时同事务复活 sla_states。
// 底层仓储不支持事务钩子时返回 ErrTxCloserUnavailable，不静默降级成只改工单。
func (r *EntRepository) EscalateTicketWithTxHook(
	ctx context.Context, id int, reason string, tenantID int, escalatedBy int, hook TxTicketReopenHook,
) (*Ticket, error) {
	updater, ok := r.repo.(ticket.TransactionalUpdater)
	if !ok {
		return nil, ErrTxCloserUnavailable
	}
	current, err := r.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	updated, err := updater.UpdateWithTxHook(ctx, id, escalateUpdateParams(current), tenantID,
		func(tx *ent.Tx, t *ticket.Ticket) error {
			if hook == nil {
				return nil
			}
			return hook(ctx, tx, r.toDomain(t))
		})
	if err != nil {
		return nil, err
	}
	return r.toDomain(updated), nil
}

func (r *EntRepository) UpdateSLADeadlines(ctx context.Context, id int, responseDeadline, resolutionDeadline *time.Time, slaDefinitionID *int, tenantID int) error {
	return r.repo.UpdateSLADeadlines(ctx, id, responseDeadline, resolutionDeadline, slaDefinitionID, tenantID)
}

// GetSLADefinitionName 按租户读取 SLA 定义名称。
// 定义 ID 来自工单/SLA 状态表，必须带 tenant 谓词，避免跨租户名称泄漏；
// 定义已删除或不属于当前租户时返回空名，由响应侧显示 "-"。
func (r *EntRepository) GetSLADefinitionName(ctx context.Context, tenantID int, definitionID int) (string, error) {
	if r.client == nil || tenantID <= 0 || definitionID <= 0 {
		return "", nil
	}
	sla, err := r.client.SLADefinition.Query().
		Where(sladefinition.ID(definitionID), sladefinition.TenantID(tenantID)).
		Select(sladefinition.FieldName).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("query sla definition name: %w", err)
	}
	return sla.Name, nil
}

// GetUserNamesByIDs 批量读取当前租户内用户显示名（id -> name）。
// 跨租户 ID、非正数 ID 与缺失租户一律不进映射，响应侧会退回显示用户 ID。
func (r *EntRepository) GetUserNamesByIDs(ctx context.Context, tenantID int, ids []int) (map[int]string, error) {
	out := make(map[int]string, len(ids))
	if r.client == nil || tenantID <= 0 || len(ids) == 0 {
		return out, nil
	}
	seen := make(map[int]struct{}, len(ids))
	uniq := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	users, err := r.client.User.Query().
		Where(user.TenantIDEQ(tenantID), user.IDIn(uniq...)).
		Select(user.FieldID, user.FieldName).
		All(ctx)
	if err != nil {
		return out, fmt.Errorf("query user display names: %w", err)
	}
	for _, u := range users {
		out[u.ID] = u.Name
	}
	return out, nil
}

// 注：模板 CRUD 不在本仓储实现——它们唯一所有者是 productionSvc
// （共享层工单服务的模板 CRUD），此前这里的返回伪造数据的 stub 已移除。

func ptrTicketStatus(v ticket.Status) *ticket.Status {
	return &v
}

// RecordTicketWorkflowActionTx 在调用方事务内写入 ticket_workflow_records。
// txc 必须是状态写入所在事务的 ent client：历史记录与业务动作同生共死，
// 另开连接会在回滚时留下「动作没生效但历史已写入」的反向脏数据。
func (r *EntRepository) RecordTicketWorkflowActionTx(
	ctx context.Context, txc *ent.Client, in TicketWorkflowRecordInput,
) error {
	if txc == nil {
		return fmt.Errorf("record ticket workflow action: nil transaction client")
	}
	createdAt := in.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	if _, err := txc.TicketWorkflowRecord.Create().
		SetAction(in.Action).
		SetTicketID(in.TicketID).
		SetOperatorID(in.OperatorID).
		SetTenantID(in.TenantID).
		SetFromStatus(in.FromStatus).
		SetToStatus(in.ToStatus).
		SetReason(in.Reason).
		SetComment(in.Comment).
		SetCreatedAt(createdAt).
		Save(ctx); err != nil {
		return fmt.Errorf("record ticket workflow action: %w", err)
	}
	return nil
}
