package dto

import "time"

// IncidentSLAResponse 事件 SLA 读面（GET /api/v1/incidents/:id/sla，2026-12-08）。
//
// 事件域此前只有 pause/resume 两个写端点，没有读端点：前端事件详情看不到
// 剩余响应/解决时间，值班人只能凭「催办」猜。工单（/tickets/:id/sla）与问题
// （/problems/:id/sla）都有读端点，事件缺一条——同一套 SLA 引擎、同一个
// sla_states 表，能力却在事件域断掉。
//
// 核心口径（与问题域契约一致）：bound=false 是「该事件没配 SLA」的如实回答，
// 不是「SLA 正常且未超时」。调用方必须把 bound=false 与 status=active 区分开，
// 否则「能力没接」会被读成「服务达标」。
//
// status 取值：unbound / active / warning / breached / paused / met。
type IncidentSLAResponse struct {
	IncidentID         int        `json:"incidentId"`
	IncidentNumber     string     `json:"incidentNumber,omitempty"`
	Priority           string     `json:"priority"`
	Bound              bool       `json:"bound"`
	SLADefinitionID    int        `json:"slaDefinitionId,omitempty"`
	Status             string     `json:"status"`
	ResponseDeadline   *time.Time `json:"responseDeadline,omitempty"`
	ResolutionDeadline *time.Time `json:"resolutionDeadline,omitempty"`
	FirstResponseAt    *time.Time `json:"firstResponseAt,omitempty"`
	ResolvedAt         *time.Time `json:"resolvedAt,omitempty"`
	PausedDurationSec  int        `json:"pausedDurationSeconds,omitempty"`
	PausedAt           *time.Time `json:"pausedAt,omitempty"`
	PauseReason        string     `json:"pauseReason,omitempty"`

	// 剩余时间（分钟，可为负；paused 时按暂停前冻结值返回）。
	// 与工单 TicketSLAInfo 的字段语义保持一致，前端可直接复用同一套展示组件。
	ResponseTimeLeft     int  `json:"responseTimeLeftMinutes"`
	IsResponseBreached   bool `json:"isResponseBreached"`
	ResolutionTimeLeft   int  `json:"resolutionTimeLeftMinutes"`
	IsResolutionBreached bool `json:"isResolutionBreached"`
}
