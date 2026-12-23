package service

import (
	"context"
	"fmt"
	"strings"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/department"
	"itsm-backend/ent/domainconfig"
	"itsm-backend/ent/team"

	"go.uber.org/zap"
)

// ErrConfigNotFound 表示全局 → 租户 → 部门 → 团队 各层级均未命中配置。
// 这是合法的空结果而非内部错误：调用方必须用 errors.Is 区分，并映射为
// data=null 的成功响应，不能返回 500/5001。
var ErrConfigNotFound = dto.ErrConfigNotFound

// ConfigInheritanceService provides hierarchical configuration with inheritance
type ConfigInheritanceService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewConfigInheritanceService creates a new ConfigInheritanceService
func NewConfigInheritanceService(client *ent.Client, logger *zap.SugaredLogger) *ConfigInheritanceService {
	return &ConfigInheritanceService{
		client: client,
		logger: logger,
	}
}

// ResolvedConfig represents a fully resolved configuration
type ResolvedConfig = dto.ResolvedConfig

// InheritanceLevel represents a level in the inheritance chain
type InheritanceLevel struct {
	TenantID     int
	DepartmentID int
	TeamID       int
	Source       string
}

// GetEffectiveConfig resolves configuration with inheritance chain
// Chain: Global -> Tenant -> Department(ancestors) -> Team
func (s *ConfigInheritanceService) GetEffectiveConfig(
	ctx context.Context,
	tenantID, departmentID, teamID int,
	configType, configKey string,
) (*ResolvedConfig, error) {
	s.logger.Infow(
		"Resolving effective config",
		"tenant_id", tenantID,
		"department_id", departmentID,
		"team_id", teamID,
		"config_type", configType,
		"config_key", configKey,
	)

	// Build inheritance chain
	chain, err := s.buildInheritanceChain(ctx, tenantID, departmentID, teamID)
	if err != nil {
		return nil, fmt.Errorf("failed to build inheritance chain: %w", err)
	}

	var baseConfig map[string]interface{}
	var fieldSources map[string]dto.ConfigFieldSource
	var resolvedMode string
	var resolvedSource string
	var resolvedVersion int

	// targetScope 是本次查询的目标作用域（链上最具体且合法的层级）：
	// 来自更上层作用域的字段标记 inherited=true，来自目标作用域自身为 false。
	targetScope := chain[len(chain)-1].Source
	walkedPath := make([]string, 0, len(chain))

	// Walk chain from global to specific
	for _, level := range chain {
		walkedPath = append(walkedPath, level.Source)
		config, err := s.client.DomainConfig.Query().
			Where(
				domainconfig.TenantIDEQ(level.TenantID),
				domainconfig.DepartmentIDEQ(level.DepartmentID),
				domainconfig.TeamIDEQ(level.TeamID),
				domainconfig.ConfigTypeEQ(configType),
				domainconfig.ConfigKeyEQ(configKey),
				domainconfig.IsActiveEQ(true),
			).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				continue // No config at this level, inherit from parent
			}
			return nil, fmt.Errorf("failed to query config: %w", err)
		}

		switch config.InheritMode {
		case dto.InheritModeOverride:
			// Complete replacement at this level, then allow more specific levels to override/extend it.
			s.logger.Infow(
				"Config override found",
				"source", level.Source,
				"key", configKey,
			)
			oldLeaves := flattenConfigLeaves(baseConfig)
			newValues := cloneConfig(config.ConfigValue)
			newLeaves := flattenConfigLeaves(newValues)
			nextSources := make(map[string]dto.ConfigFieldSource, len(newLeaves))
			for fieldPath, fieldValue := range newLeaves {
				// override 是整段替换：标量替换父级对象（或对象替换父级标量）
				// 同样构成覆盖，必须按前缀冲突判定，与 extend 分支保持一致。
				// 只做 leaf 路径精确键匹配会把这类形状变化误报为 overridden=false。
				hadParentValue := configFieldConflicts(oldLeaves, fieldPath)
				nextSources[fieldPath] = dto.ConfigFieldSource{
					Value:           fieldValue,
					SourceScope:     scopeKind(level.Source),
					SourceConfigID:  config.ID,
					SourceVersion:   config.Version,
					Inherited:       level.Source != targetScope,
					Overridden:      hadParentValue,
					InheritancePath: append([]string(nil), walkedPath...),
				}
			}
			baseConfig = newValues
			fieldSources = nextSources
			resolvedMode = "override"
			resolvedSource = level.Source
			resolvedVersion = config.Version

		case dto.InheritModeExtend:
			// Merge with parent
			if baseConfig == nil {
				baseConfig = make(map[string]interface{})
			}
			if fieldSources == nil {
				fieldSources = make(map[string]dto.ConfigFieldSource)
			}
			oldLeaves := flattenConfigLeaves(baseConfig)
			sourceLeaves := flattenConfigLeaves(config.ConfigValue)
			for fieldPath, fieldValue := range sourceLeaves {
				overridden := configFieldConflicts(oldLeaves, fieldPath)
				setNestedConfigValue(baseConfig, fieldPath, fieldValue)
				pruneConfigFieldSources(fieldSources, fieldPath)
				fieldSources[fieldPath] = dto.ConfigFieldSource{
					Value:           fieldValue,
					SourceScope:     scopeKind(level.Source),
					SourceConfigID:  config.ID,
					SourceVersion:   config.Version,
					Inherited:       level.Source != targetScope,
					Overridden:      overridden,
					InheritancePath: append([]string(nil), walkedPath...),
				}
			}
			resolvedMode = "extend"
			resolvedSource = level.Source
			resolvedVersion = config.Version

		case dto.InheritModeInherit:
			// Use parent value (do nothing at this level)
			continue
		default:
			// 历史脏数据或绕过写入口直接改库留下的非法值：不能当成 inherit
			// 悄悄跳过，必须可观测；但也不要让一次解析整体 500。
			s.logger.Warnw("Unknown inherit mode, level ignored",
				"mode", config.InheritMode,
				"config_type", configType,
				"config_key", configKey,
				"source", level.Source,
			)
			continue
		}
	}

	if baseConfig == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrConfigNotFound, configType, configKey)
	}

	return &ResolvedConfig{
		Key:          configKey,
		Value:        baseConfig,
		Source:       resolvedSource,
		InheritMode:  resolvedMode,
		Version:      resolvedVersion,
		FieldSources: fieldSources,
	}, nil
}

// scopeKind 从层级标签提取作用域类型（global / tenant / department / team）。
func scopeKind(source string) string {
	if idx := strings.IndexByte(source, ':'); idx >= 0 {
		return source[:idx]
	}
	return source
}

// flattenConfigLeaves 把嵌套配置对象展开为「点分字段路径 -> 叶子值」。
// 非空 map 递归展开；标量、数组与空 map 视为叶子。
func flattenConfigLeaves(values map[string]interface{}) map[string]interface{} {
	leaves := make(map[string]interface{})
	for key, value := range values {
		collectConfigLeaves(key, value, leaves)
	}
	return leaves
}

func collectConfigLeaves(prefix string, value interface{}, out map[string]interface{}) {
	if nested, ok := value.(map[string]interface{}); ok && len(nested) > 0 {
		for key, child := range nested {
			collectConfigLeaves(prefix+"."+key, child, out)
		}
		return
	}
	out[prefix] = value
}

// configFieldConflicts 报告字段路径是否替换了已有值（精确命中、替换父级对象，
// 或父级标量被本次对象覆盖）。
func configFieldConflicts(existing map[string]interface{}, fieldPath string) bool {
	if _, ok := existing[fieldPath]; ok {
		return true
	}
	for oldPath := range existing {
		if strings.HasPrefix(oldPath, fieldPath+".") || strings.HasPrefix(fieldPath, oldPath+".") {
			return true
		}
	}
	return false
}

// setNestedConfigValue 把点分字段路径写回嵌套 map，按需创建中间对象。
func setNestedConfigValue(target map[string]interface{}, fieldPath string, value interface{}) {
	parts := strings.Split(fieldPath, ".")
	current := target
	for i, part := range parts {
		if i == len(parts)-1 {
			current[part] = value
			return
		}
		next, ok := current[part].(map[string]interface{})
		if !ok {
			next = make(map[string]interface{})
			current[part] = next
		}
		current = next
	}
}

// pruneConfigFieldSources 移除被新字段值替换/遮蔽的旧来源条目。
func pruneConfigFieldSources(sources map[string]dto.ConfigFieldSource, fieldPath string) {
	for existing := range sources {
		if existing == fieldPath ||
			strings.HasPrefix(existing, fieldPath+".") ||
			strings.HasPrefix(fieldPath, existing+".") {
			delete(sources, existing)
		}
	}
}

// buildInheritanceChain builds the inheritance chain from global to specific.
// 只有「属于当前租户且未软删」的部门/团队才会进入继承链：跨租户、不存在或
// 已删除的组织 id 不得参与解析（历史脏配置因此不再生效，但不会被删除）。
func (s *ConfigInheritanceService) buildInheritanceChain(
	ctx context.Context,
	tenantID, departmentID, teamID int,
) ([]InheritanceLevel, error) {
	chain := []InheritanceLevel{
		{TenantID: 0, DepartmentID: 0, TeamID: 0, Source: "global"},        // Global defaults
		{TenantID: tenantID, DepartmentID: 0, TeamID: 0, Source: "tenant"}, // Tenant level
	}

	departmentInTenant := true
	if departmentID > 0 {
		// Get department ancestors (仅返回本租户内真实存在且未软删的部门)
		deptAncestors, err := s.getDepartmentAncestors(ctx, tenantID, departmentID)
		if err != nil {
			return nil, err
		}
		departmentInTenant = len(deptAncestors) > 0
		for _, deptID := range deptAncestors {
			chain = append(chain, InheritanceLevel{
				TenantID:     tenantID,
				DepartmentID: deptID,
				TeamID:       0,
				Source:       fmt.Sprintf("department:%d", deptID),
			})
		}
	}

	if teamID > 0 {
		if !departmentInTenant {
			// 指定的部门不在本租户（或不存在）：团队层级携带的部门作用域同样非法，
			// 不能借团队层级让悬空/跨租部门参与继承。
			s.logger.Warnw("Team level skipped: department is not in tenant",
				"tenant_id", tenantID, "department_id", departmentID, "team_id", teamID)
		} else {
			teamExists, err := s.client.Team.Query().
				Where(
					team.IDEQ(teamID),
					team.TenantIDEQ(tenantID),
					team.DeletedAtIsNil(),
				).
				Exist(ctx)
			if err != nil {
				return nil, fmt.Errorf("failed to query team %d: %w", teamID, err)
			}
			if teamExists {
				chain = append(chain, InheritanceLevel{
					TenantID:     tenantID,
					DepartmentID: departmentID,
					TeamID:       teamID,
					Source:       fmt.Sprintf("team:%d", teamID),
				})
			} else {
				s.logger.Warnw("Team not found in tenant, team level skipped",
					"tenant_id", tenantID, "team_id", teamID)
			}
		}
	}

	return chain, nil
}

// getDepartmentAncestors returns department IDs from root to specified department.
// 只有本租户内真实存在且未软删的部门才进入继承链：不存在的部门 id（含跨租户
// 或已软删）不会出现在结果中，链在此终止；其余 DB 错误必须向上传播，不能
// 吞掉后伪装成一条更短的继承链。
func (s *ConfigInheritanceService) getDepartmentAncestors(
	ctx context.Context,
	tenantID, departmentID int,
) ([]int, error) {
	ancestors := []int{}
	visited := make(map[int]struct{})
	currentID := departmentID

	// Traverse up the department tree
	for currentID > 0 {
		// ParentID 自引用 / 成环会让原实现无限循环。命中已访问节点即停，
		// 保留已解析出的链而不是让请求挂死。
		if _, seen := visited[currentID]; seen {
			s.logger.Warnw("Department ancestor cycle detected",
				"tenant_id", tenantID, "department_id", currentID)
			break
		}
		visited[currentID] = struct{}{}

		dept, err := s.client.Department.Query().
			Where(
				department.IDEQ(currentID),
				department.TenantIDEQ(tenantID),
				department.DeletedAtIsNil(),
			).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				break
			}
			return nil, fmt.Errorf("failed to query department %d: %w", currentID, err)
		}

		ancestors = append([]int{currentID}, ancestors...) // Prepend to get root-first order
		currentID = dept.ParentID
	}

	return ancestors, nil
}

// cloneConfig 深拷贝，避免 override 后的 extend 写回父级共享的嵌套 map。
func cloneConfig(source map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(source))
	for k, v := range source {
		if nested, ok := v.(map[string]interface{}); ok {
			cloned[k] = cloneConfig(nested)
			continue
		}
		cloned[k] = v
	}
	return cloned
}

// configWriteMaxRetries 限定并发写冲突（版本 CAS 落空 / 并发创建撞唯一索引）的
// 重试次数；用尽后返回 409 让调用方重试，而不是覆盖他人更新或吞掉冲突。
const configWriteMaxRetries = 5

// validateOrgScope 校验配置作用域里的部门/团队真实存在、属于当前租户且未软删。
// 配置一旦绑定了跨租户或不存在的组织 id，就会进入继承链被解析，必须在写入口拒绝。
// 不区分「不存在」与「属于他租」的文案，避免探测他租组织 id。
func (s *ConfigInheritanceService) validateOrgScope(
	ctx context.Context,
	tenantID, departmentID, teamID int,
) error {
	if tenantID <= 0 {
		return common.NewValidationError("缺少租户上下文，无法保存配置", nil)
	}
	if departmentID < 0 || teamID < 0 {
		return common.NewValidationError("部门ID和团队ID不能为负数", nil)
	}
	if departmentID > 0 {
		exists, err := s.client.Department.Query().
			Where(
				department.IDEQ(departmentID),
				department.TenantIDEQ(tenantID),
				department.DeletedAtIsNil(),
			).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("failed to validate department %d: %w", departmentID, err)
		}
		if !exists {
			return common.NewValidationError("部门不存在或不属于当前租户", nil)
		}
	}
	if teamID > 0 {
		exists, err := s.client.Team.Query().
			Where(
				team.IDEQ(teamID),
				team.TenantIDEQ(tenantID),
				team.DeletedAtIsNil(),
			).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("failed to validate team %d: %w", teamID, err)
		}
		if !exists {
			return common.NewValidationError("团队不存在或不属于当前租户", nil)
		}
	}
	return nil
}

// SetConfig sets a configuration at a specific level.
// 并发语义：版本号是乐观锁，更新时把期望版本钉在 UPDATE 的 WHERE 上；
// 若期间有并发写者推进了版本则重读后重试，并发创建撞唯一索引时同样转为更新，
// 保证每次成功保存都让版本恰好 +1，不发生「后写覆盖先写但版本不变」的丢更新。
func (s *ConfigInheritanceService) SetConfig(
	ctx context.Context,
	tenantID, departmentID, teamID int,
	configType, configKey string,
	configValue map[string]interface{},
	inheritMode string,
	description string,
) error {
	if !dto.IsValidInheritMode(inheritMode) {
		return common.NewValidationError("inheritMode 必须为 inherit / override / extend", nil)
	}
	if err := s.validateOrgScope(ctx, tenantID, departmentID, teamID); err != nil {
		return err
	}

	for attempt := 0; attempt < configWriteMaxRetries; attempt++ {
		// Check if config already exists
		existing, err := s.client.DomainConfig.Query().
			Where(
				domainconfig.TenantIDEQ(tenantID),
				domainconfig.DepartmentIDEQ(departmentID),
				domainconfig.TeamIDEQ(teamID),
				domainconfig.ConfigTypeEQ(configType),
				domainconfig.ConfigKeyEQ(configKey),
			).
			Only(ctx)

		if err != nil && !ent.IsNotFound(err) {
			return fmt.Errorf("failed to query existing config: %w", err)
		}

		if existing != nil {
			// 乐观锁更新：租户谓词 + 期望版本都钉在写语句上，读后归属变化或
			// 版本被并发推进时影响 0 行，由重试循环重读最新状态。
			affected, err := s.client.DomainConfig.Update().
				Where(
					domainconfig.IDEQ(existing.ID),
					domainconfig.TenantIDEQ(tenantID),
					domainconfig.VersionEQ(existing.Version),
				).
				SetConfigValue(configValue).
				SetInheritMode(inheritMode).
				SetDescription(description).
				SetVersion(existing.Version + 1).
				Save(ctx)
			if err != nil {
				return fmt.Errorf("failed to update config: %w", err)
			}
			if affected > 0 {
				return nil
			}
			continue
		}

		// Create new config
		_, err = s.client.DomainConfig.Create().
			SetTenantID(tenantID).
			SetDepartmentID(departmentID).
			SetTeamID(teamID).
			SetConfigType(configType).
			SetConfigKey(configKey).
			SetConfigValue(configValue).
			SetInheritMode(inheritMode).
			SetDescription(description).
			Save(ctx)
		if err == nil {
			return nil
		}
		if ent.IsConstraintError(err) {
			// 并发创建命中唯一索引：已有同作用域记录，重试走更新路径。
			continue
		}
		return fmt.Errorf("failed to create config: %w", err)
	}

	return common.NewStateConflictError("配置正在被并发更新，请稍后重试", "config version conflict retries exhausted")
}

// ListConfigs lists all configurations for a tenant
func (s *ConfigInheritanceService) ListConfigs(
	ctx context.Context,
	tenantID int,
	configType string,
) ([]*ent.DomainConfig, error) {
	query := s.client.DomainConfig.Query().
		Where(domainconfig.TenantIDIn(0, tenantID))

	if configType != "" {
		query = query.Where(domainconfig.ConfigTypeEQ(configType))
	}

	return query.Order(ent.Asc(domainconfig.FieldConfigType), ent.Asc(domainconfig.FieldConfigKey)).All(ctx)
}
