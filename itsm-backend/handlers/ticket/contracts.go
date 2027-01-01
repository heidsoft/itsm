package ticket

import (
	"context"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	repoTicket "itsm-backend/repository/ticket"
)

// 工单模板 CRUD、导出与 SLA 读面由组合根注入实现。方法集 = handlers/ticket
// 下所有生产文件对 productionSvc / slaMonitor 字段的真实调用并集。
//
// 注意共享层工单服务的 GetTicketSLAInfo 与 CalculateSLAMetrics 返回值
// 已下沉为 dto.TicketSLAInfo / dto.SLAMonitorMetrics（service 侧仅保留别名），
// 因此契约无需引用共享层即可保持签名一致。

type TicketProductionService interface {
	AssignTicket(ctx context.Context, ticketID, assigneeID, tenantID int) (*repoTicket.Ticket, error)
	AssignTicketWithWorkflowAdvance(ctx context.Context, ticketID, assigneeID, tenantID, actorUserID int) (*repoTicket.Ticket, error)
	CopyTicketTemplate(ctx context.Context, tenantID, templateID int, newName string) (*dto.TicketTemplate, error)
	CreateTicket(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) (*repoTicket.Ticket, error)
	CreateTicketTemplate(ctx context.Context, tenantID int, req interface{}) (interface{}, error)
	DeleteTicketTemplate(ctx context.Context, tenantID, templateID int) error
	ExportTickets(ctx context.Context, tenantID int, filters map[string]interface{}, format string, currentUserID int, currentRole string) ([]byte, error)
	GetTicketActivity(ctx context.Context, ticketID, tenantID int) ([]map[string]interface{}, error)
	GetTicketSLAInfo(ctx context.Context, ticketID, tenantID int) (*dto.TicketSLAInfo, error)
	GetTicketTemplate(ctx context.Context, tenantID, templateID int) (*dto.TicketTemplate, error)
	GetTicketTemplateCategories(ctx context.Context, tenantID int) ([]string, error)
	GetTicketTemplates(ctx context.Context, tenantID int) ([]interface{}, error)
	UpdateTicketTemplate(ctx context.Context, tenantID, templateID int, req interface{}) (interface{}, error)
	UpdateTicketTemplateStatus(ctx context.Context, tenantID, templateID int, isActive bool) (*dto.TicketTemplate, error)
	ValidateAssignee(ctx context.Context, assigneeID, tenantID int) error
	ValidateCategory(ctx context.Context, categoryID, tenantID int) error
}

type TicketSLAMonitor interface {
	CalculateSLAMetrics(ctx context.Context, tenantID int, startTime, endTime time.Time) (*dto.SLAMonitorMetrics, error)
	GetSLAState(ctx context.Context, tenantID int, aggregateType string, aggregateID int) (*ent.SLAState, error)
	PauseSLA(ctx context.Context, tenantID int, entityType string, entityID int, reason string) error
	ResumeSLA(ctx context.Context, tenantID int, entityType string, entityID int) error
}

// TicketSLAResolutionRecorder 在工单解决事务内回写 sla_states。
// 独立窄接口让测试替身无需实现整个监控服务；生产装配由 SLAMonitorService 满足。
type TicketSLAResolutionRecorder interface {
	RecordResolutionTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, at time.Time) error
}

// TicketSLATerminalRecorder 在工单进入无计时终态（cancelled / rejected / closed）
// 的事务内收口 sla_states：写 resolved_at 并判定 met/breached，同时清掉内联暂停标记。
// 与 TicketSLAResolutionRecorder 分开：解决路径的既有替身不必被迫实现新方法。
// 收 *ent.Client 是为了同时服务只拿得到 tx.Client() 的关闭钩子；调用方必须传事务绑定 client。
type TicketSLATerminalRecorder interface {
	SettleTerminalTx(ctx context.Context, txc *ent.Client, tenantID, ticketID int, at time.Time) error
}

// TxTicketResolver 把工单写成 resolved 并在同一事务内执行 hook。
// 与 TxTicketCloser 对称：SLA 收口失败必须回滚状态写入，不能留下
// 「工单已解决但 SLA 仍 active」的半截事实。
type TxTicketResolver interface {
	ResolveTicketWithTxHook(ctx context.Context, ticketID int, version int, tenantID int, resolution string, hook TxTicketResolutionHook) (*Ticket, error)
}

// TxTicketResolutionHook 在已提交前的工单更新事务内执行，updated 携带仓储写入的
// 权威 ResolvedAt（而非 handler 的本地 now），确保 SLA 与工单使用同一时间戳。
type TxTicketResolutionHook func(ctx context.Context, tx *ent.Tx, updated *Ticket) error

// PendingSLAReason 是 pending 自动暂停 SLA 的原因标记，与
// internal/services.SLAMonitorService.PendingAutoPauseReason 保持一致。
// 域包不反向依赖 internal/services，故在此定义镜像常量。
const PendingSLAReason = "auto:pending"

// TicketSLAPendingHooks 在工单状态流转事务内联动 pending 自动暂停/恢复。
// 窄接口只暴露 pending 语义，生产装配由 SLAMonitorService 满足。
type TicketSLAPendingHooks interface {
	PausePendingTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, reason string) error
	ResumePendingTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, reason string) error
}

// TicketSLAEscalationRecorder 在升级事务内按新优先级重算 SLA 截止时间。
type TicketSLAEscalationRecorder interface {
	EscalateRepriceTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, escalatedPriority, ticketType string, reopen bool) error
}

// TicketSLAReopenRecorder 在工单重开事务内重新激活 sla_states。
// 与 TicketSLAResolutionRecorder 对称：解决时收口，重开时复原计时。
// 独立窄接口让测试替身无需实现整个监控服务；生产装配由 SLAMonitorService 满足。
type TicketSLAReopenRecorder interface {
	ReopenTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int) error
}

// TxTicketReopener 把工单写成重开态（清 resolved_at/closed_at）并在同一事务内执行 hook。
// 与 TxTicketResolver 对称：只有仓储持有事务边界，SLA 重新激活必须与工单状态写入
// 同生共死——先提交状态再补写 SLA 会留下「工单已重开但 SLA 仍 met」的半截事实。
type TxTicketReopener interface {
	ReopenTicketWithTxHook(ctx context.Context, ticketID int, version int, tenantID int, status string, hook TxTicketReopenHook) (*Ticket, error)
}

// TxTicketEscalater 按升级阶梯改写工单，并在同一事务内执行重开 hook。
// 存在的理由：升级固定把状态写成 in_progress，而仓储对 in_progress 一律
// ClearResolvedAt —— 对已解决工单而言升级**就是一次重开**。仓储边界必须和
// TxTicketReopener 一样持有事务，否则 SLA 复活与工单写入分叉，重开的工单
// 停留在已收口的 sla_states 上。
type TxTicketEscalater interface {
	EscalateTicketWithTxHook(ctx context.Context, ticketID int, reason string, tenantID int, escalatedBy int, hook TxTicketReopenHook) (*Ticket, error)
}

// TxTicketLifecycleUpdater 在一个事务内按完整 UpdateParams 更新工单并执行 hook。
// 供 PUT /tickets/:id 的生命周期分派使用：该入口会把 status 与其余字段
// （title/priority/description/…）一起提交，收敛到状态钩子时必须保全整个字段集，
// 且 CAS 必须用**客户端提交的 version**（旧 repo.Update 语义），否则 stale 客户端
// 可静默覆盖别人的写入、或字段被静默丢弃。
type TxTicketLifecycleUpdater interface {
	UpdateTicketWithTxHook(ctx context.Context, id int, params *UpdateParams, tenantID int, hook TxTicketLifecycleHook) (*Ticket, error)
}

// TxTicketLifecycleHook 在工单更新事务内、字段写入之后、提交之前执行。
// updated 携带仓储写入的权威值（含 ResolvedAt），供 SLA 收口使用。
// 与 TxTicketResolutionHook 签名相同但语义独立：本钩子承载「完整字段集更新」，
// 不与 status-only 路径共享类型，避免误用。
type TxTicketLifecycleHook func(ctx context.Context, tx *ent.Tx, updated *Ticket) error

// TxTicketReopenHook 在重开事务内、状态写入之后、提交之前执行。
type TxTicketReopenHook func(ctx context.Context, tx *ent.Tx, updated *Ticket) error

// TicketWorkflowTerminator 在「工单进入终态」时终止关联的 BPMN 流程实例。
//
// 存在的理由是一条实测出来的分叉：工单有两个可达的关闭入口——详情页走
// `POST /tickets/workflow/close`（内部服务层，同事务终止实例并取消待办），列表页
// 走 `POST /tickets/:id/close`（本包，原先只 `UpdateStatus("closed")`，**完全不碰
// 流程**）。同一条工单在列表页关闭后，实例仍是 running、待办仍然可见；用户再把待办
// 完成掉，引擎沿网关继续 createUserTask（内置 ticket_general_flow 的「升级处理」是
// 回环），于是出现「工单已关闭却不断冒出新的待办」—— 这就是浏览器 QA 的 F1。
// 只改列表查询把待办藏起来是掩耳盗铃：残留任务被完成后仍会复活。
//
// 因此终态收敛必须落在 service 层的**每一个**写 closed 的路径上，而不是某一个
// handler。用窄接口而不是直接依赖服务实现，是为了不让 handlers/ticket 反向依赖
// internal/services（那是层次倒置，且会拖进 BPMN 执行器整条依赖链）。
//
// 语义约定（实现方负责保证）：
//   - 无运行中实例 → nil（幂等，兼容未绑定流程的存量工单）；
//   - 存在未完成的审批节点待办 → 409，绝不代签或绕过职责分离；
//   - 其余 → 终止实例 + 取消遗留待办。
type TicketWorkflowTerminator interface {
	// TerminateTicketWorkflowTx 在调用方已开启的事务内终止流程实例。
	// txc 必须是该事务的 ent client——传 nil 或另开 client 都会失去原子性，
	// 变成「状态回滚了、实例却已终止」的反向分叉。
	TerminateTicketWorkflowTx(ctx context.Context, txc *ent.Client, tenantID, actorUserID, ticketID int, reason string) error
}

// TxTicketCloser 是「把工单写成 closed 且带事务钩子」的窄契约。
//
// 状态写入与流程终止必须同事务，而 ent.Tx 只在 repository 层可见，因此关闭动作本身
// 也得由 repository 承担：hook 在事务内、在状态写入之后执行（与
// repository/ticket.TransactionalUpdater.UpdateWithTxHook 语义一致）。
// 用 hook 而不是让 service 直接开事务，是因为 handlers/ticket 不该持有 *ent.Client。
//
// 不放进 Repository 主接口：那是「工单域的读写全集」，而本能力只在终态收敛时使用；
// 用类型断言按需接线，未接线的仓储（如部分测试替身）仍可编译，走无流程收口的旧行为。
type TxTicketCloser interface {
	// CloseTicketWithTxHook 以 CAS（version 条件）把工单置为 closed，并在同一事务内
	// 执行 hook。hook 返回错误则整体回滚。
	CloseTicketWithTxHook(ctx context.Context, ticketID int, version int, tenantID int, hook TxCloseHook) (*Ticket, error)
}

// TxCloseHook 在已开启的事务内被调用，用于终止关联流程实例。
// 参数是事务内的 ent client（*ent.Client 视图），不是裸 ctx：拿到它才能保证
// 流程终止与工单状态写入同生共死。
type TxCloseHook func(ctx context.Context, txc *ent.Client) error

// TicketWorkflowRecordInput 描述一条工单生命周期动作的历史记录。
// 操作者必须来自认证上下文（handler 传入的 actorID），不得由客户端请求体决定。
type TicketWorkflowRecordInput struct {
	TicketID   int
	TenantID   int
	OperatorID int
	Action     string
	FromStatus string
	ToStatus   string
	Reason     string
	Comment    string
	CreatedAt  time.Time
}

// TxTicketWorkflowRecorder 在调用方事务内写入 ticket_workflow_records（工单历史第一事实源）。
//
// 存在的理由（QA-0439 复验三项 FAIL）：handlers/ticket 的 /resolve、/close、/escalate
// 与 PUT /status、PUT /tickets/:id 都只改工单行，不落 workflow_records；而
// GET /tickets/:id/history 以 records 为第一事实源、字段合成仅兜底，于是：
//   - 真实 escalate 不入历史（写侧补写只在 internal/services 的版本里，HTTP 链路不经过它）；
//   - resolved/closed 只剩无操作者的合成条目（uid=0、userName 空）；
//   - 前端只能显示「系统」，审计证据链断裂。
//
// 用事务内钩子而不是提交后补写：状态写入与历史记录同生共死，杜绝「动作成功但无留痕」
// 与「留痕成功但状态回滚」两种半截事实。与 TxTicketCloser 同款窄接口，不加入
// Repository 主接口，未实现的测试替身走告警跳过分支。
type TxTicketWorkflowRecorder interface {
	RecordTicketWorkflowActionTx(ctx context.Context, txc *ent.Client, in TicketWorkflowRecordInput) error
}
