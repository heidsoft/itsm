package service_catalog

import (
	"context"
	"errors"
	"fmt"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/cloudservice"
	"itsm-backend/ent/servicecatalog"
)

// EntRepository implements Repository using Ent
type EntRepository struct {
	client *ent.Client
}

// NewEntRepository creates a new EntRepository
func NewEntRepository(client *ent.Client) *EntRepository {
	return &EntRepository{client: client}
}

func (r *EntRepository) Create(ctx context.Context, catalog *ServiceCatalog) (*ServiceCatalog, error) {
	entFunc := r.client.ServiceCatalog.Create().
		SetName(catalog.Name).
		SetCategory(catalog.Category).
		SetDescription(catalog.Description).
		SetDeliveryTime(catalog.DeliveryTime).
		SetStatus(catalog.Status).
		SetIsActive(catalog.Status == "enabled").
		SetTenantID(catalog.TenantID).
		SetIcon(catalog.Icon).
		SetServiceType(catalog.ServiceType).
		SetPrice(catalog.Price).
		SetUnit(catalog.Unit).
		SetRequiresApproval(catalog.RequiresApproval).
		SetApprovalLevel(catalog.ApprovalLevel).
		SetApprovers(catalog.Approvers).
		SetSLAResponseTime(catalog.SLAResponseTime).
		SetSLAResolutionTime(catalog.SLAResolutionTime).
		SetFormSchema(catalog.FormSchema).
		SetAvailableRegions(catalog.AvailableRegions).
		SetAvailableSpecs(catalog.AvailableSpecs).
		SetSortOrder(catalog.SortOrder)
	if catalog.CITypeID > 0 {
		entFunc = entFunc.SetCiTypeID(catalog.CITypeID)
	}
	if catalog.CloudServiceID > 0 {
		entFunc = entFunc.SetCloudServiceID(catalog.CloudServiceID)
	}

	res, err := entFunc.Save(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(res), nil
}

func (r *EntRepository) Get(ctx context.Context, tenantID int, id int) (*ServiceCatalog, error) {
	res, err := r.client.ServiceCatalog.Query().
		Where(
			servicecatalog.ID(id),
			servicecatalog.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(res), nil
}

// ListByIDs 返回同租户下指定 ID 的目录项，供列表类读面一次批量富化。
func (r *EntRepository) ListByIDs(ctx context.Context, tenantID int, ids []int) ([]*ServiceCatalog, error) {
	if len(ids) == 0 {
		return []*ServiceCatalog{}, nil
	}
	entList, err := r.client.ServiceCatalog.Query().
		Where(
			servicecatalog.TenantID(tenantID),
			servicecatalog.IDIn(ids...),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]*ServiceCatalog, 0, len(entList))
	for _, item := range entList {
		list = append(list, r.toDomain(item))
	}
	return list, nil
}

func (r *EntRepository) List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceCatalog, int, error) {
	query := r.client.ServiceCatalog.Query().
		Where(servicecatalog.TenantID(tenantID))

	if filters.Category != "" {
		query = query.Where(servicecatalog.Category(filters.Category))
	}
	if filters.Status != "" {
		switch filters.Status {
		case "enabled":
			query = query.Where(servicecatalog.StatusIn("enabled", "active"))
		case "disabled":
			query = query.Where(servicecatalog.StatusIn("disabled", "inactive"))
		default:
			query = query.Where(servicecatalog.Status(filters.Status))
		}
	}
	// 关键词与 Search 同一套匹配口径，避免「列表搜」和「门户搜」给出不同结果。
	if filters.Keyword != "" {
		query = query.Where(
			servicecatalog.Or(
				servicecatalog.NameContains(filters.Keyword),
				servicecatalog.DescriptionContains(filters.Keyword),
			),
		)
	}
	// 0 是这些可空外键的「未关联」哨兵，所以筛选参数只在 >0 时生效。
	if filters.CiTypeID > 0 {
		query = query.Where(servicecatalog.CiTypeID(filters.CiTypeID))
	}
	if filters.CloudServiceID > 0 {
		query = query.Where(servicecatalog.CloudServiceID(filters.CloudServiceID))
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	// 兜底而非所有者：HTTP 入口已经用 common.GetPaginationFromQuery 夹紧过一次，
	// 这里保护的是非 HTTP 调用方（tests/scenarios 直接 repo.List(...) 传零值）。
	// 零值 Page/Size 会算出 Offset(0) + Limit(0)，而 Ent 的 Limit(0) 等于不加 LIMIT
	// —— 一次「没传分页参数」的调用就会把该租户的服务目录整表读出来。
	filters.Page, filters.PageSize = common.ValidatePagination(filters.Page, filters.PageSize)

	entList, err := query.
		Order(ent.Asc(servicecatalog.FieldSortOrder), ent.Desc(servicecatalog.FieldCreatedAt), ent.Asc(servicecatalog.FieldID)).
		Offset((filters.Page - 1) * filters.PageSize).
		Limit(filters.PageSize).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}

	var list []*ServiceCatalog
	for _, item := range entList {
		list = append(list, r.toDomain(item))
	}
	return list, total, nil
}

func (r *EntRepository) Update(ctx context.Context, tenantID int, catalog *ServiceCatalog) (*ServiceCatalog, error) {
	update := r.client.ServiceCatalog.UpdateOneID(catalog.ID).
		Where(servicecatalog.TenantID(tenantID)).
		SetName(catalog.Name).
		SetCategory(catalog.Category).
		SetDescription(catalog.Description).
		SetDeliveryTime(catalog.DeliveryTime).
		SetStatus(catalog.Status).
		SetIsActive(catalog.Status == "enabled").
		SetIcon(catalog.Icon).
		SetServiceType(catalog.ServiceType).
		SetPrice(catalog.Price).
		SetUnit(catalog.Unit).
		SetRequiresApproval(catalog.RequiresApproval).
		SetApprovalLevel(catalog.ApprovalLevel).
		SetApprovers(catalog.Approvers).
		SetSLAResponseTime(catalog.SLAResponseTime).
		SetSLAResolutionTime(catalog.SLAResolutionTime).
		SetFormSchema(catalog.FormSchema).
		SetAvailableRegions(catalog.AvailableRegions).
		SetAvailableSpecs(catalog.AvailableSpecs).
		SetSortOrder(catalog.SortOrder)
	// 关联字段必须无条件写入：service 层先加载权威实体再按指针补丁赋值，
	// 这里的 0 就是「调用方显式清空」。用 `> 0` 守卫会让清空关联返回 200 却保住旧值。
	update = update.
		SetCiTypeID(catalog.CITypeID).
		SetCloudServiceID(catalog.CloudServiceID)

	res, err := update.Save(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(res), nil
}

func (r *EntRepository) Delete(ctx context.Context, tenantID int, id int) error {
	return r.client.ServiceCatalog.UpdateOneID(id).
		Where(servicecatalog.TenantID(tenantID)).
		SetStatus("disabled").
		SetIsActive(false).
		Exec(ctx)
}

func (r *EntRepository) NameExists(ctx context.Context, tenantID int, name string, excludeID int) (bool, error) {
	query := r.client.ServiceCatalog.Query().
		Where(servicecatalog.TenantIDEQ(tenantID), servicecatalog.NameEqualFold(name))
	if excludeID > 0 {
		query = query.Where(servicecatalog.IDNEQ(excludeID))
	}
	return query.Exist(ctx)
}

// ErrCITypeUnavailable / ErrCloudServiceUnavailable 是引用校验的稳定错误类。
// service 层据此映射中文提示，仓储层不得把驱动/英文原文当成用户可见消息上抛。
var (
	ErrCITypeUnavailable       = errors.New("ci type unavailable")
	ErrCloudServiceUnavailable = errors.New("cloud service unavailable")
)

func (r *EntRepository) ValidateReferences(ctx context.Context, tenantID, ciTypeID, cloudServiceID int) error {
	if ciTypeID > 0 {
		exists, err := r.client.CIType.Query().
			Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID), citype.IsActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCITypeUnavailable, err)
		}
		if !exists {
			return ErrCITypeUnavailable
		}
	}
	if cloudServiceID > 0 {
		exists, err := r.client.CloudService.Query().
			Where(cloudservice.IDEQ(cloudServiceID), cloudservice.TenantIDEQ(tenantID), cloudservice.IsActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCloudServiceUnavailable, err)
		}
		if !exists {
			return ErrCloudServiceUnavailable
		}
	}
	return nil
}

func (r *EntRepository) Count(ctx context.Context, tenantID int, filters ListFilters) (int, error) {
	query := r.client.ServiceCatalog.Query().Where(servicecatalog.TenantID(tenantID))
	if filters.Status != "" {
		switch filters.Status {
		case "enabled":
			query = query.Where(servicecatalog.StatusIn("enabled", "active"))
		case "disabled":
			query = query.Where(servicecatalog.StatusIn("disabled", "inactive"))
		default:
			query = query.Where(servicecatalog.Status(filters.Status))
		}
	}
	return query.Count(ctx)
}

func (r *EntRepository) CountByCategory(ctx context.Context, tenantID int) (map[string]int, error) {
	catalogs, err := r.client.ServiceCatalog.Query().
		Where(servicecatalog.TenantID(tenantID)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]int)
	for _, cat := range catalogs {
		result[cat.Category]++
	}
	return result, nil
}

func (r *EntRepository) Search(ctx context.Context, tenantID int, keyword string, filters ListFilters) ([]*ServiceCatalog, int, error) {
	query := r.client.ServiceCatalog.Query().
		Where(
			servicecatalog.TenantID(tenantID),
			servicecatalog.StatusIn("enabled", "active"),
		)

	// 关键词搜索：name OR description
	if keyword != "" {
		query = query.Where(
			servicecatalog.Or(
				servicecatalog.NameContains(keyword),
				servicecatalog.DescriptionContains(keyword),
			),
		)
	}

	// 分类过滤
	if filters.Category != "" {
		query = query.Where(servicecatalog.Category(filters.Category))
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	// 分页：兜底规则与 List 一致（零值会退化成整表读取）
	filters.Page, filters.PageSize = common.ValidatePagination(filters.Page, filters.PageSize)
	offset := (filters.Page - 1) * filters.PageSize
	catalogs, err := query.
		Order(ent.Asc(servicecatalog.FieldSortOrder), ent.Desc(servicecatalog.FieldCreatedAt), ent.Asc(servicecatalog.FieldID)).
		Offset(offset).
		Limit(filters.PageSize).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}

	var list []*ServiceCatalog
	for _, item := range catalogs {
		list = append(list, r.toDomain(item))
	}

	return list, total, nil
}

func (r *EntRepository) toDomain(e *ent.ServiceCatalog) *ServiceCatalog {
	approvers := e.Approvers
	if approvers == nil {
		approvers = []int{}
	}
	regions := e.AvailableRegions
	if regions == nil {
		regions = []string{}
	}
	specs := e.AvailableSpecs
	if specs == nil {
		specs = []string{}
	}
	return &ServiceCatalog{
		ID:                e.ID,
		Name:              e.Name,
		Category:          e.Category,
		Description:       e.Description,
		Icon:              e.Icon,
		ServiceType:       e.ServiceType,
		Price:             e.Price,
		DeliveryTime:      e.DeliveryTime,
		Unit:              e.Unit,
		RequiresApproval:  e.RequiresApproval,
		ApprovalLevel:     e.ApprovalLevel,
		Approvers:         approvers,
		SLAResponseTime:   e.SLAResponseTime,
		SLAResolutionTime: e.SLAResolutionTime,
		CITypeID:          e.CiTypeID,
		CloudServiceID:    e.CloudServiceID,
		FormSchema:        e.FormSchema,
		AvailableRegions:  regions,
		AvailableSpecs:    specs,
		Status:            e.Status,
		TenantID:          e.TenantID,
		IsActive:          e.IsActive,
		SortOrder:         e.SortOrder,
		CreatedAt:         e.CreatedAt,
		UpdatedAt:         e.UpdatedAt,
	}
}
