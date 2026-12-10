package email_intake

import (
	"context"

	"itsm-backend/dto"
	repositoryTicket "itsm-backend/repository/ticket"
)

// EmailIncidentCreator 是邮件报障自动/确认建单路径对事件单域的窄契约。
//
// 编排器只调用 CreateFromEmail，且入参与返回值都是 dto 值类型，因此域包
// 不再需要持有共享层的具体 IncidentService；具体指针隐式满足本接口，
// 组合根与测试夹具的装配调用点无需改动。
type EmailIncidentCreator interface {
	CreateFromEmail(ctx context.Context, tenantID int, command dto.EmailIncidentCommand) (*dto.IncidentResponse, error)
}

// RepairTicketCreator 是邮件报修产出维修工单的窄契约。
//
// 返回领域仓储的工单值类型（与 alertpromotion.TicketCreator 同形），生产侧
// 由 *service.TicketService 隐式满足；域包不引用共享层实现，L.3 归零不受影响。
type RepairTicketCreator interface {
	CreateTicket(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) (*repositoryTicket.Ticket, error)
}
