package servicerequest

// Status values are shared by the service-request domain and its provisioning consumer.
const (
	StatusSubmitted        = "submitted"
	StatusManagerApproved  = "manager_approved"
	StatusITApproved       = "it_approved"
	StatusSecurityApproved = "security_approved"
	StatusRejected         = "rejected"
	StatusProvisioning     = "provisioning"
	StatusDelivered        = "delivered"
	StatusFailed           = "failed"
	StatusCancelled        = "cancelled"
)

// LevelApprovedStatus 返回第 level 级审批通过后的请求状态。
// 末级统一为 security_approved（履约门禁），中间级为 manager_approved / it_approved。
// 这是三级审批语义的单一事实源：handlers/service_request 与 service/bpmn 共用，
// 避免两处各写一份映射导致状态漂移（BPMN 曾据此写入词表外的 approved/in_progress）。
func LevelApprovedStatus(level, total int) string {
	if level >= total {
		return StatusSecurityApproved
	}
	if level == 1 {
		return StatusManagerApproved
	}
	return StatusITApproved
}

// OperationalTransitions 是服务请求运营状态机（运营推进 / 取消）的单一事实源。
// 键为当前状态，值为允许迁移到的目标状态集合；rejected / delivered / cancelled
// 为不可逆终态，出边为空。handlers/service_request 与 service/bpmn 共用本表，
// 避免运营接口与 BPMN 服务任务各维护一份状态机导致漂移。
var OperationalTransitions = map[string]map[string]struct{}{
	StatusSubmitted:        {StatusCancelled: {}},
	StatusManagerApproved:  {StatusCancelled: {}},
	StatusITApproved:       {StatusCancelled: {}},
	StatusSecurityApproved: {StatusProvisioning: {}, StatusCancelled: {}},
	StatusProvisioning:     {StatusDelivered: {}, StatusFailed: {}},
	StatusFailed:           {StatusProvisioning: {}, StatusCancelled: {}},
	StatusRejected:         {},
	StatusDelivered:        {},
	StatusCancelled:        {},
}

// serviceTaskTransitions 是 BPMN service_request_task 服务任务允许的状态迁移：
// 运营迁移（OperationalTransitions）+ 审批推进边（逐级审批或末级直达 security_approved）
// + 审批驳回边（仅终审通过前可驳回；进入履约后只能履约收口或取消）。
var serviceTaskTransitions = func() map[string]map[string]struct{} {
	out := make(map[string]map[string]struct{}, len(OperationalTransitions))
	for from, targets := range OperationalTransitions {
		out[from] = make(map[string]struct{}, len(targets)+4)
		for to := range targets {
			out[from][to] = struct{}{}
		}
	}
	add := func(from string, targets ...string) {
		for _, to := range targets {
			out[from][to] = struct{}{}
		}
	}
	add(StatusSubmitted, StatusManagerApproved, StatusSecurityApproved, StatusRejected)
	add(StatusManagerApproved, StatusITApproved, StatusSecurityApproved, StatusRejected)
	add(StatusITApproved, StatusSecurityApproved, StatusRejected)
	return out
}()

// IsTerminalStatus 报告服务请求是否已进入不可逆终态（rejected / delivered / cancelled）。
func IsTerminalStatus(status string) bool {
	return status == StatusRejected || status == StatusDelivered || status == StatusCancelled
}

// IsValidOperationalTransition 校验运营状态迁移；同状态视为幂等重复确认。
func IsValidOperationalTransition(current, next string) bool {
	if current == next {
		return true
	}
	allowed, ok := OperationalTransitions[current]
	if !ok {
		return false
	}
	_, ok = allowed[next]
	return ok
}

// IsValidServiceTaskTransition 校验 BPMN 服务任务允许的状态迁移；同状态视为幂等重放
// （是否真正写入由调用方按动作语义决定，例如已处于目标终态时只做幂等 no-op）。
func IsValidServiceTaskTransition(current, next string) bool {
	if current == next {
		return true
	}
	allowed, ok := serviceTaskTransitions[current]
	if !ok {
		return false
	}
	_, ok = allowed[next]
	return ok
}
