package service_catalog

import "context"

// Repository defines the interface for data persistence.
// 实现见 repository_impl.go（EntRepository）。
type Repository interface {
	Create(ctx context.Context, catalog *ServiceCatalog) (*ServiceCatalog, error)
	Get(ctx context.Context, tenantID int, id int) (*ServiceCatalog, error)
	ListByIDs(ctx context.Context, tenantID int, ids []int) ([]*ServiceCatalog, error)
	List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceCatalog, int, error)
	Search(ctx context.Context, tenantID int, keyword string, filters ListFilters) ([]*ServiceCatalog, int, error)
	Update(ctx context.Context, tenantID int, catalog *ServiceCatalog) (*ServiceCatalog, error)
	Delete(ctx context.Context, tenantID int, id int) error
	Count(ctx context.Context, tenantID int, filters ListFilters) (int, error)
	CountByCategory(ctx context.Context, tenantID int) (map[string]int, error)
	NameExists(ctx context.Context, tenantID int, name string, excludeID int) (bool, error)
	ValidateReferences(ctx context.Context, tenantID, ciTypeID, cloudServiceID int) error
	// GetApprovalChainBinding 按 ID 查一条审批链并判定它能否作为本租户服务请求的
	// 目录专属审批链。返回的 Status 区分未绑定/有效/不存在/已停用/实体类型不符/
	// 跨租户，供写侧失败关闭与读侧如实披露使用。
	GetApprovalChainBinding(ctx context.Context, tenantID, chainID int) (*ApprovalChainBinding, error)
	// GetApprovalChainBindings 批量判定多个审批链绑定，供列表读面一次查库回显状态，
	// 避免逐条目录查库的 N+1。
	GetApprovalChainBindings(ctx context.Context, tenantID int, chainIDs []int) (map[int]*ApprovalChainBinding, error)
}
