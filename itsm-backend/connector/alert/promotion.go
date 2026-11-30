package alert

import "context"

// PromotionResult 描述一次告警提升为「事件 + 跟进工单」的结果。
// Duplicate=true 表示该告警在去重窗口内已处理过，本轮没有产生新单据。
type PromotionResult struct {
	Applied    bool `json:"applied"`
	Duplicate  bool `json:"duplicate"`
	IncidentID int  `json:"incident_id,omitempty"`
	TicketID   int  `json:"ticket_id,omitempty"`
}

// Promoter 是告警接入点到业务域之间的最小契约。
// 生产实现位于 internal/alertpromotion，由 bootstrap 注入；
// connector/alert 不依赖任何业务域实现，避免反向耦合。
type Promoter interface {
	Promote(ctx context.Context, tenantID int, alert *StandardAlert, rawPayload []byte) (PromotionResult, error)
}
