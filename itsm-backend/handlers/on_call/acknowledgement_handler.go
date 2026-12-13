package on_call

import (
	"errors"
	"strconv"

	"itsm-backend/common"

	"github.com/gin-gonic/gin"
)

// 回执的 HTTP 面（QA-0303）。
//
// 契约见 docs/engineering/qa-0303-oncall-ack-contract.md §7：
//
//	GET  /api/v1/on-call/acknowledgements          on_call:read
//	GET  /api/v1/on-call/acknowledgements/:id      on_call:read
//	POST /api/v1/on-call/acknowledgements/:id/ack    on_call:acknowledge
//	POST /api/v1/on-call/acknowledgements/:id/decline on_call:acknowledge
//
// 语义要点：
//   - 跨租户与不存在同形态（404），不泄漏存在性。
//   - 非被指派人操作 → 409（不是 403）：从调用者视角"这条回执当前不由你处理"，
//     与"回执不存在"区分开的同时不泄漏他人数据。
//   - 终态不可改写 → 409。
//   - 版本失配 → 409（乐观锁）。
//   - decline 缺 reason → 400。
type AckHandler struct {
	svc    *AckService
	logger ackLogger
}

// ackLogger 是最小日志接口，避免在本包耦合 zap。
type ackLogger interface {
	Errorw(msg string, keysAndValues ...interface{})
}

// NewAckHandler 创建回执 HTTP 处理器。
//
// svc 为 nil 时返回**非 nil** 的处理器，但其所有方法 fail-closed（服务层
// 返回 ErrAckNotFound → 404）。是否注册路由由组合根按 svc.Enabled() 决定，
// 不藏在构造函数里——否则路由表面无法在测试里被验证。
func NewAckHandler(svc *AckService, logger ackLogger) *AckHandler {
	return &AckHandler{svc: svc, logger: logger}
}

// ackDecisionRequest 是 ack / decline 的请求体。
type ackDecisionRequest struct {
	ExpectedVersion int    `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

// ackListQuery 是列表查询参数。
type ackListQuery struct {
	Status     string `json:"status"`
	AssigneeID int    `json:"assigneeId"`
}

// ListAcknowledgements 列出回执。
//
// @Summary 值班确认回执列表
// @Tags 值班管理
// @Param status query string false "状态：pending/acknowledged/declined/escalated"
// @Param assigneeId query int false "被指派人ID"
// @Router /api/v1/on-call/acknowledgements [get]
func (h *AckHandler) ListAcknowledgements(c *gin.Context) {
	tenantID, ok := h.tenant(c)
	if !ok {
		return
	}
	status := c.Query("status")
	assigneeID, _ := strconv.Atoi(c.DefaultQuery("assigneeId", "0"))
	items, err := h.svc.List(c.Request.Context(), tenantID, status, assigneeID)
	if err != nil {
		h.fail(c, err, "查询值班确认回执失败")
		return
	}
	if items == nil {
		items = []*Acknowledgement{}
	}
	common.Success(c, gin.H{"items": items})
}

// GetAcknowledgement 读取单条回执。
//
// @Summary 值班确认回执详情
// @Tags 值班管理
// @Router /api/v1/on-call/acknowledgements/{id} [get]
func (h *AckHandler) GetAcknowledgement(c *gin.Context) {
	tenantID, ok := h.tenant(c)
	if !ok {
		return
	}
	id, ok := h.pathID(c)
	if !ok {
		return
	}
	ack, err := h.svc.Get(c.Request.Context(), tenantID, id)
	if err != nil {
		h.fail(c, err, "查询值班确认回执失败")
		return
	}
	common.Success(c, ack)
}

// Acknowledge 回执确认。
//
// @Summary 确认值班回执
// @Tags 值班管理
// @Router /api/v1/on-call/acknowledgements/{id}/ack [post]
func (h *AckHandler) Acknowledge(c *gin.Context) {
	h.decide(c, true)
}

// Decline 回执拒绝。
//
// @Summary 拒绝值班回执
// @Tags 值班管理
// @Router /api/v1/on-call/acknowledgements/{id}/decline [post]
func (h *AckHandler) Decline(c *gin.Context) {
	h.decide(c, false)
}

func (h *AckHandler) decide(c *gin.Context, isAck bool) {
	tenantID, ok := h.tenant(c)
	if !ok {
		return
	}
	actorID, ok := h.actor(c)
	if !ok {
		return
	}
	id, ok := h.pathID(c)
	if !ok {
		return
	}
	var req ackDecisionRequest
	// body 可为空（此时 expectedVersion 缺省 → 由服务层按版本冲突拒绝，
	// 而不是悄悄当成 1 放行）。
	_ = c.ShouldBindJSON(&req)
	decision := AckDecision{
		TenantID:        tenantID,
		ID:              id,
		ActorID:         actorID,
		ExpectedVersion: req.ExpectedVersion,
		Reason:          req.Reason,
	}
	var (
		updated *Acknowledgement
		err     error
	)
	if isAck {
		updated, err = h.svc.Acknowledge(c.Request.Context(), decision, c.GetString("role"))
	} else {
		updated, err = h.svc.Decline(c.Request.Context(), decision, c.GetString("role"))
	}
	if err != nil {
		h.fail(c, err, "操作值班确认回执失败")
		return
	}
	common.Success(c, updated)
}

func (h *AckHandler) tenant(c *gin.Context) (int, bool) {
	tenantID := c.GetInt("tenant_id")
	if tenantID <= 0 {
		common.ParamError(c, "租户信息错误")
		return 0, false
	}
	return tenantID, true
}

func (h *AckHandler) actor(c *gin.Context) (int, bool) {
	v, exists := c.Get("user_id")
	if !exists {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return 0, false
	}
	id, ok := v.(int)
	if !ok || id <= 0 {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return 0, false
	}
	return id, true
}

func (h *AckHandler) pathID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ParamError(c, "回执ID格式错误")
		return 0, false
	}
	return id, true
}

// fail 把领域错误映射为稳定 HTTP 语义。
//
// 不泄露内部细节：未知错误一律 500 + 通用文案。
func (h *AckHandler) fail(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, ErrAckNotFound):
		common.NotFound(c, "值班确认回执不存在")
	case errors.Is(err, ErrAckReasonRequired):
		common.ParamErrorWithErr(c, err, "拒绝回执必须填写原因")
	case errors.Is(err, ErrAckVersionConflict):
		common.Conflict(c, "回执已被其他操作更新，请刷新后重试", nil)
	case errors.Is(err, ErrAckTerminal):
		common.Conflict(c, "回执已处于终态，不能重复操作", nil)
	case errors.Is(err, ErrAckInvalidTransition):
		common.Conflict(c, "不允许该回执状态迁移", nil)
	case errors.Is(err, ErrAckNotAssignee):
		common.Conflict(c, "该回执当前不由你处理", nil)
	default:
		if h.logger != nil {
			h.logger.Errorw("on-call acknowledgement request failed", "error", err)
		}
		common.InternalError(c, fallback)
	}
}
