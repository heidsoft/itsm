package router

import (
	"itsm-backend/handlers/on_call"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
)

// SetupOnCallRoutes 注册值班排班域路由。
//
// 权限码沿用迁移 20260824 已种下的 on_call:{read,write}，与菜单基线一致。
// 排班数据此前只能直接改库，本路由是它唯一的 HTTP 所有者。
func SetupOnCallRoutes(tenant *gin.RouterGroup, h *on_call.Handler) {
	onCall := tenant.Group("/on-call")
	{
		onCall.GET("/schedules", middleware.RequirePermission("on_call", "read"), h.ListSchedules)
		onCall.POST("/schedules", middleware.RequirePermission("on_call", "write"), h.CreateSchedule)
		onCall.GET("/schedules/:id", middleware.RequirePermission("on_call", "read"), h.GetSchedule)
		onCall.PUT("/schedules/:id", middleware.RequirePermission("on_call", "write"), h.UpdateSchedule)
		onCall.DELETE("/schedules/:id", middleware.RequirePermission("on_call", "write"), h.DeleteSchedule)

		onCall.GET("/shifts", middleware.RequirePermission("on_call", "read"), h.ListShifts)
		onCall.POST("/shifts", middleware.RequirePermission("on_call", "write"), h.CreateShift)
		onCall.PUT("/shifts/:id", middleware.RequirePermission("on_call", "write"), h.UpdateShift)
		onCall.DELETE("/shifts/:id", middleware.RequirePermission("on_call", "write"), h.DeleteShift)

		onCall.GET("/current", middleware.RequirePermission("on_call", "read"), h.Current)
	}
}

// SetupOnCallAcknowledgementRoutes 注册值班确认回执路由（QA-0303）。
//
// 契约见 docs/engineering/qa-0303-oncall-ack-contract.md §7。
//
// 权限码口径：
//   - 读面（列表 / 详情）挂 on_call:read——与排班读面同码，值班工作台
//     一张页面拿齐排班与回执，不必再申请第二个读码。
//   - 写面（确认 / 拒绝）挂 on_call:acknowledge——独立于 on_call:write。
//     理由：on_call:write 是"维护排班"（改班表、加班次），而 acknowledge
//     是"对派单负责"（确认已知晓）。混码会让值班人拿到排班编辑权，
//     或让只读岗拿到确认权。
//
// ackHandler 为 nil 时（回执仓储未装配，例如未跑迁移的旧部署）整组路由不注册——
// 宁可 404（能力未启用），也不要挂一个必然 500 的端点。
func SetupOnCallAcknowledgementRoutes(tenant *gin.RouterGroup, h *on_call.AckHandler) {
	if h == nil {
		return
	}
	ack := tenant.Group("/on-call/acknowledgements")
	{
		ack.GET("", middleware.RequirePermission("on_call", "read"), h.ListAcknowledgements)
		ack.GET("/:id", middleware.RequirePermission("on_call", "read"), h.GetAcknowledgement)
		ack.POST("/:id/ack", middleware.RequirePermission("on_call", "acknowledge"), h.Acknowledge)
		ack.POST("/:id/decline", middleware.RequirePermission("on_call", "acknowledge"), h.Decline)
	}
}
