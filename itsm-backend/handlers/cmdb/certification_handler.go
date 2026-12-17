package cmdb

// CI 数据认证任务的 HTTP 适配层。
// 权限复用 cmdb:read/cmdb:write（路由层 RequirePermission），不新增权限码。

import (
	"errors"
	"strconv"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/handlerctx"
	"itsm-backend/dto"
	"itsm-backend/ent"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// CICertificationHandler 认证任务 HTTP handler。
type CICertificationHandler struct {
	svc    *CICertificationService
	logger *zap.SugaredLogger
}

// NewCICertificationHandler 构造 handler。
func NewCICertificationHandler(svc *CICertificationService, logger *zap.SugaredLogger) *CICertificationHandler {
	return &CICertificationHandler{svc: svc, logger: logger}
}

// nilIfZero 把 ent 的零值时间转成 nil：time.Time 的 omitempty 不生效，
// 零值会被序列化成 0001-01-01T00:00:00Z，前端无法区分「从未确认/未设截止」
// 与「真的在那一天发生」。ent 的 Optional+Time 字段在 Go 侧仍是值类型，
// 故这里按 IsZero 判定而非指针判空。
func nilIfZero(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func toCICertificationTaskResponse(t *ent.CICertificationTask, ciNames map[int]string, now time.Time) *dto.CICertificationTaskResponse {
	return &dto.CICertificationTaskResponse{
		IsOverdue: t.Status == "pending" && !t.DueAt.IsZero() && t.DueAt.Before(now),
		ID:        t.ID, CIID: t.CiID, CIName: ciNames[t.CiID], Status: t.Status,
		AssigneeID: t.AssigneeID, ConfirmedBy: t.ConfirmedBy,
		ConfirmedAt: nilIfZero(t.ConfirmedAt), DueAt: nilIfZero(t.DueAt),
		Evidence: t.Evidence, Source: t.Source,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

// CreateTask POST /cmdb/certification/tasks
func (h *CICertificationHandler) CreateTask(c *gin.Context) {
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	var req dto.CreateCICertificationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamError(c, "请求参数错误")
		return
	}
	task, err := h.svc.CreateTask(c.Request.Context(), tenantID, c.GetInt("user_id"), &req)
	if err != nil {
		h.respondError(c, err, "创建认证任务失败")
		return
	}
	common.Success(c, toCICertificationTaskResponse(task, nil, time.Now()))
}

// ConfirmTask POST /cmdb/certification/tasks/:id/confirm
func (h *CICertificationHandler) ConfirmTask(c *gin.Context) {
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ParamError(c, "任务ID非法")
		return
	}
	var req dto.ConfirmCICertificationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamError(c, "请求参数错误")
		return
	}
	task, err := h.svc.ConfirmTask(c.Request.Context(), tenantID, c.GetInt("user_id"), id, &req)
	if err != nil {
		h.respondError(c, err, "完成认证失败")
		return
	}
	common.Success(c, toCICertificationTaskResponse(task, nil, time.Now()))
}

// ListTasks GET /cmdb/certification/tasks
func (h *CICertificationHandler) ListTasks(c *gin.Context) {
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	pg := common.GetPaginationFromQuery(c)
	status := c.Query("status")
	switch status {
	case "", "pending", "overdue", "confirmed":
	default:
		common.ParamError(c, "认证状态无效")
		return
	}
	result, err := h.svc.ListTasks(c.Request.Context(), tenantID, pg.Page, pg.PageSize, status)
	if err != nil {
		h.respondError(c, err, "查询认证任务失败")
		return
	}
	common.Success(c, result)
}

// respondError preserves specific domain messages; confirmation races are 409 conflicts.
// Ownership/identity failures retain their existing validation response contract.
func (h *CICertificationHandler) respondError(c *gin.Context, err error, msg string) {
	var publicMsg string
	switch {
	case errors.Is(err, ErrCITaskAlreadyPending):
		common.FailWithErr(c, common.NewStateConflictError(ErrCITaskAlreadyPending.Error(), "pending certification exists"), ErrCITaskAlreadyPending.Error())
		return
	case errors.Is(err, ErrCINotOwned):
		publicMsg = ErrCINotOwned.Error()
	case errors.Is(err, ErrCITaskAlreadyConfirmed):
		common.FailWithErr(c, common.NewStateConflictError(ErrCITaskAlreadyConfirmed.Error(), "certification status CAS"), ErrCITaskAlreadyConfirmed.Error())
		return
	case errors.Is(err, ErrCICertificationActorMissing):
		publicMsg = ErrCICertificationActorMissing.Error()
	default:
		if h.logger != nil {
			h.logger.Errorw(msg, "error", err)
		}
		common.RespondError(c, err, msg)
		return
	}
	common.FailWithErr(c, common.NewValidationError(publicMsg, err), publicMsg)
}
