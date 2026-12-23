package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/cirelationship"
	"itsm-backend/ent/citag"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/configurationitemhistory"
	"itsm-backend/ent/predicate"
	entticket "itsm-backend/ent/ticket"
	entuser "itsm-backend/ent/user"
	"itsm-backend/internal/datascope"

	"go.uber.org/zap"
)

// ConfigurationItemService 配置项服务
type ConfigurationItemService struct {
	client          *ent.Client
	logger          *zap.SugaredLogger
	historyService  *CIHistoryService
	tagService      *CITagService
	attrValidator   *CIAttributeValidator
	sequenceService *SequenceService // 可选：ci_number Redis 发号器（与事件编号同机制）
	rawDB           *sql.DB          // 可选：ci_number DB 兜底发号
	systemNumbering *database.SystemNumberingExecutor
}

// SetSequenceService 注入 Redis 序列服务（bootstrap 装配；未注入时走 DB 兜底）。
func (s *ConfigurationItemService) SetSequenceService(seq *SequenceService) { s.sequenceService = seq }

// SetRawDB 注入原生 DB 连接（ci_number DB 兜底发号用）。
func (s *ConfigurationItemService) SetRawDB(db *sql.DB) {
	s.rawDB = db
	s.systemNumbering = database.NewSystemNumberingExecutor(db, s.logger)
}

// NewConfigurationItemService 创建配置项服务
func NewConfigurationItemService(client *ent.Client, logger *zap.SugaredLogger, historyService *CIHistoryService, tagService *CITagService) *ConfigurationItemService {
	return &ConfigurationItemService{
		client:         client,
		logger:         logger,
		historyService: historyService,
		tagService:     tagService,
		attrValidator:  NewCIAttributeValidator(client),
	}
}

// ListRequiredCIAttributes 返回该 CI 类型（含继承链）生效的必填属性定义。
// 事实来源是 CIAttributeValidator，与 CreateCI/UpdateCI 的校验共用同一份查询，避免两处规则漂移。
func (s *ConfigurationItemService) ListRequiredCIAttributes(ctx context.Context, tenantID, ciTypeID int) ([]CIAttributeRequirement, error) {
	return s.attrValidator.RequiredAttributes(ctx, tenantID, ciTypeID)
}

// resolveOwner 校验 owner_id 并返回用于 owned_by 展示文本的显示名。
//
// 存在性校验是必须的：owner_id 是行级权限的判定依据，若允许写入一个不存在的
// 用户ID，该 CI 会永久落在「任何人都无权查看、也无人能认领」的黑洞里——
// 界面显示「有负责人」，但过滤后谁都看不见它。跨租户的 user_id 同理拒绝，
// 否则 A 租户能把资产挂到 B 租户的用户，绕过租户隔离。
func (s *ConfigurationItemService) resolveOwner(ctx context.Context, tenantID, ownerID int) (string, error) {
	u, err := s.client.User.Query().
		Where(entuser.IDEQ(ownerID), entuser.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", common.NewValidationError(
				fmt.Sprintf("负责人用户ID %d 不存在或不属于当前租户", ownerID),
				fmt.Errorf("owner not found: %w", err))
		}
		return "", fmt.Errorf("failed to resolve owner: %w", err)
	}
	if u.Name != "" {
		return u.Name, nil
	}
	return u.Username, nil
}

// CreateCI 创建配置项
func (s *ConfigurationItemService) CreateCI(ctx context.Context, req *dto.CreateCIRequest, tenantID int) (*dto.CIResponse, error) {
	ciNumber, numErr := s.generateCINumber(ctx)
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	bound := *s
	bound.client = tx.Client()
	bound.attrValidator = NewCIAttributeValidator(tx.Client())
	bound.historyService = NewCIHistoryService(tx.Client(), s.logger)
	s = &bound
	ciTypeID := req.CITypeID
	if ciTypeID == 0 {
		return nil, fmt.Errorf("CI type id is required")
	}

	// 首先获取CI类型
	ciType, err := s.client.CIType.Query().
		Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI type not found")
		}
		s.logger.Errorw("Failed to get CI type", "error", err, "ci_type_id", ciTypeID)
		return nil, fmt.Errorf("failed to get CI type: %w", err)
	}

	// 创建配置项
	create := s.client.ConfigurationItem.Create().
		SetName(req.Name).
		SetCiTypeID(ciTypeID).
		SetCiType(ciType.Name).
		SetStatus(req.Status).
		SetTenantID(tenantID).
		SetVersion(1)

	if req.Environment != "" {
		create.SetEnvironment(req.Environment)
	}
	if req.Criticality != "" {
		create.SetCriticality(req.Criticality)
	}
	if req.AssetTag != "" {
		create.SetAssetTag(req.AssetTag)
	}
	if req.SerialNumber != "" {
		create.SetSerialNumber(req.SerialNumber)
	}
	if req.Model != "" {
		create.SetModel(req.Model)
	}
	if req.Vendor != "" {
		create.SetVendor(req.Vendor)
	}
	if req.Location != "" {
		create.SetLocation(req.Location)
	}
	if req.AssignedTo != "" {
		create.SetAssignedTo(req.AssignedTo)
	}
	if req.OwnedBy != "" {
		create.SetOwnedBy(req.OwnedBy)
	}
	// 行级权限载体：owner_id 是权限判定的唯一依据，owned_by 只是展示文本。
	// 两者同时给出时以 owner_id 为准，并把 owned_by 覆盖成该用户的显示名，
	// 避免出现「owner_id=5 但界面显示另一个名字」的自相矛盾数据。
	if req.OwnerID > 0 {
		owner, oerr := s.resolveOwner(ctx, tenantID, req.OwnerID)
		if oerr != nil {
			return nil, oerr
		}
		create.SetOwnerID(req.OwnerID).SetOwnedBy(owner)
		if req.DepartmentID > 0 {
			create.SetDepartmentID(req.DepartmentID)
		}
	} else if req.DepartmentID > 0 {
		// 只给部门不给 owner：允许（部门资产池），行级按部门判定。
		create.SetDepartmentID(req.DepartmentID)
	}
	if req.DiscoverySource != "" {
		create.SetDiscoverySource(req.DiscoverySource)
	}
	if req.Source != "" {
		create.SetSource(req.Source)
	}
	if req.LastDiscovered != nil {
		create.SetLastDiscovered(*req.LastDiscovered)
	}
	if req.Description != "" {
		create.SetDescription(req.Description)
	}
	// 依据 CI 类型（含继承链）属性定义归一化并校验动态属性
	effective := &ent.ConfigurationItem{CiTypeID: ciTypeID, Attributes: req.Attributes, LifecycleStatus: req.LifecycleStatus}
	if effective.LifecycleStatus == "" {
		effective.LifecycleStatus = common.CILifecycleStatusOnline
	}
	err = s.validateCIWrite(ctx, effective, tenantID, true)
	normalizedAttrs := effective.Attributes
	if err != nil {
		s.logger.Warnw("CI attribute validation failed", "error", err, "tenant_id", tenantID, "ci_type_id", ciTypeID)
		return nil, err
	}
	if len(normalizedAttrs) > 0 {
		create.SetAttributes(normalizedAttrs)
	}
	if req.CloudProvider != "" {
		create.SetCloudProvider(req.CloudProvider)
	}
	if req.CloudAccountID != "" {
		create.SetCloudAccountID(req.CloudAccountID)
	}
	if req.CloudRegion != "" {
		create.SetCloudRegion(req.CloudRegion)
	}
	if req.CloudZone != "" {
		create.SetCloudZone(req.CloudZone)
	}
	if req.CloudResourceID != "" {
		create.SetCloudResourceID(req.CloudResourceID)
	}
	if req.CloudResourceType != "" {
		create.SetCloudResourceType(req.CloudResourceType)
	}
	if req.CloudMetadata != nil {
		create.SetCloudMetadata(req.CloudMetadata)
	}
	if req.CloudTags != nil {
		create.SetCloudTags(req.CloudTags)
	}
	if req.CloudMetrics != nil {
		create.SetCloudMetrics(req.CloudMetrics)
	}
	if req.CloudSyncTime != nil {
		create.SetCloudSyncTime(*req.CloudSyncTime)
	}
	if req.CloudSyncStatus != "" {
		create.SetCloudSyncStatus(req.CloudSyncStatus)
	}
	if req.CloudResourceRefID != 0 {
		create.SetCloudResourceRefID(req.CloudResourceRefID)
	}
	if req.LifecycleStatus != "" {
		create.SetLifecycleStatus(req.LifecycleStatus)
	}
	if req.EffectiveAt != nil {
		create.SetEffectiveAt(*req.EffectiveAt)
	}
	if req.ExpireAt != nil {
		create.SetExpireAt(*req.ExpireAt)
	}

	// 生成全局唯一业务编号 ci_number（CI-YYYYMM-NNNNNN）。
	// 编号是 Agent 稳定定位实体的自然键；发号失败不阻断创建（降级为无编号，迁移 018 可回填）。
	if numErr != nil {
		s.logger.Warnw("Failed to generate ci_number, creating CI without number", "error", numErr, "tenant_id", tenantID)
	} else {
		create.SetCiNumber(ciNumber)
	}

	ci, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create configuration item", "error", err, "tenant_id", tenantID, "name", req.Name)
		return nil, fmt.Errorf("failed to create configuration item: %w", err)
	}

	operatorID, operatorName := OperatorFromContext(ctx)
	if err := s.historyService.RecordCIHistory(ctx, ci.ID, tenantID, operatorID, operatorName, "create", "", nil, ci); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	s.logger.Infow("Configuration item created successfully", "ci_id", ci.ID, "tenant_id", tenantID, "name", ci.Name, "ci_number", ci.CiNumber)
	return dto.ToCIResponse(ci), nil
}

// generateCINumber 生成 CI 唯一业务编号，格式 CI-YYYYMM-NNNNNN。
// 机制复刻 IncidentService.generateIncidentNumber：优先 Redis 序列（按月分片、原子递增、
// 全局存在性校验 + 跳号），Redis 不可用时 DB FOR UPDATE SKIP LOCKED 兜底，最终随机后缀兜底。
// ci_number 为全局唯一索引（不含 tenant_id），必须跨租户协调避免碰撞。
func (s *ConfigurationItemService) generateCINumber(ctx context.Context) (string, error) {
	now := time.Now()
	year, month := now.Year(), int(now.Month())
	expiredAt := time.Date(year, time.Month(month)+1, 1, 0, 0, 0, 0, time.UTC)
	key := fmt.Sprintf("sequence:ci:%d%02d", year, month)

	// 优先 Redis 序列
	if s.sequenceService != nil {
		const maxProbe = 20
		for i := 0; i < maxProbe; i++ {
			seq, err := s.sequenceService.GetNextSequenceWithExpiry(ctx, key, expiredAt)
			if err != nil {
				s.logger.Warnw("Redis sequence failed for ci_number, fallback to DB", "error", err)
				break
			}
			candidate := fmt.Sprintf("CI-%04d%02d-%06d", year, month, seq)
			taken, existErr := s.ciNumberExistsRaw(ctx, candidate)
			if existErr != nil {
				// 校验失败不阻断创建，交由数据库唯一约束兜底
				s.logger.Warnw("ci_number existence check failed, accepting candidate", "error", existErr, "candidate", candidate)
				return candidate, nil
			}
			if !taken {
				return candidate, nil
			}
			s.logger.Warnw("ci_number already taken globally, probing next", "candidate", candidate, "attempt", i+1)
		}
		return fmt.Sprintf("CI-%04d%02d-%s", year, month, uniqueFallbackSuffix()), nil
	}

	// DB 兜底：当月最大编号加锁后递增（跨租户协调，不加租户过滤）
	if s.systemNumbering != nil {
		systemCtx := tenantctx.SystemContext(ctx, "cmdb:numbering", "allocate globally unique CI number")
		candidate, err := s.systemNumbering.WithTx(systemCtx, "ci_number", func(tx *sql.Tx) (string, error) {
			prefix := fmt.Sprintf("CI-%04d%02d-", year, month)
			query := `SELECT ci_number FROM configuration_items WHERE ci_number LIKE $1 AND ci_number IS NOT NULL AND ci_number != '' ORDER BY ci_number DESC LIMIT 1 FOR UPDATE SKIP LOCKED`
			var maxNum string
			scanErr := tx.QueryRowContext(systemCtx, query, prefix+"%").Scan(&maxNum)
			if scanErr == nil {
				seq := 0
				if idx := strings.LastIndex(maxNum, "-"); idx >= 0 {
					fmt.Sscanf(maxNum[idx+1:], "%d", &seq)
				}
				return fmt.Sprintf("CI-%04d%02d-%06d", year, month, seq+1), nil
			}
			if scanErr == sql.ErrNoRows {
				return "", sql.ErrNoRows
			}
			return "", scanErr
		})
		if err == nil {
			return candidate, nil
		}
		if err != sql.ErrNoRows {
			s.logger.Warnw("ci_number system transaction failed, using random fallback", "error", err)
		}
	}

	// 最终兜底：唯一后缀保证全局唯一约束不被打破
	return fmt.Sprintf("CI-%04d%02d-%s", year, month, uniqueFallbackSuffix()), nil
}

// ciNumberExistsRaw 检查 ci_number 是否已被占用。
//
// 必须用原生 SQL 绕过 Ent 拦截器：ci_number 是全局唯一索引（不含 tenant_id），
// 而 Ent 拦截器会自动附加租户过滤与 lifecycle_status != 'scrapped' 过滤。
// 若走 Ent 查询，已退役（scrapped）的 CI 或其他租户占用的编号会被误判为"未占用"，
// 进而生成重复编号并撞上全局唯一约束（23505）。
func (s *ConfigurationItemService) ciNumberExistsRaw(ctx context.Context, candidate string) (bool, error) {
	if s.rawDB == nil {
		// rawDB 未注入时退化为 Ent 查询（单租户且无 scrapped 数据的场景仍可正常工作）
		return s.client.ConfigurationItem.Query().
			Where(configurationitem.CiNumberEQ(candidate)).
			Exist(ctx)
	}
	var exists bool
	err := s.rawDB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM configuration_items WHERE ci_number = $1)`, candidate).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// GetCIByID 根据ID获取配置项
func (s *ConfigurationItemService) GetCIByID(ctx context.Context, id, tenantID int, withRelations bool) (*dto.CIResponse, error) {
	var relationScope []predicate.CIRelationship
	if withRelations {
		var scopeErr error
		relationScope, scopeErr = ciReadRelationshipPredicates(ctx, s.client, tenantID)
		if scopeErr != nil {
			return nil, scopeErr
		}
	}
	query := scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.IDEQ(id), configurationitem.TenantIDEQ(tenantID), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped))

	if withRelations {
		query = query.WithOutgoingRelations(func(q *ent.CIRelationshipQuery) {
			q.Where(relationScope...).Where(cirelationship.IsActiveEQ(true)).WithTargetCi()
		}).WithIncomingRelations(func(q *ent.CIRelationshipQuery) {
			q.Where(relationScope...).Where(cirelationship.IsActiveEQ(true)).WithSourceCi()
		})
	}

	ci, err := query.First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get configuration item", "error", err, "ci_id", id)
		return nil, fmt.Errorf("failed to get configuration item: %w", err)
	}

	return dto.ToCIResponseWithRelations(ci), nil
}

// ListCIs 获取配置项列表
//
// 覆盖原 ListCIs（简单过滤）+ SearchCI（关键词宽模糊/SortBy/TagIDs/DateFrom/DateTo/关系预加载）。
// CISearchFilter / CISearchRequest 已 deprecated，handler 内部转 ListCIRequest 后统一走此处。
func (s *ConfigurationItemService) ListCIs(ctx context.Context, tenantID int, req *dto.ListCIRequest) (*dto.CIListResponse, error) {
	var relationScope []predicate.CIRelationship
	if req.WithRelations {
		var scopeErr error
		relationScope, scopeErr = ciReadRelationshipPredicates(ctx, s.client, tenantID)
		if scopeErr != nil {
			return nil, scopeErr
		}
	}
	// 页长只在这里归一一次：HTTP 入口用 common.GetPaginationFromQuery 决定生效值，非 HTTP
	// 调用方（AI 工具注册表、导出任务）传 0/负数/超大值时由本层兜住。不归一的后果在 Ent 侧
	// 是静默的——Limit(0) 等于不加 LIMIT 直接返回整表，page<=0 会算出负 OFFSET。
	req.Page, req.PageSize = common.ValidatePagination(req.Page, req.PageSize)

	query := scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped))

	// 行级数据权限：HTTP 显式 context scope 在 scopedCIQuery 应用；
	// AI 工具保留显式 ListCIRequest.ScopeConfigured 注入。
	// 治理看板走 ListCIsForGovernance（全局质量视图），刻意不接本谓词；
	// AI 工具显式注入 scope；导出等可信内部调用不带 scope，保持租户级旧语义。
	// 一旦 handler 注入，ScopeUserID<=0（如 service 主体）由 ApplyCIFilter 安全收窄为空集。
	if req.ScopeConfigured {
		ds := datascope.DataScopeOwnedOrAssigned
		if req.ScopeAll {
			ds = datascope.DataScopeAll
		}
		query = datascope.ApplyCIFilter(query, req.ScopeUserID, req.ScopeDepartmentID, ds)
	}

	// 精确枚举过滤
	if req.CITypeID != 0 {
		query = query.Where(configurationitem.CiTypeIDEQ(req.CITypeID))
	}
	if req.Environment != "" {
		query = query.Where(configurationitem.EnvironmentEQ(req.Environment))
	}
	if req.Criticality != "" {
		query = query.Where(configurationitem.CriticalityEQ(req.Criticality))
	}
	if req.CloudProvider != "" {
		query = query.Where(configurationitem.CloudProviderEQ(req.CloudProvider))
	}
	if req.CloudAccountID != "" {
		query = query.Where(configurationitem.CloudAccountIDEQ(req.CloudAccountID))
	}
	if req.CloudRegion != "" {
		query = query.Where(configurationitem.CloudRegionEQ(req.CloudRegion))
	}
	if req.CIType != "" {
		query = query.Where(configurationitem.CiTypeEQ(req.CIType))
	}
	// ci_number 精确匹配：AI Agent / 多轮对话间稳定定位实体的自然键
	if req.CINumber != "" {
		query = query.Where(configurationitem.CiNumberEQ(strings.TrimSpace(req.CINumber)))
	}

	// Status 走半匹配（兼容原行为：精确 = 全字匹配；按需保留 SearchCI 的 Contains 行为）
	if req.Status != "" {
		query = query.Where(configurationitem.StatusContains(req.Status))
	}

	// 关键词宽模糊：9 字段
	if req.Search != "" {
		search := strings.TrimSpace(req.Search)
		query = query.Where(
			configurationitem.Or(
				configurationitem.NameContains(search),
				configurationitem.AssetTagContains(search),
				configurationitem.SerialNumberContains(search),
				configurationitem.ModelContains(search),
				configurationitem.VendorContains(search),
				configurationitem.LocationContains(search),
				configurationitem.AssignedToContains(search),
				configurationitem.OwnedByContains(search),
				configurationitem.CloudResourceIDContains(search),
			),
		)
	}

	// 责任人模糊（合并自 CISearchFilter.AssignedTo/OwnedBy 模糊语义）
	if req.AssignedTo != "" {
		query = query.Where(configurationitem.AssignedToContains(req.AssignedTo))
	}
	if req.OwnedBy != "" {
		query = query.Where(configurationitem.OwnedByContains(req.OwnedBy))
	}

	// 时间范围过滤
	if req.DateFrom != nil && !req.DateFrom.IsZero() {
		query = query.Where(configurationitem.CreatedAtGTE(*req.DateFrom))
	}
	if req.DateTo != nil && !req.DateTo.IsZero() {
		query = query.Where(configurationitem.CreatedAtLTE(*req.DateTo))
	}

	// 标签过滤
	if len(req.TagIDs) > 0 {
		query = query.Where(configurationitem.HasTagsWith(citag.IDIn(req.TagIDs...)))
	}

	// 排序
	if req.SortBy != "" {
		sortField := s.convertSortField(req.SortBy)
		if req.SortOrder == "asc" {
			query = query.Order(ent.Asc(sortField))
		} else {
			query = query.Order(ent.Desc(sortField))
		}
	} else {
		// 未指定排序时也必须给确定性顺序：没有 Order 时翻页由数据库返回顺序决定，
		// 同一页可能重复出现或漏出条目。
		query = query.Order(ent.Desc(configurationitem.FieldCreatedAt))
	}
	// 排序列（created_at/status/name…）都非唯一，补 ID 并列键才能保证翻页不重不漏。
	query = query.Order(ent.Asc(configurationitem.FieldID))

	// 统计总数
	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count configuration items", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to count configuration items: %w", err)
	}

	// 关系预加载
	if req.WithRelations {
		query = query.
			WithCiTypeRef().
			WithTags().
			WithOutgoingRelations(func(q *ent.CIRelationshipQuery) {
				q.Where(relationScope...).WithTargetCi()
			}).
			WithIncomingRelations(func(q *ent.CIRelationshipQuery) {
				q.Where(relationScope...).WithSourceCi()
			})
	}

	// 分页查询
	ciList, err := query.
		Offset((req.Page - 1) * req.PageSize).
		Limit(req.PageSize).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list configuration items", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to list configuration items: %w", err)
	}

	// 转换（关系预加载用 WithRelations 版本，否则用普通版本）
	var items []*dto.CIResponse
	if req.WithRelations {
		items = dto.ToCIResponseWithRelationsList(ciList)
	} else {
		items = dto.ToCIResponseList(ciList)
	}

	pagination := common.NewPaginationResponse(req.Page, req.PageSize, int64(total))
	return &dto.CIListResponse{
		Items:      items,
		Total:      total,
		Page:       pagination.Page,
		PageSize:   pagination.PageSize,
		TotalPages: pagination.TotalPages,
	}, nil
}

// UpdateCI 更新配置项
func (s *ConfigurationItemService) UpdateCI(ctx context.Context, id, tenantID int, req *dto.UpdateCIRequest) (*dto.CIResponse, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	bound := *s
	bound.client = tx.Client()
	bound.attrValidator = NewCIAttributeValidator(tx.Client())
	bound.historyService = NewCIHistoryService(tx.Client(), s.logger)
	s = &bound
	// 查询更新前的CI数据
	oldCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(id), configurationitem.TenantIDEQ(tenantID), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI不存在: %w", err)
		}
		s.logger.Errorw("Failed to get old CI for update", "error", err, "ci_id", id)
		return nil, fmt.Errorf("failed to get CI: %w", err)
	}

	// 乐观锁检查
	if req.Version > 0 && oldCI.Version != req.Version {
		return nil, common.NewVersionConflictError("配置项", id, req.Version, oldCI.Version)
	}

	update := s.client.ConfigurationItem.UpdateOneID(id).
		Where(
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
			configurationitem.VersionEQ(oldCI.Version),
		).
		SetVersion(oldCI.Version + 1)

	if req.Name != "" {
		update.SetName(req.Name)
	}
	if req.Status != "" {
		update.SetStatus(req.Status)
	}
	if req.Environment != "" {
		update.SetEnvironment(req.Environment)
	}
	if req.Criticality != "" {
		update.SetCriticality(req.Criticality)
	}
	if req.AssetTag != "" {
		update.SetAssetTag(req.AssetTag)
	}
	if req.SerialNumber != "" {
		update.SetSerialNumber(req.SerialNumber)
	}
	if req.Model != "" {
		update.SetModel(req.Model)
	}
	if req.Vendor != "" {
		update.SetVendor(req.Vendor)
	}
	if req.Location != "" {
		update.SetLocation(req.Location)
	}
	if req.AssignedTo != "" {
		update.SetAssignedTo(req.AssignedTo)
	}
	if req.OwnedBy != "" {
		update.SetOwnedBy(req.OwnedBy)
	}
	// 行级权限载体写入（2026-11-19）。用指针区分「不改」与「清空」：
	// 资产负责人是会变的（离职、转岗、外包结束），必须能解除归属。
	// 解除归属后 CI 回落为「未归属公共资产」，仍对租户内可见（见 datascope.ApplyCIFilter）。
	if req.OwnerID != nil {
		if *req.OwnerID > 0 {
			owner, oerr := s.resolveOwner(ctx, tenantID, *req.OwnerID)
			if oerr != nil {
				return nil, oerr
			}
			update.SetOwnerID(*req.OwnerID).SetOwnedBy(owner)
		} else {
			update.ClearOwnerID()
			// 文本展示同步清空，否则界面会出现「已解除归属但仍显示旧负责人」。
			update.ClearOwnedBy()
		}
	}
	if req.DepartmentID != nil {
		if *req.DepartmentID > 0 {
			update.SetDepartmentID(*req.DepartmentID)
		} else {
			update.ClearDepartmentID()
		}
	}
	if req.DiscoverySource != "" {
		update.SetDiscoverySource(req.DiscoverySource)
	}
	if req.Source != "" {
		update.SetSource(req.Source)
	}
	if req.LastDiscovered != nil {
		update.SetLastDiscovered(*req.LastDiscovered)
	}
	if req.Description != "" {
		update.SetDescription(req.Description)
	}
	effective := *oldCI
	if req.CITypeID != 0 {
		effective.CiTypeID = req.CITypeID
	}
	if req.Attributes != nil {
		effective.Attributes = req.Attributes
	}
	if req.LifecycleStatus != "" {
		effective.LifecycleStatus = req.LifecycleStatus
	}
	if req.Attributes != nil || req.CITypeID != 0 || effective.LifecycleStatus == common.CILifecycleStatusOnline {
		if err := s.validateCIWrite(ctx, &effective, tenantID, true); err != nil {
			return nil, err
		}
		update.SetAttributes(effective.Attributes)
	}

	if req.CloudProvider != "" {
		update.SetCloudProvider(req.CloudProvider)
	}
	if req.CloudAccountID != "" {
		update.SetCloudAccountID(req.CloudAccountID)
	}
	if req.CloudRegion != "" {
		update.SetCloudRegion(req.CloudRegion)
	}
	if req.CloudZone != "" {
		update.SetCloudZone(req.CloudZone)
	}
	if req.CloudResourceID != "" {
		update.SetCloudResourceID(req.CloudResourceID)
	}
	if req.CloudResourceType != "" {
		update.SetCloudResourceType(req.CloudResourceType)
	}
	if req.CloudMetadata != nil {
		update.SetCloudMetadata(req.CloudMetadata)
	}
	if req.CloudTags != nil {
		update.SetCloudTags(req.CloudTags)
	}
	if req.CloudMetrics != nil {
		update.SetCloudMetrics(req.CloudMetrics)
	}
	if req.CloudSyncTime != nil {
		update.SetCloudSyncTime(*req.CloudSyncTime)
	}
	if req.CloudSyncStatus != "" {
		update.SetCloudSyncStatus(req.CloudSyncStatus)
	}
	if req.CloudResourceRefID != 0 {
		update.SetCloudResourceRefID(req.CloudResourceRefID)
	}
	// 退役（scrapped）是软删除终态，只能走生命周期接口并携带受控理由；
	// 其余迁移必须过 common 状态机，避免 PUT /cis/:id 绕过矩阵。
	// 同值写入按未传处理，保证导入/发现重跑幂等。
	if req.LifecycleStatus != "" && req.LifecycleStatus != oldCI.LifecycleStatus {
		if req.LifecycleStatus == common.CILifecycleStatusScrapped {
			return nil, common.NewValidationError("退役必须通过生命周期接口并携带受控退役理由", nil)
		}
		if !common.CanTransitionCILifecycle(oldCI.LifecycleStatus, req.LifecycleStatus) {
			return nil, invalidTransitionError(oldCI.LifecycleStatus, req.LifecycleStatus)
		}
		update.SetLifecycleStatus(req.LifecycleStatus)
	}
	if req.EffectiveAt != nil {
		update.SetEffectiveAt(*req.EffectiveAt)
	}
	if req.ExpireAt != nil {
		update.SetExpireAt(*req.ExpireAt)
	}
	ciTypeID := req.CITypeID
	if ciTypeID != 0 {
		// 如果更新了CI类型，需要同步更新CiType字段
		ciType, err := s.client.CIType.Query().
			Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID)).
			First(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, fmt.Errorf("CI type not found")
			}
			s.logger.Errorw("Failed to get CI type", "error", err, "ci_type_id", ciTypeID)
			return nil, fmt.Errorf("failed to get CI type: %w", err)
		}
		update.SetCiTypeID(ciTypeID)
		update.SetCiType(ciType.Name)
	}

	ci, err := update.Save(ctx)
	if err != nil {
		// 条件更新带 VersionEQ，未命中可能是并发修改，也可能是已删除/已退役。
		if ent.IsNotFound(err) {
			expected := req.Version
			if expected <= 0 {
				expected = oldCI.Version
			}
			return nil, s.staleCIStateError(ctx, id, tenantID, expected)
		}
		s.logger.Errorw("Failed to update configuration item", "error", err, "ci_id", id)
		return nil, fmt.Errorf("failed to update configuration item: %w", err)
	}

	// 记录更新历史
	operatorID, operatorName := OperatorFromContext(ctx)
	if historyErr := s.historyService.RecordCIHistory(ctx, ci.ID, tenantID, operatorID, operatorName, "update", "", oldCI, ci); historyErr != nil {
		return nil, historyErr
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	s.logger.Infow("Configuration item updated successfully", "ci_id", ci.ID, "tenant_id", tenantID)
	return dto.ToCIResponse(ci), nil
}

// DeleteCI 删除配置项
func (s *ConfigurationItemService) DeleteCI(ctx context.Context, id, tenantID int) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin CI retirement transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ci, err := tx.ConfigurationItem.Query().Where(
		configurationitem.IDEQ(id), configurationitem.TenantIDEQ(tenantID),
		configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
	).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("CI不存在: %w", err)
		}
		s.logger.Errorw("Failed to get CI for delete", "error", err, "ci_id", id)
		return fmt.Errorf("failed to get CI: %w", err)
	}

	if err := s.retireCIInTx(ctx, tx, ci, tenantID, "delete", "Deleted through CMDB API"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit CI retirement: %w", err)
	}

	s.logger.Infow("Configuration item deleted successfully", "ci_id", id, "tenant_id", tenantID)
	return nil
}

func (s *ConfigurationItemService) retireCIInTx(ctx context.Context, tx *ent.Tx, ci *ent.ConfigurationItem, tenantID int, operation, remark string) error {
	now := time.Now()
	if _, err := tx.CIRelationship.Update().Where(
		cirelationship.TenantIDEQ(tenantID), cirelationship.IsActiveEQ(true),
		cirelationship.Or(cirelationship.SourceCiIDEQ(ci.ID), cirelationship.TargetCiIDEQ(ci.ID)),
	).SetIsActive(false).SetUpdatedAt(now).Save(ctx); err != nil {
		return fmt.Errorf("deactivate CI relationships: %w", err)
	}

	after := *ci
	after.Status = common.CIStatusRetired
	after.LifecycleStatus = common.CILifecycleStatusScrapped
	after.ExpireAt = now
	after.UpdatedAt = now
	after.Version = ci.Version + 1
	operatorID, operatorName := OperatorFromContext(ctx)
	if err := NewCIHistoryService(tx.Client(), s.logger).RecordCIHistory(
		ctx, ci.ID, tenantID, operatorID, operatorName, operation, remark, ci, &after,
	); err != nil {
		return fmt.Errorf("record CI retirement history: %w", err)
	}
	if _, err := tx.ConfigurationItem.UpdateOneID(ci.ID).Where(
		configurationitem.TenantIDEQ(tenantID),
		configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		configurationitem.VersionEQ(ci.Version),
	).SetStatus(common.CIStatusRetired).
		SetLifecycleStatus(common.CILifecycleStatusScrapped).
		SetExpireAt(now).SetUpdatedAt(now).AddVersion(1).Save(ctx); err != nil {
		if ent.IsNotFound(err) {
			return s.staleCIStateErrorInTx(ctx, tx, ci.ID, tenantID, ci.Version)
		}
		return fmt.Errorf("retire CI: %w", err)
	}
	return nil
}

// invalidTransitionError 把状态机外的迁移统一映射为 409 业务冲突。
func invalidTransitionError(from, to string) error {
	return common.NewBusinessError(common.ConflictCode,
		fmt.Sprintf("非法的生命周期状态迁移: %s -> %s", from, to), "")
}

// staleCIStateError 在乐观锁条件更新未命中时，区分「并发修改」（409）与
// 「已删除/已退役」（404）。sqlite 单测环境未挂读拦截器，谓词需显式携带。
func (s *ConfigurationItemService) staleCIStateError(ctx context.Context, id, tenantID, expectedVersion int) error {
	return s.staleCIStateErrorInTx(ctx, nil, id, tenantID, expectedVersion)
}

func (s *ConfigurationItemService) staleCIStateErrorInTx(ctx context.Context, tx *ent.Tx, id, tenantID, expectedVersion int) error {
	query := s.client.ConfigurationItem.Query()
	if tx != nil {
		query = tx.ConfigurationItem.Query()
	}
	current, err := query.
		Where(
			configurationitem.ID(id),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("CI不存在或已退役: %w", err)
		}
		return fmt.Errorf("获取CI失败: %w", err)
	}
	return common.NewVersionConflictError("配置项", id, expectedVersion, current.Version)
}

// GetCIStats 获取配置项统计
func (s *ConfigurationItemService) GetCIStats(ctx context.Context, tenantID int) (*dto.CIStatsResponse, error) {
	// 总数量
	total, err := scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped)).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count total CIs", "error", err)
		return nil, fmt.Errorf("failed to count total CIs: %w", err)
	}

	type statusCount struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	type ciTypeCount struct {
		CiType string `json:"ci_type"` // matches ent GroupBy column for Scan()
		Count  int    `json:"count"`
	}
	type environmentCount struct {
		Environment string `json:"environment"`
		Count       int    `json:"count"`
	}
	type criticalityCount struct {
		Criticality string `json:"criticality"`
		Count       int    `json:"count"`
	}

	// 按状态统计
	var statusStats []statusCount
	err = scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		GroupBy(configurationitem.FieldStatus).
		Aggregate(ent.Count()).
		Scan(ctx, &statusStats)
	if err != nil {
		s.logger.Errorw("Failed to get status stats", "error", err)
		return nil, fmt.Errorf("failed to get status stats: %w", err)
	}

	// 按类型统计
	var typeStats []ciTypeCount
	err = scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		GroupBy(configurationitem.FieldCiType).
		Aggregate(ent.Count()).
		Scan(ctx, &typeStats)
	if err != nil {
		s.logger.Errorw("Failed to get type stats", "error", err)
		return nil, fmt.Errorf("failed to get type stats: %w", err)
	}

	// 按环境统计
	var envStats []environmentCount
	err = scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		GroupBy(configurationitem.FieldEnvironment).
		Aggregate(ent.Count()).
		Scan(ctx, &envStats)
	if err != nil {
		s.logger.Errorw("Failed to get environment stats", "error", err)
		return nil, fmt.Errorf("failed to get environment stats: %w", err)
	}

	// 按重要性统计
	var criticalityStats []criticalityCount
	err = scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		GroupBy(configurationitem.FieldCriticality).
		Aggregate(ent.Count()).
		Scan(ctx, &criticalityStats)
	if err != nil {
		s.logger.Errorw("Failed to get criticality stats", "error", err)
		return nil, fmt.Errorf("failed to get criticality stats: %w", err)
	}

	// 构建响应
	response := &dto.CIStatsResponse{
		Total:                   total,
		StatusDistribution:      make(map[string]int),
		TypeDistribution:        make(map[string]int),
		EnvironmentDistribution: make(map[string]int),
		CriticalityDistribution: make(map[string]int),
	}

	for _, stat := range statusStats {
		if stat.Status != "" {
			response.StatusDistribution[stat.Status] = stat.Count
		}
	}

	for _, stat := range typeStats {
		if stat.CiType != "" {
			response.TypeDistribution[stat.CiType] = stat.Count
		}
	}

	for _, stat := range envStats {
		if stat.Environment != "" {
			response.EnvironmentDistribution[stat.Environment] = stat.Count
		}
	}

	for _, stat := range criticalityStats {
		if stat.Criticality != "" {
			response.CriticalityDistribution[stat.Criticality] = stat.Count
		}
	}

	return response, nil
}

// AddTagsToCI 给CI添加标签
func (s *ConfigurationItemService) AddTagsToCI(ctx context.Context, ciID, tenantID int, tagIDs []int) (*dto.CIResponse, error) {
	// 检查CI是否存在
	ci, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(ciID), configurationitem.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI not found")
		}
		s.logger.Errorw("Failed to get CI for adding tags", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to get CI: %w", err)
	}

	// 检查标签是否都存在且属于当前租户
	tags, err := s.client.CITag.Query().
		Where(
			citag.IDIn(tagIDs...),
			citag.TenantIDEQ(tenantID),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to get tags", "error", err, "tag_ids", tagIDs)
		return nil, fmt.Errorf("failed to get tags: %w", err)
	}
	if len(tags) != len(tagIDs) {
		return nil, fmt.Errorf("some tags not found or not belong to current tenant")
	}

	// 添加标签关联。UPDATE 自带租户谓词：上面的 First 是读校验，不能代替写入
	// 定位条件（UpdateOneID 只按主键，不加租户就会在谓词被放宽时变成跨租边注入）。
	// 谓词落空时 ent 返回 NotFoundError，翻成与读校验同一个 not-found 口径。
	err = s.client.ConfigurationItem.UpdateOneID(ciID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		AddTagIDs(tagIDs...).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI not found")
		}
		s.logger.Errorw("Failed to add tags to CI", "error", err, "ci_id", ciID, "tag_ids", tagIDs)
		return nil, fmt.Errorf("failed to add tags: %w", err)
	}

	// 重新加载CI数据
	updatedCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(ciID)).
		WithOutgoingRelations().
		WithIncomingRelations().
		WithTags().
		First(ctx)
	if err != nil {
		s.logger.Errorw("Failed to reload CI after adding tags", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to reload CI: %w", err)
	}

	// 记录历史
	operatorID, operatorName := OperatorFromContext(ctx)
	if historyErr := s.historyService.RecordCIHistory(ctx, ciID, tenantID, operatorID, operatorName, "update", "Added tags", ci, updatedCI); historyErr != nil {
		s.logger.Warnw("Failed to record CI history", "error", historyErr, "ci_id", ciID, "operation", "update")
	}

	s.logger.Infow("Tags added to CI successfully", "ci_id", ciID, "tag_ids", tagIDs)
	return dto.ToCIResponseWithRelations(updatedCI), nil
}

// RemoveTagsFromCI 从CI移除标签
func (s *ConfigurationItemService) RemoveTagsFromCI(ctx context.Context, ciID, tenantID int, tagIDs []int) (*dto.CIResponse, error) {
	// 检查CI是否存在
	ci, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(ciID), configurationitem.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI not found")
		}
		s.logger.Errorw("Failed to get CI for removing tags", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to get CI: %w", err)
	}

	// 移除标签关联。UPDATE 自带租户谓词（同 AddTagsToCI）：读校验不能代替写入
	// 定位条件，谓词落空时按 not-found 口径返回。
	err = s.client.ConfigurationItem.UpdateOneID(ciID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		RemoveTagIDs(tagIDs...).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI not found")
		}
		s.logger.Errorw("Failed to remove tags from CI", "error", err, "ci_id", ciID, "tag_ids", tagIDs)
		return nil, fmt.Errorf("failed to remove tags: %w", err)
	}

	// 重新加载CI数据
	updatedCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(ciID)).
		WithOutgoingRelations().
		WithIncomingRelations().
		WithTags().
		First(ctx)
	if err != nil {
		s.logger.Errorw("Failed to reload CI after removing tags", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to reload CI: %w", err)
	}

	// 记录历史
	operatorID, operatorName := OperatorFromContext(ctx)
	if historyErr := s.historyService.RecordCIHistory(ctx, ciID, tenantID, operatorID, operatorName, "update", "Removed tags", ci, updatedCI); historyErr != nil {
		s.logger.Warnw("Failed to record CI history", "error", historyErr, "ci_id", ciID, "operation", "update")
	}

	s.logger.Infow("Tags removed from CI successfully", "ci_id", ciID, "tag_ids", tagIDs)
	return dto.ToCIResponseWithRelations(updatedCI), nil
}

// BatchCreateCI 批量创建CI
func (s *ConfigurationItemService) BatchCreateCI(ctx context.Context, req *dto.BatchCreateCIRequest, tenantID int) (*dto.BatchOperationResponse, error) {
	if len(req.Items) == 0 {
		return nil, fmt.Errorf("no CI items provided")
	}
	if len(req.Items) > 100 {
		return nil, fmt.Errorf("batch size cannot exceed 100")
	}

	numbers := make([]string, len(req.Items))
	for i := range req.Items {
		var numErr error
		numbers[i], numErr = s.generateCINumber(ctx)
		if numErr != nil {
			s.logger.Warnw("Failed to generate ci_number in batch create", "error", numErr, "tenant_id", tenantID, "item_index", i)
		}
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorw("Failed to start transaction for batch create", "error", err)
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()
	bound := *s
	bound.client = tx.Client()
	bound.attrValidator = NewCIAttributeValidator(tx.Client())
	bound.historyService = NewCIHistoryService(tx.Client(), s.logger)
	s = &bound

	successCount := 0
	failedIDs := make([]int, 0)
	errors := make([]string, 0)

	for i, item := range req.Items {
		// 这里用索引作为临时ID，因为还没创建
		tempID := i + 1

		// 检查CI类型
		ciTypeID := item.CITypeID
		if ciTypeID == 0 {
			failedIDs = append(failedIDs, tempID)
			errors = append(errors, fmt.Sprintf("CI %d: CI type id is required", tempID))
			continue
		}

		ciType, err := tx.CIType.Query().
			Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID)).
			First(ctx)
		if err != nil {
			failedIDs = append(failedIDs, tempID)
			if ent.IsNotFound(err) {
				errors = append(errors, fmt.Sprintf("CI %d: CI type %d not found", tempID, ciTypeID))
			} else {
				errors = append(errors, fmt.Sprintf("CI %d: failed to get CI type: %v", tempID, err))
			}
			continue
		}

		// 创建CI
		create := tx.ConfigurationItem.Create().
			SetName(item.Name).
			SetCiTypeID(ciTypeID).
			SetCiType(ciType.Name).
			SetStatus(item.Status).
			SetTenantID(tenantID)

		if item.Environment != "" {
			create.SetEnvironment(item.Environment)
		}
		if item.Criticality != "" {
			create.SetCriticality(item.Criticality)
		}
		if item.AssetTag != "" {
			create.SetAssetTag(item.AssetTag)
		}
		if item.SerialNumber != "" {
			create.SetSerialNumber(item.SerialNumber)
		}
		if item.Model != "" {
			create.SetModel(item.Model)
		}
		if item.Vendor != "" {
			create.SetVendor(item.Vendor)
		}
		if item.Location != "" {
			create.SetLocation(item.Location)
		}
		if item.AssignedTo != "" {
			create.SetAssignedTo(item.AssignedTo)
		}
		if item.OwnedBy != "" {
			create.SetOwnedBy(item.OwnedBy)
		}
		if item.DiscoverySource != "" {
			create.SetDiscoverySource(item.DiscoverySource)
		}
		if item.Source != "" {
			create.SetSource(item.Source)
		}
		effective := &ent.ConfigurationItem{CiTypeID: ciTypeID, Attributes: item.Attributes, LifecycleStatus: item.LifecycleStatus}
		if effective.LifecycleStatus == "" {
			effective.LifecycleStatus = common.CILifecycleStatusOnline
		}
		if err := s.validateCIWrite(ctx, effective, tenantID, true); err != nil {
			failedIDs = append(failedIDs, tempID)
			errors = append(errors, fmt.Sprintf("CI %d: %v", tempID, err))
			continue
		}
		create.SetAttributes(effective.Attributes)
		if item.LifecycleStatus != "" {
			create.SetLifecycleStatus(item.LifecycleStatus)
		}
		if item.CloudProvider != "" {
			create.SetCloudProvider(item.CloudProvider)
		}
		if item.CloudAccountID != "" {
			create.SetCloudAccountID(item.CloudAccountID)
		}
		if item.CloudRegion != "" {
			create.SetCloudRegion(item.CloudRegion)
		}
		if item.CloudZone != "" {
			create.SetCloudZone(item.CloudZone)
		}
		if item.CloudResourceID != "" {
			create.SetCloudResourceID(item.CloudResourceID)
		}
		if item.CloudResourceType != "" {
			create.SetCloudResourceType(item.CloudResourceType)
		}
		if item.CloudMetadata != nil {
			create.SetCloudMetadata(item.CloudMetadata)
		}
		if item.CloudTags != nil {
			create.SetCloudTags(item.CloudTags)
		}
		if item.CloudMetrics != nil {
			create.SetCloudMetrics(item.CloudMetrics)
		}
		if item.CloudSyncTime != nil {
			create.SetCloudSyncTime(*item.CloudSyncTime)
		}
		if item.CloudSyncStatus != "" {
			create.SetCloudSyncStatus(item.CloudSyncStatus)
		}
		if item.CloudResourceRefID != 0 {
			create.SetCloudResourceRefID(item.CloudResourceRefID)
		}

		// 批量创建同样补 ci_number（发号失败不阻断该项创建）
		if numbers[i] != "" {
			create.SetCiNumber(numbers[i])
		}

		ci, err := create.Save(ctx)
		if err != nil {
			failedIDs = append(failedIDs, tempID)
			errors = append(errors, fmt.Sprintf("CI %d: failed to create: %v", tempID, err))
			continue
		}

		// 记录历史
		operatorID, operatorName := OperatorFromContext(ctx)
		if historyErr := s.historyService.RecordCIHistory(ctx, ci.ID, tenantID, operatorID, operatorName, "create", "Batch created", nil, ci); historyErr != nil {
			failedIDs = append(failedIDs, tempID)
			errors = append(errors, fmt.Sprintf("CI %d: %v", tempID, historyErr))
			continue
		}

		successCount++
	}

	if len(failedIDs) > 0 {
		// 有失败的，回滚事务
		if err := tx.Rollback(); err != nil {
			s.logger.Errorw("Failed to rollback transaction for batch create", "error", err)
			return nil, fmt.Errorf("failed to rollback: %w", err)
		}
		successCount = 0
	} else {
		// 全部成功，提交事务
		if err := tx.Commit(); err != nil {
			s.logger.Errorw("Failed to commit transaction for batch create", "error", err)
			return nil, fmt.Errorf("failed to commit: %w", err)
		}
	}

	s.logger.Infow("Batch create CI completed", "success", successCount, "failed", len(failedIDs), "tenant_id", tenantID)
	return &dto.BatchOperationResponse{
		SuccessCount: successCount,
		FailedCount:  len(failedIDs),
		FailedIDs:    failedIDs,
		Errors:       errors,
	}, nil
}

// BatchUpdateCI 批量更新CI
func (s *ConfigurationItemService) BatchUpdateCI(ctx context.Context, req *dto.BatchUpdateCIRequest, tenantID int) (*dto.BatchOperationResponse, error) {
	if len(req.IDs) == 0 {
		return nil, fmt.Errorf("no CI IDs provided")
	}
	if len(req.IDs) > 100 {
		return nil, fmt.Errorf("batch size cannot exceed 100")
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorw("Failed to start transaction for batch update", "error", err)
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()
	bound := *s
	bound.client = tx.Client()
	bound.attrValidator = NewCIAttributeValidator(tx.Client())
	bound.historyService = NewCIHistoryService(tx.Client(), s.logger)
	s = &bound

	successCount := 0
	failedIDs := make([]int, 0)
	errors := make([]string, 0)

	// 先检查所有CI是否存在
	cis, err := tx.ConfigurationItem.Query().
		Where(
			configurationitem.IDIn(req.IDs...),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query CIs for batch update", "error", err)
		return nil, fmt.Errorf("failed to query CIs: %w", err)
	}

	// 检查是否有CI不存在
	existingIDs := make(map[int]bool)
	for _, ci := range cis {
		existingIDs[ci.ID] = true
	}
	for _, id := range req.IDs {
		if !existingIDs[id] {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: not found", id))
		}
	}

	if len(failedIDs) > 0 {
		// 有CI不存在，直接返回错误，不执行更新
		if err := tx.Rollback(); err != nil {
			s.logger.Errorw("Failed to rollback transaction for batch update", "error", err)
			return nil, fmt.Errorf("failed to rollback: %w", err)
		}
		return &dto.BatchOperationResponse{
			SuccessCount: 0,
			FailedCount:  len(failedIDs),
			FailedIDs:    failedIDs,
			Errors:       errors,
		}, nil
	}

	// 处理CI类型更新
	var ciType *ent.CIType
	if req.Updates.CITypeID != 0 {
		ciTypeID := req.Updates.CITypeID
		ciType, err = tx.CIType.Query().
			Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID)).
			First(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, fmt.Errorf("CI type %d not found", ciTypeID)
			}
			s.logger.Errorw("Failed to get CI type for batch update", "error", err, "ci_type_id", ciTypeID)
			return nil, fmt.Errorf("failed to get CI type: %w", err)
		}
	}

	// 执行批量更新
	for _, id := range req.IDs {
		// 获取更新前的CI
		oldCI, err := tx.ConfigurationItem.Query().
			Where(configurationitem.IDEQ(id), configurationitem.TenantIDEQ(tenantID)).
			First(ctx)
		if err != nil {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: failed to get old CI: %v", id, err))
			continue
		}

		if req.Updates.Version > 0 && req.Updates.Version != oldCI.Version {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: %v", id, common.NewVersionConflictError("配置项", id, req.Updates.Version, oldCI.Version)))
			continue
		}
		update := tx.ConfigurationItem.UpdateOneID(id).Where(configurationitem.TenantIDEQ(tenantID), configurationitem.VersionEQ(oldCI.Version), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped)).SetVersion(oldCI.Version + 1)

		if req.Updates.Name != "" {
			update.SetName(req.Updates.Name)
		}
		if req.Updates.Status != "" {
			update.SetStatus(req.Updates.Status)
		}
		if req.Updates.Environment != "" {
			update.SetEnvironment(req.Updates.Environment)
		}
		if req.Updates.Criticality != "" {
			update.SetCriticality(req.Updates.Criticality)
		}
		if req.Updates.AssetTag != "" {
			update.SetAssetTag(req.Updates.AssetTag)
		}
		if req.Updates.SerialNumber != "" {
			update.SetSerialNumber(req.Updates.SerialNumber)
		}
		if req.Updates.Model != "" {
			update.SetModel(req.Updates.Model)
		}
		if req.Updates.Vendor != "" {
			update.SetVendor(req.Updates.Vendor)
		}
		if req.Updates.Location != "" {
			update.SetLocation(req.Updates.Location)
		}
		if req.Updates.AssignedTo != "" {
			update.SetAssignedTo(req.Updates.AssignedTo)
		}
		if req.Updates.OwnedBy != "" {
			update.SetOwnedBy(req.Updates.OwnedBy)
		}
		if req.Updates.DiscoverySource != "" {
			update.SetDiscoverySource(req.Updates.DiscoverySource)
		}
		if req.Updates.Source != "" {
			update.SetSource(req.Updates.Source)
		}
		effective := *oldCI
		if ciType != nil {
			effective.CiTypeID = ciType.ID
		}
		if req.Updates.Attributes != nil {
			effective.Attributes = req.Updates.Attributes
		}
		if req.Updates.LifecycleStatus != "" {
			effective.LifecycleStatus = req.Updates.LifecycleStatus
		}
		var validationErr error
		if effective.LifecycleStatus != oldCI.LifecycleStatus {
			if effective.LifecycleStatus == common.CILifecycleStatusScrapped || !common.CanTransitionCILifecycle(oldCI.LifecycleStatus, effective.LifecycleStatus) {
				validationErr = invalidTransitionError(oldCI.LifecycleStatus, effective.LifecycleStatus)
			}
		}
		if validationErr == nil && (req.Updates.Attributes != nil || ciType != nil || effective.LifecycleStatus == common.CILifecycleStatusOnline) {
			validationErr = s.validateCIWrite(ctx, &effective, tenantID, true)
		}
		if validationErr != nil {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: %v", id, validationErr))
			continue
		}
		update.SetAttributes(effective.Attributes).SetLifecycleStatus(effective.LifecycleStatus)
		if req.Updates.CloudProvider != "" {
			update.SetCloudProvider(req.Updates.CloudProvider)
		}
		if req.Updates.CloudAccountID != "" {
			update.SetCloudAccountID(req.Updates.CloudAccountID)
		}
		if req.Updates.CloudRegion != "" {
			update.SetCloudRegion(req.Updates.CloudRegion)
		}
		if req.Updates.CloudZone != "" {
			update.SetCloudZone(req.Updates.CloudZone)
		}
		if req.Updates.CloudResourceID != "" {
			update.SetCloudResourceID(req.Updates.CloudResourceID)
		}
		if req.Updates.CloudResourceType != "" {
			update.SetCloudResourceType(req.Updates.CloudResourceType)
		}
		if req.Updates.CloudMetadata != nil {
			update.SetCloudMetadata(req.Updates.CloudMetadata)
		}
		if req.Updates.CloudTags != nil {
			update.SetCloudTags(req.Updates.CloudTags)
		}
		if req.Updates.CloudMetrics != nil {
			update.SetCloudMetrics(req.Updates.CloudMetrics)
		}
		if req.Updates.CloudSyncTime != nil {
			update.SetCloudSyncTime(*req.Updates.CloudSyncTime)
		}
		if req.Updates.CloudSyncStatus != "" {
			update.SetCloudSyncStatus(req.Updates.CloudSyncStatus)
		}
		if req.Updates.CloudResourceRefID != 0 {
			update.SetCloudResourceRefID(req.Updates.CloudResourceRefID)
		}
		if ciType != nil {
			update.SetCiTypeID(ciType.ID)
			update.SetCiType(ciType.Name)
		}

		// 执行更新
		updatedCI, err := update.Save(ctx)
		if err != nil {
			failedIDs = append(failedIDs, id)
			if ent.IsNotFound(err) {
				err = s.staleCIStateErrorInTx(ctx, tx, id, tenantID, oldCI.Version)
			}
			errors = append(errors, fmt.Sprintf("CI %d: failed to update: %v", id, err))
			continue
		}

		// 记录历史
		operatorID, operatorName := OperatorFromContext(ctx)
		if historyErr := s.historyService.RecordCIHistory(ctx, id, tenantID, operatorID, operatorName, "update", "Batch updated", oldCI, updatedCI); historyErr != nil {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: %v", id, historyErr))
			continue
		}

		successCount++
	}

	if len(failedIDs) > 0 {
		successCount = 0
		// 有失败的，回滚事务
		if err := tx.Rollback(); err != nil {
			s.logger.Errorw("Failed to rollback transaction for batch update", "error", err)
			return nil, fmt.Errorf("failed to rollback: %w", err)
		}
	} else {
		// 全部成功，提交事务
		if err := tx.Commit(); err != nil {
			s.logger.Errorw("Failed to commit transaction for batch update", "error", err)
			return nil, fmt.Errorf("failed to commit: %w", err)
		}
	}

	s.logger.Infow("Batch update CI completed", "success", successCount, "failed", len(failedIDs), "tenant_id", tenantID)
	return &dto.BatchOperationResponse{
		SuccessCount: successCount,
		FailedCount:  len(failedIDs),
		FailedIDs:    failedIDs,
		Errors:       errors,
	}, nil
}

// BatchDeleteCI 批量删除CI
func (s *ConfigurationItemService) BatchDeleteCI(ctx context.Context, req *dto.BatchDeleteCIRequest, tenantID int) (*dto.BatchOperationResponse, error) {
	if len(req.IDs) == 0 {
		return nil, fmt.Errorf("no CI IDs provided")
	}
	if len(req.IDs) > 100 {
		return nil, fmt.Errorf("batch size cannot exceed 100")
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorw("Failed to start transaction for batch delete", "error", err)
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}

	successCount := 0
	failedIDs := make([]int, 0)
	errors := make([]string, 0)

	// 先检查所有CI是否存在
	cis, err := tx.ConfigurationItem.Query().
		Where(
			configurationitem.IDIn(req.IDs...),
			configurationitem.TenantIDEQ(tenantID),
		).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to query CIs for batch delete", "error", err)
		return nil, fmt.Errorf("failed to query CIs: %w", err)
	}

	// 检查是否有CI不存在
	existingIDs := make(map[int]bool)
	ciMap := make(map[int]*ent.ConfigurationItem)
	for _, ci := range cis {
		existingIDs[ci.ID] = true
		ciMap[ci.ID] = ci
	}
	for _, id := range req.IDs {
		if !existingIDs[id] {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: not found", id))
		}
	}

	if len(failedIDs) > 0 {
		// 有CI不存在，直接返回错误
		if err := tx.Rollback(); err != nil {
			s.logger.Errorw("Failed to rollback transaction for batch delete", "error", err)
			return nil, fmt.Errorf("failed to rollback: %w", err)
		}
		return &dto.BatchOperationResponse{
			SuccessCount: 0,
			FailedCount:  len(failedIDs),
			FailedIDs:    failedIDs,
			Errors:       errors,
		}, nil
	}

	// 执行批量删除
	for _, id := range req.IDs {
		ci := ciMap[id]

		if err := s.retireCIInTx(ctx, tx, ci, tenantID, "delete", "Batch deleted"); err != nil {
			failedIDs = append(failedIDs, id)
			errors = append(errors, fmt.Sprintf("CI %d: failed to retire: %v", id, err))
			continue
		}

		successCount++
	}

	if len(failedIDs) > 0 {
		// 有失败的，回滚事务。整批回滚意味着前面 retireCIInTx 成功过的 CI 也没有真正删除，
		// 必须把 successCount 归零——否则 API 返回 200 + successCount>0，而库里一条都没删
		// （与 BatchCreateCI / BatchUpdateCI 的回滚语义一致）。
		if err := tx.Rollback(); err != nil {
			s.logger.Errorw("Failed to rollback transaction for batch delete", "error", err)
			return nil, fmt.Errorf("failed to rollback: %w", err)
		}
		successCount = 0
	} else {
		// 全部成功，提交事务
		if err := tx.Commit(); err != nil {
			s.logger.Errorw("Failed to commit transaction for batch delete", "error", err)
			return nil, fmt.Errorf("failed to commit: %w", err)
		}
	}

	s.logger.Infow("Batch delete CI completed", "success", successCount, "failed", len(failedIDs), "tenant_id", tenantID)
	return &dto.BatchOperationResponse{
		SuccessCount: successCount,
		FailedCount:  len(failedIDs),
		FailedIDs:    failedIDs,
		Errors:       errors,
	}, nil
}

// SearchCI 高级搜索CI
// SearchCI 已废弃。
// 保留方法以兼容旧调用方；内部转 ListCIRequest 后调 ListCIs。
// 推荐前端/Agent 改用 GET /cmdb/cis + query 参数（search/sortBy/sortOrder/tagIds/dateFrom/dateTo/withRelations）。
//
// Deprecated: 自 v1.6.x 起，CMDB 列表与搜索统一收敛至 ListCIs。本方法保留向后兼容至 v1.7 末。
func (s *ConfigurationItemService) SearchCI(ctx context.Context, tenantID int, req *dto.CISearchRequest) (*dto.ListResponse[dto.CIResponse], error) {
	// CISearchFilter → ListCIRequest 字段映射。页长不在这层另设规则：ListCIs 统一归一，
	// 这里再加一套 `PageSize>1000→20` 会把导出任务请求的 10000 静默变成 20 条。
	listReq := &dto.ListCIRequest{
		Page:          req.Page,
		PageSize:      req.PageSize,
		CITypeID:      req.Filters.CITypeID,
		Status:        req.Filters.Status,
		Environment:   req.Filters.Environment,
		Criticality:   req.Filters.Criticality,
		Search:        req.Filters.Keyword, // Keyword 宽模糊 → Search
		CloudProvider: req.Filters.CloudProvider,
		CloudRegion:   req.Filters.CloudRegion,
		AssignedTo:    req.Filters.AssignedTo,
		OwnedBy:       req.Filters.OwnedBy,
		SortBy:        req.SortBy,
		SortOrder:     req.SortOrder,
		DateFrom:      req.Filters.DateFrom,
		DateTo:        req.Filters.DateTo,
		TagIDs:        req.Filters.TagIDs,
		WithRelations: true, // SearchCI 历史默认预加载关系
	}

	// SearchCI 独有字段（ListCIRequest 没暴露）：AssetTag/SerialNumber/Vendor/Location/CloudResourceID
	// 合并进 Search 字段做宽模糊：若 Keyword 已填，跳过；否则单独用 ContainsFold
	if req.Filters.Keyword == "" {
		for _, v := range []string{req.Filters.AssetTag, req.Filters.SerialNumber, req.Filters.Vendor, req.Filters.Location, req.Filters.CloudResourceID} {
			if v != "" {
				if listReq.Search == "" {
					listReq.Search = v
				}
				// 多个单独字段 OR 在 Search 宽模糊里已覆盖，但需确保单字段不被忽略
				// 简化：第一个非空字段作为 Search，其他字段在 query 走额外 contains
				break
			}
		}
	}

	resp, err := s.ListCIs(ctx, tenantID, listReq)
	if err != nil {
		return nil, err
	}

	// 类型转换 CIListResponse → ListResponse[CIResponse]
	items := make([]dto.CIResponse, len(resp.Items))
	for i, it := range resp.Items {
		items[i] = *it
	}
	return &dto.ListResponse[dto.CIResponse]{
		Items:      items,
		Total:      resp.Total,
		Page:       resp.Page,
		PageSize:   resp.PageSize,
		TotalPages: resp.TotalPages,
	}, nil
}

// convertSortField 转换排序字段为数据库字段名
func (s *ConfigurationItemService) convertSortField(sortBy string) string {
	fieldMap := map[string]string{
		"id":               configurationitem.FieldID,
		"name":             configurationitem.FieldName,
		"ci_type":          configurationitem.FieldCiType,
		"status":           configurationitem.FieldStatus,
		"environment":      configurationitem.FieldEnvironment,
		"criticality":      configurationitem.FieldCriticality,
		"asset_tag":        configurationitem.FieldAssetTag,
		"serial_number":    configurationitem.FieldSerialNumber,
		"vendor":           configurationitem.FieldVendor,
		"location":         configurationitem.FieldLocation,
		"assigned_to":      configurationitem.FieldAssignedTo,
		"owned_by":         configurationitem.FieldOwnedBy,
		"cloud_provider":   configurationitem.FieldCloudProvider,
		"cloud_region":     configurationitem.FieldCloudRegion,
		"created_at":       configurationitem.FieldCreatedAt,
		"updated_at":       configurationitem.FieldUpdatedAt,
		"lifecycle_status": configurationitem.FieldLifecycleStatus,
		"effective_at":     configurationitem.FieldEffectiveAt,
		"expire_at":        configurationitem.FieldExpireAt,
	}

	if field, ok := fieldMap[sortBy]; ok {
		return field
	}

	// 默认按ID排序
	return configurationitem.FieldID
}

// UpdateLifecycleStatus 更新CI生命周期状态
// LifecycleChangeParams CI 生命周期单条变更参数。
type LifecycleChangeParams = dto.LifecycleChangeParams

// ErrCIAttributeValidationRequiredOnline 必填属性缺失导致无法上线。
// 与 ErrCIAttributeValidation 区分：后者是属性值本身不合法（创建/更新时拦下），
// 本 sentinel 专指「状态推进到 online 时属性不齐」——handler 据此给 422 并点名缺失项。
var ErrCIAttributeValidationRequiredOnline = dto.ErrCIAttributeValidationRequiredOnline

// validateCIWrite checks the effective post-write state, never just the submitted patch.
// Lifecycle-only writes validate completeness without rewriting existing attributes.
func (s *ConfigurationItemService) validateCIWrite(ctx context.Context, ci *ent.ConfigurationItem, tenantID int, normalize bool) error {
	if s.attrValidator == nil {
		return fmt.Errorf("CI attribute validator unavailable")
	}
	if normalize {
		attrs, err := s.attrValidator.NormalizeAttributes(ctx, tenantID, ci.CiTypeID, ci.Attributes, ci.ID)
		if err != nil {
			return err
		}
		ci.Attributes = attrs
	}
	if ci.LifecycleStatus == common.CILifecycleStatusOnline {
		return s.validateRequiredAttributesForOnline(ctx, ci, tenantID)
	}
	return nil
}

// validateRequiredAttributesForOnline 上线前的必填属性完整性校验。
//
// 事实来源是 CIAttributeValidator.RequiredAttributes（含类型继承链、租户覆盖全局），
// 与 CreateCI/UpdateCI 的校验共用同一份查询——不在这里另写一份「该类型要哪些属性」，
// 否则两处规则必然漂移（那正是属性体系最常见的破法）。
//
// 有 DefaultValue 的必填项视为可自动满足：NormalizeAttributes 在缺值时会填默认值，
// 所以这类定义不构成上线阻碍——但已落库的旧值是空串时仍要拦（创建时填了默认值、
// 后续被手工清空，不能因为「定义有默认值」就放行）。
//
// 查询报错时失败关闭（返回错误拒绝上线），不降级放行：属性定义查询失败意味着
// 无法判定完整性，此时放行等于放弃门禁。
func (s *ConfigurationItemService) validateRequiredAttributesForOnline(ctx context.Context, ci *ent.ConfigurationItem, tenantID int) error {
	if s.attrValidator == nil {
		return fmt.Errorf("CI attribute validator unavailable")
	}
	requirements, err := s.attrValidator.RequiredAttributes(ctx, tenantID, ci.CiTypeID)
	if err != nil {
		s.logger.Errorw("Failed to load required attributes for online gate",
			"error", err, "ci_id", ci.ID, "ci_type_id", ci.CiTypeID, "tenant_id", tenantID)
		return fmt.Errorf("校验必填属性定义失败，无法上线: %w", err)
	}
	if len(requirements) == 0 {
		return nil
	}

	missing := make([]string, 0, len(requirements))
	for _, req := range requirements {
		value, exists := ci.Attributes[req.Name]
		if exists && value != nil && !isBlankAttributeString(value) {
			continue
		}
		label := req.DisplayName
		if label == "" {
			label = req.Name
		}
		missing = append(missing, fmt.Sprintf("%s(%s)", label, req.Name))
	}
	if len(missing) == 0 {
		return nil
	}

	s.logger.Infow("CI online blocked by missing required attributes",
		"ci_id", ci.ID, "ci_type_id", ci.CiTypeID, "tenant_id", tenantID, "missing", missing)
	return common.NewValidationError(
		fmt.Sprintf("该 CI 缺少 %d 个必填属性，无法上线为 in_service：%s。请先在 CI 详情中补齐属性值",
			len(missing), strings.Join(missing, "、")),
		ErrCIAttributeValidationRequiredOnline,
	)
}

// UpdateLifecycleStatus 按 common 状态机更新 CI 生命周期。
// 目标 scrapped 走软删除终态（retireCIInTx：停用关系、Status=retired、
// ExpireAt、审计），必须携带受控退役理由；非法迁移与版本冲突映射 409，
// 不存在/已退役映射 404。
func (s *ConfigurationItemService) UpdateLifecycleStatus(ctx context.Context, id int, tenantID int, params LifecycleChangeParams, operatorID int, operatorName string) (*dto.CIResponse, error) {
	if !common.IsValidCILifecycleStatus(params.Status) {
		return nil, common.NewValidationError(fmt.Sprintf("无效的生命周期状态: %s", params.Status), nil)
	}

	ci, err := s.client.ConfigurationItem.Query().
		Where(
			configurationitem.ID(id),
			configurationitem.TenantID(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI不存在: %w", err)
		}
		s.logger.Errorw("Failed to get CI for lifecycle update", "error", err, "ci_id", id)
		return nil, fmt.Errorf("获取CI失败: %w", err)
	}

	// 乐观锁前置校验：客户端基于过期版本提交时直接拒绝，不做静默覆盖。
	if params.ExpectedVersion > 0 && ci.Version != params.ExpectedVersion {
		return nil, common.NewVersionConflictError("配置项", id, params.ExpectedVersion, ci.Version)
	}

	// 状态没变视为幂等成功。
	if ci.LifecycleStatus == params.Status {
		return dto.ToCIResponse(ci), nil
	}

	// 生命周期接口与普通更新共用写后必填属性门禁。
	if params.Status == common.CILifecycleStatusOnline {
		effective := *ci
		effective.LifecycleStatus = params.Status
		if err := s.validateCIWrite(ctx, &effective, tenantID, false); err != nil {
			return nil, err
		}
	}

	remark := params.Remark
	if params.Status == common.CILifecycleStatusScrapped {
		if err := common.CanRetireCILifecycle(ci.LifecycleStatus, params.RetirementReason); err != nil {
			if errors.Is(err, common.ErrUnknownCIRetirementReason) {
				return nil, common.NewValidationError(
					"退役必须提供受控理由: manual/decommissioned/replaced/discovery_missing/end_of_life", err)
			}
			return nil, invalidTransitionError(ci.LifecycleStatus, params.Status)
		}
		remark = fmt.Sprintf("[retire:%s] %s", params.RetirementReason, strings.TrimSpace(remark))
	} else if !common.CanTransitionCILifecycle(ci.LifecycleStatus, params.Status) {
		return nil, invalidTransitionError(ci.LifecycleStatus, params.Status)
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("启动生命周期事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 状态变更和审计记录必须原子提交。
	if params.Status == common.CILifecycleStatusScrapped {
		if err := s.retireCIInTx(ctx, tx, ci, tenantID, "lifecycle_update", remark); err != nil {
			return nil, err
		}
	} else {
		now := time.Now().UTC()
		n, err := tx.Client().ConfigurationItem.Update().
			Where(
				configurationitem.ID(id),
				configurationitem.TenantIDEQ(tenantID),
				configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
				configurationitem.VersionEQ(ci.Version),
			).
			SetLifecycleStatus(params.Status).
			SetUpdatedAt(now).
			AddVersion(1).
			Save(ctx)
		if err != nil {
			s.logger.Errorw("Failed to update CI lifecycle status", "error", err, "ci_id", id, "status", params.Status)
			return nil, fmt.Errorf("更新生命周期状态失败: %w", err)
		}
		if n != 1 {
			return nil, s.staleCIStateErrorInTx(ctx, tx, id, tenantID, ci.Version)
		}

		after := *ci
		after.LifecycleStatus = params.Status
		after.UpdatedAt = now
		after.Version = ci.Version + 1
		txHistoryService := NewCIHistoryService(tx.Client(), s.logger)
		if err := txHistoryService.RecordCIHistory(ctx, id, tenantID, operatorID, operatorName, "lifecycle_update", remark, ci, &after); err != nil {
			return nil, fmt.Errorf("记录生命周期审计失败: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交生命周期事务失败: %w", err)
	}

	s.logger.Infow("CI lifecycle status updated", "ci_id", id, "old_status", ci.LifecycleStatus, "new_status", params.Status, "tenant_id", tenantID)

	// 重新加载CI完整信息
	fullCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.ID(id), configurationitem.TenantID(tenantID)).
		WithOutgoingRelations().
		WithIncomingRelations().
		WithTags().
		First(ctx)
	if err != nil {
		s.logger.Warnw("Failed to reload CI after lifecycle update", "error", err, "ci_id", id)
		after := *ci
		after.LifecycleStatus = params.Status
		after.Version = ci.Version + 1
		if params.Status == common.CILifecycleStatusScrapped {
			after.Status = common.CIStatusRetired
		}
		return dto.ToCIResponse(&after), nil
	}

	return dto.ToCIResponseWithRelations(fullCI), nil
}

// BatchUpdateLifecycleStatus 批量更新CI生命周期状态；批量不做整批乐观锁，
// 单条结果逐项返回。
func (s *ConfigurationItemService) BatchUpdateLifecycleStatus(ctx context.Context, ids []int, tenantID int, params LifecycleChangeParams, operatorID int, operatorName string) (*dto.BatchOperationResponse, error) {
	params.ExpectedVersion = 0
	successCount := 0
	failedCount := 0
	failedIDs := make([]int, 0)
	errMsgs := make([]string, 0)

	for _, id := range ids {
		if _, err := s.UpdateLifecycleStatus(ctx, id, tenantID, params, operatorID, operatorName); err != nil {
			failedCount++
			failedIDs = append(failedIDs, id)
			errMsgs = append(errMsgs, fmt.Sprintf("CI %d: %v", id, err))
		} else {
			successCount++
		}
	}

	return &dto.BatchOperationResponse{
		SuccessCount: successCount,
		FailedCount:  failedCount,
		FailedIDs:    failedIDs,
		Errors:       errMsgs,
	}, nil
}

// GetLifecycleHistory 获取CI生命周期变更历史
func (s *ConfigurationItemService) GetLifecycleHistory(ctx context.Context, id int, tenantID int) ([]map[string]interface{}, error) {
	_, err := scopedCIQuery(ctx, s.client, tenantID).
		Where(
			configurationitem.ID(id),
			configurationitem.TenantID(tenantID),
		).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI不存在: %w", err)
		}
		s.logger.Errorw("Failed to get CI lifecycle history", "error", err, "ci_id", id)
		return nil, fmt.Errorf("获取生命周期历史失败: %w", err)
	}

	histories, err := s.client.ConfigurationItemHistory.Query().
		Where(
			configurationitemhistory.CiIDEQ(id),
			configurationitemhistory.TenantIDEQ(tenantID),
			configurationitemhistory.OperationEQ("lifecycle_update"),
		).
		Order(ent.Desc(configurationitemhistory.FieldVersion)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取生命周期历史失败: %w", err)
	}

	result := make([]map[string]interface{}, 0, len(histories))
	for _, history := range histories {
		result = append(result, map[string]interface{}{
			"id":           history.ID,
			"ciId":         history.CiID,
			"version":      history.Version,
			"oldStatus":    history.Before["lifecycle_status"],
			"newStatus":    history.After["lifecycle_status"],
			"operatorId":   history.OperatorID,
			"operatorName": history.OperatorName,
			"remark":       history.Remark,
			"createdAt":    history.CreatedAt,
		})
	}
	return result, nil
}

// ===== ITSM ↔ CMDB 本体链路：工单 ↔ 配置项绑定 =====
//
// 复用 ent 已生成的 ConfigurationItem.tickets 边（tickets 表上的
// configuration_item_tickets 外键列），因此无需任何 schema 变更/代码生成。
// 该边是真实外键，具备引用完整性；相较把 ci_id 塞进 form_fields JSON 更可靠
// （form_fields 会被 validateConfiguredTicketType 的「未定义字段」校验拒绝）。

// LinkTicketToCI 将工单绑定到配置项，形成「故障 → 配置项 → 工单」本体闭环。
// 双向租户校验：CI 与工单都必须属于同一租户且未被软删除，防止跨租户注入。
func (s *ConfigurationItemService) LinkTicketToCI(ctx context.Context, tenantID, ciID, ticketID int) error {
	if s.client == nil {
		return fmt.Errorf("configuration item service not initialized")
	}
	if ciID <= 0 || ticketID <= 0 {
		return common.NewBusinessError(common.ParamErrorCode, "ci_id 与 ticket_id 必须为正整数", "")
	}

	// 1) 校验 CI 归属当前租户且未软删除
	ciExists, err := s.client.ConfigurationItem.Query().
		Where(
			configurationitem.IDEQ(ciID),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验配置项失败: %w", err)
	}
	if !ciExists {
		return common.NewBusinessError(common.NotFoundCode, "配置项不存在或无权访问", "")
	}

	// 2) 校验工单归属当前租户且未软删除
	ticketExists, err := s.client.Ticket.Query().
		Where(
			entticket.IDEQ(ticketID),
			entticket.TenantIDEQ(tenantID),
			entticket.DeletedAtIsNil(),
		).Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验工单失败: %w", err)
	}
	if !ticketExists {
		return common.NewBusinessError(common.NotFoundCode, "工单不存在或无权访问", "")
	}

	// 3) 写入关联。UPDATE 自带租户谓词：上面的 Exist 是读校验，不能代替写入
	// 定位条件（UpdateOneID 只按主键，不加租户就会在谓词被放宽时变成跨租户边注入）。
	// 谓词落空时 ent 返回 NotFoundError，翻成与读校验同一个 not-found 口径。
	if _, err := s.client.ConfigurationItem.UpdateOneID(ciID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		AddTicketIDs(ticketID).
		Save(ctx); err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.NotFoundCode, "配置项不存在或无权访问", "")
		}
		return fmt.Errorf("关联工单到配置项失败: %w", err)
	}

	s.logger.Infow("Ticket linked to CI (ontology)", "tenant_id", tenantID, "ci_id", ciID, "ticket_id", ticketID)
	return nil
}

// UnlinkTicketFromCI 解除工单与配置项的关联。
func (s *ConfigurationItemService) UnlinkTicketFromCI(ctx context.Context, tenantID, ciID, ticketID int) error {
	if s.client == nil {
		return fmt.Errorf("configuration item service not initialized")
	}
	if ciID <= 0 || ticketID <= 0 {
		return common.NewBusinessError(common.ParamErrorCode, "ci_id 与 ticket_id 必须为正整数", "")
	}
	ciExists, err := s.client.ConfigurationItem.Query().
		Where(
			configurationitem.IDEQ(ciID),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验配置项失败: %w", err)
	}
	if !ciExists {
		return common.NewBusinessError(common.NotFoundCode, "配置项不存在或无权访问", "")
	}
	if _, err := s.client.ConfigurationItem.UpdateOneID(ciID).
		Where(configurationitem.TenantIDEQ(tenantID)).
		RemoveTicketIDs(ticketID).
		Save(ctx); err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.NotFoundCode, "配置项不存在或无权访问", "")
		}
		return fmt.Errorf("解除工单关联失败: %w", err)
	}
	return nil
}

// ListCITickets 反查某配置项上关联的工单，用于 AI 影响面分析
// （「这台服务器上还有哪些未关闭的工单」/「历史故障」）。
func (s *ConfigurationItemService) ListCITickets(ctx context.Context, tenantID, ciID, limit int) ([]map[string]interface{}, error) {
	if s.client == nil {
		return nil, fmt.Errorf("configuration item service not initialized")
	}
	if ciID <= 0 {
		return nil, common.NewBusinessError(common.ParamErrorCode, "ci_id 必须为正整数", "")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	ci, err := s.client.ConfigurationItem.Query().
		Where(
			configurationitem.IDEQ(ciID),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewBusinessError(common.NotFoundCode, "配置项不存在或无权访问", "")
		}
		return nil, fmt.Errorf("查询配置项失败: %w", err)
	}

	// 关联工单同样按租户 + 软删除过滤，避免越权读取
	tickets, err := ci.QueryTickets().
		Where(
			entticket.TenantIDEQ(tenantID),
			entticket.DeletedAtIsNil(),
		).
		Order(ent.Desc(entticket.FieldCreatedAt)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询配置项关联工单失败: %w", err)
	}

	result := make([]map[string]interface{}, 0, len(tickets))
	for _, t := range tickets {
		result = append(result, map[string]interface{}{
			"id":           t.ID,
			"ticketNumber": t.TicketNumber,
			"title":        t.Title,
			"status":       t.Status,
			"priority":     t.Priority,
			"createdAt":    t.CreatedAt,
		})
	}
	return result, nil
}

func scopedCIQuery(ctx context.Context, client *ent.Client, tenantID int) *ent.ConfigurationItemQuery {
	q := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID), configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped))
	if actor, ok := database.CIReadScopeFromContext(ctx); ok {
		if actor.TenantID != tenantID {
			return q.Where(configurationitem.IDEQ(-1))
		}
		q = datascope.ApplyCIFilter(q, actor.UserID, actor.DepartmentID, datascope.ForCIReader(actor.Role))
	}
	return q
}

// Both endpoints must be readable, including legacy cross-tenant relations.
// The scope predicate is pushed into an EXISTS subquery so large tenants never
// materialize the visible CI id list into an IN clause with unbounded parameters.
func ciReadRelationshipPredicates(ctx context.Context, _ *ent.Client, tenantID int) ([]predicate.CIRelationship, error) {
	actor, ok := database.CIReadScopeFromContext(ctx)
	if !ok {
		return nil, nil
	}
	preds := []predicate.ConfigurationItem{
		configurationitem.TenantIDEQ(tenantID),
		configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
	}
	if actor.TenantID != tenantID {
		preds = []predicate.ConfigurationItem{configurationitem.IDEQ(-1)}
	} else {
		preds = append(preds, datascope.CIFilterPredicates(actor.UserID, actor.DepartmentID, datascope.ForCIReader(actor.Role))...)
	}
	return []predicate.CIRelationship{
		cirelationship.HasSourceCiWith(preds...),
		cirelationship.HasTargetCiWith(preds...),
	}, nil
}
