package ai

import (
	"context"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/aianalysisresult"
	"itsm-backend/ent/conversation"
	"itsm-backend/ent/message"
	"itsm-backend/ent/rootcauseanalysis"
	"itsm-backend/ent/toolinvocation"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/toolapproval"
)

type EntRepository struct {
	client *ent.Client
}

func NewEntRepository(client *ent.Client) *EntRepository {
	return &EntRepository{client: client}
}

// Conversations

func toConversationDomain(e *ent.Conversation) *Conversation {
	if e == nil {
		return nil
	}
	return &Conversation{
		ID:        e.ID,
		Title:     e.Title,
		UserID:    e.UserID,
		TenantID:  e.TenantID,
		CreatedAt: e.CreatedAt,
	}
}

func (r *EntRepository) CreateConversation(ctx context.Context, c *Conversation) (*Conversation, error) {
	e, err := r.client.Conversation.Create().
		SetTitle(c.Title).
		SetUserID(c.UserID).
		SetTenantID(c.TenantID).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return toConversationDomain(e), nil
}

func (r *EntRepository) GetConversation(ctx context.Context, id int, tenantID int, userID int) (*Conversation, error) {
	// 租户 + 属主双谓词：会话是用户私有的（列表按 userID 过滤），只校验租户
	// 会让同租户内任意用户按 id 读走他人对话。
	e, err := r.client.Conversation.Query().
		Where(conversation.ID(id), conversation.TenantID(tenantID), conversation.UserID(userID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return toConversationDomain(e), nil
}

func (r *EntRepository) ListConversations(ctx context.Context, tenantID int, userID int) ([]*Conversation, error) {
	es, err := r.client.Conversation.Query().
		Where(conversation.TenantID(tenantID), conversation.UserID(userID)).
		Order(ent.Desc(conversation.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	var res []*Conversation
	for _, e := range es {
		res = append(res, toConversationDomain(e))
	}
	return res, nil
}

func (r *EntRepository) DeleteConversation(ctx context.Context, id int, tenantID int, userID int) error {
	// 与读面同口径：租户 + 属主。删除也是所有权操作——同租户内 A 用户不应
	// 能删掉 B 用户的会话。
	_, err := r.client.Conversation.Delete().
		Where(conversation.ID(id), conversation.TenantID(tenantID), conversation.UserID(userID)).
		Exec(ctx)
	return err
}

// Messages

func toMessageDomain(e *ent.Message) *Message {
	if e == nil {
		return nil
	}
	return &Message{
		ID:             e.ID,
		ConversationID: e.ConversationID,
		Role:           e.Role,
		Content:        e.Content,
		RequestID:      e.RequestID,
		CreatedAt:      e.CreatedAt,
	}
}

func (r *EntRepository) CreateMessage(ctx context.Context, m *Message) (*Message, error) {
	e, err := r.client.Message.Create().
		SetConversationID(m.ConversationID).
		SetRole(m.Role).
		SetContent(m.Content).
		SetRequestID(m.RequestID).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return toMessageDomain(e), nil
}

func (r *EntRepository) GetMessages(ctx context.Context, conversationID int, tenantID int) ([]*Message, error) {
	// 租户过滤经 conversation 边做：message 表自身没有 tenant_id 字段，
	// 不带边谓词就是无边界读取——任何已知 conversation_id 都能读走消息。
	es, err := r.client.Message.Query().
		Where(message.ConversationID(conversationID),
			message.HasConversationWith(conversation.TenantID(tenantID))).
		Order(ent.Asc(message.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	var res []*Message
	for _, e := range es {
		res = append(res, toMessageDomain(e))
	}
	return res, nil
}

// Tool Invocations

func toToolInvocationDomain(e *ent.ToolInvocation) *ToolInvocation {
	if e == nil {
		return nil
	}
	var approvedAt *time.Time
	if !e.ApprovedAt.IsZero() {
		t := e.ApprovedAt
		approvedAt = &t
	}
	return &ToolInvocation{
		ID:               e.ID,
		TenantID:         e.TenantID,
		ConversationID:   e.ConversationID,
		ToolName:         e.ToolName,
		Arguments:        e.Arguments,
		Status:           e.Status,
		Result:           e.Result,
		Error:            e.Error,
		NeedsApproval:    e.NeedsApproval,
		ApprovalState:    e.ApprovalState,
		ApprovedBy:       e.ApprovedBy,
		ApprovalReason:   e.ApprovalReason,
		ApprovedAt:       approvedAt,
		RequestID:        e.RequestID,
		CreatedAt:        e.CreatedAt,
		UserID:           e.UserID,
		PermissionCheck:  e.PermissionCheck,
		PermissionReason: e.PermissionReason,
		RoleSnapshot:     e.RoleSnapshot,
		TicketID:         e.TicketID,
		ChangeID:         e.ChangeID,
		PolicyVersion:    e.PolicyVersion,
		RunID:            e.RunID,
		DryRun:           e.DryRun,
	}
}

func (r *EntRepository) CreateToolInvocation(ctx context.Context, i *ToolInvocation) (*ToolInvocation, error) {
	e, err := r.client.ToolInvocation.Create().
		SetTenantID(i.TenantID).
		SetToolName(i.ToolName).
		SetArguments(i.Arguments).
		SetStatus(i.Status).
		SetNeedsApproval(i.NeedsApproval).
		SetApprovalState(i.ApprovalState).
		SetRequestID(i.RequestID).
		SetUserID(i.UserID).
		SetPermissionCheck(i.PermissionCheck).
		SetPermissionReason(i.PermissionReason).
		SetRoleSnapshot(i.RoleSnapshot).
		SetTicketID(i.TicketID).
		SetChangeID(i.ChangeID).
		SetPolicyVersion(i.PolicyVersion).
		SetRunID(i.RunID).
		SetDryRun(i.DryRun).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return toToolInvocationDomain(e), nil
}

func (r *EntRepository) GetToolInvocation(ctx context.Context, id int, tenantID int) (*ToolInvocation, error) {
	e, err := r.client.ToolInvocation.Query().
		Where(toolinvocation.ID(id), toolinvocation.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return toToolInvocationDomain(e), nil
}

// GetToolInvocationScoped 是详情读面的收口入口。
//
// ownerUserID > 0 时在 SQL 层加 `user_id = ownerUserID` 谓词：收窄必须发生在
// 数据库边界内。若改成「查全量再在内存里比对 user_id」，他人的参数已经越过
// DB 边界进了进程——那时即便最终不返回，也已经不满足「不读走」的要求。
//
// 查不到时返回 ent.NotFoundError：详情端点按 id 精确寻址，「不存在」与
// 「存在但不属于你」必须同码，否则调用方能从错误差异反推某个 id 是否存在。
func (r *EntRepository) GetToolInvocationScoped(ctx context.Context, id, tenantID, ownerUserID int) (*ToolInvocation, error) {
	q := r.client.ToolInvocation.Query().
		Where(toolinvocation.ID(id), toolinvocation.TenantID(tenantID))
	if ownerUserID > 0 {
		q = q.Where(toolinvocation.UserIDEQ(ownerUserID))
	}
	e, err := q.Only(ctx)
	if err != nil {
		return nil, err
	}
	return toToolInvocationDomain(e), nil
}

// ListToolInvocationsByRun 按运行轮次取出该轮全部工具调用，按创建时间正序。
//
// 正序而非倒序：调用链要按「先判定、再审批、后执行」的时间顺序读，
// 倒序会把因果读反。
//
// runID 为空时返回空集而不是全表：空串语义是「不属于任何运行轮次」，
// 按它查询没有意义，若落进全表扫描等于把租户内所有历史调用都吐出来。
func (r *EntRepository) ListToolInvocationsByRun(ctx context.Context, tenantID int, runID string) ([]*ToolInvocation, error) {
	return r.ListToolInvocationsByRunScoped(ctx, tenantID, runID, 0)
}

// ListToolInvocationsByRunScoped 是轮次读面的收口入口。
//
// ownerUserID > 0 时只返回该用户自己发起的调用。与详情读面同理，收窄必须在
// SQL 层：轮次读面的语义是「这一轮 Agent 做了哪几步」，在内存里过滤会让
// 返回的条数与真实步骤数不符，审计回放据此推断出的因果链就是错的。
func (r *EntRepository) ListToolInvocationsByRunScoped(ctx context.Context, tenantID int, runID string, ownerUserID int) ([]*ToolInvocation, error) {
	if strings.TrimSpace(runID) == "" || tenantID <= 0 {
		return []*ToolInvocation{}, nil
	}
	q := r.client.ToolInvocation.Query().
		Where(
			toolinvocation.TenantIDEQ(tenantID),
			toolinvocation.RunIDEQ(runID),
		)
	if ownerUserID > 0 {
		q = q.Where(toolinvocation.UserIDEQ(ownerUserID))
	}
	invocations, err := q.
		Order(ent.Asc(toolinvocation.FieldCreatedAt), ent.Asc(toolinvocation.FieldID)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*ToolInvocation, 0, len(invocations))
	for _, e := range invocations {
		out = append(out, toToolInvocationDomain(e))
	}
	return out, nil
}

// ListToolInvocations 按租户 + 审批状态列出工具调用记录，按创建时间倒序。
// state 为空时返回该租户全部调用；传 "pending" 即审批人待办。
//
// 预演记录（dry_run=true）**一律排除**，无论 state 取什么值。
//
// 理由不是「预演不重要」，而是「预演不是调用」：审批队列的每一行都对应一次
// 真实待发生的副作用，审批人点「通过」会真的放行一个写操作。若预演行混进来，
// 审批人会对一条从未被调度执行、也不需要放行的记录点通过——放行一个不存在的
// 操作，与漏批一个真实操作同样危险，且更难发现（列表看起来正常）。
// 预演的产出是决策结论，读它应走 dry-run 接口本身的响应，而不是审批待办。
//
// 发起人收窄（2026-12-08）：f.FilterByOwner 为真时只返回 f.OwnerUserID 发起的
// 调用。这是「无 ai:approve 的角色能看到整个租户审批队列」的收口——原实现
// 只看 ai:read，而 end_user 持有该码，于是未见习的普通用户能读到他人的工具名、
// 风险等级与调用参数（参数里可能含内建凭据/内网地址/业务数据）。
// 「能看见」本身就是信息面泄露，与「能不能审批」是两个层次，必须分开收口。
//
// fail-closed：f.FilterByOwner 为真而 f.OwnerUserID <= 0 时返回错误，绝不
// 静默退化成不过滤——那会把「上下文缺失」翻成「看全租户」。
func (r *EntRepository) ListToolInvocations(ctx context.Context, f ToolInvocationListFilter) ([]*ToolInvocation, error) {
	if f.TenantID <= 0 {
		return nil, fmt.Errorf("ai: ListToolInvocations 需要有效 tenantID，得到 %d", f.TenantID)
	}
	if f.FilterByOwner && f.OwnerUserID <= 0 {
		return nil, fmt.Errorf("ai: 按发起人收窄时 ownerUserID 必须 > 0，得到 %d", f.OwnerUserID)
	}
	q := r.client.ToolInvocation.Query().
		Where(
			toolinvocation.TenantID(f.TenantID),
			toolinvocation.DryRunEQ(false),
		)
	if f.FilterByOwner {
		q = q.Where(toolinvocation.UserIDEQ(f.OwnerUserID))
	}
	if f.State == "pending" {
		// 「待办」是一个业务状态而不是单个字段取值：AI 发起的调用可能是
		// 单人待批、双人首审、双人复审。审批人列表必须一次全部看到，
		// 否则高危操作会卡在 awaiting_second 没人处理。
		q = q.Where(toolinvocation.ApprovalStateIn(
			"pending", "pending_agent", "pending_agent_two", "awaiting_second",
		))
	} else if f.State != "" {
		q = q.Where(toolinvocation.ApprovalStateEQ(f.State))
	}
	invocations, err := q.
		Order(ent.Desc(toolinvocation.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*ToolInvocation, 0, len(invocations))
	for _, e := range invocations {
		out = append(out, toToolInvocationDomain(e))
	}
	return out, nil
}

// CountToolInvocationsByApprovalState 按审批态分组计数。
//
// 存在的理由与 ListToolInvocations 的合并语义直接相关：后者 state="pending"
// 一次返回四种待批态（审批页需要一次看全），所以它**无法**被用来取单态的
// 精确条数——Pending 会被算成四态之和。聚合读面要的是「pending 几条、
// pending_agent 几条」这种精确数字，只能另开一条读面。
//
// dry_run 排除规则与 ListToolInvocations 一致（预演不是调用，不进任何队列视图），
// 且这条规则只在此处与那里各写一次——两处若出现分歧，审批页与聚合面就会
// 对同一队列报出不同数字，而没有任何测试会替发现它。
func (r *EntRepository) CountToolInvocationsByApprovalState(ctx context.Context, tenantID int) (map[string]int, error) {
	type approvalStateRow struct {
		ApprovalState string `json:"approval_state"`
		Count         int    `json:"count"`
	}

	var rows []approvalStateRow
	err := r.client.ToolInvocation.Query().
		Where(
			toolinvocation.TenantID(tenantID),
			toolinvocation.DryRunEQ(false),
		).
		GroupBy(toolinvocation.FieldApprovalState).
		Aggregate(ent.Count()).
		Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}

	// 必须初始化为空 map 而不是 nil：调用方（聚合读面）会直接读四个键，
	// nil map 读值返回 0 虽然不 panic，但把 nil 往下传会让「空队列」
	// 与「查询没跑」在序列化后不可区分（nil → null，{} → {}）。
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.ApprovalState] = row.Count
	}
	return counts, nil
}

// DecideToolInvocation 原子推进审批状态。批准时在同一事务内写入 ai.tool.execute 命令：
// 审批落库但命令没入箱，会让调用永远停在 pending，且没有可恢复的记录。
// 审批状态用「当前状态」条件更新做 CAS，重复/并发审批返回业务冲突而不是再次入箱。
//
// 状态机（AI 主体的风险分级人工确认）：
//
//	pending           人发起 → approved/rejected（保留历史语义）
//	pending_agent     AI 发起、单人 → approved/rejected（禁止发起人自批）
//	pending_agent_two AI 发起、双人 → awaiting_second（第一票，不放行）
//	awaiting_second   双人复审 → approved/rejected（审批人必须不同于首审人）
//
// 只有 approved 分支入箱执行，awaiting_second 绝不产生命令。
func (r *EntRepository) DecideToolInvocation(ctx context.Context, id, tenantID, actorID int, approve bool, reason string) (*ToolInvocation, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	existing, err := tx.ToolInvocation.Query().
		Where(toolinvocation.ID(id), toolinvocation.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	current := existing.ApprovalState
	// AI 发起的调用区分「单人审批」与「双人审批」；人发起的 pending 保持历史语义。
	isAgent := current == "pending_agent" || current == "pending_agent_two" || current == "awaiting_second"
	switch current {
	case "pending", "pending_agent", "pending_agent_two", "awaiting_second":
	default:
		return nil, common.NewBusinessError(common.ConflictCode, "该工具调用已审批，不能重复处理", "")
	}

	// 审批有效期：待决调用超过 TTL 后不得再被放行。
	//
	// 为什么放在状态校验之后、自审/双人校验之前：过期是终态判断，与「谁
	// 来审」无关；先判过期才能保证无论审批人是谁都拿不到放行。
	// 拒绝票不受有效期限制——叫停一个已过期的请求是安全方向，也允许管理员
	// 用它清理待办；这里只拦截 approve。
	//
	// 过期不是静默失败：把 approval_state 落成 expired 并写原因，让审计能回答
	// 「这次调用为什么没执行」，也让它从 pending 列表里消失，不再反复被点。
	if approve && approvalRequestExpired(existing, current, time.Now()) {
		reason := fmt.Sprintf("审批已超过有效期（%s），请重新发起工具调用", toolapproval.TTL)
		if _, updateErr := tx.ToolInvocation.UpdateOneID(id).
			Where(toolinvocation.TenantIDEQ(tenantID), toolinvocation.ApprovalStateEQ(current)).
			SetApprovalState("expired").
			SetApprovalReason(reason).
			Save(ctx); updateErr != nil {
			if ent.IsNotFound(updateErr) {
				return nil, common.NewBusinessError(common.ConflictCode, "该工具调用已审批，不能重复处理", "")
			}
			return nil, updateErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, commitErr
		}
		return nil, common.NewBusinessError(common.ConflictCode, reason, "")
	}

	// AI 操作的硬约束：发起人不得审批自己发起的操作。
	// 提示词注入诱导 LLM 发起写操作后，若能用同一账号「自己批自己」，
	// 整个人工确认闸门就形同虚设。
	if isAgent && existing.UserID != 0 && existing.UserID == actorID {
		return nil, common.NewBusinessError(common.ConflictCode,
			"发起人不得审批自己发起的 AI 操作，请由另一名审批人确认", "")
	}

	state := "rejected"
	enqueue := false
	if approve {
		switch current {
		case "pending_agent_two":
			// 第一票：只记录首审人并转入复审，绝不放行执行。
			state = "awaiting_second"
		case "awaiting_second":
			// 第二票：必须与首审人是两个人。
			if existing.ApprovedBy != 0 && existing.ApprovedBy == actorID {
				return nil, common.NewBusinessError(common.ConflictCode,
					"双人审批要求两名不同的审批人", "")
			}
			state, enqueue = "approved", true
			reason = fmt.Sprintf("%s | 首审人:%d 复审人:%d", reason, existing.ApprovedBy, actorID)
		default:
			state, enqueue = "approved", true
		}
	}
	if !approve {
		enqueue = false
	}

	update := tx.ToolInvocation.UpdateOneID(id).
		Where(toolinvocation.TenantIDEQ(tenantID), toolinvocation.ApprovalStateEQ(current)).
		SetApprovalState(state).
		SetApprovalReason(reason)
	// approved_by/approved_at 只在「批准」票写入；拒绝时留着会让人误读成「谁批准了」。
	// 双人首审写首审人，复审写复审人（首审人已并入 approval_reason 保留审计链）。
	if approve {
		update.SetApprovedBy(actorID).SetApprovedAt(time.Now())
	}
	updated, err := update.Save(ctx)
	if ent.IsNotFound(err) {
		return nil, common.NewBusinessError(common.ConflictCode, "该工具调用已审批，不能重复处理", "")
	}
	if err != nil {
		return nil, err
	}

	if enqueue {
		if _, _, err := commandbus.EnqueueTxIdempotent(ctx, tx, commandbus.EnqueueRequest{
			TenantID:       tenantID,
			CommandType:    commandbus.CommandExecuteAITool,
			AggregateType:  "tool_invocation",
			AggregateID:    id,
			IdempotencyKey: fmt.Sprintf("tool_invocation:%d:execute", id),
			// 工具副作用不可幂等：失败进死信等人工判定，不能自动重试。
			MaxAttempts: 1,
			Payload:     map[string]interface{}{"invocationId": id},
		}); err != nil {
			return nil, fmt.Errorf("enqueue ai tool execution: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return toToolInvocationDomain(updated), nil
}

// approvalRequestExpired 决定一次待决审批的有效期基准。
//
// 双人审批的第二票以「首审时间」为基准，而不是创建时间：否则首审人批完后
// 第二个人可以无限期补票，双人复核就退化成「迟早会通过」。
// 其余待决态（pending / pending_agent / pending_agent_two）以创建时间为基准。
func approvalRequestExpired(inv *ent.ToolInvocation, state string, now time.Time) bool {
	return toolapproval.ExpiredFor(state, inv.CreatedAt, inv.ApprovedAt, now)
}

// Root Cause Analysis

func toRCADomain(e *ent.RootCauseAnalysis) *RootCauseAnalysis {
	if e == nil {
		return nil
	}
	return &RootCauseAnalysis{
		ID:              e.ID,
		TicketID:        e.TicketID,
		TicketNumber:    e.TicketNumber,
		TicketTitle:     e.TicketTitle,
		AnalysisDate:    e.AnalysisDate,
		RootCauses:      e.RootCauses,
		AnalysisSummary: e.AnalysisSummary,
		ConfidenceScore: e.ConfidenceScore,
		AnalysisMethod:  e.AnalysisMethod,
		TenantID:        e.TenantID,
		CreatedAt:       e.CreatedAt,
		UpdatedAt:       e.UpdatedAt,
	}
}

func (r *EntRepository) CreateRCA(ctx context.Context, rca *RootCauseAnalysis) (*RootCauseAnalysis, error) {
	e, err := r.client.RootCauseAnalysis.Create().
		SetTicketID(rca.TicketID).
		SetTicketNumber(rca.TicketNumber).
		SetTicketTitle(rca.TicketTitle).
		SetAnalysisDate(rca.AnalysisDate).
		SetRootCauses(rca.RootCauses).
		SetAnalysisSummary(rca.AnalysisSummary).
		SetConfidenceScore(rca.ConfidenceScore).
		SetAnalysisMethod(rca.AnalysisMethod).
		SetTenantID(rca.TenantID).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return toRCADomain(e), nil
}

func (r *EntRepository) GetRCAByTicket(ctx context.Context, ticketID int, tenantID int) (*RootCauseAnalysis, error) {
	e, err := r.client.RootCauseAnalysis.Query().
		Where(rootcauseanalysis.TicketID(ticketID), rootcauseanalysis.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return toRCADomain(e), nil
}

func (r *EntRepository) UpdateRCA(ctx context.Context, rca *RootCauseAnalysis) (*RootCauseAnalysis, error) {
	e, err := r.client.RootCauseAnalysis.UpdateOneID(rca.ID).
		SetRootCauses(rca.RootCauses).
		SetAnalysisSummary(rca.AnalysisSummary).
		SetConfidenceScore(rca.ConfidenceScore).
		SetAnalysisMethod(rca.AnalysisMethod).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return toRCADomain(e), nil
}

// AI Analysis Results

func toAIAnalysisResultDomain(e *ent.AIAnalysisResult) *AIAnalysisResult {
	return &AIAnalysisResult{
		ID:              e.ID,
		TenantID:        e.TenantID,
		UserID:          e.UserID,
		AnalysisType:    e.AnalysisType,
		TicketID:        e.TicketID,
		IncidentID:      e.IncidentID,
		TicketNumber:    e.TicketNumber,
		TicketTitle:     e.TicketTitle,
		RequestPrompt:   e.RequestPrompt,
		ResultJSON:      e.ResultJSON,
		Model:           e.Model,
		LatencyMs:       e.LatencyMs,
		TotalTokens:     e.TotalTokens,
		CostUSD:         e.CostUsd,
		ConfidenceScore: e.ConfidenceScore,
		Degraded:        e.Degraded,
		CreatedAt:       e.CreatedAt,
	}
}

func (r *EntRepository) SaveAIAnalysisResult(ctx context.Context, a *AIAnalysisResult) (*AIAnalysisResult, error) {
	create := r.client.AIAnalysisResult.Create().
		SetTenantID(a.TenantID).
		SetUserID(a.UserID).
		SetAnalysisType(a.AnalysisType).
		SetRequestPrompt(a.RequestPrompt).
		SetResultJSON(a.ResultJSON).
		SetModel(a.Model).
		SetDegraded(a.Degraded)
	if a.TicketID > 0 {
		create.SetTicketID(a.TicketID)
	}
	if a.IncidentID > 0 {
		create.SetIncidentID(a.IncidentID)
	}
	if a.TicketNumber != "" {
		create.SetTicketNumber(a.TicketNumber)
	}
	if a.TicketTitle != "" {
		create.SetTicketTitle(a.TicketTitle)
	}
	if a.LatencyMs > 0 {
		create.SetLatencyMs(a.LatencyMs)
	}
	if a.TotalTokens > 0 {
		create.SetTotalTokens(a.TotalTokens)
	}
	if a.CostUSD > 0 {
		create.SetCostUsd(a.CostUSD)
	}
	if a.ConfidenceScore > 0 {
		create.SetConfidenceScore(a.ConfidenceScore)
	}
	e, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	return toAIAnalysisResultDomain(e), nil
}

// GetLatestAIAnalysisResultByTicket 返回该工单指定分析类型的最近一条结果。
//
// 用于分诊幂等：同一工单重复打开详情页时复用既有结论，不重复调 LLM。
// 找不到返回 (nil, nil)：调用方按「首次分析」处理，不当作错误。
func (r *EntRepository) GetLatestAIAnalysisResultByTicket(ctx context.Context, ticketID int, tenantID int, analysisType string) (*AIAnalysisResult, error) {
	if ticketID <= 0 || tenantID <= 0 {
		return nil, nil
	}
	q := r.client.AIAnalysisResult.Query().
		Where(
			aianalysisresult.TicketID(ticketID),
			aianalysisresult.TenantID(tenantID),
		)
	if analysisType != "" {
		q = q.Where(aianalysisresult.AnalysisType(analysisType))
	}
	e, err := q.Order(ent.Desc(aianalysisresult.FieldCreatedAt)).First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return toAIAnalysisResultDomain(e), nil
}

func (r *EntRepository) ListAIAnalysisResults(ctx context.Context, tenantID int, analysisType string, limit int, scope AnalysisReadScope) ([]*AIAnalysisResult, error) {
	// fail-closed：非全量视角必须给出有效 ownerUserID，否则返回错误而不是
	// 静默退化成「不过滤」——那会把「上下文缺失」翻成「看全租户」。
	if !scope.FullAccess && scope.OwnerUserID <= 0 {
		return nil, fmt.Errorf("ai: ListAIAnalysisResults 按发起人收窄时 ownerUserID 必须 > 0，得到 %d", scope.OwnerUserID)
	}
	q := r.client.AIAnalysisResult.Query().
		Where(aianalysisresult.TenantID(tenantID))
	if !scope.FullAccess {
		q = q.Where(aianalysisresult.UserIDEQ(scope.OwnerUserID))
	}
	if analysisType != "" {
		q = q.Where(aianalysisresult.AnalysisType(analysisType))
	}
	if limit <= 0 {
		limit = 20
	}
	es, err := q.Order(ent.Desc(aianalysisresult.FieldCreatedAt)).Limit(limit).All(ctx)
	if err != nil {
		return nil, err
	}
	res := make([]*AIAnalysisResult, 0, len(es))
	for _, e := range es {
		res = append(res, toAIAnalysisResultDomain(e))
	}
	return res, nil
}

func (r *EntRepository) GetAIAnalysisResult(ctx context.Context, id int, tenantID int, scope AnalysisReadScope) (*AIAnalysisResult, error) {
	// fail-closed：与列表读面同一口径，缺归属参数即报错，绝不静默放开。
	if !scope.FullAccess && scope.OwnerUserID <= 0 {
		return nil, fmt.Errorf("ai: GetAIAnalysisResult 按发起人收窄时 ownerUserID 必须 > 0，得到 %d", scope.OwnerUserID)
	}
	q := r.client.AIAnalysisResult.Query().
		Where(aianalysisresult.ID(id), aianalysisresult.TenantID(tenantID))
	if !scope.FullAccess {
		q = q.Where(aianalysisresult.UserIDEQ(scope.OwnerUserID))
	}
	e, err := q.Only(ctx)
	if err != nil {
		return nil, err
	}
	return toAIAnalysisResultDomain(e), nil
}

func (r *EntRepository) DeleteAIAnalysisResult(ctx context.Context, id int, tenantID int) error {
	return r.client.AIAnalysisResult.DeleteOneID(id).
		Where(aianalysisresult.TenantID(tenantID)).
		Exec(ctx)
}
