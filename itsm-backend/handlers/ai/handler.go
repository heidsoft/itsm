package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"itsm-backend/common"
	"itsm-backend/common/handlerctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/internal/authz"
	"itsm-backend/internal/invocationid"
	"itsm-backend/internal/knowledgeaccess"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// ListTools handles GET /api/v1/agent/tools
// 按 ToolDefinition.Resource/Action 过滤，仅返回当前角色有权限的工具
func (h *Handler) ListTools(c *gin.Context) {
	role := c.GetString("role")
	tenantID := c.GetInt("tenant_id")

	if tenantID <= 0 || c.GetInt("user_id") <= 0 || role == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}
	if h.svc.entClient == nil || h.svc.tools == nil {
		common.Fail(c, common.ServiceUnavailableCode, "AI 工具权限服务未就绪")
		return
	}

	// 按租户动态化工具参数（list_cis 的 ci_type 枚举来自该租户 CIType 表）
	allTools := h.svc.ListToolsForTenant(c.Request.Context(), tenantID)

	visible := make([]dto.ToolDefinition, 0, len(allTools))
	for _, t := range allTools {
		if middleware.HasResourcePermission(c.Request.Context(), h.svc.entClient, role, t.Resource, t.Action, tenantID) {
			visible = append(visible, t)
		}
	}
	common.Success(c, gin.H{"items": visible})
}

// ExecuteTool handles POST /api/v1/agent/tools/execute
func (h *Handler) ExecuteTool(c *gin.Context) {
	var req struct {
		Name string                 `json:"name" binding:"required"`
		Args map[string]interface{} `json:"args"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID <= 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}

	// 校验工具存在性；写工具（!ReadOnly）交由 ExecuteTool 统一走审批流
	// （创建 pending invocation + 入队等待人工审批），与聊天路径行为一致。
	if h.svc.tools == nil {
		common.Fail(c, common.ServiceUnavailableCode, "AI 工具注册表未就绪")
		return
	}
	toolDef := h.svc.tools.GetTool(req.Name)
	if toolDef == nil {
		common.Fail(c, common.UnknownToolCode, "unknown tool: "+req.Name)
		return
	}

	if req.Args == nil {
		req.Args = map[string]interface{}{}
	}

	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.AuthFailed(c, "用户信息缺失")
		return
	}
	role := c.GetString("role")

	res, invocationID, err := h.svc.ExecuteTool(c.Request.Context(), userID, tenantID, role, req.Name, req.Args)
	if err != nil {
		if errors.Is(err, ErrToolUnavailable) {
			common.Fail(c, common.ServiceUnavailableCode, "AI 工具权限服务未就绪")
			return
		}
		// 区分权限拒绝与未知工具的错误码
		if errors.Is(err, ErrToolPermissionDenied) {
			common.Fail(c, common.ToolPermissionDeniedCode, "无权执行该工具")
			return
		}
		if errors.Is(err, ErrUnknownTool) {
			common.Fail(c, common.UnknownToolCode, "工具不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	if invocationID > 0 {
		// 回执必须如实反映落库的审批态，不能一律写 "pending"：
		// AI/服务主体发起的写工具会落 pending_agent / pending_agent_two，
		// 硬编码 "pending" 会让调用方（前端审批页、MCP 客户端、Agent 编排器）
		// 误判「一人批完即放行」，而实际还卡在 awaiting_second 或需两名不同审批人。
		approvalState, nextActions := h.pendingApprovalReceipt(c.Request.Context(), invocationID, tenantID)
		common.Success(c, dto.ToolExecutionResponse{
			Status: "pending", Summary: pendingApprovalSummary(approvalState), InvocationID: invocationID,
			ApprovalState: approvalState, NextActions: nextActions, Artifacts: []string{},
		})
		return
	}
	common.Success(c, gin.H{
		"status":      "success",
		"summary":     "tool executed",
		"nextActions": []string{"If the result is incomplete, refine args and retry."},
		"artifacts":   []string{},
		"data":        res,
	})
}

// DryRunTool handles POST /api/v1/agent/tools/dry-run
//
// 预演：现在调用这个工具会发生什么。跑完真实判定链（Gate 2 角色 RBAC +
// Gate 2.5 主体策略 + 审批人数），但**不执行工具、不建待审批行**。
//
// 与 POST /tools/execute 的关系：判定只有一份（service.evaluateToolCall），
// 所以两者对「是否允许 / 是否需审批 / 需要几人」的回答必然一致；
// 差别只在副作用。调用方可以用本接口在真正调用前确认可行性，
// 而不必为此制造一条真实的待审批待办。
//
// 权限用 ai:read 而不是 ai:write：预演不产生任何业务副作用，
// 只读权限者预演自己的可调工具是合理需求；若用 ai:write 会出现
// 「有读权限但无写权限的人无法判断自己能不能写」的悖论。
func (h *Handler) DryRunTool(c *gin.Context) {
	var req struct {
		Name string                 `json:"name" binding:"required"`
		Args map[string]interface{} `json:"args"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID <= 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	if h.svc.tools == nil {
		common.Fail(c, common.ServiceUnavailableCode, "AI 工具注册表未就绪")
		return
	}
	if req.Args == nil {
		req.Args = map[string]interface{}{}
	}

	userID := c.GetInt("user_id")
	// service 主体 userID 恒为 0 属正常（与 ExecuteTool 同一身份守卫口径）。
	// 但预演是「替某个用户问会发生什么」，service 主体没有可归属的用户，
	// 且预演本身不需要真实副作用，故此处要求真实用户身份。
	if userID <= 0 {
		common.AuthFailed(c, "用户信息缺失")
		return
	}
	role := c.GetString("role")

	resp, err := h.svc.DryRunTool(c.Request.Context(), userID, tenantID, role, req.Name, req.Args)
	if err != nil {
		if errors.Is(err, ErrToolUnavailable) {
			common.Fail(c, common.ServiceUnavailableCode, "AI 工具权限服务未就绪")
			return
		}
		if errors.Is(err, ErrUnknownTool) {
			common.Fail(c, common.UnknownToolCode, "工具不存在")
			return
		}
		if errors.Is(err, ErrToolPermissionDenied) {
			// 定义漏配属于服务端配置缺陷，不是调用方越权：用 500 而非 403，
			// 否则运维会去查权限表，而真因在工具注册里。
			common.FailWithErr(c, err, "工具定义不完整")
			return
		}
		common.FailWithErr(c, err, "预演失败")
		return
	}
	common.Success(c, resp)
}

// ReviewToolInvocation handles POST /api/v1/agent/tools/invocations/:id/review
//
// 复核一条既有工具调用：按它**当时的发起主体**与**当前策略**重新判定，
// 并报出两次判定的策略指纹比对结论。零副作用，不执行工具、不推进审批状态。
//
// 存在的业务理由：审批队列里的记录可能排队数小时。审批人批一条几小时前的
// AI 写操作前必须知道「策略改了没有、现在这条还合规吗」。落库的 policyVersion
// 只能回答「当时依据哪版策略」，不能回答「现在是否仍然放行」——而审批的
// 效力取决于**批准那一刻**的判定，不是排队时的。
//
// 权限用 ai:read：复核是只读判定，不产生任何副作用。审批动作本身仍由
// POST /tools/:id/approve（ai:write）门控，两者不可混用。
func (h *Handler) ReviewToolInvocation(c *gin.Context) {
	idStr := c.Param("id")
	invocationID, err := strconv.Atoi(idStr)
	if err != nil || invocationID <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid invocation id")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID <= 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	if h.svc.tools == nil {
		common.Fail(c, common.ServiceUnavailableCode, "AI 工具注册表未就绪")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.AuthFailed(c, "用户信息缺失")
		return
	}

	resp, reviewErr := h.svc.ReviewInvocation(c.Request.Context(), invocationID, tenantID, h.invocationReadScope(c, tenantID, userID))
	if reviewErr != nil {
		switch {
		case errors.Is(reviewErr, ErrToolUnavailable):
			common.Fail(c, common.ServiceUnavailableCode, "AI 工具权限服务未就绪")
		case errors.Is(reviewErr, ErrUnknownTool):
			// 工具已下线或记录参数损坏：不是「被拒」，也不该伪装成 404
			// （记录本身可能存在）。用 409 表达「当前不可复核」。
			common.Fail(c, common.ConflictCode, "该调用当前不可复核")
		case errors.Is(reviewErr, ErrToolPermissionDenied):
			common.Fail(c, common.ConflictCode, "发起人或调用身份已失效，请重新发起")
		case ent.IsNotFound(reviewErr):
			common.Fail(c, common.NotFoundCode, "invocation not found")
		default:
			h.svc.logger.Warnw("AI tool invocation review failed",
				"tenant_id", tenantID, "invocation_id", invocationID, "error", reviewErr)
			common.FailWithErr(c, reviewErr, "复核失败")
		}
		return
	}
	common.Success(c, resp)
}

// pendingApprovalReceipt 读取刚创建的 invocation 的**落库**审批态，供执行回执如实返回。
//
// 为什么要回读而不是由 Service 返回值携带：ExecuteTool 的返回契约是
// (result, invocationID, error) 三元组，被 4 条通道复用（HTTP、MCP、聊天工具循环、
// Skill）。给它加第四个返回值会波及所有调用点与契约测试；回读一次本身也有价值——
// 若落库状态与预期不符（并发审批已把它推到 awaiting_second/approved），
// 回执必须以库为准，不能凭调用时的推断。
//
// 读取失败不阻断回执：此时退回 "pending" 并附告警，因为「待审批」这个事实
// 已经由 invocationID>0 确定，状态细分读不到只是信息缺失，不是执行失败。
func (h *Handler) pendingApprovalReceipt(ctx context.Context, invocationID, tenantID int) (string, []string) {
	inv, err := h.svc.repo.GetToolInvocation(ctx, invocationID, tenantID)
	if err != nil || inv == nil || inv.ApprovalState == "" {
		return "pending", []string{"等待审批后执行"}
	}
	return inv.ApprovalState, pendingApprovalNextActions(inv.ApprovalState)
}

// pendingApprovalNextActions 给出该审批态下调用方应有的下一步，避免调用方
// 把「已放入审批队列」误读为「已执行」或「一人批完即放行」。
func pendingApprovalNextActions(state string) []string {
	switch state {
	case "pending_agent_two":
		// AI 发起的双人审批：首票只是转入 awaiting_second，不放行。
		return []string{"需要两名不同审批人依次批准（首票后进入 awaiting_second）", "发起人不得自批", "审批通过后由执行器落地副作用"}
	case "awaiting_second":
		return []string{"已有一名审批人批准，仍需第二名不同审批人复审", "发起人不得自批"}
	case "pending_agent":
		return []string{"需要一名非发起人的审批人批准", "发起人不得自批", "审批通过后由执行器落地副作用"}
	case "approved":
		return []string{"已通过审批，等待执行器落地副作用", "可查询 invocation 状态确认最终结果"}
	case "rejected":
		return []string{"审批已驳回，工具不会执行", "如需重试请重新发起调用"}
	default:
		return []string{"等待审批后执行"}
	}
}

// pendingApprovalSummary 返回与真实审批态一致的摘要文案。
// 双人审批与单人审批的摘要必须可区分，否则前端/Agent 无法据此提示审批工作量。
func pendingApprovalSummary(state string) string {
	switch state {
	case "pending_agent_two":
		return "AI 发起的工具操作已提交，需两名不同审批人批准"
	case "awaiting_second":
		return "AI 发起的工具操作已获首票，仍需第二名审批人复审"
	case "pending_agent":
		return "AI 发起的工具操作已提交，需一名非发起人审批人批准"
	case "approved":
		return "工具操作已通过审批，等待执行"
	case "rejected":
		return "工具操作已被驳回"
	default:
		return "工具操作已提交审批"
	}
}

// Chat handles POST /api/v1/ai/chat
func (h *Handler) Chat(c *gin.Context) {
	var req struct {
		Query          string `json:"query" binding:"required"`
		PageSize       int    `json:"pageSize"`
		ConversationID int    `json:"conversationId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	userID := c.GetInt("user_id")
	role := c.GetString("role")
	if tenantID <= 0 || userID <= 0 || role == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}

	// 注入知识访问者身份：RAG 检索据此做分类级可见性过滤（L0 权限边界）。
	// 不注入则按匿名处理，已纳管的受限分类一律不可见（fail-closed）。
	chatCtx := knowledgeaccess.WithViewer(c.Request.Context(), knowledgeaccess.Viewer{UserID: userID, Role: role})

	// ChatWithTrace 在 Chat 之上补检索溯源（口径版本 / 检索模式 / 命中分）
	// 并落服务端决策底账。答案片段来自知识库检索，model 记的是检索模式而不是
	// 生成模型——写成模型名就是伪造归因。
	result, err := h.svc.ChatWithTrace(chatCtx, tenantID, userID, req.Query, req.PageSize, req.ConversationID)
	if err != nil {
		var access *chatAccessError
		if errors.As(err, &access) {
			respondConversationError(c, access.cause)
			return
		}
		// RAG 失败时降级处理：返回空结果而非 500 错误，避免前端崩溃
		h.svc.logger.Warnw("AI Chat RAG 检索失败，返回降级响应", "error_class", "retrieval_failed", "tenantID", tenantID)
		common.Success(c, gin.H{
			"answers":        []interface{}{},
			"conversationId": 0,
			"degraded":       true,
			"message":        "AI 服务暂时不可用，请稍后重试",
		})
		return
	}

	common.Success(c, gin.H{
		"answers":        result.Answers,
		"conversationId": result.ConversationID,
		"promptVersion":  result.PromptVersion,
		"model":          result.Model,
		"confidence":     result.Confidence,
		"auditId":        result.AuditID,
	})
}

// ChatStream handles POST /api/v1/ai/chat/stream and emits Server-Sent Events.
// Events:
//   - event: sources        data: [{objectType,id,title,snippet,score,...}]
//   - event: delta          data: {"content": "..."}
//   - event: done           data: {"conversationId": <id>}
//   - event: error          data: {"message": "..."}
func (h *Handler) ChatStream(c *gin.Context) {
	var req struct {
		Query          string `json:"query" binding:"required"`
		PageSize       int    `json:"pageSize"`
		ConversationID int    `json:"conversationId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	userID := c.GetInt("user_id")
	role := c.GetString("role")
	if tenantID <= 0 || userID <= 0 || strings.TrimSpace(role) == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		// Streaming not supported: fall back to a normal chat response so the
		// client still gets an answer.
		answers, convID, err := h.svc.Chat(
			knowledgeaccess.WithViewer(c.Request.Context(), knowledgeaccess.Viewer{UserID: userID, Role: role}),
			tenantID, userID, req.Query, req.PageSize, req.ConversationID)
		if err != nil {
			common.FailWithErr(c, err, "操作失败")
			return
		}
		common.Success(c, gin.H{"answers": answers, "conversationId": convID})
		return
	}

	writeEvent := func(event string, payload interface{}) {
		if !c.Writer.Written() {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Accel-Buffering", "no")
		}
		buf, err := json.Marshal(payload)
		if err != nil {
			return
		}
		// Multi-line data payloads must be prefixed on each line, but json.Marshal
		// produces a single line, so a single data: prefix is sufficient.
		_, _ = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, string(buf))
		flusher.Flush()
	}

	onSources := func(items []map[string]any) {
		writeEvent("sources", items)
	}
	onDelta := func(delta string) {
		writeEvent("delta", map[string]string{"content": delta})
	}

	// 注入访问者身份：AI 助手主链路，RAG 据此做知识分类可见性过滤（L0 权限边界）
	convID, _, err := h.svc.ChatStream(
		knowledgeaccess.WithViewer(c.Request.Context(), knowledgeaccess.Viewer{UserID: userID, Role: role}),
		tenantID, userID, role, req.Query, req.PageSize, req.ConversationID, onSources, onDelta)
	if err != nil {
		var access *chatAccessError
		if errors.As(err, &access) {
			respondConversationError(c, access.cause)
			return
		}
		h.svc.logger.Warnw("AI ChatStream 失败", "error_class", "stream_failed", "tenantID", tenantID)
		// 配额/限流拒绝携带可行动文案：SSE 已 200 开头，客户端只能靠 event 里
		// 的语义字段区分「稍后再试（预算）」与「服务故障」。
		payload := map[string]string{"message": "AI 服务暂时不可用，请稍后重试"}
		if errors.Is(err, dto.ErrQuotaExceeded) {
			payload["reason"] = "quota_exceeded"
			payload["message"] = "本月 AI token 配额已用完，请联系管理员调整配额或下月再试"
		} else if errors.Is(err, dto.ErrRateLimited) {
			payload["reason"] = "rate_limited"
			payload["message"] = "请求过于频繁，请稍后重试"
		}
		writeEvent("error", payload)
		return
	}
	writeEvent("done", map[string]int{"conversationId": convID})
}

// ListConversations handles GET /api/v1/ai/conversations
func (h *Handler) ListConversations(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	if c.GetInt("user_id") <= 0 || c.GetString("role") == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}
	userID := c.GetInt("user_id")
	convs, err := h.svc.ListConversations(c.Request.Context(), tenantID, userID)
	if err != nil {
		common.FailWithErr(c, err, "获取会话列表失败")
		return
	}
	common.Success(c, gin.H{"items": convs})
}

// GetConversation handles GET /api/v1/ai/conversations/:id
func (h *Handler) GetConversation(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 || c.GetString("role") == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的会话ID")
		return
	}
	// 会话是用户私有的：校验租户 + 属主。他人会话与不存在都走同一条 404 路径，
	// 不通过错误差异暴露「这个 id 是否存在」。DB 故障必须走 500，不能折叠成 404。
	messages, err := h.svc.GetConversationMessages(c.Request.Context(), id, tenantID, userID)
	if err != nil {
		respondConversationError(c, err)
		return
	}
	common.Success(c, gin.H{"items": messages})
}

// DeleteConversation handles DELETE /api/v1/ai/conversations/:id
func (h *Handler) DeleteConversation(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 || c.GetString("role") == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的会话ID")
		return
	}
	if err := h.svc.DeleteConversation(c.Request.Context(), id, tenantID, userID); err != nil {
		respondConversationError(c, err)
		return
	}
	common.Success(c, nil)
}

// respondConversationError 会话读/删的错误分类单一事实源：
// ent.NotFoundError（真不存在，以及跨租户/跨用户经谓词表现为 not found）统一
// 404「会话不存在」——保留防枚举语义，不泄露资源存在性；其余（DB 故障等）
// 交 RespondError 归 500，原始驱动错误只进日志、不进响应。
func respondConversationError(c *gin.Context, err error) {
	var notFound *ent.NotFoundError
	if errors.As(err, &notFound) {
		common.NotFound(c, "会话不存在")
		return
	}
	common.RespondError(c, err, "会话操作失败")
}

// analysisReadScope 计算分析历史读面的归属收窄参数。
//
// 列表与详情两条读面共用这一个判定入口——各写一份必然漂移，漂移的后果正是
// 「列表里看不到，但知道 id 就能点开详情」。判据与 AI 域其余读面（工具调用
// 列表/详情/轮次，r18/r36）同源：
//   - 持 ai:approve → 租户全量（审批/审计链不破）；
//   - 不持       → 仅本人发起的分析；
//   - entClient 为 nil（RBAC 真源不可读）→ fail-closed 收窄到本人；
//   - 用 AuthorizeResource（多角色）而非单角色入口：附加角色同样生效，
//     与主角色物化到 context 的 RBACMiddleware 一致。
//
// 返回 (scope, ok)：ok=false 表示身份上下文缺失（缺 user_id），调用方必须
// 直接 401，不得继续用零值 userID 走后续查询。
func (h *Handler) analysisReadScope(c *gin.Context, tenantID int) (AnalysisReadScope, bool) {
	userID := c.GetInt("user_id")
	if userID <= 0 {
		return AnalysisReadScope{}, false
	}
	canApprove := h.svc.entClient != nil &&
		middleware.AuthorizeResource(c.Request.Context(), h.svc.entClient,
			middleware.GetContextRoles(c), "ai", "approve", tenantID)
	if canApprove {
		return AnalysisReadScope{FullAccess: true}, true
	}
	return AnalysisReadScope{FullAccess: false, OwnerUserID: userID}, true
}

// ListAIAnalysisResults handles GET /api/v1/ai/analysis-results
func (h *Handler) ListAIAnalysisResults(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	scope, ok := h.analysisReadScope(c, tenantID)
	if !ok {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}
	analysisType := c.Query("type")
	limit := 20
	if l := c.Query("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	results, err := h.svc.ListAIAnalysisResults(c.Request.Context(), tenantID, analysisType, limit, scope)
	if err != nil {
		common.FailWithErr(c, err, "获取分析历史失败")
		return
	}
	common.Success(c, gin.H{"items": results})
}

// GetAIAnalysisResult handles GET /api/v1/ai/analysis-results/:id
func (h *Handler) GetAIAnalysisResult(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	scope, ok := h.analysisReadScope(c, tenantID)
	if !ok {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的记录ID")
		return
	}
	result, err := h.svc.GetAIAnalysisResult(c.Request.Context(), id, tenantID, scope)
	if err != nil {
		// 读他人记录与「不存在」同码（404），不通过错误差异暴露 id 是否存在。
		// 保留 FailWithErr 的业务错误语义（如仓储 fail-closed 配置错误），
		// 但按 id 寻址的分析详情，NotFound 是最贴合的对外码。
		if ent.IsNotFound(err) {
			common.NotFound(c, "分析结果不存在")
			return
		}
		common.FailWithErr(c, err, "获取分析结果失败")
		return
	}
	common.Success(c, result)
}

// DeleteAIAnalysisResult handles DELETE /api/v1/ai/analysis-results/:id
func (h *Handler) DeleteAIAnalysisResult(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的记录ID")
		return
	}
	if err := h.svc.DeleteAIAnalysisResult(c.Request.Context(), id, tenantID); err != nil {
		common.FailWithErr(c, err, "删除分析结果失败")
		return
	}
	common.Success(c, nil)
}

// GetDeepAnalytics handles POST /api/v1/ai/analytics
func (h *Handler) GetDeepAnalytics(c *gin.Context) {
	var req dto.DeepAnalyticsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	// R1：viewer 只从认证上下文取，报表与列表/导出共用同一行级谓词。
	userID, role := handlerctx.ReportViewer(c)
	viewer := dto.DashboardViewer{UserID: userID, Role: role}
	res, err := h.svc.GetDeepAnalytics(c.Request.Context(), &req, tenantID, viewer)
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}
	common.Success(c, res)
}

// GetTrendPrediction handles POST /api/v1/ai/predictions
func (h *Handler) GetTrendPrediction(c *gin.Context) {
	var req dto.TrendPredictionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	// userID 用于把预测底账归属到具体操作者：谁依据这组预测做了决策，事后可追。
	userID := c.GetInt("user_id")
	// R1：预测底账归属用 userID；统计范围另用 viewer（角色 + 用户 ID）。
	_, role := handlerctx.ReportViewer(c)
	viewer := dto.DashboardViewer{UserID: userID, Role: role}
	res, err := h.svc.GetTrendPrediction(c.Request.Context(), &req, tenantID, userID, viewer)
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}
	common.Success(c, res)
}

// AnalyzeTicket handles POST /api/v1/ai/tickets/:id/analyze
func (h *Handler) AnalyzeTicket(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid ticket id")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")

	res, err := h.svc.AnalyzeTicketWithAudit(c.Request.Context(), id, tenantID, userID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, res)
}

// InvestigateTicket handles POST /api/v1/ai/tickets/:id/investigate.
//
// 触发一等公民的工单调查编排（triage → KB → CMDB → LLM 综合）。错误映射：
// 目标工单不存在（含跨租户，不泄漏存在性）→ 404；编排依赖未装配 → 503。
func (h *Handler) InvestigateTicket(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid ticket id")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID, role := handlerctx.ReportViewer(c)
	if userID <= 0 {
		common.AuthFailed(c, "用户信息缺失")
		return
	}

	res, err := h.svc.InvestigateTicket(c.Request.Context(), id, tenantID, userID, role)
	if err != nil {
		if errors.Is(err, ErrInvestigationTicketNotFound) {
			common.NotFoundWithErr(c, err, "工单不存在")
			return
		}
		if errors.Is(err, ErrInvestigationUnavailable) {
			common.Fail(c, common.ServiceUnavailableCode, "AI 工单调查服务尚未就绪")
			return
		}
		common.FailWithErr(c, err, "工单调查失败")
		return
	}
	common.Success(c, res)
}

// AnalyzeIncident handles POST /api/v1/ai/incidents/:id/analyze.
func (h *Handler) AnalyzeIncident(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid incident id")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	res, err := h.svc.AnalyzeIncidentWithAudit(c.Request.Context(), id, tenantID, userID)
	if err != nil {
		if errors.Is(err, dto.ErrIncidentNotFound) {
			common.NotFoundWithErr(c, err, "事件不存在")
			return
		}
		if errors.Is(err, dto.ErrAIAnalysisUnavailable) {
			common.Fail(c, common.ServiceUnavailableCode, "AI 事件分析服务尚未就绪")
			return
		}
		common.FailWithErr(c, err, "事件分析失败")
		return
	}
	common.Success(c, res)
}

// SummarizeTicket handles GET /api/v1/ai/tickets/:id/summary
// B9: AI 工单总结 - 优先用 LLM，fallback 用字段拼接
func (h *Handler) SummarizeTicket(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid ticket id")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	// userID 用于把决策底账归属到具体操作者：谁采纳/拒绝了这条 AI 建议，
	// 事后要能追到人。取不到时传 0（skill 等无用户上下文的调用同此）。
	userID := c.GetInt("user_id")

	summary, err := h.svc.SummarizeTicket(c.Request.Context(), id, tenantID, userID)
	if err != nil {
		h.svc.logger.Warnw("AI摘要失败，返回降级响应", "error", err, "ticketID", id)
		common.Success(c, gin.H{
			"degraded": true,
			"message":  "AI 摘要服务暂时不可用，请稍后重试",
			"summary":  "",
		})
		return
	}
	common.Success(c, summary)
}

// SaveFeedback handles POST /api/v1/ai/feedback
func (h *Handler) SaveFeedback(c *gin.Context) {
	var req struct {
		Kind     string  `json:"kind" binding:"required"`
		Query    string  `json:"query"`
		ItemType *string `json:"itemType"`
		ItemID   *int    `json:"itemId"`
		Useful   bool    `json:"useful" binding:"required"`
		Score    *int    `json:"score"`
		Notes    *string `json:"notes"`
		Accepted *bool   `json:"accepted"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")
	requestID := c.GetString("request_id")
	if requestID == "" {
		// 幂等/归因身份禁止拼时间戳（AGENTS.md）：随机 128-bit ID 兜底，
		// 用户归属已由 tenant_id/user_id 列承载，不再拼进 ID。
		requestID = ledgerRequestID(c.Request.Context(), "feedback")
	}

	var itemTypeVal string
	if req.ItemType != nil {
		itemTypeVal = *req.ItemType
	}

	err := h.svc.SaveFeedback(c.Request.Context(), tenantID, userID, requestID, req.Kind, req.Query, itemTypeVal, req.ItemID, req.Useful, req.Score, req.Notes, req.Accepted)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, gin.H{"message": "Feedback saved"})
}

// RecordAudit handles POST /api/v1/ai/audit.
// It records the GA AI trace contract without allowing the AI to auto-apply high-risk actions.
func (h *Handler) RecordAudit(c *gin.Context) {
	var req struct {
		Scenario      string                 `json:"scenario" binding:"required"`
		InputRef      string                 `json:"inputRef" binding:"required"`
		PromptVersion string                 `json:"promptVersion"`
		Model         string                 `json:"model"`
		Confidence    float64                `json:"confidence"`
		Suggestion    map[string]interface{} `json:"suggestion" binding:"required"`
		Accepted      bool                   `json:"accepted"`
		Notes         string                 `json:"notes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	// 置信度契约统一 0-1：超出区间或 NaN/Inf 一律 400，不再静默 clamp——
	// 非法值进入 evaluator 的置信度校准分桶会把整个桶污染成"低置信"。
	if req.Confidence < 0 || req.Confidence > 1 || math.IsNaN(req.Confidence) || math.IsInf(req.Confidence, 0) {
		common.Fail(c, common.ValidationError, "confidence 必须在 0-1 之间（0 与 1 边界合法）")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	requestID := c.GetString("request_id")
	if requestID == "" {
		// 幂等/归因身份禁止拼时间戳（AGENTS.md）：随机 128-bit ID 兜底。
		requestID = ledgerRequestID(c.Request.Context(), "ai_audit")
	}

	notePayload := map[string]interface{}{
		"promptVersion": req.PromptVersion,
		"model":         req.Model,
		"confidence":    req.Confidence,
		"suggestion":    req.Suggestion,
		"notes":         req.Notes,
	}
	noteBytes, _ := json.Marshal(notePayload)
	note := string(noteBytes)
	itemType := "ai_audit"
	score := int(req.Confidence * 100)
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}

	if err := h.svc.SaveFeedback(c.Request.Context(), tenantID, userID, requestID, req.Scenario, req.InputRef, itemType, nil, req.Accepted, &score, &note, &req.Accepted); err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, gin.H{
		"requestId":     requestID,
		"scenario":      req.Scenario,
		"inputRef":      req.InputRef,
		"promptVersion": req.PromptVersion,
		"model":         req.Model,
		"confidence":    req.Confidence,
		"accepted":      req.Accepted,
	})
}

// GetEvaluation handles GET /api/v1/ai/evaluation.
// 输出 AI 评估报告：按场景的有用率、置信度校准、平台级 LLM 成功率/延迟。
func (h *Handler) GetEvaluation(c *gin.Context) {
	days := queryInt(c, "days", 30)
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	report, err := h.svc.Evaluate(c.Request.Context(), tenantID, days)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, report)
}

// GetAuditLogs handles GET /api/v1/ai/audit-logs.
// 分页查询 AI 审计记录（item_type='ai_audit'），可按场景 kind 过滤。
//
// 读面收口（V4.0 r27）：路由闸 ai:read 是 end_user 也持有的入口权限，审计行里
// 却有 suggestionBody/decidedBy/notes 等全租户敏感内容。与 r18 的 tool
// invocations 同一判据——「能看见」与「能决策」是两个层次，动作受 ai:write
// 门控不等于读面安全。这里按决策端点 PATCH /ai/audit-logs/:id 的同一权限码
// ai:write 分段：
//   - 持 ai:write（管理员/知识管理员）→ 原全量行为不变；
//   - 不持 → 只返回本人发起的审计行（不是 403：查自己的是合理需求）；
//   - entClient 为 nil（RBAC 真源不可读）→ fail-closed 收窄到本人；
//   - 缺 user_id → 401，不得静默按租户全量。
//
// 判定走 middleware.AuthorizeResource（多角色），不用单角色便捷入口——否则
// 附加角色授予的 ai:write 会被忽略，管理员被误降级成只看自己的。
// 信封保持平台标准五键不变（不另加 scope 键）：前端「我的 AI 操作」与
// 管理审计页是两个独立入口，各自语义由入口决定，无需在响应体重复声明范围。
func (h *Handler) GetAuditLogs(c *gin.Context) {
	pg := common.GetPaginationFromQuery(c)
	days := queryInt(c, "days", 90)
	kind := c.Query("kind")
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		// ResolveTenantID 已按中间件契约写入 401/403/500，不能再写第二个响应体。
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}

	canAuditAll := h.svc.entClient != nil &&
		middleware.AuthorizeResource(c.Request.Context(), h.svc.entClient,
			middleware.GetContextRoles(c), "ai", "write", tenantID)
	ownerUserID := userID
	if canAuditAll {
		ownerUserID = 0 // 管理视图：不按发起人收窄
	}

	entries, total, err := h.svc.ListAuditLogsForUser(c.Request.Context(), tenantID, ownerUserID, pg.Page, pg.PageSize, kind, days)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.SuccessWithPagination(c, entries, pg.Page, pg.PageSize, int64(total))
}

// UpdateAuditAccepted handles PATCH /api/v1/ai/audit-logs/:id.
//
// AI Audit accept/reject feedback loop 闭合：让
// 操作者在 Audit Console 详情 Drawer 里点 Accept/Revoke 翻转
// 已记录的决策。原 ai_feedbacks 表写时即终态（append-only），
// 现在允许 PATCH 翻 accepted 列；用 usecase / version 不变量校验
// 不在此层（粗粒度足够）。
//
// V3.0 §10 决策绑定：决策者身份（认证上下文的 user_id）随 accepted
// 一并落库（decided_by/decided_at）。此前 handler 根本不取 user_id，
// 「谁批的」在整条链路上无处可查——审计行看起来闭环，证据链实际断裂。
// 身份缺失直接 401 拒绝：宁可失败也不落「不知道谁批的」决策行。
//
// V3.0 §10 内容绑定：请求可携带 suggestionFingerprint（决策方读到的内容
// 指纹）。服务端重算库内当前指纹并比对，失配即 409 拒绝本次决策——
// 这正是「如果审批后操作参数发生变化，必须重新评估并重新审批」的落点：
// 操作者看到的是旧内容却要批新内容时，必须先重新查看再重新决策。
// 未携带指纹时不阻断（旧客户端兼容），但那条路径不提供内容保护。
func (h *Handler) UpdateAuditAccepted(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		common.ParamErrorWithErr(c, err, "id 参数非法")
		return
	}
	var req struct {
		Accepted *bool `json:"accepted" binding:"required"`
		// SuggestionFingerprint 是**可选**的：携带则强制比对，失配 409；
		// 不携带则跳过比对（客户端未升级时的兼容路径）。
		SuggestionFingerprint string `json:"suggestionFingerprint"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	actorID := c.GetInt("user_id")
	if actorID <= 0 {
		common.Fail(c, common.AuthFailedCode, "决策者身份缺失，无法记录审计决策")
		return
	}

	if err := h.svc.UpdateAuditAccepted(c.Request.Context(), tenantID, id, actorID, *req.Accepted, req.SuggestionFingerprint); err != nil {
		switch {
		case errors.Is(err, dto.ErrFeedbackNotFound):
			common.NotFoundWithErr(c, err, "audit-logs 行不存在或非 ai_audit")
			return
		case errors.Is(err, dto.ErrFeedbackContentChanged):
			// 409 而不是 400：请求本身合法，是被审内容的状态变了。
			// 文案要给出可行动的下一步——重新查看内容后再决策。
			common.Fail(c, common.ConflictCode,
				"该 AI 建议的内容已变更，请重新查看后再决策")
			return
		}
		common.FailWithErr(c, err, "更新 accepted 失败")
		return
	}
	common.Success(c, gin.H{"id": id, "accepted": *req.Accepted, "decidedBy": actorID})
}

// queryInt 解析正整数查询参数，非法/缺失时回退到默认值。
func queryInt(c *gin.Context, key string, def int) int {
	if v := c.Query(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// GetMetrics handles GET /api/v1/ai/metrics.
func (h *Handler) GetMetrics(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	lookbackDays := 7
	if daysStr := c.Query("days"); daysStr != "" {
		if days, err := strconv.Atoi(daysStr); err == nil && days > 0 && days <= 365 {
			lookbackDays = days
		}
	}
	metrics, err := h.svc.GetMetrics(c.Request.Context(), tenantID, lookbackDays)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, metrics)
}

// KnowledgeSearch handles POST /api/v1/ai/rag/search - RAG search over knowledge base
func (h *Handler) KnowledgeSearch(c *gin.Context) {
	var req struct {
		Query    string `json:"query" binding:"required"`
		PageSize int    `json:"pageSize" binding:"min=0,max=100"`
		Type     string `json:"type" binding:"omitempty,oneof=kb incident"` // kb|incident
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	userID := c.GetInt("user_id")
	role := c.GetString("role")
	if tenantID <= 0 || userID <= 0 || strings.TrimSpace(role) == "" {
		common.AuthFailed(c, "缺少有效身份上下文")
		return
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		common.ParamError(c, "请输入检索关键词")
		return
	}
	limit := req.PageSize
	if limit <= 0 {
		limit = 5
	}

	ctx := knowledgeaccess.WithViewer(c.Request.Context(), knowledgeaccess.Viewer{UserID: userID, Role: role})
	if req.Type == "incident" {
		rows, err := h.svc.SearchIncidentHistory(ctx, tenantID, req.Query, limit, middleware.GetContextRoles(c))
		if err != nil {
			common.RespondError(c, err, "检索历史事件失败")
			return
		}
		common.Success(c, gin.H{"items": rows, "degraded": false})
		return
	}
	result, err := h.svc.SearchKnowledge(ctx, tenantID, req.Query, req.Type, limit)
	if err != nil {
		h.svc.logger.Warnw("AI知识搜索失败，返回降级响应", "error_class", "retrieval_failed", "tenantID", tenantID)
		common.Success(c, gin.H{
			"items":    []interface{}{},
			"degraded": true,
			"message":  "AI 搜索服务暂时不可用，请稍后重试",
		})
		return
	}
	items := knowledgeSearchItems(result, limit)
	degraded := false
	for _, item := range items {
		if item["degraded"] == true {
			degraded = true
			break
		}
	}
	common.Success(c, gin.H{"items": items, "degraded": degraded})
}

// Triage handles POST /api/v1/ai/triage - Ticket classification and recommendation
//
// ticketId 可选：带上后按工单幂等（同一工单只分析一次，重复进入详情页复用既有结论），
// 避免每次刷新都重跑模型并让分类在多次之间漂移（prod 实测 F2）。
func (h *Handler) Triage(c *gin.Context) {
	var req struct {
		TicketID    int    `json:"ticketId"`
		Title       string `json:"title" binding:"required"`
		Description string `json:"description"`
		Category    string `json:"category"`
		Priority    string `json:"priority"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BindValidationError(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}

	result, err := h.svc.TriageTicket(c.Request.Context(), tenantID, c.GetInt("user_id"), req.Title, req.Description, req.Category, req.Priority, req.TicketID)
	if err != nil {
		h.svc.logger.Warnw("AI分诊失败，返回降级响应", "error", err, "tenantID", tenantID)
		common.Success(c, gin.H{
			"title":       req.Title,
			"description": req.Description,
			"suggestions": map[string]interface{}{},
			"degraded":    true,
			"message":     "AI 分诊服务暂时不可用，请稍后重试",
		})
		return
	}
	common.Success(c, result)
}

// CreateTicketByAI handles POST /api/v1/ai/ticket/create
// 通过 AI 解析自然语言描述，智能分析描述并返回工单创建建议
func (h *Handler) CreateTicketByAI(c *gin.Context) {
	var req struct {
		Description string `json:"description" binding:"required"`
		TenantID    int    `json:"tenantId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}

	// 调用 AI 分析描述，返回工单创建建议
	result, err := h.svc.CreateTicketByAI(c.Request.Context(), req.Description, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "AI ticket creation failed")
		return
	}
	common.Success(c, result)
}

// GetToolInvocation handles GET /api/v1/agent/tools/:id
// 查询工具执行记录（跨租户隔离）
//
// 读面收口（V4.0 r36）：路由闸只有 ai:read（end_user 持有），而仓储原实现
// 只按 tenant_id 过滤——普通用户只要知道一个 invocation id 就能读走全租户
// 任何人的调用详情：工具名、风险等级、**服务端解包后的真实参数**（可能带
// 凭据、内网地址、他人单据内容）、执行结果、策略版本。
//
// 与 r18 已修的列表读面同源判据：「能看见」与「能审批」是两个层次的权限。
// r18 把列表收口了，详情与轮次两条读面漏了——列表安全而详情可越权，
// 是最容易被误判为「已收口」的状态。
//
// 现在按 ai:approve 分段（判定入口与审批端点同源）：
//   - 持 ai:approve → 租户全量（审批链需要读他人参数，不破）；
//   - 不持          → 仅本人发起；读他人的按「不存在」处理（404），
//     与「不存在」同码，避免从错误差异反推 id 存在性；
//   - 判定不可读（entClient=nil）→ fail-closed 收窄到本人；
//   - 缺 user_id → 401，不得静默按租户全量。
func (h *Handler) GetToolInvocation(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid invocation id")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}

	ownerUserID := h.invocationReadScope(c, tenantID, userID)
	inv, err := h.svc.repo.GetToolInvocationScoped(c.Request.Context(), id, tenantID, ownerUserID)
	if err != nil {
		if ent.IsNotFound(err) {
			// 「不存在」与「存在但不属于你」同码：不从错误差异暴露 id 存在性。
			common.Fail(c, common.NotFoundCode, "invocation not found")
			return
		}
		h.svc.logger.Warnw("查询工具调用详情失败", "error", err, "tenantID", tenantID)
		common.Fail(c, common.InternalErrorCode, "查询工具调用失败")
		return
	}
	// 统一走 toolInvocationView：此前这里手写一份 gin.H，导致新增审计字段
	// （policyVersion/runId）只在列表页出现、详情页缺失。审计字段的字段级
	// 漂移比缺字段更糟——详情页是复查单条调用时唯一会看的页面。
	common.Success(c, h.toolInvocationView(c.Request.Context(), tenantID, inv))
}

// invocationReadScope 计算工具调用读面的「按发起人收窄」参数。
//
// 返回 ownerUserID：
//   - 0 → 不收窄（持 ai:approve 的审批人视角，与列表读面同一判定）；
//   - > 0 → 只读该用户发起的记录（普通用户视角 / 判定不可读时的 fail-closed）。
//
// 判定入口必须与审批端点 POST /agent/tools/:id/approve 同源：
// 用 middleware.AuthorizeResource（多角色，主角色 + 附加角色）而不是
// 单角色便捷入口——只读主角色会让「附加角色授予的 ai:approve」失效，
// 表现为「审批队列是空的」而不是报错。
//
// entClient 为 nil 时判定必然不可读，此时**收窄**（返回 userID）而不是
// 放宽：权限系统读不出来时，「看得更多」永远是错的那一侧。
//
// 三条读面（列表 / 详情 / 轮次）共用这一个函数：分段口径一旦分叉，
// 就会出现「列表里看不到、详情里能点开」这种前后不一致的越权缺口。
func (h *Handler) invocationReadScope(c *gin.Context, tenantID, userID int) int {
	canApprove := h.svc.entClient != nil &&
		middleware.AuthorizeResource(c.Request.Context(), h.svc.entClient,
			middleware.GetContextRoles(c), "ai", "approve", tenantID)
	if canApprove {
		return 0
	}
	return userID
}

// invocationPolicyMeta 返回该工具对应权限码的风险摘要，供展示面使用。
// 策略不可读时返回 unknown/0：展示面不因目录不可读整体失败，
// 安全判定仍以执行时 Gate 2.5 严格路径为准。

// toolInvocationView 把工具调用记录序列化成 API 响应体。
//
// 收敛成单一函数而不是三处各写一份 gin.H：字段集合一旦分叉，
// 必然出现「详情页有、列表页没有」的字段级漂移——审计字段尤其不能这样，
// 复查时看不到策略版本就等于没记。
//
// policyVersion 原样透出三态（空串 / unknown / 指纹），不在此处做解释性改写：
// 读面把语义翻译成「人类友好」会掩盖「读不出来」与「无策略参与」的区别。
func (h *Handler) toolInvocationView(ctx context.Context, tenantID int, inv *ToolInvocation) gin.H {
	riskLevel, minApprovals := h.invocationPolicyMeta(ctx, tenantID, inv.ToolName)
	// 信封是服务端内部存储格式，绝不能原样透出给客户端；解码失败时保留
	// 原始文本供审计排查，并显式标记 identitySource=unreadable，不静默伪装。
	argsOut, principalOut, identitySource := inv.Arguments, "", "unreadable"
	if decoded, derr := invocationid.Decode(inv.Arguments, inv.PolicyVersion, inv.UserID); derr == nil {
		buf, _ := json.Marshal(decoded.Args)
		argsOut = string(buf)
		principalOut, identitySource = decoded.Principal, decoded.Source
	}
	return gin.H{
		"id":               inv.ID,
		"toolName":         inv.ToolName,
		"arguments":        argsOut,
		"principal":        principalOut,
		"identitySource":   identitySource,
		"result":           inv.Result,
		"error":            inv.Error,
		"status":           inv.Status,
		"needsApproval":    inv.NeedsApproval,
		"approvalState":    inv.ApprovalState,
		"approvalReason":   inv.ApprovalReason,
		"permissionCheck":  inv.PermissionCheck,
		"permissionReason": inv.PermissionReason,
		"requestId":        inv.RequestID,
		"createdAt":        inv.CreatedAt,
		"conversationId":   inv.ConversationID,
		"userId":           inv.UserID,
		// Phase B6：业务单据强关联（0 表示无关联）
		"ticketId":     inv.TicketID,
		"changeId":     inv.ChangeID,
		"riskLevel":    riskLevel,
		"minApprovals": minApprovals,
		// 审计回放（2026-11-21）
		"policyVersion": inv.PolicyVersion,
		"runId":         inv.RunID,
		// 预演标记（2026-11-21）。读面必须带上它：审批队列虽然已把
		// dry_run=true 排除在外，但「按运行轮次」读面（ListRunInvocations）
		// 与详情读面会同时出现真实调用与预演记录，消费方（前端调用链视图、
		// 事后审计）只有拿到这个布尔值才能区分「这一步真的发生了」与
		// 「这一步只是在问会发生什么」。漏掉它，预演就会在回放里被当成真实动作。
		"dryRun": inv.DryRun,
	}
}

// ListToolInvocations handles GET /api/v1/agent/tools/invocations
// 列出工具调用审批记录，供审批人查看待办。默认返回 pending（待审批），
// 支持 ?state=approved|rejected|auto 查看其它状态。跨租户隔离由 tenant_id 强制。
//
// 每条记录附带该工具对应权限码的运行期策略摘要（riskLevel/minApprovals），
// 供审批页展示风险分级与审批进度。策略缺失时降级为 unknown/0：
// 展示面不因目录不可读而整体失败，安全判定仍以执行时 Gate 2.5 严格路径为准。
//
// 读面收口（2026-12-08）：路由闸是 ai:read，而 end_user 持有该码——原实现
// 让普通用户读到**整个租户**的待批调用（工具名、风险等级、调用参数）。参数是
// 服务端解包后的真实业务载荷，可能带着凭据、内网地址、他人单据内容。
// 「能看见」与「能审批」是两个不同层次的权限，不能共用一个码。
//
// 现在按 ai:approve 分段：
//   - 有 ai:approve：审批人视角，看租户内该状态的全部调用（原行为不变）。
//   - 无 ai:approve：只返回**本人发起**的调用，供「我的 AI 操作」自查。
//     不是返回 403——用户查自己的调用是合理需求，一刀切拒绝会把正常页面弄坏。
//
// 判定复用 middleware.HasResourcePermission（与 ListTools 同源，不建第二套 RBAC 求值）。
// 响应显式携带 scope=tenant|own，让调用方知道自己看到的是哪一层，
// 而不是让人从条数猜——少了这个字段，「只看到自己 3 条」会被误读成「队列只有 3 条」。
func (h *Handler) ListToolInvocations(c *gin.Context) {
	state := c.Query("state")
	if state == "" {
		state = "pending"
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}

	// 无 ai:approve 则收窄到本人发起；判定不可读时 middleware 侧 fail-closed
	// （返回 false），即「读不出权限就不给租户全量视图」，这是安全的一侧。
	//
	// 判定与详情 / 轮次两条读面共用 invocationReadScope：三处各写一份判定
	// 必然漂移，漂移的后果是「列表里看不到、详情里能点开」这种前后不一致
	// 的越权缺口——比单点越权更难被发现。
	ownerUserID := h.invocationReadScope(c, tenantID, userID)
	canApprove := ownerUserID == 0

	filter := ToolInvocationListFilter{
		TenantID:      tenantID,
		State:         state,
		FilterByOwner: !canApprove,
		OwnerUserID:   userID,
	}
	scope := "tenant"
	if !canApprove {
		scope = "own"
	}

	invs, err := h.svc.repo.ListToolInvocations(c.Request.Context(), filter)
	if err != nil {
		h.svc.logger.Warnw("查询工具调用列表失败", "error", err, "tenantID", tenantID, "scope", scope)
		common.Fail(c, common.InternalErrorCode, "查询工具调用失败")
		return
	}

	items := make([]gin.H, 0, len(invs))
	for _, inv := range invs {
		items = append(items, h.toolInvocationView(c.Request.Context(), tenantID, inv))
	}
	common.Success(c, gin.H{"items": items, "state": state, "scope": scope})
}

// ControlPlaneOverview handles GET /api/v1/agent/control-plane
//
// 一次请求返回 AI 工具控制面的当前状态：工具可见面（按当前角色）、
// 待批队列（四种审批态分别计数）、策略配置面（配了/没配/配坏了）、
// 最近拒绝（仅真实调用，排除预演）。
//
// 为什么需要一个聚合读面（《Agent 控制面差距报告》P2-5）：
// 现在判断「策略是否生效」要分别调 /permissions/:id/policy 与
// /agent/tools/invocations?state=pending，再自己拿工具清单比可见性——
// 三个真源、三次请求，运维只能人工拼装，「昨天改的策略到底生效没有」
// 这个最常见的问题没有确定答案。
//
// **本端点不做任何判定**：不跑 evaluateToolCall、不重算 Gate 2/Gate 2.5。
// 一旦聚合面自己判定一次，它就成了第二个判定点，与真实执行路径分叉——
// 那正是本项目明令禁止的。「现在是什么样」走本端点，
// 「允不允许」走 dry-run / review。
//
// 失败语义：任一真源读失败即整单 500，绝不返回部分数据。
// 半真半假的运维视图比没有视图更危险——看到「0 个待批」会让人以为
// 队列已清空，而实际是查询失败了。
func (h *Handler) ControlPlaneOverview(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	role := c.GetString("role")
	userID := c.GetInt("user_id")
	if tenantID <= 0 || role == "" {
		common.Fail(c, common.AuthFailedCode, "缺少有效身份上下文")
		return
	}
	// 缺 user_id 必须 401：不能让零值 userID 走「不收窄」的租户全量分支，
	// 否则任何注入了 tenant_id/role 却漏了 user_id 的链路都能读走全租户拒绝记录。
	if userID <= 0 {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}
	if h.svc.entClient == nil || h.svc.tools == nil {
		common.Fail(c, common.ServiceUnavailableCode, "AI 工具权限服务未就绪")
		return
	}

	// 与工具调用列表/详情/轮次、分析历史共用同一个分段判定：持 ai:approve
	// 看全量，不持只看本人，RBAC 真源不可读时 fail-closed 收窄。
	ownerUserID := h.invocationReadScope(c, tenantID, userID)
	overview, err := h.svc.GetControlPlaneOverviewScoped(c.Request.Context(), tenantID, role, ownerUserID)
	if err != nil {
		h.svc.logger.Warnw("聚合控制面读面失败", "error", err, "tenantID", tenantID, "role", role)
		common.Fail(c, common.InternalErrorCode, "聚合控制面数据失败")
		return
	}

	common.Success(c, overview)
}

// ListRunInvocations handles GET /api/v1/agent/runs/:runId/invocations
//
// 按运行轮次返回该轮全部工具调用（含只读审计行），按时间正序。
// 这是「不可抵赖审计」的读面：调用链按发生顺序排列，每步带
// policyVersion（依据哪版策略放行）与 approvalState（是否需要及是否通过审批）。
//
// 跨租户隔离：run_id 是调用方可传的字符串，仓储层强制带 tenant_id 谓词；
// 若只按 run_id 查，任何人都能读到别人的运行记录。
//
// 读面收口（V4.0 r36）：租户隔离挡不住**同租户内**的越权——run_id 由服务端
// 生成（run_ + 32 hex）但会随响应回传给调用方，拿到别人的 run_id 就能读走
// 整轮证据链（工具名 + 真实参数 + 结果 + 策略版本）。路由闸只有 ai:read
// （end_user 持有），因此按 ai:approve 分段：持码看整轮，不持只看本人发起。
// 判定与列表 / 详情两条读面共用 invocationReadScope，避免口径分叉。
//
// 空 run_id 返回 400 而不是全表：空串语义是「不属于任何运行轮次」，
// 没有可聚合的内容，静默返回空集会让调用方以为「这轮什么都没做」。
func (h *Handler) ListRunInvocations(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("runId"))
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	if userID <= 0 {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return
	}
	if runID == "" {
		common.Fail(c, common.ParamErrorCode, "runId 不能为空")
		return
	}
	// 长度上限：run_id 是客户端可控字符串，超长值会让索引查询退化为扫表，
	// 也会污染审计日志。64 字符足以覆盖当前生成格式（run_ + 32 hex）。
	if len(runID) > 64 {
		common.Fail(c, common.ParamErrorCode, "runId 过长")
		return
	}

	ownerUserID := h.invocationReadScope(c, tenantID, userID)
	invs, err := h.svc.repo.ListToolInvocationsByRunScoped(c.Request.Context(), tenantID, runID, ownerUserID)
	if err != nil {
		h.svc.logger.Warnw("按运行轮次查询工具调用失败",
			"error", err, "tenantID", tenantID, "runId", runID)
		common.Fail(c, common.InternalErrorCode, "查询运行轮次记录失败")
		return
	}

	items := make([]gin.H, 0, len(invs))
	for _, inv := range invs {
		items = append(items, h.toolInvocationView(c.Request.Context(), tenantID, inv))
	}
	common.Success(c, gin.H{"items": items, "runId": runID, "count": len(items)})
}

// invocationPolicyMeta 返回工具对应权限码的风险等级与最低审批人数（只读展示用）。
func (h *Handler) invocationPolicyMeta(ctx context.Context, tenantID int, toolName string) (string, int) {
	toolDef := h.svc.tools.GetTool(toolName)
	if toolDef == nil || toolDef.Resource == "" || toolDef.Action == "" {
		return "unknown", 0
	}
	catalog := authz.Shared()
	if catalog == nil {
		return "unknown", 0
	}
	def, err := catalog.Lookup(ctx, tenantID, toolDef.Resource+":"+toolDef.Action)
	if err != nil || def == nil {
		return "unknown", 0
	}
	return def.Policy.RiskLevel, def.Policy.MinApprovals
}

// ApproveTool handles POST /api/v1/agent/tools/:id/approve
// 审批危险工具执行请求（RBAC 由路由中间件强制）
func (h *Handler) ApproveTool(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "invalid invocation id")
		return
	}
	var req struct {
		Approve *bool  `json:"approve" binding:"required"`
		Reason  string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.Fail(c, common.ParamErrorCode, "请求参数错误")
		return
	}
	tenantID := c.GetInt("tenant_id")
	if tenantID <= 0 {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失")
		return
	}
	userID := c.GetInt("user_id")
	// Phase A：角色传入审批资格矩阵——审批人须持目标工具 resource:action。
	role := c.GetString("role")

	state, err := h.svc.ApproveTool(c.Request.Context(), id, tenantID, userID, role, *req.Approve, req.Reason)
	if err != nil {
		// 不存在是 404，重复审批是 409，其余内部错误 500——不能一律折叠成 404。
		common.RespondError(c, err, "工具调用审批失败")
		return
	}
	common.Success(c, gin.H{"invocationId": id, "approvalState": state})
}
