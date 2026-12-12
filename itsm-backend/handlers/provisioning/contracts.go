package provisioning

import (
	"context"

	"itsm-backend/ent"
)

// ProvisioningTaskService 是交付任务 handler 真正消费的最小能力面。
// 方法集按整个域包的生产文件对字段的调用并集整理；组合根注入的共享层
// 具体指针自动满足接口，装配代码无需改动。
// 交付动作会对真实基础设施产生副作用，新增方法前先确认该域确实需要。
type ProvisioningTaskService interface {
	CreateTaskFromServiceRequest(ctx context.Context, serviceRequestID, tenantID, actorUserID int) (*ent.ProvisioningTask, error)
	ExecuteTask(ctx context.Context, taskID, tenantID, actorUserID int) (*ent.ProvisioningTask, error)
	ListTasksByServiceRequest(ctx context.Context, serviceRequestID, tenantID int) ([]*ent.ProvisioningTask, error)
	ResolveTaskManually(ctx context.Context, taskID, tenantID, actorUserID int, outcome, note string) (*ent.ProvisioningTask, error)
	RetryTask(ctx context.Context, taskID, tenantID, actorUserID int, reason string) (*ent.ProvisioningTask, error)
}

// ServiceRequestReadable 是交付任务读面复用的服务申请行级可见性判定。
// 由组合根注入 service_request.Service.AssertReadable（其内部就是详情同源的
// GetForActor 判据），签名与之一致。只判可见性、不返回业务数据：
//   - 可见返回 nil；
//   - 不可见/不存在返回 *common.AppError(NotFound)，handler 统一映射 404/4004，
//     不在响应层区分，避免泄漏同租户内他人资源的存在性。
//
// 零依赖：签名不使用 service_request 包的类型，避免 provisioning → 该包横向依赖。
type ServiceRequestReadable func(ctx context.Context, serviceRequestID, tenantID, actorID int, actorRole string) error
