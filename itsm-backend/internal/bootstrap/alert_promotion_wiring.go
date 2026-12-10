package bootstrap

import (
	"go.uber.org/zap"

	"itsm-backend/config"
	"itsm-backend/connector"
	connectorAlert "itsm-backend/connector/alert"
	"itsm-backend/ent"
	"itsm-backend/internal/alertpromotion"
	service "itsm-backend/internal/services"
)

// wireAlertPromotion 把告警接入点接到「事件 + 跟进工单」提升器。
// reporter 未配置时不注入：告警仍按原路径落库，但不会用「0 条单据」冒充闭环。
func wireAlertPromotion(
	cfg *config.Config,
	alertHandler *connectorAlert.Handler,
	client *ent.Client,
	incidentService *service.IncidentService,
	ticketService *service.TicketService,
	ticketAssociationService *service.TicketAssociationService,
	inboundDedup *connector.InboundDedup,
	sugar *zap.SugaredLogger,
) {
	if cfg == nil || alertHandler == nil {
		return
	}
	if cfg.CloudSignal.AutomationReporterID <= 0 {
		if sugar != nil {
			sugar.Warnw("alert promotion disabled: CLOUD_SIGNAL_AUTOMATION_REPORTER_ID is not set")
		}
		return
	}
	alertHandler.SetPromoter(alertpromotion.New(
		incidentService,
		incidentService,
		ticketService,
		ticketAssociationService,
		inboundDedup,
		alertpromotion.NewEntCILookup(client),
		cfg.CloudSignal.AutomationReporterID,
		sugar,
	))
}
