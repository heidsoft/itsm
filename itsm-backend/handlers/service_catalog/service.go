package service_catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.uber.org/zap"
	"itsm-backend/common"
	"itsm-backend/domain/provisioning"
	domainServiceRequest "itsm-backend/domain/servicerequest"
)

// Service defines the business logic
type Service struct {
	repo   Repository
	logger *zap.SugaredLogger
}

// nameConflict 给管理员返回可直接定位的中文冲突提示，重名的具体值只进 Detail 供日志使用。
func nameConflict(name string) error {
	return common.NewAppError(common.ErrCodeConflict, "服务目录名称已存在，请换一个名称", http.StatusConflict, nil).WithDetail(name)
}

// NewService creates a new Service
func NewService(repo Repository, logger *zap.SugaredLogger) *Service {
	return &Service{
		repo:   repo,
		logger: logger,
	}
}

// validateReferencesFor 把仓储层的引用校验错误映射成页面能直接展示的中文提示。
// 这里禁止把 err.Error() 当成用户消息：它会带上驱动原文和英文错误串。
func validateReferencesFor(ctx context.Context, repo Repository, tenantID, ciTypeID, cloudServiceID int) error {
	err := repo.ValidateReferences(ctx, tenantID, ciTypeID, cloudServiceID)
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrCITypeUnavailable):
		return common.NewBadRequestError("关联的 CI 类型不存在或未启用", err)
	case errors.Is(err, ErrCloudServiceUnavailable):
		return common.NewBadRequestError("关联的云服务不存在或未启用", err)
	default:
		return common.NewInternalError("关联资源校验失败", err)
	}
}

func (s *Service) Create(ctx context.Context, catalog *ServiceCatalog) (*ServiceCatalog, error) {
	catalog.Name = strings.TrimSpace(catalog.Name)
	catalog.Category = strings.TrimSpace(catalog.Category)
	if catalog.Name == "" || catalog.Category == "" {
		return nil, common.NewBadRequestError("服务名称与服务分类不能为空", nil)
	}
	if catalog.DeliveryTime == 0 {
		catalog.DeliveryTime = 1
	}
	if catalog.DeliveryTime < 1 || catalog.DeliveryTime > 3650 {
		return nil, common.NewBadRequestError("交付天数必须在 1 到 3650 之间", nil)
	}
	if catalog.Status == "" {
		catalog.Status = "enabled"
	}
	if !isValidCatalogStatus(catalog.Status) {
		return nil, common.NewBadRequestError(msgInvalidStatus, nil)
	}
	if catalog.CloudServiceID > 0 && catalog.CITypeID == 0 {
		return nil, common.NewBadRequestError("关联云服务时必须选择 CI 类型", nil)
	}
	if _, err := ParseFormSchema(catalog.FormSchema); err != nil {
		return nil, common.NewBadRequestError("申请表单配置无效："+err.Error(), err)
	}
	// 目录专属审批链绑定校验：显式配置了链就必须是一条真实可用链。
	// 校验不通过一律拒绝写入，不落「链 ID 存进去了但运行时才发现失效」的半配置。
	if err := s.validateApprovalChainBinding(ctx, catalog.TenantID, catalog.ApprovalChainID); err != nil {
		return nil, err
	}
	exists, err := s.repo.NameExists(ctx, catalog.TenantID, catalog.Name, 0)
	if err != nil {
		return nil, common.NewInternalError("Failed to validate service catalog name", err)
	}
	if exists {
		return nil, nameConflict(catalog.Name)
	}
	if err := validateReferencesFor(ctx, s.repo, catalog.TenantID, catalog.CITypeID, catalog.CloudServiceID); err != nil {
		return nil, err
	}
	return s.repo.Create(ctx, catalog)
}

func (s *Service) Get(ctx context.Context, tenantID int, id int) (*ServiceCatalog, error) {
	return s.repo.Get(ctx, tenantID, id)
}

// GetApprovalChainBindings 批量判定目录的审批链绑定状态，供读面如实回显。
//
// 读面必须区分「未绑定」与「绑定失效」：两者在审批运行时行为不同（未绑定回退
// 租户激活链，失效绑定失败关闭）。若读面都显示成「未绑定」，管理员看到的与
// 实际执行的就对不上。
func (s *Service) GetApprovalChainBindings(ctx context.Context, tenantID int, chainIDs []int) (map[int]*ApprovalChainBinding, error) {
	return s.repo.GetApprovalChainBindings(ctx, tenantID, chainIDs)
}

// validateApprovalChainBinding 校验目录专属审批链绑定是否可用。
//
// chainID == 0 是「未绑定目录专属链」的合法哨兵：服务请求此时回退租户激活链，
// 不做校验、不报错。chainID > 0 时必须命中一条真实可用的链，否则拒绝写入。
//
// 失败关闭的根据：绑定一旦显式配置，它就是服务请求审批策略的第一优先级。
// 若允许落一条失效绑定，运行时要么静默回退到租户链（绕过管理员配置），
// 要么整条申请卡死——两者都比创建时直接拒绝更糟。
func (s *Service) validateApprovalChainBinding(ctx context.Context, tenantID, chainID int) error {
	if chainID <= 0 {
		return nil
	}
	binding, err := s.repo.GetApprovalChainBinding(ctx, tenantID, chainID)
	if err != nil {
		// 读取异常同样失败关闭：查不到链状态就不能确认它是否可用。
		return common.NewInternalError("审批链绑定校验失败", err)
	}
	switch binding.Status {
	case ApprovalChainBindingOK:
		return nil
	case ApprovalChainBindingMissing:
		return common.NewBadRequestError("绑定的审批链不存在，请选择一个真实存在的审批链", nil)
	case ApprovalChainBindingInactive:
		return common.NewBadRequestError("绑定的审批链已停用，请先启用该审批链或改用其他审批链", nil)
	case ApprovalChainBindingWrongEntityType:
		return common.NewBadRequestError("绑定的审批链不适用于服务请求，请选择实体类型为 service_request 的审批链", nil)
	case ApprovalChainBindingCrossTenant:
		// 跨租户是安全事件：文案不暴露「该链属于哪个租户」，只说不可用。
		return common.NewBadRequestError("绑定的审批链不属于当前租户，无法使用", nil)
	case ApprovalChainBindingTooManyLevels:
		// 配置能力不得超出对应业务域的执行能力（K1.3 INV-09）：超限的链即使
		// 状态可用，服务请求的状态机也执行不了（只建模到三级）。在绑定时
		// 拒绝，配置者当场拿到可行动的错误；否则会退化成「管理员配置成功、
		// 普通员工申请失败」的断点。
		return common.NewBadRequestError(
			fmt.Sprintf("绑定的审批链层级超出服务请求支持范围（最多 %d 级），请改用不超过该层级的审批链",
				domainServiceRequest.MaxApprovalChainLevels), nil)
	default:
		return common.NewInternalError("审批链绑定校验失败：未知绑定状态", nil)
	}
}

func (s *Service) List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceCatalog, int, error) {
	// 页长不在这里夹紧：HTTP 入口用 common.GetPaginationFromQuery 做唯一所有者，
	// 非 HTTP 调用方（tests/scenarios 直接打 repo）由 EntRepository.List 兜底。
	// handler、Service.List、Service.Search 各写一遍夹紧，就是同一件事的三个所有者。
	return s.repo.List(ctx, tenantID, filters)
}

func (s *Service) Update(ctx context.Context, tenantID int, id int, patch *CatalogPatch) (*ServiceCatalog, error) {
	current, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if patch == nil {
		return current, nil
	}

	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" {
			return nil, common.NewBadRequestError("服务名称不能为空", nil)
		}
		current.Name = name
	}
	if patch.Category != nil {
		category := strings.TrimSpace(*patch.Category)
		if category == "" {
			return nil, common.NewBadRequestError("服务分类不能为空", nil)
		}
		current.Category = category
	}
	if patch.Description != nil {
		current.Description = *patch.Description
	}
	if patch.Icon != nil {
		current.Icon = *patch.Icon
	}
	if patch.ServiceType != nil {
		serviceType := strings.TrimSpace(*patch.ServiceType)
		if serviceType != "" && !isValidServiceType(serviceType) {
			return nil, common.NewBadRequestError("服务类型只能是 vm/rds/oss/network/storage/security/custom", nil)
		}
		current.ServiceType = serviceType
	}
	if patch.Price != nil {
		if *patch.Price < 0 {
			return nil, common.NewBadRequestError("价格不能为负数", nil)
		}
		current.Price = *patch.Price
	}
	if patch.Unit != nil {
		unit := strings.TrimSpace(*patch.Unit)
		if unit != "" && !isValidUnit(unit) {
			return nil, common.NewBadRequestError("计价单位只能是 月/次/用户", nil)
		}
		current.Unit = unit
	}
	if patch.DeliveryTime != nil {
		if *patch.DeliveryTime < 1 || *patch.DeliveryTime > 3650 {
			return nil, common.NewBadRequestError("交付天数必须在 1 到 3650 之间", nil)
		}
		current.DeliveryTime = *patch.DeliveryTime
	}
	if patch.RequiresApproval != nil {
		current.RequiresApproval = *patch.RequiresApproval
	}
	if patch.ApprovalLevel != nil {
		if *patch.ApprovalLevel < 0 || *patch.ApprovalLevel > 3 {
			return nil, common.NewBadRequestError("审批级别必须在 0 到 3 之间（0 表示未配置）", nil)
		}
		current.ApprovalLevel = *patch.ApprovalLevel
	}
	if patch.SLAResponseTime != nil {
		if *patch.SLAResponseTime < 0 {
			return nil, common.NewBadRequestError("SLA 响应时限不能为负数", nil)
		}
		current.SLAResponseTime = *patch.SLAResponseTime
	}
	if patch.SLAResolutionTime != nil {
		if *patch.SLAResolutionTime < 0 {
			return nil, common.NewBadRequestError("SLA 解决时限不能为负数", nil)
		}
		current.SLAResolutionTime = *patch.SLAResolutionTime
	}
	if patch.CITypeID != nil {
		if *patch.CITypeID < 0 {
			return nil, common.NewBadRequestError("CI 类型 ID 无效", nil)
		}
		current.CITypeID = *patch.CITypeID
	}
	if patch.CloudServiceID != nil {
		if *patch.CloudServiceID < 0 {
			return nil, common.NewBadRequestError("云服务 ID 无效", nil)
		}
		current.CloudServiceID = *patch.CloudServiceID
	}
	if patch.FormSchema != nil {
		if _, err := ParseFormSchema(*patch.FormSchema); err != nil {
			return nil, common.NewBadRequestError("申请表单配置无效："+err.Error(), err)
		}
		current.FormSchema = *patch.FormSchema
	}
	if patch.SortOrder != nil {
		if *patch.SortOrder < 0 {
			return nil, common.NewBadRequestError("排序不能为负数", nil)
		}
		current.SortOrder = *patch.SortOrder
	}
	if patch.Approvers != nil {
		current.Approvers = *patch.Approvers
	}
	// 目录专属审批链绑定的显式更新：nil = 未提交（保持原值）；非 nil = 按值写入，
	// 0 表示显式清除绑定（恢复走租户激活链）。清除是合法业务动作，不做校验拒绝。
	if patch.ApprovalChainID != nil {
		chainID := *patch.ApprovalChainID
		if chainID < 0 {
			return nil, common.NewBadRequestError("审批链 ID 无效", nil)
		}
		if chainID > 0 {
			// 绑定新链必须当场可用；链在别处失效时不能落库成「看着绑了其实不生效」。
			if err := s.validateApprovalChainBinding(ctx, tenantID, chainID); err != nil {
				return nil, err
			}
		}
		current.ApprovalChainID = chainID
	}
	if patch.AvailableRegions != nil {
		current.AvailableRegions = *patch.AvailableRegions
	}
	if patch.AvailableSpecs != nil {
		current.AvailableSpecs = *patch.AvailableSpecs
	}

	// 云服务依赖 CI 类型：解绑 CI 会让已关联的云服务失去归属，必须一起拒绝。
	if current.CloudServiceID > 0 && current.CITypeID == 0 {
		return nil, common.NewBadRequestError("关联云服务时必须选择 CI 类型", nil)
	}
	if patch.Status != nil {
		status := strings.TrimSpace(*patch.Status)
		if !isValidCatalogStatus(status) {
			return nil, common.NewBadRequestError(msgInvalidStatus, nil)
		}
		current.Status = status
	}
	current.IsActive = current.Status == "enabled"

	exists, err := s.repo.NameExists(ctx, tenantID, current.Name, id)
	if err != nil {
		return nil, common.NewInternalError("Failed to validate service catalog name", err)
	}
	if exists {
		return nil, nameConflict(current.Name)
	}
	if err := validateReferencesFor(ctx, s.repo, tenantID, current.CITypeID, current.CloudServiceID); err != nil {
		return nil, err
	}

	return s.repo.Update(ctx, tenantID, current)
}

func (s *Service) Delete(ctx context.Context, tenantID int, id int) error {
	if _, err := s.repo.Get(ctx, tenantID, id); err != nil {
		return err
	}
	return s.repo.Delete(ctx, tenantID, id)
}

func (s *Service) Search(ctx context.Context, tenantID int, keyword string, filters ListFilters) ([]*ServiceCatalog, int, error) {
	// 页长夹紧见 List 上的说明：唯一的 HTTP 所有者在 handler 入口，兜底在 repository。
	return s.repo.Search(ctx, tenantID, strings.TrimSpace(keyword), filters)
}

func isValidCatalogStatus(status string) bool {
	return status == "enabled" || status == "disabled"
}

const msgInvalidStatus = "状态只能是 enabled 或 disabled"

var catalogUnits = map[string]bool{"月": true, "次": true, "用户": true}

func isValidServiceType(serviceType string) bool {
	_, known := provisioning.CatalogDelivery(serviceType)
	return known
}

func isValidUnit(unit string) bool {
	return catalogUnits[unit]
}

func (s *Service) GetStats(ctx context.Context, tenantID int) (*ServiceStats, error) {
	// Count total services
	total, err := s.repo.Count(ctx, tenantID, ListFilters{})
	if err != nil {
		return nil, err
	}

	// Count published (enabled) services
	enabled, err := s.repo.Count(ctx, tenantID, ListFilters{Status: "enabled"})
	if err != nil {
		return nil, err
	}

	// Count by category
	byCategory, err := s.repo.CountByCategory(ctx, tenantID)
	if err != nil {
		return nil, err
	}

	return &ServiceStats{
		TotalServices:     total,
		PublishedServices: enabled,
		Categories:        byCategory,
	}, nil
}
