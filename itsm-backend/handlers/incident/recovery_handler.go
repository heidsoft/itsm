package incident

import (
	"github.com/gin-gonic/gin"

	"itsm-backend/common"
)

// ConfirmRecovery 业务恢复确认：记录确认事实并关闭事件。
// @Summary 业务恢复确认
// @Description 业务人员确认业务已恢复，记录确认人与说明，经权威生命周期解决并关闭事件
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body object true "恢复确认请求（note）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 403 {object} common.Response
// @Failure 404 {object} common.Response
// @Failure 409 {object} common.Response
// @Router /api/v1/incidents/{id}/confirm-recovery [post]
func (h *IncidentHandler) ConfirmRecovery(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}
	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	updated, err := h.service.ConfirmRecovery(
		c.Request.Context(), id, c.GetInt("user_id"), c.GetInt("tenant_id"),
		req.Note, c.GetString("role"),
	)
	if err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, gin.H{
		"incident_id":        updated.ID,
		"status":             updated.Status,
		"recovery_confirmed": true,
	})
}
