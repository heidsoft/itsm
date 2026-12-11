package ai

import (
	"context"
)

// ToolInvocationListFilter 是工具调用列表读面的过滤条件。
//
// 为什么用结构体而不是继续加位置参数：本方法的调用点只有审批队列一处，
// 但过滤维度已经是三维（租户 / 审批态 / 发起人）。用 `(ctx, tenantID, state, userID)`
// 这种形态时，`userID` 恰好为 0 会被误读成「不按发起人过滤」——而 0 是
// 「上下文缺失」这一 fail-closed 语义，两者绝不能落到同一个值上。结构体让
// 每个维度都有名字，且 FilterByOwner 显式声明「本查询是否按发起人收窄」，
// 调用方必须明确它到底要不要收窄，不能靠传 0 蒙混。
type ToolInvocationListFilter struct {
	// TenantID 必须 > 0：租户是硬边界，缺失由调用方 fail-closed。
	TenantID int
	// State 为空表示该租户全部审批态；"pending" 是业务语义的合并查询
	// （pending / pending_agent / pending_agent_two / awaiting_second 四态）。
	State string
	// FilterByOwner 为真时只返回 OwnerUserID 发起的调用。
	//
	// 审批队列的读面收口：无 ai:approve 的角色只能看到「本人发起」的调用，
	// 不再能看到他人的工具名/风险等级/参数。审批动作本身仍受 ai:approve 门控，
	// 但「能看见」已经是信息泄露——参数里可能带着凭据、内网地址、业务数据。
	FilterByOwner bool
	// OwnerUserID 仅在 FilterByOwner 为真时生效，且必须 > 0；
	// 否则 repository 返回错误，而不是静默退化成「不过滤」。
	OwnerUserID int
}

// AnalysisReadScope 是分析历史读面的归属收窄参数（列表与详情共用，单一真源）。
//
// 读面收口（V4.0 r40）：AIAnalysisResult 带 user_id（分析发起人），而路由闸
// 只有 ai:read（end_user 持有）。无 ai:approve 的角色只看自己发起的分析，
// 不能一次列表捞走全租户的 request_prompt（用户原始提问正文）与 result_json
// （完整分析结论）——「能看见」与「能发起分析」是两个层次，不能共用一个码。
//
// FullAccess=true 表示租户全量（持 ai:approve 的审批/审计视角）；
// 否则必须给出 OwnerUserID>0，repository 会校验，缺失即报错而非静默退化成
// 「不过滤」（那会把「上下文缺失」翻成「看全租户」）。
type AnalysisReadScope struct {
	FullAccess  bool
	OwnerUserID int
}

// Repository interface for AI domain
type Repository interface {
	// Conversations
	CreateConversation(ctx context.Context, c *Conversation) (*Conversation, error)
	// GetConversation 按 id + 租户 + 属主读会话。
	//
	// 必须带 userID：会话是**用户私有**的（ListConversations 也按 userID 过滤），
	// 只校验租户意味着同租户内 A 用户可读 B 用户的对话内容。租户是资源边界，
	// 用户是所有权边界，两者都要校验。
	GetConversation(ctx context.Context, id int, tenantID int, userID int) (*Conversation, error)
	ListConversations(ctx context.Context, tenantID int, userID int) ([]*Conversation, error)
	DeleteConversation(ctx context.Context, id int, tenantID int, userID int) error

	// Messages
	CreateMessage(ctx context.Context, m *Message) (*Message, error)
	// GetMessages 读会话内的消息，必须带租户谓词。
	//
	// message 表自身没有 tenant_id 字段（消息挂在会话上），所以租户过滤要
	// 经 conversation 边做；不带就是无边界读取——任何已知 conversation_id
	// 都能被读走。
	GetMessages(ctx context.Context, conversationID int, tenantID int) ([]*Message, error)

	// Tool Invocations
	CreateToolInvocation(ctx context.Context, i *ToolInvocation) (*ToolInvocation, error)
	// GetToolInvocation 按 id + 租户读单条调用（不按发起人收窄）。
	//
	// ⚠️ 这是**内部/审批路径**用的读法：服务层 ReviewInvocation 与 ApproveTool
	// 需要读到他人发起的记录才能完成审批链。HTTP 读面不得直接用它——
	// 详情端点 GET /agent/tools/:id 必须走 GetToolInvocationScoped 收窄，
	// 否则普通用户（持 ai:read、end_user 就有）能读走全租户的调用参数。
	GetToolInvocation(ctx context.Context, id int, tenantID int) (*ToolInvocation, error)
	// GetToolInvocationScoped 是详情读面的收口入口：ownerUserID > 0 时只返回
	// 该用户自己发起的调用，查不到即「不可见」（不区分「不存在」与「存在但
	// 不属于你」——详情端点是按 id 精确寻址，错误差异本身会暴露 id 存在性）。
	//
	// ownerUserID = 0 表示不按发起人收窄（审批人/内部路径）。
	GetToolInvocationScoped(ctx context.Context, id, tenantID, ownerUserID int) (*ToolInvocation, error)
	DecideToolInvocation(ctx context.Context, id, tenantID, actorID int, approve bool, reason string) (*ToolInvocation, error)
	ListToolInvocations(ctx context.Context, f ToolInvocationListFilter) ([]*ToolInvocation, error)
	// CountToolInvocationsByApprovalState 按审批态分组计数（键 = approval_state）。
	//
	// 为什么必须新增而不是复用 ListToolInvocations 逐态调用：
	// ListToolInvocations 的 state="pending" 是**业务语义的合并查询**——它一次
	// 返回 pending / pending_agent / pending_agent_two / awaiting_second 四种态
	// （审批页需要一次看全，否则高危操作会卡在 awaiting_second 无人处理）。
	// 拿它当「单态计数」用，Pending 会变成四态之和，而其余三态各自又精确，
	// 于是 Total 被重复累加（实测：期望 10、实得 19）。
	//
	// 合并语义不能改（审批页依赖它），所以精确分组只能另开一条读面。
	// 顺带解决一个真实开销：为计数把整行捞回来，待批队列一大就是
	// 「查 500 行只为了知道 500 这个数字」。
	//
	// dry_run 排除规则必须在这里与 ListToolInvocations 保持一致——
	// 预演行不是调用，任何队列视图都不该把它算进待办。
	CountToolInvocationsByApprovalState(ctx context.Context, tenantID int) (map[string]int, error)
	// ListToolInvocationsByRun 按运行轮次取出该轮全部工具调用（含只读审计行）。
	//
	// 存在的理由：审计要求「不可抵赖 + 可回放」，而一次 Agent 会话的多次调用
	// 此前只能按 id 逐条看。run_id 贯穿后，这一条查询就是「这个 Agent 这一轮
	// 做了什么」的唯一读面——判定依据（policy_version）、审批态、结果一次取出。
	//
	// 必须带 tenant_id 谓词：run_id 是客户端可影响的字符串，仅按 run 查等于
	// 允许跨租户读取他人运行记录。
	//
	// ⚠️ 这是**租户级**读法。HTTP 读面 GET /agent/runs/:runId/invocations
	// 必须走 ListToolInvocationsByRunScoped 按发起人收窄——否则普通用户
	// 拿到 run_id 就能读走整轮他人的调用链（工具名 + 参数 + 策略版本）。
	ListToolInvocationsByRun(ctx context.Context, tenantID int, runID string) ([]*ToolInvocation, error)
	// ListToolInvocationsByRunScoped 是轮次读面的收口入口：ownerUserID > 0 时
	// 只返回该用户自己发起的调用；ownerUserID = 0 表示不收窄（审批人/内部）。
	//
	// 收窄必须在 SQL 层做：查全量后在内存里丢弃会让「轮次里有多少步」
	// 这个审计语义失真（调用方会以为这一轮只有自己那一步）。
	ListToolInvocationsByRunScoped(ctx context.Context, tenantID int, runID string, ownerUserID int) ([]*ToolInvocation, error)

	// Root Cause Analysis
	CreateRCA(ctx context.Context, r *RootCauseAnalysis) (*RootCauseAnalysis, error)
	GetRCAByTicket(ctx context.Context, ticketID int, tenantID int) (*RootCauseAnalysis, error)
	UpdateRCA(ctx context.Context, r *RootCauseAnalysis) (*RootCauseAnalysis, error)

	// AI Analysis Results
	SaveAIAnalysisResult(ctx context.Context, r *AIAnalysisResult) (*AIAnalysisResult, error)
	// scope 做行级归属收窄：无 ai:approve 的角色只能看到自己发起的分析。
	ListAIAnalysisResults(ctx context.Context, tenantID int, analysisType string, limit int, scope AnalysisReadScope) ([]*AIAnalysisResult, error)
	GetAIAnalysisResult(ctx context.Context, id int, tenantID int, scope AnalysisReadScope) (*AIAnalysisResult, error)
	DeleteAIAnalysisResult(ctx context.Context, id int, tenantID int) error
	// GetLatestAIAnalysisResultByTicket 返回该工单指定分析类型的最近一条结果。
	//
	// 用于「按工单幂等」：同一工单重复进入详情页时复用既有分诊结论，
	// 不再重复调 LLM（prod 实测 F2：每次进详情都重跑一次，分类还会漂移）。
	GetLatestAIAnalysisResultByTicket(ctx context.Context, ticketID int, tenantID int, analysisType string) (*AIAnalysisResult, error)
}
