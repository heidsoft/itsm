package bootstrap

import (
	"itsm-backend/handlers/email_intake"
	service "itsm-backend/internal/services"
)

// 编译期锁定：报修窄契约必须由工单域生产服务满足，不能靠测试夹具冒充。
var _ email_intake.RepairTicketCreator = (*service.TicketService)(nil)

// wireEmailRepairTickets 把邮件报修会话接到工单域。未注入时报修会话停在
// VERIFIED，不会把「只有解析结果」的状态伪装成维修工单已创建。
func wireEmailRepairTickets(orchestrator *email_intake.EmailIntakeOrchestrator, ticketService *service.TicketService) {
	if orchestrator == nil || ticketService == nil {
		return
	}
	orchestrator.SetRepairTicketCreator(ticketService)
}
