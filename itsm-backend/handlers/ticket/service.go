package ticket

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/internal/datascope"
	repoTicket "itsm-backend/repository/ticket"

	"go.uber.org/zap"
)

// ErrTicketInvalidTransition 是工单状态机非法迁移的哨兵错误。
// 与 incident 领域的 ErrIncidentInvalidTransition 对齐：service 层 wrap 后返回，
// handler 层通过 errors.Is 识别并映射为 409 Conflict + BusinessError。
var ErrTicketInvalidTransition = fmt.Errorf("invalid ticket status transition")

// Service handles ticket business logic.
// All operations go through the Repository interface (tenant-isolated).
type Service struct {
	repo          Repository
	productionSvc TicketProductionService
	slaMonitor    TicketSLAMonitor
	logger        *zap.SugaredLogger
	// terminator 在工单进入终态时终止关联 BPMN 流程实例。
	// nil 表示组装根未接线（测试或精简部署）：此时回落到只改状态的旧行为，
	// 但会在日志里显式告警，不静默假装流程已收敛。
	terminator TicketWorkflowTerminator
}

// NewService creates a new ticket service.
func NewService(repo Repository, productionSvc TicketProductionService, slaMonitor TicketSLAMonitor, logger *zap.SugaredLogger) *Service {
	return &Service{repo: repo, productionSvc: productionSvc, slaMonitor: slaMonitor, logger: logger}
}

// SetWorkflowTerminator 注入终态流程终止器。由组装根调用。
//
// 用 setter 而不是加进 NewService 的参数表：NewService 在全仓只有组装根一处调用，
// 但测试替身遍布各包；改签名会让一批只关心别的用例的测试被迫补参，而它们对流程
// 终止毫无兴趣。setter 让「接线」成为显式的一步，漏接线也能在日志里被发现。
func (s *Service) SetWorkflowTerminator(t TicketWorkflowTerminator) *Service {
	s.terminator = t
	return s
}

// ListOptions 承载工单读面上「与身份有关、但不属于筛选条件」的开关。
//
// 为什么需要它：List 已经有一长串位置参数（tenantID、分页、filters、viewerID、
// viewerRole），再接一个 bool 会让调用点出现 `..., currentRole, true` 这种读不出
// 含义的实参，而且下一个开关进来时又得再改一遍签名。改用选项结构后，新增能力
// 是加字段而不是加参数。
type ListOptions struct {
	// CanClaimTicket 表示调用者持有 ticket:assign，因而有资格看见本租户的
	// **未分配**工单（待领取队列）。
	//
	// 这个判定**必须在 handler 层算**：ticket:assign 可能由 m2m 附加角色授予，
	// 而 service 只拿到主角色（c.GetString("role")）。在这里按角色名反推会
	// 静默漏掉附加角色带来的授权——那正是 HasResourcePermission 单角色判定
	// 被替换成 AuthorizeResource 多角色判定的原因。service 只消费结论，
	// 不自己猜。
	CanClaimTicket bool

	// OnlyUnclaimed 表示本次请求**只要**待领取单（前端「待领取」页签）。
	//
	// 与 CanClaimTicket 分开是两个不同的问题：
	//   - CanClaimTicket 是能力（我是坐席、我能接单）；
	//   - OnlyUnclaimed 是意图（这一屏我只要还没人接的单子）。
	// 合成一个开关会让「坐席的默认工单列表」也被塞进未分配单，从而与
	// GetStats 的读数对不上——统计卡片说「待处理 12」，列表里却多出一批
	// 从来没算进去的单子。2026-10-20 生产实测过这类口径分叉，代价是坐席
	// 找不到卡片指向的那批工单。默认列表口径必须与统计严格一致。
	OnlyUnclaimed bool
}

// claimScope 按「角色档位 + 本次意图」解析工单读面范围。
//
// 只有**显式要待领取队列**且确实持有 ticket:assign 时才放宽到含未分配单的档位；
// 默认列表维持 OwnedOrAssigned，与 GetStats/Search/Overdue 保持同一口径。
// 能力不足（无 ticket:assign）时即使请求 unassigned=true 也退回最窄档：
// 看见一堆自己点不动「认领」的单子，比看不见更糟。
//
// 判定逻辑收敛在 datascope.ClaimableScope，避免与工作台 KPI 等读面分叉。
func claimScope(currentRole string, opts ListOptions) datascope.DataScope {
	if !opts.OnlyUnclaimed {
		return datascope.ForTicketReader(currentRole)
	}
	return datascope.ClaimableScope(currentRole, opts.CanClaimTicket)
}

// PauseSLA 暂停工单 SLA 计时，落到 SLA 领域的权威实现。
func (s *Service) PauseSLA(ctx context.Context, tenantID, ticketID int, reason string) error {
	if s.slaMonitor == nil {
		return common.NewBusinessError(common.ServiceUnavailableCode, "SLA 计时服务未接入", "")
	}
	return s.slaMonitor.PauseSLA(ctx, tenantID, "ticket", ticketID, reason)
}

// ResumeSLA 恢复工单 SLA 计时（暂停时长顺延截止时间）。
func (s *Service) ResumeSLA(ctx context.Context, tenantID, ticketID int) error {
	if s.slaMonitor == nil {
		return common.NewBusinessError(common.ServiceUnavailableCode, "SLA 计时服务未接入", "")
	}
	return s.slaMonitor.ResumeSLA(ctx, tenantID, "ticket", ticketID)
}

// Create creates a new ticket.
// Delegates to productionSvc.CreateTicket which handles workflow outbox,
// SLA, notifications, automation rules, and other side effects.
func (s *Service) Create(ctx context.Context, tenantID int, params *CreateParams) (*Ticket, error) {
	s.logger.Infow("Creating ticket", "title", params.Title, "tenant_id", tenantID)

	if params.RequesterID == 0 {
		return nil, common.NewBadRequestError("requester_id is required", nil)
	}
	if params.Priority == "" {
		params.Priority = "medium"
	}
	if params.Type == "" {
		params.Type = "incident"
	}

	// Build the DTO for the production service which owns workflow/SLA/outbox logic.
	req := &dto.CreateTicketRequest{
		Title:                 params.Title,
		Description:           params.Description,
		Type:                  params.Type,
		Priority:              params.Priority,
		RequesterID:           params.RequesterID,
		FormFields:            params.FormFields,
		TagIDs:                params.TagIDs,
		WorkflowDefinitionKey: params.WorkflowDefinitionKey,
	}
	if params.AssigneeID != nil {
		req.AssigneeID = *params.AssigneeID
	}
	if params.TicketTypeID != nil {
		req.TicketTypeID = params.TicketTypeID
	}
	if params.CategoryID != nil {
		req.CategoryID = params.CategoryID
	}
	if params.TemplateID != nil {
		req.TemplateID = params.TemplateID
	}
	if params.ParentTicketID != nil {
		req.ParentTicketID = params.ParentTicketID
	}

	// productionSvc 为 nil 时（单元测试 harness 场景）降级为纯 repo 创建，
	// 跳过工作流/SLA/通知等生产侧副作用——生产装配恒传非 nil。
	if s.productionSvc == nil {
		return s.repo.Create(ctx, params, tenantID)
	}

	created, err := s.productionSvc.CreateTicket(ctx, req, tenantID)
	if err != nil {
		return nil, err
	}

	return productionTicketToTicket(created), nil
}

// productionTicketToTicket 把 productionSvc 的创建结果转为 handler 层实体供响应映射。
// 漏拷的字段会被 TicketResponse 的 omitempty 直接从 API 响应里吞掉
// （ticketTypeId 曾因此从 POST /api/v1/tickets 响应中消失），新增字段必须同步。
func productionTicketToTicket(t *repoTicket.Ticket) *Ticket {
	return &Ticket{
		ID:             t.ID,
		TicketNumber:   t.TicketNumber,
		Title:          t.Title,
		Description:    t.Description,
		Status:         string(t.Status),
		Priority:       string(t.Priority),
		Type:           string(t.Type),
		TicketTypeID:   t.TicketTypeID,
		TicketTypeCode: t.TicketTypeCode,
		TicketTypeName: t.TicketTypeName,
		FormFields:     t.FormFields,
		RequesterID:    t.RequesterID,
		AssigneeID:     t.AssigneeID,
		TenantID:       t.TenantID,
		Version:        t.Version,
		CreatedAt:      t.CreatedAt,
		UpdatedAt:      t.UpdatedAt,
	}
}

// Get retrieves a ticket by ID.
func (s *Service) Get(ctx context.Context, id int, tenantID int) (*Ticket, error) {
	return s.repo.GetByID(ctx, id, tenantID)
}

// GetByNumber retrieves a ticket by its business ticket number (e.g. TKT-202609-000010).
// 用于让 GET /api/v1/tickets/:id 同时支持数字 ID 与业务工单号。
func (s *Service) GetByNumber(ctx context.Context, ticketNumber string, tenantID int) (*Ticket, error) {
	return s.repo.GetByNumber(ctx, ticketNumber, tenantID)
}

// dataScopeForRole 返回某角色在工单读取上的行级数据范围。
// 判定已收敛到 datascope.ForTicketReader，工作台 KPI 与工单列表/统计共用同一规则。
func dataScopeForRole(currentRole string) datascope.DataScope {
	return datascope.ForTicketReader(currentRole)
}

// List lists tickets with pagination and filtering.
func (s *Service) List(ctx context.Context, tenantID int, page, size int, filters map[string]interface{}, currentUserID int, currentRole string, opts ListOptions) ([]*Ticket, int, error) {
	return s.repo.List(ctx, tenantID, page, size, filters, claimScope(currentRole, opts), currentUserID)
}

// LoadUserNames 批量投影用户显示名，供响应里的 requesterName/assigneeName 使用。
// 姓名只是展示增强：查询失败返回空映射，让响应退回用户 ID，而不是整页报错。
func (s *Service) LoadUserNames(ctx context.Context, tenantID int, ids []int) map[int]string {
	if s.repo == nil {
		return map[int]string{}
	}
	names, err := s.repo.GetUserNamesByIDs(ctx, tenantID, ids)
	if err != nil {
		s.logger.Warnw("加载用户显示名失败", "tenant_id", tenantID, "error", err)
		return map[int]string{}
	}
	return names
}

// Update updates a ticket.
// 写路径行级校验——写权限 ⊆ 读权限，普通角色仅可修改
// 本人创建或受理的工单（datascope.CanWriteResource）。
func (s *Service) Update(ctx context.Context, tenantID int, id int, params *UpdateParams, actorID int, actorRole string) (*Ticket, error) {
	// Fetch current ticket to get version for optimistic locking
	current, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
		return nil, common.NewForbiddenError("无权限修改该工单：仅创建人、受理人或管理员可操作")
	}
	if params.Version == 0 {
		params.Version = current.Version
	}
	if params.Status != nil && !common.IsValidTicketStatusTransition(current.Status, *params.Status) {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to '%s'", ErrTicketInvalidTransition, current.Status, *params.Status))
	}
	// params.AssigneeID 可指向任意租户的用户，必须由 productionSvc 做同租户校验。
	if params.AssigneeID != nil && *params.AssigneeID > 0 && s.productionSvc != nil {
		if err := s.productionSvc.ValidateAssignee(ctx, *params.AssigneeID, tenantID); err != nil {
			return nil, err
		}
	}
	// 分类同理，且 ticket.category_id 没有外键约束，他租主键会被 DB 照单全收。
	// 0 是「清空分类」的语义（repository.Update 走 ClearCategoryID），不需要校验归属。
	if params.CategoryID != nil && *params.CategoryID > 0 && s.productionSvc != nil {
		if err := s.productionSvc.ValidateCategory(ctx, *params.CategoryID, tenantID); err != nil {
			return nil, err
		}
	}

	// PATCH 语义下客户端常回传整个表单。未变化的字段必须从落库参数里摘掉：
	// 仓储对 status 无条件 SetStatus 并重置 resolved_at/closed_at，回传当前状态
	// 会把已解决工单的解决时间改成此刻；全量无变化时更应直接返回，不推进 version。
	if !params.ReplaceTags {
		params = dropUnchangedUpdateParams(params, current)
		// 版本不一致时不能短路：无变化的载荷同样要返回 409，否则过期客户端
		// 可以用一次空更新「成功」掩盖自己读到的是旧数据。
		if isNoChangeUpdate(params) && params.Version == current.Version {
			return current, nil
		}
	}

	updated, err := s.applyUpdate(ctx, current, params, tenantID, actorID)
	if err != nil {
		return nil, fmt.Errorf("update ticket: %w", err)
	}
	return updated, nil
}

// applyUpdate 是 Update 的写面执行者：按「本次是否改变了工单状态」分派到
// 与其它生命周期入口**同一条**收敛路径。
//
// 为什么必须分派而不是一律 repo.Update：本入口（PUT /api/v1/tickets/:id）会把
// status 字段随表单一起提交，前端详情页编辑表单（TicketDetail → TicketApi.updateTicket）
// 与看板拖拽（TicketKanban.handleStatusChange）都在用它。因此「解决 / 重开 / 关闭」
// 三个业务动作在这里有第二个可达入口。此前该入口只改工单行，权威事实全部失联：
//
//   - 重开（resolved → open/in_progress）：sla_states 停留 met/breached 且
//     resolved_at 非空 → FindOverdueAggregateIDs 只扫 status=active，该工单永久退出
//     逾期列表与看板分母；下一次解决还会被 RecordResolutionInTx 的「已 resolved
//     幂等早退」吞掉，SLA 计时彻底失联。
//   - 解决（→ resolved）：sla_states 停留 active，解决后的工单仍被逾期扫描
//     当作未解决计入分母。
//   - 关闭（→ closed）：BPMN 流程实例不被终止、遗留待办不被取消——这正是 F1
//     （「工单已关闭却不断冒出新待办」）的同构形态，ebc01a701 修过
//     /close 与 /status 两个入口，本入口被漏掉。
//
// 不变式：**同一业务动作的多条路径必须对称**。收敛点落在 service 层而不是
// 某个 handler，因为写 status 的入口不止一个，逐个补必漏。
//
// 状态未变化时直接回落普通 Update：普通字段（标题 / 优先级 / 分类等）的更新
// 不需要事务钩子，走轻量路径即可。
func (s *Service) applyUpdate(
	ctx context.Context, current *Ticket, params *UpdateParams, tenantID int, actorID int,
) (*Ticket, error) {
	if params.Status == nil || *params.Status == current.Status {
		return s.repo.Update(ctx, current.ID, params, tenantID)
	}

	// 生命周期分派统一走 TxTicketLifecycleUpdater：保全同请求提交的全部字段，
	// 且 CAS 用客户端提交的 version（与旧 repo.Update 同语义）——
	// status-only 钩子会丢弃 title/priority 等字段，传 current.Version 会让
	// stale 客户端静默覆盖别人的写入。
	updater, supportsHook := s.repo.(TxTicketLifecycleUpdater)
	if !supportsHook {
		s.logger.Warnw("工单生命周期更新缺少事务钩子能力，回落普通更新（SLA/流程不收口）",
			"ticket_id", current.ID, "tenant_id", tenantID, "status", *params.Status)
		return s.repo.Update(ctx, current.ID, params, tenantID)
	}

	switch {
	case *params.Status == common.TicketStatusClosed:
		// 关闭：字段写入与「终止关联 BPMN 流程实例」同事务（与 UpdateStatus(closed)、
		// CloseTicket 同源），并在同一事务补写 close 历史记录（QA-0439）。
		return updater.UpdateTicketWithTxHook(ctx, current.ID, params, tenantID,
			func(ctx context.Context, txc *ent.Tx, updated *Ticket) error {
				if err := s.recordWorkflowActionTx(ctx, txc.Client(), TicketWorkflowRecordInput{
					TicketID: current.ID, TenantID: tenantID, OperatorID: actorID,
					Action:     string(dto.WorkflowActionClose),
					FromStatus: current.Status, ToStatus: "closed",
				}); err != nil {
					return err
				}
				if err := s.terminateWorkflowTx(ctx, txc, updated, tenantID, actorID, "工单更新为关闭"); err != nil {
					return err
				}
				// 关闭同样是无计时终态：approved → closed 等未经过 resolved 的路径
				// 也必须同事务收口 SLA（已收口的 resolved → closed 幂等跳过）。
				return s.settleTerminalSLATx(ctx, txc.Client(), tenantID, current.ID)
			})
	case *params.Status == common.TicketStatusResolved:
		// 解决：字段写入与 SLA 收口同事务（与 /resolve、UpdateStatus(resolved) 同源），
		// 同一事务补写 resolve 历史记录（QA-0439）。
		recorder, hasRecorder := s.slaMonitor.(TicketSLAResolutionRecorder)
		if params.Resolution == nil && current.Resolution != nil {
			// 客户端未重新提交解决方案时保留既有值，与 status-only 钩子行为一致。
			params.Resolution = current.Resolution
		}
		if !hasRecorder {
			s.logger.Warnw("工单更新未回写 SLA：组装根未注入 TicketSLAResolutionRecorder，sla_states 会停留在 active",
				"ticket_id", current.ID, "tenant_id", tenantID)
		}
		return updater.UpdateTicketWithTxHook(ctx, current.ID, params, tenantID,
			func(ctx context.Context, tx *ent.Tx, updated *Ticket) error {
				at := time.Now()
				if updated.ResolvedAt != nil {
					at = *updated.ResolvedAt
				}
				resolution := ""
				if params.Resolution != nil {
					resolution = *params.Resolution
				}
				if err := s.recordWorkflowActionTx(ctx, tx.Client(), TicketWorkflowRecordInput{
					TicketID: current.ID, TenantID: tenantID, OperatorID: actorID,
					Action:     string(dto.WorkflowActionResolve),
					FromStatus: current.Status, ToStatus: "resolved",
					Comment: resolution, CreatedAt: at,
				}); err != nil {
					return err
				}
				if !hasRecorder {
					return nil
				}
				return recorder.RecordResolutionTx(ctx, tx, tenantID, current.ID, at)
			})
	case isTicketReopen(current.Status, *params.Status):
		// 重开：字段写入与 SLA 重新激活同事务（与 UpdateStatus(open)、
		// /tickets/workflow/reopen 同源）。
		recorder, hasRecorder := s.slaMonitor.(TicketSLAReopenRecorder)
		if hasRecorder {
			return updater.UpdateTicketWithTxHook(ctx, current.ID, params, tenantID,
				func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
					return recorder.ReopenTx(ctx, tx, tenantID, current.ID)
				})
		}
		s.logger.Warnw("工单重开未回写 SLA：缺少事务重开记录器，sla_states 会停留在已收口状态",
			"ticket_id", current.ID, "tenant_id", tenantID, "status", *params.Status)
	case isTicketTerminalStatus(*params.Status):
		// 取消 / 拒绝是无计时终态：状态写入与 SLA 收口同事务（含退出 pending 时
		// 已自动暂停的 SLA），否则终态工单的 sla_states 永久停留 active/paused。
		return updater.UpdateTicketWithTxHook(ctx, current.ID, params, tenantID,
			func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
				return s.settleTerminalSLATx(ctx, tx.Client(), tenantID, current.ID)
			})
	}

	// pending 联动：进入 pending 自动暂停、退出 pending 到在办态恢复自动暂停，
	// 与工单字段写入同事务，失败则整笔状态变更回滚。
	if hook := s.pendingLifecycleHook(tenantID, current.ID, current.Status, *params.Status); hook != nil {
		updater, supportsHook := s.repo.(TxTicketLifecycleUpdater)
		if supportsHook {
			return updater.UpdateTicketWithTxHook(ctx, current.ID, params, tenantID, hook)
		}
		s.logger.Warnw("工单状态变更缺少事务钩子：pending SLA 联动未生效",
			"ticket_id", current.ID, "tenant_id", tenantID, "status", *params.Status)
	}
	// 其余状态（new / assigned / cancelled / rejected / approved）
	// 不涉及 SLA 收口与流程终止，走普通更新（同样带完整字段与客户端 version）。
	return s.repo.Update(ctx, current.ID, params, tenantID)
}

// pendingLifecycleHook 返回 pending 进入/退出时与工单写入同事务的 SLA 联动钩子。
// 只恢复由 pending 自动暂停的计时，不提前解除人工暂停，也不复活终态计时。
func (s *Service) pendingLifecycleHook(tenantID, ticketID int, current, next string) TxTicketLifecycleHook {
	hooks, ok := s.slaMonitor.(TicketSLAPendingHooks)
	if !ok {
		return nil
	}
	switch {
	case next == common.TicketStatusPending && current != common.TicketStatusPending:
		return func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
			return hooks.PausePendingTx(ctx, tx, tenantID, ticketID, PendingSLAReason)
		}
	case current == common.TicketStatusPending && (next == common.TicketStatusInProgress || next == common.TicketStatusOpen):
		return func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
			return hooks.ResumePendingTx(ctx, tx, tenantID, ticketID, PendingSLAReason)
		}
	}
	return nil
}

// terminateWorkflowTx 在已开启的事务内终止关联流程实例；未接线终止器时
// 显式告警（不静默），回落语义与 closeWithWorkflowTermination 一致。
func (s *Service) terminateWorkflowTx(
	ctx context.Context, txc *ent.Tx, updated *Ticket, tenantID, actorID int, reason string,
) error {
	if s.terminator == nil {
		s.logger.Warnw("工单关闭未触发流程收口：组装根未注入 TicketWorkflowTerminator，"+
			"工单已置 closed 但关联 BPMN 实例可能仍在运行（F1 分叉）",
			"ticket_id", updated.ID, "tenant_id", tenantID)
		return nil
	}
	// 把事务 client 原样交给终止器：它必须在这同一个事务里读写流程实例表。
	return s.terminator.TerminateTicketWorkflowTx(ctx, txc.Client(), tenantID, actorID, updated.ID, reason)
}

// dropUnchangedUpdateParams 把与当前值相同的字段置空，只让真正的变化落库。
func dropUnchangedUpdateParams(params *UpdateParams, current *Ticket) *UpdateParams {
	if params.Title != nil && *params.Title == current.Title {
		params.Title = nil
	}
	if params.Description != nil && *params.Description == current.Description {
		params.Description = nil
	}
	if params.Status != nil && *params.Status == current.Status {
		params.Status = nil
	}
	if params.Priority != nil && *params.Priority == current.Priority {
		params.Priority = nil
	}
	if params.Type != nil && *params.Type == current.Type {
		params.Type = nil
	}
	if params.AssigneeID != nil && assigneeIDValue(current.AssigneeID) == *params.AssigneeID {
		params.AssigneeID = nil
	}
	if params.CategoryID != nil && categoryIDValue(current.CategoryID) == *params.CategoryID {
		params.CategoryID = nil
	}
	if params.Resolution != nil && current.Resolution != nil && *params.Resolution == *current.Resolution {
		params.Resolution = nil
	}
	if params.FormFields != nil && formFieldsEqual(*params.FormFields, current.FormFields) {
		params.FormFields = nil
	}
	return params
}

func isNoChangeUpdate(params *UpdateParams) bool {
	return params.Title == nil && params.Description == nil && params.Status == nil &&
		params.Priority == nil && params.Type == nil && params.AssigneeID == nil &&
		params.CategoryID == nil && params.Resolution == nil && params.FormFields == nil &&
		!params.ReplaceTags && len(params.TagIDs) == 0
}

func categoryIDValue(id *int) int {
	if id == nil {
		return 0
	}
	return *id
}

func assigneeIDValue(id *int) int {
	if id == nil {
		return 0
	}
	return *id
}

func formFieldsEqual(a, b map[string]interface{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || !reflect.DeepEqual(av, bv) {
			return false
		}
	}
	return true
}

// Delete soft-deletes a ticket.
// 删除同样受行级写权限约束，不能只校验租户隔离。
func (s *Service) Delete(ctx context.Context, id int, tenantID int, actorID int, actorRole string) error {
	current, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
		return common.NewForbiddenError("无权限删除该工单：仅创建人、受理人或管理员可操作")
	}
	return s.repo.Delete(ctx, id, tenantID)
}

// batchDeleteAffectedCounter 是可选窄接口：只有真正暴露受影响行数的仓储才能
// 支撑「批量删除成功」这一反馈。单测 mock / 旧装配不支持时保持旧语义，避免
// 为了可观测性给所有仓储实现强加签名变更。
type batchDeleteAffectedCounter interface {
	BatchDeleteWithCount(ctx context.Context, ids []int, tenantID int) (int, error)
}

// BatchDelete deletes multiple tickets.
// 逐单行级校验，任一单据无权限则整体拒绝（全有或全无），
// 避免批量接口被用来越权删除他人工单。
//
// QA-0322：仓储 UPDATE 带租户/软删谓词会静默跳过不属于本租户、不存在或
// 已删除的 ID。若只丢弃 affected rows，handler 会把 len(ids) 当作
// deletedCount 报给客户端——API 200 但数据库只删了一部分。这里以真实
// 落库行数为准：少于请求行数即 409，文案直接告诉管理员刷新并核对归属。
func (s *Service) BatchDelete(ctx context.Context, ids []int, tenantID int, actorID int, actorRole string) error {
	if !datascope.IsDataScopeAllRole(actorRole) {
		for _, id := range ids {
			current, err := s.repo.GetByID(ctx, id, tenantID)
			if err != nil {
				return err
			}
			if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
				return common.NewForbiddenError(fmt.Sprintf("无权限删除工单 %d：仅创建人、受理人或管理员可操作", id))
			}
		}
	}
	if counter, ok := s.repo.(batchDeleteAffectedCounter); ok {
		deleted, err := counter.BatchDeleteWithCount(ctx, ids, tenantID)
		if err != nil {
			return err
		}
		if deleted != len(ids) {
			return common.NewStateConflictError(
				fmt.Sprintf("批量删除未完成：请求 %d 条，实际删除 %d 条；请刷新后核对工单是否属于当前租户或已被删除", len(ids), deleted),
				"",
			)
		}
		return nil
	}
	return s.repo.BatchDelete(ctx, ids, tenantID)
}

// AssignTicket assigns a ticket to a user.
// productionSvc 为 nil（仅单测 harness）时退回裸 repo，同租户/状态机/CAS/副作用校验一并跳过。
func (s *Service) AssignTicket(ctx context.Context, ticketID int, assigneeID int, tenantID int) (*Ticket, error) {
	if s.productionSvc == nil {
		return s.repo.AssignTicket(ctx, ticketID, assigneeID, tenantID)
	}
	updated, err := s.productionSvc.AssignTicket(ctx, ticketID, assigneeID, tenantID)
	if err != nil {
		return nil, err
	}
	return productionTicketToTicket(updated), nil
}

// AssignTicketWithActor 是 HTTP 分配入口使用的变体：带上真实操作人，
// 让「工单分配 + BPMN 当前作业待办推进」在同一事务内完成。
//
// 保留不带 actor 的 AssignTicket 给既有调用方（含单测夹具与批量分配路径）；
// 没有操作人身份时引擎无法校验任务归属，不应伪造系统身份去推进流程。
func (s *Service) AssignTicketWithActor(ctx context.Context, ticketID int, assigneeID int, tenantID int, actorID int) (*Ticket, error) {
	if s.productionSvc == nil {
		return s.repo.AssignTicket(ctx, ticketID, assigneeID, tenantID)
	}
	updated, err := s.productionSvc.AssignTicketWithWorkflowAdvance(ctx, ticketID, assigneeID, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	return productionTicketToTicket(updated), nil
}

// EscalateTicket escalates a ticket.
// 升级是生命周期写操作，与 Update/Delete 同风险面——行级校验
// 写权限 ⊆ 读权限（普通角色仅创建人/受理人/管理员）。
func (s *Service) EscalateTicket(ctx context.Context, ticketID int, reason string, tenantID int, escalatedBy int, actorRole string) (*Ticket, error) {
	current, err := s.lifecycleGuard(ctx, ticketID, escalatedBy, actorRole, tenantID, "升级")
	if err != nil {
		return nil, err
	}
	if !common.IsValidTicketStatusTransition(current.Status, "in_progress") {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to 'in_progress'", ErrTicketInvalidTransition, current.Status))
	}
	// 升级把状态写成 in_progress，仓储对该状态一律 ClearResolvedAt —— 对已解决工单
	// 而言升级就是一次重开，必须与 PUT /tickets/:id/status、/tickets/workflow/reopen
	// 同源：状态写入与 SLA 复活/重算同事务。
	//
	// QA-0439 复验：escalate 是生命周期关键动作，历史记录（workflow_records）同样
	// 必须落在 HTTP 实际链路的状态事务内——此前补写只在 internal/services 版本，
	// HTTP 链路直达 repo，真实升级在 /history 里完全不可见。
	reopen := isTicketReopen(current.Status, "in_progress")
	reprice, hasReprice := s.slaMonitor.(TicketSLAEscalationRecorder)
	recorder, hasReopen := s.slaMonitor.(TicketSLAReopenRecorder)
	if escalator, supportsHook := s.repo.(TxTicketEscalater); supportsHook {
		if reopen && !hasReprice && !hasReopen {
			s.logger.Warnw("工单升级重开未回写 SLA：缺少事务升级记录器，sla_states 会停留在已收口状态",
				"ticket_id", ticketID, "tenant_id", tenantID)
		}
		return escalator.EscalateTicketWithTxHook(ctx, ticketID, reason, tenantID, escalatedBy,
			func(ctx context.Context, tx *ent.Tx, updated *Ticket) error {
				if err := s.recordWorkflowActionTx(ctx, tx.Client(), TicketWorkflowRecordInput{
					TicketID: ticketID, TenantID: tenantID, OperatorID: escalatedBy,
					Action:     string(dto.WorkflowActionEscalate),
					FromStatus: current.Status, ToStatus: updated.Status, Reason: reason,
				}); err != nil {
					return err
				}
				// QA-0461：从 pending 升级会强制把状态写回 in_progress（离开等待态），
				// 与 PUT /status、PUT /:id 的 pending 退出同源：先在同一事务内恢复
				// 由 pending 触发的自动暂停（只解除 auto:pending，不动人工暂停），
				// 再按新优先级重算截止时间，避免「工单在办、SLA 停表」的半截事实。
				if pendingHook := s.pendingLifecycleHook(tenantID, ticketID, current.Status, updated.Status); pendingHook != nil {
					if err := pendingHook(ctx, tx, updated); err != nil {
						return err
					}
				}
				// 重开复活沿用既有 TicketSLAReopenRecorder 钩子（含其失败注入与回滚语义），
				// 重算只负责按新优先级从原始起算时间重定截止时间。
				if reopen && hasReopen {
					if err := recorder.ReopenTx(ctx, tx, tenantID, ticketID); err != nil {
						return err
					}
				}
				if hasReprice {
					nextPriority := updated.Priority
					if nextPriority == "" {
						nextPriority = current.Priority
					}
					return reprice.EscalateRepriceTx(ctx, tx, tenantID, ticketID, nextPriority, updated.Type, false)
				}
				return nil
			})
	}
	if reopen {
		s.logger.Warnw("工单升级重开未回写 SLA：缺少事务升级钩子或记录器，sla_states 会停留在已收口状态",
			"ticket_id", ticketID, "tenant_id", tenantID)
	}
	return s.repo.EscalateTicket(ctx, ticketID, reason, tenantID, escalatedBy)
}

// ResolveTicket resolves a ticket with a resolution note.
// 生命周期写操作做行级校验，不能只校验租户隔离。
func (s *Service) ResolveTicket(ctx context.Context, ticketID int, resolution string, tenantID int, actorID int, actorRole string) (*Ticket, error) {
	current, err := s.lifecycleGuard(ctx, ticketID, actorID, actorRole, tenantID, "解决")
	if err != nil {
		return nil, err
	}
	if current.Status == common.TicketStatusResolved {
		return nil, common.NewBusinessError(common.ConflictCode, "工单已解决，请勿重复操作", "")
	}
	if !common.IsValidTicketStatusTransition(current.Status, "resolved") {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to 'resolved'", ErrTicketInvalidTransition, current.Status))
	}
	resolver, supportsHook := s.repo.(TxTicketResolver)
	recorder, hasRecorder := s.slaMonitor.(TicketSLAResolutionRecorder)
	if supportsHook {
		if !hasRecorder {
			s.logger.Warnw("工单解决未回写 SLA：组装根未注入 TicketSLAResolutionRecorder，sla_states 会停留在 active",
				"ticket_id", ticketID, "tenant_id", tenantID)
		}
		return resolver.ResolveTicketWithTxHook(ctx, ticketID, current.Version, tenantID, resolution,
			func(ctx context.Context, tx *ent.Tx, updated *Ticket) error {
				at := time.Now()
				if updated.ResolvedAt != nil {
					at = *updated.ResolvedAt
				}
				if err := s.recordWorkflowActionTx(ctx, tx.Client(), TicketWorkflowRecordInput{
					TicketID: ticketID, TenantID: tenantID, OperatorID: actorID,
					Action:     string(dto.WorkflowActionResolve),
					FromStatus: current.Status, ToStatus: "resolved",
					Comment: resolution, CreatedAt: at,
				}); err != nil {
					return err
				}
				if !hasRecorder {
					return nil
				}
				return recorder.RecordResolutionTx(ctx, tx, tenantID, ticketID, at)
			})
	}
	if !hasRecorder {
		s.logger.Warnw("工单解决未回写 SLA：组装根未注入 TicketSLAResolutionRecorder，sla_states 会停留在 active",
			"ticket_id", ticketID, "tenant_id", tenantID)
	}
	return s.repo.ResolveTicket(ctx, ticketID, resolution, tenantID)
}

// recordWorkflowActionTx 在状态写入同一事务内补写 ticket_workflow_records。
// 仓储未实现 TxTicketWorkflowRecorder（仅测试替身）时显式告警并跳过——生产装配的
// EntRepository 恒实现该窄接口。写入失败返回错误，由事务回滚保证「动作与历史」同生共死。
func (s *Service) recordWorkflowActionTx(ctx context.Context, txc *ent.Client, in TicketWorkflowRecordInput) error {
	recorder, ok := s.repo.(TxTicketWorkflowRecorder)
	if !ok {
		s.logger.Warnw("工单生命周期动作未写入历史：仓储不支持事务记录器",
			"ticket_id", in.TicketID, "action", in.Action)
		return nil
	}
	return recorder.RecordTicketWorkflowActionTx(ctx, txc, in)
}

// isTicketReopen 判定是否为「已解决工单回到在办态」的重开动作。
// 状态机允许 resolved -> open / in_progress（见 common.ticketStatusTransitions）；
// 这两条都清工单 resolved_at/closed_at，必须同步恢复权威 SLA 计时。
func isTicketReopen(current, next string) bool {
	if next != common.TicketStatusOpen && next != common.TicketStatusInProgress {
		return false
	}
	// resolved → 重开与 rejected → 重新受理同构：两者进入时都已把 SLA 收口
	// （resolved 走解决事务、rejected 走终态收口），回到在办态必须同事务复活计时。
	return current == common.TicketStatusResolved || current == common.TicketStatusRejected
}

// isTicketTerminalStatus 判断目标状态是否属于「不再计时」的终态。
// resolved 由解决分支单独收口；closed 继承 resolved 的收口（并从 approved 关闭时补收口）；
// cancelled / rejected 走终态收口。
func isTicketTerminalStatus(status string) bool {
	return status == common.TicketStatusCancelled || status == common.TicketStatusRejected
}

// settleTerminalSLATx 在调用方事务内收口终态工单的 SLA（resolved_at + met/breached
// + 清内联暂停标记）。未注入终态记录器时显式告警而非静默——与解决/重开钩子同口径。
func (s *Service) settleTerminalSLATx(ctx context.Context, txc *ent.Client, tenantID, ticketID int) error {
	recorder, ok := s.slaMonitor.(TicketSLATerminalRecorder)
	if !ok {
		s.logger.Warnw("工单进入终态未收口 SLA：缺少终态记录器，sla_states 会停留在 active/paused",
			"ticket_id", ticketID, "tenant_id", tenantID)
		return nil
	}
	return recorder.SettleTerminalTx(ctx, txc, tenantID, ticketID, time.Now())
}

// CloseTicket closes a ticket.
// 生命周期写操作做行级校验，不能只校验租户隔离。
//
// 关闭是业务终态，必须与「终止关联 BPMN 流程实例」同事务：详情页的
// `/tickets/workflow/close` 早已如此，但列表页与 `PUT /tickets/:id/status` 走的是
// 本包，原先只改状态，留下 running 实例与活跃待办，用户完成待办后引擎继续推进
// （ticket_general_flow 的「升级处理」还是回环），于是"关掉的工单不断冒出新待办"。
// 收敛点放在这里而不是某个 handler，是因为写 closed 的入口有多个，逐个补必漏。
func (s *Service) CloseTicket(ctx context.Context, ticketID int, tenantID int, actorID int, actorRole string) (*Ticket, error) {
	current, err := s.lifecycleGuard(ctx, ticketID, actorID, actorRole, tenantID, "关闭")
	if err != nil {
		return nil, err
	}
	if current.Status == common.TicketStatusClosed {
		return nil, common.NewBusinessError(common.ConflictCode, "工单已关闭，请勿重复操作", "")
	}
	if !common.IsValidTicketStatusTransition(current.Status, "closed") {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to 'closed'", ErrTicketInvalidTransition, current.Status))
	}
	return s.closeWithWorkflowTermination(ctx, current, tenantID, actorID, "工单关闭")
}

// closeWithWorkflowTermination 是「写 closed + 终止流程」的唯一实现。
//
// 三态：
//   - 仓储不支持事务钩子 → 回落到只改状态，并 Warnw（不静默：静默降级正是 F1 成因）；
//   - 未接线终止器 → 同上（测试/精简部署），Warnw 说明流程未收口；
//   - 已接线 → 同事务写入 + 终止，任一失败整体回滚。
func (s *Service) closeWithWorkflowTermination(
	ctx context.Context, current *Ticket, tenantID, actorID int, reason string,
) (*Ticket, error) {
	closer, supportsHook := s.repo.(TxTicketCloser)
	if !supportsHook {
		if s.terminator == nil {
			s.logger.Warnw("工单关闭未触发流程收口：组装根未注入 TicketWorkflowTerminator，"+
				"工单已置 closed 但关联 BPMN 实例可能仍在运行（F1 分叉）",
				"ticket_id", current.ID, "tenant_id", tenantID)
		} else {
			s.logger.Warnw("工单关闭未触发流程收口：仓储不支持事务钩子，无法与状态写入同事务",
				"ticket_id", current.ID, "tenant_id", tenantID)
		}
		return s.repo.CloseTicket(ctx, current.ID, tenantID)
	}
	if s.terminator == nil {
		s.logger.Warnw("工单关闭未触发流程收口：组装根未注入 TicketWorkflowTerminator，"+
			"工单已置 closed 但关联 BPMN 实例可能仍在运行（F1 分叉）",
			"ticket_id", current.ID, "tenant_id", tenantID)
	}

	hook := func(c context.Context, txc *ent.Client) error {
		// 历史记录（QA-0439）与流程终止都必须在同一事务里写：状态、留痕、流程收口
		// 三者同生共死，避免「已关闭但历史无 close 操作者」的半截事实。
		if err := s.recordWorkflowActionTx(c, txc, TicketWorkflowRecordInput{
			TicketID: current.ID, TenantID: tenantID, OperatorID: actorID,
			Action:     string(dto.WorkflowActionClose),
			FromStatus: current.Status, ToStatus: "closed", Reason: reason,
		}); err != nil {
			return err
		}
		if s.terminator != nil {
			// 把事务 client 原样交给终止器：它必须在这同一个事务里读写流程实例表，
			// 否则「状态回滚、实例已终止」是反方向的脏状态。
			if err := s.terminator.TerminateTicketWorkflowTx(c, txc, tenantID, actorID, current.ID, reason); err != nil {
				return err
			}
		}
		// 关闭是无计时终态：与流程终止同事务收口 SLA（resolved → closed 幂等跳过）。
		return s.settleTerminalSLATx(c, txc, tenantID, current.ID)
	}
	return closer.CloseTicketWithTxHook(ctx, current.ID, current.Version, tenantID, hook)
}

// UpdateStatus updates the status of a ticket.
// 状态流转是生命周期写操作，行级校验对齐 Update/Delete
// （写权限 ⊆ 读权限，普通角色仅创建人/受理人/管理员）。
//
// 目标状态是 closed 时与 CloseTicket 走同一条终态收敛路径：`PUT /tickets/:id/status`
// 是与列表页关闭并列的第三个可达入口，只补 `/close` 会漏掉它。
func (s *Service) UpdateStatus(ctx context.Context, ticketID int, status string, tenantID int, userID int, actorRole string) (*Ticket, error) {
	current, err := s.lifecycleGuard(ctx, ticketID, userID, actorRole, tenantID, "变更状态")
	if err != nil {
		return nil, err
	}
	if !common.IsValidTicketStatusTransition(current.Status, status) {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to '%s'", ErrTicketInvalidTransition, current.Status, status))
	}
	if status == "closed" {
		return s.closeWithWorkflowTermination(ctx, current, tenantID, userID, "工单状态变更为关闭")
	}
	if status == "resolved" {
		// PUT /tickets/:id/status 是写 resolved 的第二个可达入口；必须与 /resolve
		// 共用同一 SLA 收口事务，不能只给其中一条路径打补丁。
		resolver, supportsHook := s.repo.(TxTicketResolver)
		recorder, hasRecorder := s.slaMonitor.(TicketSLAResolutionRecorder)
		if supportsHook {
			resolution := ""
			if current.Resolution != nil {
				resolution = *current.Resolution
			}
			return resolver.ResolveTicketWithTxHook(ctx, ticketID, current.Version, tenantID, resolution,
				func(ctx context.Context, tx *ent.Tx, updated *Ticket) error {
					at := time.Now()
					if updated.ResolvedAt != nil {
						at = *updated.ResolvedAt
					}
					if err := s.recordWorkflowActionTx(ctx, tx.Client(), TicketWorkflowRecordInput{
						TicketID: ticketID, TenantID: tenantID, OperatorID: userID,
						Action:     string(dto.WorkflowActionResolve),
						FromStatus: current.Status, ToStatus: "resolved",
						Comment: resolution, CreatedAt: at,
					}); err != nil {
						return err
					}
					if !hasRecorder {
						return nil
					}
					return recorder.RecordResolutionTx(ctx, tx, tenantID, ticketID, at)
				})
		}
	}
	if isTicketReopen(current.Status, status) {
		// 列表页重开（resolved -> open/in_progress）与 /tickets/workflow/reopen 是
		// 同一业务动作的两个入口；后者已在 r45 回写 SLA，这里必须共用同一事务钩子，
		// 否则重开工单保留 met/breached + resolved_at，永远退出逾期扫描分母。
		reopener, supportsHook := s.repo.(TxTicketReopener)
		recorder, hasRecorder := s.slaMonitor.(TicketSLAReopenRecorder)
		if supportsHook && hasRecorder {
			return reopener.ReopenTicketWithTxHook(ctx, ticketID, current.Version, tenantID, status,
				func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
					return recorder.ReopenTx(ctx, tx, tenantID, ticketID)
				})
		}
		s.logger.Warnw("工单重开未回写 SLA：缺少事务重开钩子或记录器，sla_states 会停留在已收口状态",
			"ticket_id", ticketID, "tenant_id", tenantID, "status", status)
	}
	if isTicketTerminalStatus(status) {
		// 取消 / 拒绝是无计时终态：状态写入与 SLA 收口同事务（含从 pending
		// 退出时已自动暂停的 SLA），与 /tickets/:id 的终态分支同源。
		updater, supportsHook := s.repo.(TxTicketLifecycleUpdater)
		if supportsHook {
			st := status
			return updater.UpdateTicketWithTxHook(ctx, ticketID, &UpdateParams{Status: &st, Version: current.Version}, tenantID,
				func(ctx context.Context, tx *ent.Tx, _ *Ticket) error {
					return s.settleTerminalSLATx(ctx, tx.Client(), tenantID, ticketID)
				})
		}
		s.logger.Warnw("工单状态变更缺少事务钩子：终态 SLA 收口未生效",
			"ticket_id", ticketID, "tenant_id", tenantID, "status", status)
	}
	if hook := s.pendingLifecycleHook(tenantID, ticketID, current.Status, status); hook != nil {
		updater, supportsHook := s.repo.(TxTicketLifecycleUpdater)
		if supportsHook {
			st := status
			return updater.UpdateTicketWithTxHook(ctx, ticketID, &UpdateParams{Status: &st, Version: current.Version}, tenantID, hook)
		}
		s.logger.Warnw("工单状态变更缺少事务钩子：pending SLA 联动未生效",
			"ticket_id", ticketID, "tenant_id", tenantID, "status", status)
	}
	return s.repo.UpdateStatus(ctx, ticketID, status, tenantID)
}

// lifecycleGuard 是 resolve/close/escalate/updateStatus 共用的行级守卫。
// 与 Update/Delete 的 CanWriteResource 校验语义一致：加载单据后校验
// 写权限 ⊆ 读权限，拒绝返回 403 Forbidden AppError。
// 返回加载的单据以避免调用方重复查询（调用方还需要当前状态做状态机校验）。
func (s *Service) lifecycleGuard(ctx context.Context, ticketID, actorID int, actorRole string, tenantID int, action string) (*Ticket, error) {
	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
		return nil, common.NewForbiddenError(fmt.Sprintf("无权限%s该工单：仅创建人、受理人或管理员可操作", action))
	}
	return current, nil
}

// lifecycleError 将状态机哨兵错误映射为 409 BusinessError，
// 与 incident 领域的 lifecycleError 对齐。
func lifecycleError(err error) error {
	if errors.Is(err, ErrTicketInvalidTransition) {
		return common.NewBusinessError(common.ConflictCode, "当前工单状态不允许此操作", "")
	}
	return err
}

// Search searches tickets by keyword.
// currentUserID/currentRole 与 List 同源：关键字搜索只是多一个过滤条件，
// 行级范围必须一致，否则普通角色可借 /tickets/search 读到全租户工单。
func (s *Service) Search(ctx context.Context, keyword string, tenantID int, page, size int, currentUserID int, currentRole string) ([]*Ticket, int, error) {
	return s.repo.Search(ctx, keyword, tenantID, page, size, dataScopeForRole(currentRole), currentUserID)
}

// GetOverdueTickets returns overdue tickets.
// 同 Search：逾期列表是工单列表的过滤视图，沿用同一套 DataScope。
func (s *Service) GetOverdueTickets(ctx context.Context, tenantID int, page, size int, currentUserID int, currentRole string) ([]*Ticket, int, error) {
	return s.repo.FindOverdue(ctx, tenantID, page, size, dataScopeForRole(currentRole), currentUserID)
}

// GetTicketsByAssignee returns tickets assigned to a specific user.
func (s *Service) GetTicketsByAssignee(ctx context.Context, assigneeID int, tenantID int) ([]*Ticket, error) {
	return s.repo.FindByAssignee(ctx, assigneeID, tenantID)
}

// GetStats 返回登录者数据范围内的工单统计，是工单统计的唯一入口。
//
// window 为 nil 时保持旧口径：统计可见范围内全部工单，不带趋势与 SLA 读数
// （工作台卡片依赖这一点，不能在这里塞默认窗口让 KPI 凭空变小）。
// window 非 nil 时计数器、超期数、分布与趋势共用同一个 created_at 窗口，
// 并按租户全量补一份 SLA 达标读数。
func (s *Service) GetStats(ctx context.Context, tenantID int, actorID int, actorRole string, window *repoTicket.StatsWindow) (*TicketStats, error) {
	scope := dataScopeForRole(actorRole)
	stats, err := s.repo.GetStats(ctx, tenantID, scope, actorID, window)
	if err != nil {
		return nil, err
	}
	stats.Scope = StatsScopeLabel(scope)
	stats.Window = StatsWindowEcho(window)
	if window != nil {
		s.attachSLACompliance(ctx, tenantID, *window, stats)
	}
	return stats, nil
}

// attachSLACompliance 补齐窗口内的 SLA 达标读数，失败时保持 nil。
//
// nil 与 0% 必须区分：达标率 0 会被读成「这个租户所有工单都超时」，
// 而计时服务未接入/查询失败是运维问题，前端要显示「不可用」而不是假数字。
func (s *Service) attachSLACompliance(ctx context.Context, tenantID int, window repoTicket.StatsWindow, stats *TicketStats) {
	if s.slaMonitor == nil {
		return
	}
	metrics, err := s.slaMonitor.CalculateSLAMetrics(ctx, tenantID, window.From, window.To)
	if err != nil {
		s.logger.Warnw("计算工单 SLA 达标率失败", "tenant_id", tenantID, "error", err)
		return
	}
	echo := StatsWindowEcho(&window)
	windowDays := 0
	if echo != nil {
		windowDays = echo.Days
	}
	stats.SLA = &TicketSLACompliance{
		ComplianceRate:     metrics.SLACompliance,
		SampledTickets:     metrics.TotalTickets,
		ViolatedTickets:    metrics.ViolatedTickets,
		AvgResponseMinutes: metrics.AvgResponseMinutes,
		AvgResolutionHours: metrics.AvgResolutionHours,
		WindowDays:         windowDays,
		Scope:              SLAScopeTenant,
	}
}

// ExportTickets 导出工单，委派给生产服务层。
//
// viewerID/viewerRole 必须下传：导出与列表共用同一套可见性判定
// （租户 + 软删 + DataScope），漏传会让普通角色导出全租户工单。
func (s *Service) ExportTickets(ctx context.Context, tenantID int, filters map[string]interface{}, format string, viewerID int, viewerRole string) ([]byte, error) {
	if s.productionSvc == nil {
		return nil, common.NewBusinessError(common.ServiceUnavailableCode, "工单导出服务未接入", "")
	}
	return s.productionSvc.ExportTickets(ctx, tenantID, filters, format, viewerID, viewerRole)
}

// ImportTickets 工单导入当前未实现，且本能力没有注册路由（POST /tickets/import
// 会被 /tickets/:id 捕获为 405）。按产品完整性计划「接真实现，或显式 unready
// 且不注册路由」的口径，这里必须返回能力不可用的分类错误：普通 fmt.Errorf 会被
// RespondError 兜底成 500，让客户端把「能力未实现」误判为服务端故障并反复重试。
// 未来若注册路由，必须先在此实现真实导入并同步 authz 预检生成物，不能只放行 5003。
func (s *Service) ImportTickets(ctx context.Context, tenantID int, data []byte, format string) error {
	return common.NewBusinessError(common.ServiceUnavailableCode, "工单导入能力未实现", "")
}

// AssignTickets assigns multiple tickets to a user.
func (s *Service) AssignTickets(ctx context.Context, tenantID int, ticketIDs []int, assigneeID int) error {
	for _, id := range ticketIDs {
		if _, err := s.AssignTicket(ctx, id, assigneeID, tenantID); err != nil {
			return err
		}
	}
	return nil
}

// ==================== 工单模板 ====================
//
// 模板的业务规则与持久化唯一所有者是 productionSvc（共享层工单服务的
// 模板 CRUD，对照 ent TicketTemplate schema）。此前这组方法委托给 Repository
// 层的 stub——CreateTemplate 原样返回入参、GetTemplate 恒 not found，属于
// "伪成功"：前端显示创建/编辑成功，库里实际没有记录，违反"能力未实现必须
// 如实暴露，禁止包装成空成功"的错误语义禁令。现在统一接通真实现；
// productionSvc 为 nil（纯单测 harness）时 fail-closed 报错，不再伪造成功。

// dtoTemplateToDomain 把共享层工单服务返回的 dto.TicketTemplate 转回
// handler 层模板实体，供 normalizeTemplate 统一映射响应。
func dtoTemplateToDomain(t *dto.TicketTemplate) *TicketTemplate {
	if t == nil {
		return nil
	}
	return &TicketTemplate{
		ID:            t.ID,
		Name:          t.Name,
		Description:   t.Description,
		Category:      t.Category,
		Priority:      t.Priority,
		Fields:        t.Fields,
		FormFields:    t.FormFields,
		WorkflowSteps: t.WorkflowSteps,
		IsActive:      t.IsActive != nil && *t.IsActive,
		CreatedAt:     t.CreatedAt,
		UpdatedAt:     t.UpdatedAt,
	}
}

// GetTicketTemplates returns all ticket templates.
func (s *Service) GetTicketTemplates(ctx context.Context, tenantID int) ([]*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	items, err := s.productionSvc.GetTicketTemplates(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	result := make([]*TicketTemplate, 0, len(items))
	for _, item := range items {
		if t, ok := item.(*dto.TicketTemplate); ok {
			result = append(result, dtoTemplateToDomain(t))
		}
	}
	return result, nil
}

// GetTicketTemplate returns a single template.
func (s *Service) GetTicketTemplate(ctx context.Context, tenantID int, templateID int) (*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	t, err := s.productionSvc.GetTicketTemplate(ctx, tenantID, templateID)
	if err != nil {
		return nil, err
	}
	return dtoTemplateToDomain(t), nil
}

// CreateTicketTemplate creates a new template.
func (s *Service) CreateTicketTemplate(ctx context.Context, tenantID int, req *dto.TicketTemplate) (*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	created, err := s.productionSvc.CreateTicketTemplate(ctx, tenantID, req)
	if err != nil {
		return nil, err
	}
	t, ok := created.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("工单模板创建返回类型异常")
	}
	return dtoTemplateToDomain(t), nil
}

// UpdateTicketTemplate updates a template.
func (s *Service) UpdateTicketTemplate(ctx context.Context, tenantID int, templateID int, req *dto.TicketTemplate) (*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	updated, err := s.productionSvc.UpdateTicketTemplate(ctx, tenantID, templateID, req)
	if err != nil {
		return nil, err
	}
	t, ok := updated.(*dto.TicketTemplate)
	if !ok {
		return nil, fmt.Errorf("工单模板更新返回类型异常")
	}
	return dtoTemplateToDomain(t), nil
}

// DeleteTicketTemplate deletes a template.
func (s *Service) DeleteTicketTemplate(ctx context.Context, tenantID int, templateID int) error {
	if s.productionSvc == nil {
		return fmt.Errorf("工单模板服务不可用")
	}
	return s.productionSvc.DeleteTicketTemplate(ctx, tenantID, templateID)
}

// UpdateTicketTemplateStatus enables or disables a template.
func (s *Service) UpdateTicketTemplateStatus(ctx context.Context, tenantID int, templateID int, isActive bool) (*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	t, err := s.productionSvc.UpdateTicketTemplateStatus(ctx, tenantID, templateID, isActive)
	if err != nil {
		return nil, err
	}
	return dtoTemplateToDomain(t), nil
}

// CopyTicketTemplate copies a template with a new name.
func (s *Service) CopyTicketTemplate(ctx context.Context, tenantID int, templateID int, newName string) (*TicketTemplate, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	t, err := s.productionSvc.CopyTicketTemplate(ctx, tenantID, templateID, newName)
	if err != nil {
		return nil, err
	}
	return dtoTemplateToDomain(t), nil
}

// GetTicketTemplateCategories returns template categories.
func (s *Service) GetTicketTemplateCategories(ctx context.Context, tenantID int) ([]string, error) {
	if s.productionSvc == nil {
		return nil, fmt.Errorf("工单模板服务不可用")
	}
	return s.productionSvc.GetTicketTemplateCategories(ctx, tenantID)
}

// GetSubtasks returns child tickets of a parent ticket.
func (s *Service) GetSubtasks(ctx context.Context, parentID int, tenantID int, currentUserID int, currentRole string) ([]*Ticket, int, error) {
	filters := map[string]interface{}{
		"parent_ticket_id": parentID,
	}
	return s.repo.List(ctx, tenantID, 1, 100, filters, datascope.DataScopeOwnedOrAssigned, currentUserID)
}

// CreateSubtask creates a child ticket.
func (s *Service) CreateSubtask(ctx context.Context, tenantID int, parentID int, params *CreateParams) (*Ticket, error) {
	params.ParentTicketID = &parentID
	return s.repo.Create(ctx, params, tenantID)
}

// UpdateSubtask updates a child ticket.
// 子任务写路径同样受行级写权限约束。
func (s *Service) UpdateSubtask(ctx context.Context, tenantID int, subtaskID int, params *UpdateParams, actorID int, actorRole string) (*Ticket, error) {
	// Verify subtask belongs to parent
	current, err := s.repo.GetByID(ctx, subtaskID, tenantID)
	if err != nil {
		return nil, err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
		return nil, common.NewForbiddenError("无权限修改该子任务：仅创建人、受理人或管理员可操作")
	}
	// 修复：原代码比较 *current.ParentTicketID != tenantID —— ParentTicketID 是父工单 ID，
	// 恒不等于 tenantID，导致所有子任务更新都被误判为"不属于父工单"。正确语义是：
	// 仅当该工单不是子任务（无父工单）时拒绝。
	if current.ParentTicketID == nil {
		return nil, common.NewBadRequestError("subtask does not belong to parent", nil)
	}
	if params.Status != nil && !common.IsValidTicketStatusTransition(current.Status, *params.Status) {
		return nil, lifecycleError(fmt.Errorf("%w: from '%s' to '%s'", ErrTicketInvalidTransition, current.Status, *params.Status))
	}
	return s.repo.Update(ctx, subtaskID, params, tenantID)
}

// DeleteSubtask deletes a child ticket.
// 子任务删除同样受行级写权限约束。
func (s *Service) DeleteSubtask(ctx context.Context, subtaskID int, tenantID int, actorID int, actorRole string) error {
	current, err := s.repo.GetByID(ctx, subtaskID, tenantID)
	if err != nil {
		return err
	}
	if !datascope.CanWriteResource(actorID, actorRole, current.RequesterID, current.AssigneeID) {
		return common.NewForbiddenError("无权限删除该子任务：仅创建人、受理人或管理员可操作")
	}
	return s.repo.Delete(ctx, subtaskID, tenantID)
}

// GetTicketSLAInfo 返回工单的 SLA 信息。
//
// 生产装配下委托给 productionSvc：SLA 字段以 sla_states 表为准、缺记录时降级到
// 工单内联字段的规则由该领域唯一实现持有。handler 层此前复制了一份 ad-hoc map，
// 字段会随一侧演进而漏掉（slaDefinitionName / ticketNumber / 剩余时间曾因此丢失）。
//
// productionSvc 为 nil（单元测试或降级装配）时用 repo 构造同一契约，字段必须与
// dto.TicketSLAInfo 保持一致。
func (s *Service) GetTicketSLAInfo(ctx context.Context, ticketID int, tenantID int) (*dto.TicketSLAInfo, error) {
	if s.productionSvc != nil {
		return s.productionSvc.GetTicketSLAInfo(ctx, ticketID, tenantID)
	}

	t, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	info := &dto.TicketSLAInfo{
		TicketID:     t.ID,
		TicketNumber: t.TicketNumber,
		Priority:     t.Priority,
	}

	// 优先从 sla_states 读取
	if s.slaMonitor != nil {
		if slaSt, slaErr := s.slaMonitor.GetSLAState(ctx, tenantID, "ticket", ticketID); slaErr == nil && slaSt != nil {
			info.SLADefinitionID = slaSt.SLADefinitionID
			if !slaSt.ResponseDeadline.IsZero() {
				info.ResponseDeadline = slaSt.ResponseDeadline
			}
			if !slaSt.ResolutionDeadline.IsZero() {
				info.ResolutionDeadline = slaSt.ResolutionDeadline
			}
			if !slaSt.FirstResponseAt.IsZero() {
				info.FirstResponseAt = &slaSt.FirstResponseAt
			}
			if !slaSt.ResolvedAt.IsZero() {
				info.ResolvedAt = &slaSt.ResolvedAt
			}
			if slaSt.Status == "paused" && !slaSt.PausedAt.IsZero() {
				info.Paused = true
				info.PausedAt = slaSt.PausedAt
			}
			s.fillSLAComputedFields(ctx, tenantID, info)
			return info, nil
		}
	}

	// 降级：使用工单内联字段
	if t.SLADefinitionID != nil {
		info.SLADefinitionID = *t.SLADefinitionID
	}
	if t.SLAResponseDeadline != nil {
		info.ResponseDeadline = *t.SLAResponseDeadline
	}
	if t.SLAResolutionDeadline != nil {
		info.ResolutionDeadline = *t.SLAResolutionDeadline
	}
	info.FirstResponseAt = t.FirstResponseAt
	info.ResolvedAt = t.ResolvedAt
	s.fillSLAComputedFields(ctx, tenantID, info)
	return info, nil
}

// fillSLAComputedFields 补齐 SLA 定义名称与响应/解决的剩余分钟数与违约标记。
// 定义名称按租户查询，避免跨租户名称泄漏；定义已删除时留空，由响应显示 "-"。
// 暂停时把计算基准冻结在 PausedAt，剩余时间与后端权威计时一致（QA-0443）。
func (s *Service) fillSLAComputedFields(ctx context.Context, tenantID int, info *dto.TicketSLAInfo) {
	if info.SLADefinitionID > 0 {
		if name, err := s.repo.GetSLADefinitionName(ctx, tenantID, info.SLADefinitionID); err == nil {
			info.SLADefinitionName = name
		} else if s.logger != nil {
			s.logger.Warnw("加载 SLA 定义名称失败", "tenant_id", tenantID, "sla_definition_id", info.SLADefinitionID, "error", err)
		}
	}

	now := time.Now()
	if info.Paused && !info.PausedAt.IsZero() {
		now = info.PausedAt
	}
	if info.FirstResponseAt != nil {
		info.ResponseTimeLeft = 0
		info.IsResponseBreached = false
	} else if !info.ResponseDeadline.IsZero() {
		if now.After(info.ResponseDeadline) {
			info.IsResponseBreached = true
		} else {
			info.ResponseTimeLeft = int(info.ResponseDeadline.Sub(now).Minutes())
		}
	}

	if info.ResolvedAt != nil {
		info.ResolutionTimeLeft = 0
		info.IsResolutionBreached = false
	} else if !info.ResolutionDeadline.IsZero() {
		if now.After(info.ResolutionDeadline) {
			info.IsResolutionBreached = true
		} else {
			info.ResolutionTimeLeft = int(info.ResolutionDeadline.Sub(now).Minutes())
		}
	}
}

// GetTicketActivity retrieves ticket activity log (merged comments, attachments, status changes)
func (s *Service) GetTicketActivity(ctx context.Context, ticketID, tenantID int) ([]map[string]interface{}, error) {
	return s.productionSvc.GetTicketActivity(ctx, ticketID, tenantID)
}
