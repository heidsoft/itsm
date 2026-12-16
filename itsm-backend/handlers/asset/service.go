// 资产领域的业务逻辑。
// 2026-11-07 从 service/asset_service.go 迁入（批次 1 续），保持导出符号与行为不变。
package asset

import (
	"context"
	"errors"
	"fmt"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/asset"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/user"

	"go.uber.org/zap"
)

// ErrAssetNotFound 表示按租户谓词查不到资产（不存在或跨租户）。
// handler 层据此返回 404/4004，掩盖跨租户与真实不存在的差异。
var ErrAssetNotFound = errors.New("asset not found")

// AssetService 资产管理服务
type AssetService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewAssetService 创建资产管理服务
func NewAssetService(client *ent.Client, logger *zap.SugaredLogger) *AssetService {
	return &AssetService{
		client: client,
		logger: logger,
	}
}

// validateTenantOwnedReferences 校验请求体引用的实体必须属于当前租户。
//
// ci_id / assigned_to / parent_asset_id 都是普通整数字段（ci_id 虽有 edge，
// 但写入时不经 edge 的租户边界）；只校验目标资产属于本租并不足以挡住「请求体
// 夹带他租 ID」——那会写入一条本租资产指向他租对象的记录，API 仍回 200。
// 这里沿用 CMDB 认证任务与变更评审组成员的口径：租户内查不到即 fail-closed。
func (s *AssetService) validateTenantOwnedReferences(ctx context.Context, tenantID int, ciID, assigneeID, parentAssetID *int) error {
	if ciID != nil {
		if *ciID <= 0 {
			return common.NewValidationError("关联配置项 ID 必须为正整数", nil)
		}
		owned, err := s.client.ConfigurationItem.Query().
			Where(configurationitem.ID(*ciID), configurationitem.TenantIDEQ(tenantID)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验关联配置项失败: %w", err)
		}
		if !owned {
			return common.NewValidationError("关联的配置项不存在或不属于当前租户", nil)
		}
	}
	if assigneeID != nil {
		if *assigneeID <= 0 {
			return common.NewValidationError("责任人 ID 必须为正整数", nil)
		}
		owned, err := s.client.User.Query().Where(user.ID(*assigneeID), user.TenantIDEQ(tenantID)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验责任人失败: %w", err)
		}
		if !owned {
			return common.NewValidationError("责任人不存在或不属于当前租户", nil)
		}
	}
	if parentAssetID != nil {
		if *parentAssetID <= 0 {
			return common.NewValidationError("父资产 ID 必须为正整数", nil)
		}
		owned, err := s.client.Asset.Query().Where(asset.ID(*parentAssetID), asset.TenantIDEQ(tenantID)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验父资产失败: %w", err)
		}
		if !owned {
			return common.NewValidationError("父资产不存在或不属于当前租户", nil)
		}
	}
	return nil
}

// CreateAsset 创建资产
func (s *AssetService) CreateAsset(ctx context.Context, req *dto.CreateAssetRequest, tenantID int) (*dto.AssetResponse, error) {
	if err := s.validateTenantOwnedReferences(ctx, tenantID, req.CIID, req.AssignedTo, req.ParentAssetID); err != nil {
		return nil, err
	}
	assetEntity, err := s.client.Asset.Create().
		SetAssetNumber(req.AssetNumber).
		SetName(req.Name).
		SetDescription(req.Description).
		SetType(req.Type).
		SetStatus(string(dto.AssetStatusAvailable)).
		SetCategory(req.Category).
		SetSubcategory(req.Subcategory).
		SetTenantID(tenantID).
		SetNillableCiID(req.CIID).
		SetNillableAssignedTo(req.AssignedTo).
		SetNillableLocationID(req.LocationID).
		SetSerialNumber(req.SerialNumber).
		SetModel(req.Model).
		SetManufacturer(req.Manufacturer).
		SetVendor(req.Vendor).
		SetPurchaseDate(req.PurchaseDate).
		SetNillablePurchasePrice(req.PurchasePrice).
		SetWarrantyExpiry(req.WarrantyExpiry).
		SetSupportExpiry(req.SupportExpiry).
		SetLocation(req.Location).
		SetDepartment(req.Department).
		SetNillableParentAssetID(req.ParentAssetID).
		SetSpecifications(req.Specifications).
		SetCustomFields(req.CustomFields).
		SetTags(req.Tags).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create asset", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to create asset: %w", err)
	}

	response := dto.ToAssetResponse(assetEntity)

	s.logger.Infow("Asset created successfully", "asset_id", assetEntity.ID, "tenant_id", tenantID)
	return response, nil
}

// GetAssetByID 根据ID获取资产
func (s *AssetService) GetAssetByID(ctx context.Context, id, tenantID int) (*dto.AssetResponse, error) {
	assetEntity, err := s.client.Asset.Query().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}

	return dto.ToAssetResponse(assetEntity), nil
}

// ListAssets 获取资产列表
func (s *AssetService) ListAssets(ctx context.Context, tenantID int, page, pageSize int, assetType, status, category string) (*dto.AssetListResponse, error) {
	// HTTP 入口已用 common.GetPaginationFromQuery 归一，这里的一道只兜非 HTTP 调用方，
	// 避免绕过 controller 时 Limit(0) 变成整表查询。
	page, pageSize = common.ValidatePagination(page, pageSize)
	query := s.client.Asset.Query().Where(asset.TenantIDEQ(tenantID))

	if assetType != "" {
		query = query.Where(asset.TypeEQ(assetType))
	}
	if status != "" {
		query = query.Where(asset.StatusEQ(status))
	}
	if category != "" {
		query = query.Where(asset.CategoryEQ(category))
	}

	// 统计总数
	total, err := query.Clone().Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count assets", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to count assets: %w", err)
	}

	offset := (page - 1) * pageSize
	// created_at 非唯一，缺 ID 并列键时翻页归属由数据库返回顺序决定，会重或漏。
	assetEntities, err := query.
		Offset(offset).
		Limit(pageSize).
		Order(ent.Desc(asset.FieldCreatedAt), ent.Asc(asset.FieldID)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list assets", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to list assets: %w", err)
	}

	pagination := common.NewPaginationResponse(page, pageSize, int64(total))
	return &dto.AssetListResponse{
		Items:      dto.ToAssetResponseList(assetEntities),
		Total:      total,
		Page:       pagination.Page,
		PageSize:   pagination.PageSize,
		TotalPages: pagination.TotalPages,
	}, nil
}

// UpdateAsset 更新资产
func (s *AssetService) UpdateAsset(ctx context.Context, id, tenantID int, req *dto.UpdateAssetRequest) (*dto.AssetResponse, error) {
	assetEntity, err := s.client.Asset.Query().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}

	if err := s.validateTenantOwnedReferences(ctx, tenantID, req.CIID, req.AssignedTo, req.ParentAssetID); err != nil {
		return nil, err
	}

	update := assetEntity.Update()

	if req.Name != nil {
		update.SetName(*req.Name)
	}
	if req.Description != nil {
		update.SetDescription(*req.Description)
	}
	if req.Type != nil {
		update.SetType(*req.Type)
	}
	if req.Category != nil {
		update.SetCategory(*req.Category)
	}
	if req.Subcategory != nil {
		update.SetSubcategory(*req.Subcategory)
	}
	if req.CIID != nil {
		update.SetCiID(*req.CIID)
	}
	if req.AssignedTo != nil {
		update.SetAssignedTo(*req.AssignedTo)
	}
	if req.LocationID != nil {
		update.SetLocationID(*req.LocationID)
	}
	if req.SerialNumber != nil {
		update.SetSerialNumber(*req.SerialNumber)
	}
	if req.Model != nil {
		update.SetModel(*req.Model)
	}
	if req.Manufacturer != nil {
		update.SetManufacturer(*req.Manufacturer)
	}
	if req.Vendor != nil {
		update.SetVendor(*req.Vendor)
	}
	if req.PurchaseDate != nil {
		update.SetPurchaseDate(*req.PurchaseDate)
	}
	if req.PurchasePrice != nil {
		update.SetPurchasePrice(*req.PurchasePrice)
	}
	if req.WarrantyExpiry != nil {
		update.SetWarrantyExpiry(*req.WarrantyExpiry)
	}
	if req.SupportExpiry != nil {
		update.SetSupportExpiry(*req.SupportExpiry)
	}
	if req.Location != nil {
		update.SetLocation(*req.Location)
	}
	if req.Department != nil {
		update.SetDepartment(*req.Department)
	}
	if req.ParentAssetID != nil {
		update.SetParentAssetID(*req.ParentAssetID)
	}
	if req.Specifications != nil {
		update.SetSpecifications(req.Specifications)
	}
	if req.CustomFields != nil {
		update.SetCustomFields(req.CustomFields)
	}
	if len(req.Tags) > 0 {
		update.SetTags(req.Tags)
	}

	updated, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to update asset: %w", err)
	}

	return dto.ToAssetResponse(updated), nil
}

// UpdateAssetStatus 更新资产状态
func (s *AssetService) UpdateAssetStatus(ctx context.Context, id, tenantID int, status string, assignedTo *int) (*dto.AssetResponse, error) {
	assetEntity, err := s.client.Asset.Query().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}

	if err := s.validateTenantOwnedReferences(ctx, tenantID, nil, assignedTo, nil); err != nil {
		return nil, err
	}

	update := assetEntity.Update().SetStatus(status)

	if assignedTo != nil {
		update.SetAssignedTo(*assignedTo)
	}

	updated, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update asset status", "error", err, "asset_id", id, "status", status)
		return nil, fmt.Errorf("failed to update asset status: %w", err)
	}

	s.logger.Infow("Asset status updated", "asset_id", id, "status", status)
	return dto.ToAssetResponse(updated), nil
}

// DeleteAsset 删除资产
func (s *AssetService) DeleteAsset(ctx context.Context, id, tenantID int) error {
	deleted, err := s.client.Asset.Delete().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete asset", "error", err, "asset_id", id)
		return fmt.Errorf("failed to delete asset: %w", err)
	}
	// 条件删除影响行数为 0 视为 not-found，不得静默假装成功。
	if deleted == 0 {
		return ErrAssetNotFound
	}

	s.logger.Infow("Asset deleted", "asset_id", id)
	return nil
}

// GetAssetStats 获取资产统计
func (s *AssetService) GetAssetStats(ctx context.Context, tenantID int) (*dto.AssetStatsResponse, error) {
	stats := &dto.AssetStatsResponse{}

	total, err := s.client.Asset.Query().Where(asset.TenantIDEQ(tenantID)).Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count assets", "error", err)
		return nil, err
	}
	stats.Total = total

	// 统计各状态数量
	countByStatus := func(status dto.AssetStatus) (int, error) {
		count, err := s.client.Asset.Query().Where(asset.TenantIDEQ(tenantID), asset.StatusEQ(string(status))).Count(ctx)
		if err != nil {
			return 0, fmt.Errorf("count assets with status %q: %w", status, err)
		}
		return count, nil
	}
	available, err := countByStatus(dto.AssetStatusAvailable)
	if err != nil {
		return nil, err
	}
	inUse, err := countByStatus(dto.AssetStatusInUse)
	if err != nil {
		return nil, err
	}
	maintenance, err := countByStatus(dto.AssetStatusMaintenance)
	if err != nil {
		return nil, err
	}
	retired, err := countByStatus(dto.AssetStatusRetired)
	if err != nil {
		return nil, err
	}
	disposed, err := countByStatus(dto.AssetStatusDisposed)
	if err != nil {
		return nil, err
	}

	stats.Available = available
	stats.InUse = inUse
	stats.Maintenance = maintenance
	stats.Retired = retired
	stats.Disposed = disposed

	return stats, nil
}

// AssignAsset 分配资产
func (s *AssetService) AssignAsset(ctx context.Context, id, tenantID, userID int) (*dto.AssetResponse, error) {
	assetEntity, err := s.client.Asset.Query().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrAssetNotFound
		}
		s.logger.Errorw("Failed to get asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}

	if err := s.validateTenantOwnedReferences(ctx, tenantID, nil, &userID, nil); err != nil {
		return nil, err
	}

	updated, err := assetEntity.Update().
		SetAssignedTo(userID).
		SetStatus(string(dto.AssetStatusInUse)).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to assign asset", "error", err, "asset_id", id, "user_id", userID)
		return nil, fmt.Errorf("failed to assign asset: %w", err)
	}

	s.logger.Infow("Asset assigned", "asset_id", id, "user_id", userID)
	return dto.ToAssetResponse(updated), nil
}

// RetireAsset 退役资产
func (s *AssetService) RetireAsset(ctx context.Context, id, tenantID int, reason string) (*dto.AssetResponse, error) {
	assetEntity, err := s.client.Asset.Query().
		Where(asset.IDEQ(id), asset.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrAssetNotFound
		}
		s.logger.Errorw("Failed to get asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}

	updated, err := assetEntity.Update().
		SetStatus(string(dto.AssetStatusRetired)).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to retire asset", "error", err, "asset_id", id)
		return nil, fmt.Errorf("failed to retire asset: %w", err)
	}

	s.logger.Infow("Asset retired", "asset_id", id, "reason", reason)
	return dto.ToAssetResponse(updated), nil
}
