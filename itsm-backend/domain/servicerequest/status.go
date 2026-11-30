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
