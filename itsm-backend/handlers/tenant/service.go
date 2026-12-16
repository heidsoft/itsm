package tenant

import (
	"context"
	"strings"

	"itsm-backend/dto"
	"itsm-backend/ent"
)

// Service 定义 tenant 域的业务接口（依赖倒置）。
// 实现由 internal/bootstrap 装配的 service.TenantService 提供；
// 测试可注入 mock 实现，使 handler 逻辑可独立验证。
// 与 user 域同属"58 裸奔域迁移样板"：域内自持接口，解耦遗留 service 包。
type Service interface {
	CreateTenant(ctx context.Context, req *dto.CreateTenantRequest) (*ent.Tenant, error)
	ListTenants(ctx context.Context, req *dto.ListTenantsRequest) ([]*ent.Tenant, int, error)
	// TenantUsageStats 批量返回租户资源使用读数（缺陷 O8）。
	// 返回 map 只含查到的租户；缺失项表示「本响应未聚合」，不是 0。
	TenantUsageStats(ctx context.Context, tenantIDs []int) (map[int]dto.TenantUsageStat, error)
	GetTenant(ctx context.Context, tenantID int) (*ent.Tenant, error)
	UpdateTenant(ctx context.Context, tenantID int, req *dto.UpdateTenantRequest) (*ent.Tenant, error)
	UpdateTenantStatus(ctx context.Context, tenantID int, status string) error
	DeleteTenant(ctx context.Context, tenantID int) error
}

// 先限定到认证租户，再对唯一可见行应用和平台列表相同的筛选与分页。
func ownTenantPage(own *ent.Tenant, req *dto.ListTenantsRequest) ([]*ent.Tenant, int) {
	if (req.Status != "" && own.Status != req.Status) ||
		(req.Type != "" && string(own.Type) != req.Type) ||
		(req.Search != "" && !strings.Contains(own.Name, req.Search) && !strings.Contains(own.Code, req.Search) && !strings.Contains(own.Domain, req.Search)) {
		return nil, 0
	}
	if req.Page > 1 {
		return nil, 1
	}
	return []*ent.Tenant{own}, 1
}
