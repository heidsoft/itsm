package service_catalog

import (
	"context"
	"errors"
	"fmt"

	"itsm-backend/common"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalchain"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/cloudservice"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/servicecatalog"
)

// 目录专属审批链绑定用到的审批链常量。与 approval_chains 域保持同一取值口径，
// 但在服务目录域内自持，避免本域新增共享层依赖。
const (
	// ApprovalChainEntityTypeServiceRequest 是服务请求审批链的实体类型值。
	ApprovalChainEntityTypeServiceRequest = "service_request"
	// ApprovalChainStatusActive 是激活态审批链的状态值。
	ApprovalChainStatusActive = "active"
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
		SetApprovalChainID(catalog.ApprovalChainID).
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
		SetApprovalChainID(catalog.ApprovalChainID).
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

// GetApprovalChainBinding 按 ID 查一条审批链并判定它能否作为本租户服务请求的
// 目录专属审批链。
//
// 判定顺序刻意与「失败关闭」语义对齐：先确认存在，再确认租户归属，最后才判
// 实体类型与状态。跨租户与「不存在」必须可区分——前者是安全事件，后者是
// 配置漂移，两者的处置文案不同。
//
// chainID <= 0 表示未绑定目录专属链，直接返回 Status=ApprovalChainBindingNone，
// 不查库（0 是「未绑定」哨兵，不是链 ID）。
func (r *EntRepository) GetApprovalChainBinding(ctx context.Context, tenantID, chainID int) (*ApprovalChainBinding, error) {
	if chainID <= 0 {
		return &ApprovalChainBinding{ChainID: 0, Status: ApprovalChainBindingNone}, nil
	}
	chain, err := r.client.ApprovalChain.Get(ctx, chainID)
	if err != nil {
		if ent.IsNotFound(err) {
			return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingMissing}, nil
		}
		return nil, err
	}
	// 租户归属判定：approval_chains.tenant_id 是可空列。历史行可能没有租户，
	// 那些行不属于任何租户，不能被当作「本租户可用」。
	if chain.TenantID != tenantID {
		return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingCrossTenant}, nil
	}
	// 失效状态也要带链名：管理页需要告诉管理员「原来绑的是哪条链」，
	// 否则只剩一个 status，管理员无从判断该换成哪条。
	if chain.EntityType != ApprovalChainEntityTypeServiceRequest {
		return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingWrongEntityType, Name: chain.Name}, nil
	}
	if chain.Status != ApprovalChainStatusActive {
		return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingInactive, Name: chain.Name}, nil
	}
	// 执行能力判定：服务请求的状态机只支持到三级，超限的链即使配置合法、
	// 状态可用，员工提交时也会被拒（handlers/service_request 的层级上限校验）。
	// 绑定是服务请求审批策略的第一优先级，绑定即承诺「这条链能被执行」，
	// 因此在绑定阶段就判为不可用，把「管理员配置成功、员工申请失败」的
	// 断点提前到配置时（K1.3 INV-09）。
	if maxLevel := approvalChainMaxLevel(chain.Chain); maxLevel > domainServiceRequest.MaxApprovalChainLevels {
		return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingTooManyLevels, Name: chain.Name}, nil
	}
	return &ApprovalChainBinding{ChainID: chainID, Status: ApprovalChainBindingOK, Name: chain.Name}, nil
}

// approvalChainMaxLevel 返回审批链的最大原始层级号；无步骤时返回 0。
//
// 用**原始层级**（step.Level）而非步骤个数：审批链允许层级不连续
// （例如只配置 L1 与 L4），此时步骤数是 2 但执行跨度是 4 级。
func approvalChainMaxLevel(steps []schema.ApprovalChainStep) int {
	maxLevel := 0
	for _, st := range steps {
		if st.Level > maxLevel {
			maxLevel = st.Level
		}
	}
	return maxLevel
}

// GetApprovalChainBindings 批量判定多个审批链绑定，供列表读面一次查库回显状态。
//
// 与 GetApprovalChainBinding 同一判定口径，只是把「按 ID 查一条」换成「按 ID 集合
// 查多条」，避免列表页逐条目录查库。查不到的链 ID 同样在结果里标记为 missing，
// 读面因此能如实显示「绑定的链已不存在」而不是静默显示未绑定。
func (r *EntRepository) GetApprovalChainBindings(ctx context.Context, tenantID int, chainIDs []int) (map[int]*ApprovalChainBinding, error) {
	out := make(map[int]*ApprovalChainBinding, len(chainIDs))
	unique := make([]int, 0, len(chainIDs))
	seen := make(map[int]bool, len(chainIDs))
	for _, id := range chainIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	for _, id := range unique {
		out[id] = &ApprovalChainBinding{ChainID: id, Status: ApprovalChainBindingMissing}
	}
	if len(unique) == 0 {
		return out, nil
	}
	chains, err := r.client.ApprovalChain.Query().
		Where(approvalchain.IDIn(unique...)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	for _, chain := range chains {
		binding := &ApprovalChainBinding{ChainID: chain.ID}
		binding.Name = chain.Name
		switch {
		case chain.TenantID != tenantID:
			binding.Status = ApprovalChainBindingCrossTenant
		case chain.EntityType != ApprovalChainEntityTypeServiceRequest:
			binding.Status = ApprovalChainBindingWrongEntityType
		case chain.Status != ApprovalChainStatusActive:
			binding.Status = ApprovalChainBindingInactive
		default:
			binding.Status = ApprovalChainBindingOK
		}
		out[chain.ID] = binding
	}
	return out, nil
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
		ApprovalChainID:   e.ApprovalChainID,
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
