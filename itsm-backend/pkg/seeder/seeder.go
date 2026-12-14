package seeder

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	domainrole "itsm-backend/domain/role"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalworkflow"
	"itsm-backend/ent/assetlicense"
	"itsm-backend/ent/change"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/department"
	"itsm-backend/ent/group"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/itemversion"
	"itsm-backend/ent/knowledgearticle"
	"itsm-backend/ent/knownerror"
	"itsm-backend/ent/marketplaceitem"
	"itsm-backend/ent/menu"
	"itsm-backend/ent/permission"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/processbinding"
	"itsm-backend/ent/release"
	"itsm-backend/ent/role"
	"itsm-backend/ent/rolepermission"
	"itsm-backend/ent/servicecatalog"
	"itsm-backend/ent/servicecatalogitem"
	"itsm-backend/ent/slaalertrule"
	"itsm-backend/ent/sladefinition"
	"itsm-backend/ent/slapolicy"
	"itsm-backend/ent/standardchange"
	"itsm-backend/ent/team"
	"itsm-backend/ent/tenant"
	"itsm-backend/ent/ticketcategory"
	"itsm-backend/ent/tickettag"
	"itsm-backend/ent/tickettype"
	"itsm-backend/ent/ticketview"
	"itsm-backend/ent/user"
	"itsm-backend/internal/authz"
	"itsm-backend/internal/services"
	"itsm-backend/pkg/credential"
	"itsm-backend/pkg/menubaseline"

	"itsm-backend/config"
	"itsm-backend/database"
	"itsm-backend/pkg/tenantmode"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// seedWorkflowTemplateFS holds complete BPMN templates for the workflow_templates seed.
//
//go:embed templates/*.bpmn
var seedWorkflowTemplateFS embed.FS

// Force import usage for ent packages (use predicate functions)
var (
	_ = incident.TitleEQ         // Used to ensure incident package is imported
	_ = problem.TitleEQ          // Used to ensure problem package is imported
	_ = change.TitleEQ           // Used to ensure change package is imported
	_ = knowledgearticle.TitleEQ // Used to ensure knowledgearticle package is imported
	_ = ticketcategory.NameEQ    // Used to ensure ticketcategory package is imported
	_ = knownerror.TitleEQ       // Used to ensure knownerror package is imported
	_ = standardchange.TitleEQ   // Used to ensure standardchange package is imported
	_ = tickettag.NameEQ         // Used to ensure tickettag package is imported
	_ = assetlicense.NameEQ      // Used to ensure assetlicense package is imported
	_ = release.TitleEQ          // Used to ensure release package is imported
	_ = slapolicy.NameEQ         // Used to ensure slapolicy package is imported
)

// SeedConfig 种子数据配置结构
type SeedConfig struct {
	Departments         []DepartmentSeed         `json:"departments"`
	Teams               []TeamSeed               `json:"teams"`
	Roles               []RoleSeed               `json:"roles"`
	Groups              []GroupSeed              `json:"groups"`
	SLADefinitions      []SLADefinitionSeed      `json:"sla_definitions"`
	SLAPolicies         []SLAPolicySeed          `json:"sla_policies"`
	ServiceCatalog      []ServiceCatalogSeed     `json:"service_catalog"`
	ServiceCatalogItems []ServiceCatalogItemSeed `json:"service_catalog_items"`
	ApprovalWorkflows   []ApprovalWorkflowSeed   `json:"approval_workflows"`
	ProcessBindings     []ProcessBindingSeed     `json:"process_bindings"`
	TicketViews         []TicketViewSeed         `json:"ticket_views"`
	CITypes             []CITypeSeed             `json:"ci_types"`
	// 可配置的种子数据
	Incidents          []IncidentSeed         `json:"incidents"`
	Problems           []ProblemSeed          `json:"problems"`
	Changes            []ChangeSeed           `json:"changes"`
	KnowledgeArticles  []KnowledgeArticleSeed `json:"knowledge_articles"`
	IncidentCategories []TicketCategorySeed   `json:"incident_categories"`
	// 标准变更模板、已知错误、标签种子数据
	StandardChanges []StandardChangeSeed `json:"standard_changes"`
	KnownErrors     []KnownErrorSeed     `json:"known_errors"`
	TicketTags      []TicketTagSeed      `json:"ticket_tags"`
	// 市场商品种子。MarketplaceItem 是全局表（无 tenant_id），
	// 用于初始化飞书/钉钉/WeCom 连接器、Skill、Plugin 目录，
	// 缺这一项市场页会是空的。
	MarketplaceItems []MarketplaceItemSeed `json:"marketplace_items"`
	// 工作流种子配置
	SeedWorkflows bool `json:"seed_workflows"`
}

type DepartmentSeed struct {
	Name       string `json:"name"`
	Code       string `json:"code"`
	Desc       string `json:"description"`
	ParentCode string `json:"parent_code"`
}

type TeamSeed struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type RoleSeed struct {
	Name        string `json:"name"`
	Code        string `json:"code"`
	Description string `json:"description"`
	// IsSystem 标记内置角色，防止被删除。schema 默认 false。
	IsSystem bool `json:"isSystem"`
}

// GroupSeed 审批组种子。Name 是 BPMN candidateGroups / assignee_type(group)
// 引用的组名，也是 ExpandGroupsToUsers 的查询键；新建组初始无成员（成员由
// 管理员在组管理页从角色对应人员中拉入），组名为空成员时依赖设计器的
// 「组+角色」融合下拉让用户直接选角色回退，不会静默失败。
type GroupSeed struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type SLADefinitionSeed struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	ServiceType    string `json:"service_type"`
	Priority       string `json:"priority"`
	ResponseTime   int    `json:"response_time"`
	ResolutionTime int    `json:"resolution_time"`
}

type ServiceCatalogSeed struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
	Category         string `json:"category"`
	ServiceType      string `json:"service_type"`
	RequiresApproval bool   `json:"requires_approval"`
	DeliveryTime     int    `json:"delivery_time"`
}

type ServiceCatalogItemSeed struct {
	CatalogName          string `json:"catalog_name"`
	Name                 string `json:"name"`
	Description          string `json:"description"`
	BusinessSubType      string `json:"business_sub_type"`
	ProcessDefinitionKey string `json:"process_definition_key"`
	RequiresApproval     bool   `json:"requires_approval"`
	EstimatedDays        int    `json:"estimated_days"`
}

type ApprovalWorkflowSeed struct {
	Name       string                   `json:"name"`
	Desc       string                   `json:"description"`
	TicketType string                   `json:"ticket_type"`
	Priority   string                   `json:"priority"`
	Nodes      []map[string]interface{} `json:"nodes"`
}

type ProcessBindingSeed struct {
	BusinessType         string `json:"business_type"`
	BusinessSubType      string `json:"business_sub_type"`
	ProcessDefinitionKey string `json:"process_definition_key"`
	IsDefault            bool   `json:"is_default"`
}

type TicketViewSeed struct {
	Name     string   `json:"name"`
	Desc     string   `json:"description"`
	IsShared bool     `json:"is_shared"`
	Columns  []string `json:"columns"`
}

type CITypeSeed struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Color       string `json:"color"`
	// AttributeSchema 是该类型的内置属性模板（JSON 文本，契约见 attributeSchemaUtils）。
	// 前端 CI 创建/编辑/详情表单以 CIType.attributeSchema 为权威来源；不填则类型为空壳。
	AttributeSchema string `json:"attribute_schema,omitempty"`
	// IsActive 缺省为启用：预置 CI 类型应开箱可用，配置省略时不得隐式禁用
	IsActive *bool `json:"is_active"`
}

// MarketplaceItemSeed 市场商品种子结构。
// MarketplaceItem 表无 tenant_id（全局商品目录），name 唯一。
// 仅作为 seed/manifest 的传输载体；持久化字段由 ent.MarketplaceItem 创建器负责。
// 缺省发布状态必须为 published，否则 ListItems 的 StatusEQ 过滤会忽略种子。
type MarketplaceItemSeed struct {
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Title            string   `json:"title"`
	Provider         string   `json:"provider"`
	Description      string   `json:"description"`
	LongDescription  string   `json:"long_description"`
	IconURL          string   `json:"icon_url"`
	Tags             []string `json:"tags"`
	Category         string   `json:"category"`
	Capabilities     []string `json:"capabilities"`
	RequiredPerms    []string `json:"required_permissions"`
	LatestVersion    string   `json:"latest_version"`
	MinSystemVersion string   `json:"min_system_version"`
	IsOfficial       bool     `json:"is_official"`
	IsFree           bool     `json:"is_free"`
	Price            float64  `json:"price"`
	License          string   `json:"license"`
	Homepage         string   `json:"homepage"`
	Repository       string   `json:"repository"`
	// Status 是目录发布状态，留空按 published 处理。退役（deprecated）用于
	// 「平台不再交付、但存量安装记录与历史条目必须保留」的商品——删除会让
	// 已安装租户的记录指向一条不存在的目录项。
	Status string `json:"status"`
	// ManifestPath 写入首个版本行的交付物定位符。技能必填（skill://<运行时技能码>），
	// 因为技能的交付物不是文件而是本进程已装配的运行时实现；连接器按 provider 名称
	// 定位，留空。缺定位符的技能条目在目录里无法交付，seed 直接报错而不是写出坏数据。
	ManifestPath string `json:"manifest_path"`
	// Dependencies 写入首个版本行的前置组件（组件名 → 版本要求，空串表示任意版本）。
	// 依赖闸门读取的是版本行而不是商品行，缺这一段就等于内置商品从不声明前置。
	Dependencies map[string]string `json:"dependencies"`
}

// IncidentSeed 事件种子数据结构
type IncidentSeed struct {
	Title          string `json:"title"`
	Description    string `json:"description"`
	Status         string `json:"status"`
	Priority       string `json:"priority"`
	Severity       string `json:"severity"`
	IncidentNumber string `json:"incident_number"`
	Category       string `json:"category"`
}

// ProblemSeed 问题种子数据结构
type ProblemSeed struct {
	ProblemNumber string `json:"problem_number"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Status        string `json:"status"`
	Priority      string `json:"priority"`
	Category      string `json:"category"`
	RootCause     string `json:"root_cause"`
	Impact        string `json:"impact"`
}

// ChangeSeed 变更种子数据结构
type ChangeSeed struct {
	ChangeNumber  string `json:"change_number"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Type          string `json:"type"`
	Status        string `json:"status"`
	Priority      string `json:"priority"`
	ImpactScope   string `json:"impact_scope"`
	RiskLevel     string `json:"risk_level"`
	Justification string `json:"justification"`
}

// KnowledgeArticleSeed 知识库文章种子数据结构
type KnowledgeArticleSeed struct {
	Title       string `json:"title"`
	Content     string `json:"content"`
	Category    string `json:"category"`
	IsPublished bool   `json:"is_published"`
	ViewCount   int    `json:"view_count"`
}

// TicketCategorySeed 工单分类种子数据结构（用于事件分类）
type TicketCategorySeed struct {
	Name        string `json:"name"`
	Code        string `json:"code"`
	Description string `json:"description"`
}

// StandardChangeSeed 标准变更模板种子数据结构
type StandardChangeSeed struct {
	Title              string   `json:"title"`
	Description        string   `json:"description"`
	ImplementationPlan string   `json:"implementation_plan"`
	RollbackPlan       string   `json:"rollback_plan"`
	Justification      string   `json:"justification"`
	Category           string   `json:"category"`
	RiskLevel          string   `json:"risk_level"`
	ImpactScope        string   `json:"impact_scope"`
	ExpectedDuration   int      `json:"expected_duration"`
	ApprovalRequired   bool     `json:"approval_required"`
	AffectedCIs        []string `json:"affected_cis"`
	Prerequisites      []string `json:"prerequisites"`
	Remarks            string   `json:"remarks"`
}

// KnownErrorSeed 已知错误种子数据结构
type KnownErrorSeed struct {
	Title            string   `json:"title"`
	Description      string   `json:"description"`
	Symptoms         string   `json:"symptoms"`
	RootCause        string   `json:"root_cause"`
	Workaround       string   `json:"workaround"`
	Resolution       string   `json:"resolution"`
	Status           string   `json:"status"`
	Category         string   `json:"category"`
	Severity         string   `json:"severity"`
	AffectedProducts []string `json:"affected_products"`
	AffectedCIs      []string `json:"affected_cis"`
	Keywords         []string `json:"keywords"`
}

// TicketTagSeed 标签种子数据结构
type TicketTagSeed struct {
	Name        string `json:"name"`
	Code        string `json:"code"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

// SLAPolicySeed SLA策略种子数据结构
type SLAPolicySeed struct {
	Name                  string `json:"name"`
	Description           string `json:"description"`
	Priority              string `json:"priority"`
	ResponseTimeMinutes   int    `json:"response_time_minutes"`
	ResolutionTimeMinutes int    `json:"resolution_time_minutes"`
	ExcludeWeekends       bool   `json:"exclude_weekends"`
	ExcludeHolidays       bool   `json:"exclude_holidays"`
	IsActive              bool   `json:"is_active"`
	PriorityScore         int    `json:"priority_score"`
}

// menuSpec 菜单种子规格——别名指向 pkg/menubaseline.MenuSpec，
// 保证种子与运行时导出/初始化共享同一份基线定义。
type menuSpec = menubaseline.MenuSpec

// platformTenantCode is the tenant that receives the platform baseline in a
// private deployment and the template source for per-tenant provisioning.
const platformTenantCode = "default"

// Seeder manages database seeding operations
type Seeder struct {
	client                  *ent.Client
	sqlDriver               dialect.Driver
	sugar                   *zap.SugaredLogger
	config                  *SeedConfig
	appConfig               *config.Config
	bpmnTemplateService     *service.BPMNTemplateService
	baselineTenantID        int
	expectedPermissions     []string
	expectedMenus           []string
	expectedRolePermissions map[string][]string
	retiredRolePermissions  map[string][]string
}

// installsPlatformTenant reports whether this seeder writes the platform
// baseline. Tenant-scoped provisioning must not create tenants or the platform
// bootstrap administrator.
func (s *Seeder) installsPlatformTenant() bool { return s.baselineTenantID == 0 }

// withBaselineTenant returns a view of the seeder that installs the product
// baseline into a specific tenant instead of the platform default tenant.
func (s *Seeder) withBaselineTenant(tenantID int) *Seeder {
	view := *s
	view.baselineTenantID = tenantID
	return &view
}

// baselineTenant resolves the tenant that receives product baseline records.
// Platform initialization keeps the historical "default" tenant; per-tenant
// provisioning pins it to the target tenant so the same helpers can never
// write into a different tenant.
func (s *Seeder) baselineTenant(ctx context.Context) (*ent.Tenant, error) {
	if s.baselineTenantID > 0 {
		target, err := s.client.Tenant.Get(ctx, s.baselineTenantID)
		if err != nil {
			return nil, fmt.Errorf("load baseline tenant %d: %w", s.baselineTenantID, err)
		}
		return target, nil
	}
	root, err := s.client.Tenant.Query().Where(tenant.CodeEQ(platformTenantCode)).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("load default baseline tenant: %w", err)
	}
	return root, nil
}

// NewSeeder creates a new Seeder instance
func NewSeeder(client *ent.Client, sugar *zap.SugaredLogger, appConfig *config.Config) *Seeder {
	permissions, menus, rolePermissions := identityRBACExpectations()
	var sqlDriver dialect.Driver
	if db := database.GetRawDB(); db != nil {
		sqlDriver = entsql.OpenDB(dialect.Postgres, db)
	}
	return &Seeder{
		client:                  client,
		sqlDriver:               sqlDriver,
		sugar:                   sugar,
		config:                  loadSeedConfig(sugar),
		appConfig:               appConfig,
		bpmnTemplateService:     service.NewBPMNTemplateService(client, sugar.Desugar()),
		expectedPermissions:     permissions,
		expectedMenus:           menus,
		expectedRolePermissions: rolePermissions,
		retiredRolePermissions:  authz.RetiredRolePermissionCodes(),
	}
}

// identityRBACExpectations derives the verification baseline without database
// access. A fresh verify-only process must not depend on seed/Apply side effects.
func identityRBACExpectations() ([]string, []string, map[string][]string) {
	permissions := AllDefinedPermissionCodes()
	specs := menuDefinitions()
	menus := make([]string, 0, len(specs))
	for _, spec := range specs {
		menus = append(menus, spec.Path)
	}
	rolePermissions := authz.BuiltinRolePermissionCodes()
	for _, codes := range rolePermissions {
		// The catalog derives some grants by iterating maps; stabilize diagnostics.
		sort.Strings(codes)
	}
	return permissions, menus, rolePermissions
}

// loadSeedConfig 从 JSON 文件加载种子配置
func loadSeedConfig(sugar *zap.SugaredLogger) *SeedConfig {
	// 配置加载优先级（简化版）：
	// 1. 环境变量 ITSM_SEED_CONFIG 指定文件
	// 2. 可执行文件所在目录下的 config/seed/default.json
	// 3. 内置默认

	// 1. 环境变量
	if configPath := os.Getenv("ITSM_SEED_CONFIG"); configPath != "" {
		if data, err := os.ReadFile(configPath); err == nil {
			var config SeedConfig
			if err := json.Unmarshal(data, &config); err == nil {
				sugar.Infow("loaded seed config from env", "path", configPath)
				return mergeSeedConfig(sugar, getProductDefaultConfig(), &config)
			}
		}
	}

	// 2. 项目配置文件（相对于可执行文件位置解析，避免 cwd 依赖）
	if resolvedPath, data := resolveSeedConfigFile(sugar); data != nil {
		var config SeedConfig
		if err := json.Unmarshal(data, &config); err == nil {
			sugar.Infow("loaded seed config from file", "path", resolvedPath)
			return mergeSeedConfig(sugar, getProductDefaultConfig(), &config)
		}
	}

	// 3. 内置默认
	sugar.Infow("using embedded default seed config")
	return getProductDefaultConfig()
}

// resolveSeedConfigFile 尝试从可执行文件所在目录加载配置文件。
// 返回 (解析后的绝对路径, 文件内容)；若未找到则返回 ("", nil)。
func resolveSeedConfigFile(sugar *zap.SugaredLogger) (string, []byte) {
	exe, err := os.Executable()
	if err != nil {
		sugar.Debugw("resolveSeedConfigFile: cannot determine executable path", "error", err)
		return "", nil
	}
	exeDir := filepath.Dir(exe)
	candidates := []string{
		filepath.Join(exeDir, "config", "seed", "default.json"),
		filepath.Join(exeDir, "..", "config", "seed", "default.json"),
	}
	for _, path := range candidates {
		if data, err := os.ReadFile(path); err == nil {
			abs, _ := filepath.Abs(path)
			return abs, data
		}
	}
	return "", nil
}

func getProductDefaultConfig() *SeedConfig {
	cfg := getEmbeddedConfig()
	cfg.Incidents = []IncidentSeed{}
	cfg.Problems = []ProblemSeed{}
	cfg.Changes = []ChangeSeed{}
	cfg.KnowledgeArticles = []KnowledgeArticleSeed{}
	return cfg
}

func containsRoleCode(roles []RoleSeed, code string) bool {
	for _, r := range roles {
		if r.Code == code {
			return true
		}
	}
	return false
}

func mergeSeedConfig(sugar *zap.SugaredLogger, base *SeedConfig, override *SeedConfig) *SeedConfig {
	if base == nil {
		return override
	}
	if override == nil {
		return base
	}
	if override.Departments != nil {
		if len(base.Departments) > 0 && len(override.Departments) != len(base.Departments) {
			sugar.Warnw("mergeSeedConfig: departments override drops builtin entries", "builtin", len(base.Departments), "override", len(override.Departments))
		}
		base.Departments = override.Departments
	}
	if override.Teams != nil {
		if len(base.Teams) > 0 && len(override.Teams) != len(base.Teams) {
			sugar.Warnw("mergeSeedConfig: teams override drops builtin entries", "builtin", len(base.Teams), "override", len(override.Teams))
		}
		base.Teams = override.Teams
	}
	if override.Groups != nil {
		if len(base.Groups) > 0 && len(override.Groups) != len(base.Groups) {
			sugar.Warnw("mergeSeedConfig: groups override drops builtin entries", "builtin", len(base.Groups), "override", len(override.Groups))
		}
		base.Groups = override.Groups
	}
	if override.Roles != nil {
		// Roles 按 Code 合并：override 中同 Code 的条目覆盖内置，内置中未被 override
		// 提及的条目保留。避免客户 JSON 只写 2 个角色就丢掉其余 17 个默认角色。
		byCode := make(map[string]RoleSeed, len(base.Roles))
		for _, r := range base.Roles {
			byCode[r.Code] = r
		}
		var dropped int
		for _, r := range override.Roles {
			if _, exists := byCode[r.Code]; exists {
				dropped++
			}
			byCode[r.Code] = r
		}
		merged := make([]RoleSeed, 0, len(byCode))
		// 保留 base 顺序，override 的新条目追加到末尾
		seen := make(map[string]bool, len(override.Roles))
		for _, r := range override.Roles {
			seen[r.Code] = true
		}
		for _, r := range base.Roles {
			if o, ok := byCode[r.Code]; ok && seen[r.Code] {
				merged = append(merged, o)
			} else {
				merged = append(merged, r)
			}
		}
		for _, r := range override.Roles {
			if !containsRoleCode(base.Roles, r.Code) {
				merged = append(merged, r)
			}
		}
		if dropped > 0 {
			sugar.Infow("mergeSeedConfig: roles merged by code", "overridden", dropped, "total", len(merged))
		}
		base.Roles = merged
	}
	if override.SLADefinitions != nil {
		base.SLADefinitions = override.SLADefinitions
	}
	if override.SLAPolicies != nil {
		base.SLAPolicies = override.SLAPolicies
	}
	if override.ServiceCatalog != nil {
		base.ServiceCatalog = override.ServiceCatalog
	}
	if override.ServiceCatalogItems != nil {
		base.ServiceCatalogItems = override.ServiceCatalogItems
	}
	if override.ApprovalWorkflows != nil {
		base.ApprovalWorkflows = override.ApprovalWorkflows
	}
	if override.ProcessBindings != nil {
		base.ProcessBindings = override.ProcessBindings
	}
	if override.TicketViews != nil {
		base.TicketViews = override.TicketViews
	}
	if override.CITypes != nil {
		base.CITypes = override.CITypes
	}
	if override.Incidents != nil {
		base.Incidents = override.Incidents
	}
	if override.Problems != nil {
		base.Problems = override.Problems
	}
	if override.Changes != nil {
		base.Changes = override.Changes
	}
	if override.KnowledgeArticles != nil {
		base.KnowledgeArticles = override.KnowledgeArticles
	}
	if override.IncidentCategories != nil {
		base.IncidentCategories = override.IncidentCategories
	}
	if override.StandardChanges != nil {
		base.StandardChanges = override.StandardChanges
	}
	if override.KnownErrors != nil {
		base.KnownErrors = override.KnownErrors
	}
	if override.TicketTags != nil {
		base.TicketTags = override.TicketTags
	}
	if override.MarketplaceItems != nil {
		base.MarketplaceItems = override.MarketplaceItems
	}
	if override.SeedWorkflows {
		base.SeedWorkflows = true
	}
	return base
}

// getEmbeddedConfig 返回内置的默认配置
func getEmbeddedConfig() *SeedConfig {
	return &SeedConfig{
		SeedWorkflows: true,
		Departments: []DepartmentSeed{
			{Name: "信息技术部", Code: "IT", Desc: "IT整体管理"},
			{Name: "IT基础架构", Code: "IT-INFRA", Desc: "基础设施运维", ParentCode: "IT"},
			{Name: "IT应用服务", Code: "IT-APP", Desc: "应用系统运维", ParentCode: "IT"},
			{Name: "IT安全", Code: "IT-SEC", Desc: "信息安全管理", ParentCode: "IT"},
			{Name: "IT项目管理", Code: "IT-PMO", Desc: "IT项目管理", ParentCode: "IT"},
			{Name: "运营管理部", Code: "OPS", Desc: "IT运营管理"},
			{Name: "服务台", Code: "OPS-SD", Desc: "一线服务支持", ParentCode: "OPS"},
			{Name: "运维中心", Code: "OPS-NOC", Desc: "7x24运维监控", ParentCode: "OPS"},
			{Name: "客户服务", Code: "OPS-CS", Desc: "客户服务体验", ParentCode: "OPS"},
			{Name: "研发部", Code: "RD", Desc: "产品研发"},
			{Name: "测试部", Code: "QA", Desc: "质量保证"},
			{Name: "人力资源部", Code: "HR", Desc: "人力资源管理"},
			{Name: "财务部", Code: "FIN", Desc: "财务管理"},
			{Name: "行政部", Code: "ADMIN", Desc: "行政管理"},
		},
		Teams: []TeamSeed{
			{Name: "服务台-L1", Description: "一线服务支持"},
			{Name: "服务台-L2", Description: "二线技术支持"},
			{Name: "服务台-L3", Description: "三线技术专家"},
			{Name: "服务器运维", Description: "服务器运维管理"},
			{Name: "网络运维", Description: "网络设备运维"},
			{Name: "数据库运维", Description: "数据库运维管理"},
			{Name: "云平台运维", Description: "云计算平台运维"},
			{Name: "ERP支持", Description: "ERP系统支持"},
			{Name: "CRM支持", Description: "CRM系统支持"},
			{Name: "OA支持", Description: "OA办公系统支持"},
			{Name: "安全运营", Description: "安全监控与响应"},
			{Name: "安全合规", Description: "安全合规管理"},
			{Name: "后端开发", Description: "后端开发团队"},
			{Name: "前端开发", Description: "前端开发团队"},
			{Name: "移动开发", Description: "移动端开发团队"},
			{Name: "测试团队", Description: "测试与质量保证"},
			{Name: "客户成功", Description: "客户成功管理"},
			{Name: "技术支持", Description: "客户服务技术支持"},
		},
		// 角色与审批组的词表权威在 Go 清单（BuiltinRoles/PracticeRoles/BuiltinGroups），
		// JSON 只提供租户级覆盖，不再复制同名的内置条目。
		Roles: PracticeRoles(),
		// 审批组种子：从对应角色拉人组成的窄集合（审批组=窄集合，角色=粗粒度池）。
		// 命名空间前缀 approvers- 刻意避开全部角色 code——ExpandGroupsToUsers 的
		// 「同名组优先于角色回退」语义下，与角色码同名的空组会挡住角色回退导致
		// 任务无人可见。新租户/新装环境组内无成员是预期状态，管理员在组管理页
		// 从角色对应人员中拉人后即生效。
		Groups: BuiltinGroups(),
		SLADefinitions: []SLADefinitionSeed{
			{Name: "SLA-P0-紧急", Description: "P0紧急级别SLA", ServiceType: "incident", Priority: "urgent", ResponseTime: 15, ResolutionTime: 120},
			{Name: "SLA-P1-高", Description: "P1高级别SLA", ServiceType: "incident", Priority: "high", ResponseTime: 30, ResolutionTime: 240},
			{Name: "SLA-P2-中", Description: "P2中级别SLA", ServiceType: "incident", Priority: "medium", ResponseTime: 120, ResolutionTime: 480},
			{Name: "SLA-P3-低", Description: "P3低级别SLA", ServiceType: "incident", Priority: "low", ResponseTime: 240, ResolutionTime: 1440},
			{Name: "SLA-服务请求", Description: "服务请求标准SLA", ServiceType: "service_request", Priority: "medium", ResponseTime: 480, ResolutionTime: 4320},
			{Name: "SLA-变更", Description: "变更请求SLA", ServiceType: "change", Priority: "high", ResponseTime: 60, ResolutionTime: 1440},
		},
		ServiceCatalog: []ServiceCatalogSeed{
			{Name: "云服务器 ECS", Description: "弹性云服务器", Category: "云计算", ServiceType: "vm", RequiresApproval: true, DeliveryTime: 1},
			{Name: "云数据库 RDS", Description: "MySQL/PostgreSQL数据库", Category: "数据库", ServiceType: "rds", RequiresApproval: true, DeliveryTime: 1},
			{Name: "对象存储 OSS", Description: "海量云存储", Category: "存储", ServiceType: "oss", RequiresApproval: false, DeliveryTime: 0},
			{Name: "CDN 加速", Description: "内容分发加速", Category: "网络", ServiceType: "network", RequiresApproval: false, DeliveryTime: 0},
			{Name: "负载均衡 SLB", Description: "流量分发服务", Category: "网络", ServiceType: "network", RequiresApproval: true, DeliveryTime: 1},
			{Name: "VPN 网关", Description: "VPN加密通道", Category: "安全", ServiceType: "security", RequiresApproval: true, DeliveryTime: 2},
			{Name: "企业邮箱", Description: "企业域名邮箱", Category: "通讯", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 1},
			{Name: "企业网盘", Description: "文件存储共享", Category: "协作", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "视频会议", Description: "高清视频会议", Category: "通讯", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "企业IM", Description: "即时通讯工具", Category: "通讯", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "漏洞扫描", Description: "Web漏洞扫描", Category: "安全", ServiceType: "security", RequiresApproval: true, DeliveryTime: 1},
			{Name: "渗透测试", Description: "安全渗透测试", Category: "安全", ServiceType: "security", RequiresApproval: true, DeliveryTime: 5},
			{Name: "等保合规", Description: "等级保护咨询", Category: "安全", ServiceType: "security", RequiresApproval: true, DeliveryTime: 30},
			{Name: "IT服务台", Description: "IT问题咨询支持", Category: "支持", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "软件安装", Description: "标准软件安装", Category: "支持", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 1},
			{Name: "账户申请", Description: "新员工账户开通", Category: "支持", ServiceType: "custom", RequiresApproval: true, DeliveryTime: 1},
			{Name: "网络接入", Description: "网络接入申请", Category: "支持", ServiceType: "custom", RequiresApproval: true, DeliveryTime: 2},
			{Name: "域名申请", Description: "内部域名注册", Category: "支持", ServiceType: "custom", RequiresApproval: true, DeliveryTime: 3},
			{Name: "代码仓库", Description: "Git代码仓库", Category: "开发", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "CI/CD流水线", Description: "自动化部署", Category: "开发", ServiceType: "custom", RequiresApproval: false, DeliveryTime: 0},
			{Name: "测试环境", Description: "预发布测试环境", Category: "开发", ServiceType: "custom", RequiresApproval: true, DeliveryTime: 2},
			{Name: "API网关", Description: "API接口管理", Category: "开发", ServiceType: "custom", RequiresApproval: true, DeliveryTime: 3},
		},
		ServiceCatalogItems: []ServiceCatalogItemSeed{
			{CatalogName: "云服务器 ECS", Name: "ECS 实例申请", Description: "申请新建弹性云服务器实例", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 1},
			{CatalogName: "云服务器 ECS", Name: "ECS 配置变更", Description: "变更现有 ECS 实例规格", BusinessSubType: "change", ProcessDefinitionKey: "change_normal_flow", RequiresApproval: true, EstimatedDays: 1},
			{CatalogName: "云服务器 ECS", Name: "ECS 故障报修", Description: "ECS 实例运行异常报修", BusinessSubType: "incident", ProcessDefinitionKey: "incident_emergency_flow", RequiresApproval: false, EstimatedDays: 0},
			{CatalogName: "云数据库 RDS", Name: "RDS 实例申请", Description: "申请新建数据库实例", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 1},
			{CatalogName: "云数据库 RDS", Name: "数据库备份恢复", Description: "申请数据库备份恢复服务", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 2},
			{CatalogName: "IT服务台", Name: "IT 问题咨询", Description: "IT 相关问题咨询与解答", BusinessSubType: "ticket", ProcessDefinitionKey: "ticket_general_flow", RequiresApproval: false, EstimatedDays: 0},
			{CatalogName: "IT服务台", Name: "密码重置", Description: "账户密码重置服务", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: false, EstimatedDays: 0},
			{CatalogName: "软件安装", Name: "标准软件安装", Description: "安装公司授权的标准软件", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: false, EstimatedDays: 1},
			{CatalogName: "账户申请", Name: "新员工账户开通", Description: "新员工 IT 账户与权限开通", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 1},
			{CatalogName: "账户申请", Name: "业务权限变更", Description: "业务系统、数据库或基础设施权限调整", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 2},
			{CatalogName: "网络接入", Name: "办公网络接入", Description: "申请办公网络接入权限", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 2},
			{CatalogName: "域名申请", Name: "内部域名注册", Description: "注册内部系统域名", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 3},
			{CatalogName: "代码仓库", Name: "Git 仓库创建", Description: "申请创建新的 Git 代码仓库", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: false, EstimatedDays: 0},
			{CatalogName: "测试环境", Name: "测试环境申请", Description: "申请预发布测试环境", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 2},
			{CatalogName: "漏洞扫描", Name: "Web 漏洞扫描", Description: "申请 Web 应用安全漏洞扫描", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 1},
			{CatalogName: "渗透测试", Name: "安全渗透测试", Description: "申请系统安全渗透测试", BusinessSubType: "service_request", ProcessDefinitionKey: "service_request_flow", RequiresApproval: true, EstimatedDays: 5},
		},
		ApprovalWorkflows: []ApprovalWorkflowSeed{
			{Name: "P0/P1事件审批", Desc: "紧急和高优先级事件需要主管审批", TicketType: "incident", Priority: "urgent,high", Nodes: []map[string]interface{}{{"type": "approval", "name": "主管审批", "approver_type": "manager", "timeout": 60}}},
			{Name: "变更审批", Desc: "所有变更请求需要多级审批", TicketType: "change", Priority: "", Nodes: []map[string]interface{}{{"type": "approval", "name": "技术审批", "approver_type": "role", "role": "engineer", "timeout": 240}, {"type": "approval", "name": "经理审批", "approver_type": "role", "role": "manager", "timeout": 480}}},
			{Name: "服务请求审批", Desc: "高价值服务请求需要审批", TicketType: "service_request", Priority: "high", Nodes: []map[string]interface{}{{"type": "approval", "name": "服务审批", "approver_type": "manager", "timeout": 120}}},
		},
		// 工单聚合只承载 ticket 域流程：这里的 incident/problem/change/service_request
		// 是工单的 type 取值，不是 incident/problem/change 领域的单据。外域流程的服务任务
		// 按 incident_id/change_id 等变量写库，工单聚合没有这些变量，会读到 0 后死信。
		ProcessBindings: []ProcessBindingSeed{
			{BusinessType: "ticket", BusinessSubType: "incident", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
			{BusinessType: "ticket", BusinessSubType: "problem", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
			{BusinessType: "ticket", BusinessSubType: "change", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
			{BusinessType: "ticket", BusinessSubType: "service_request", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
			{BusinessType: "ticket", BusinessSubType: "improvement", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
			{BusinessType: "ticket", ProcessDefinitionKey: "ticket_general_flow", IsDefault: true},
		},
		TicketViews: []TicketViewSeed{
			{Name: "我的待办工单", Desc: "分配给我的未关闭工单", IsShared: false, Columns: []string{"id", "title", "priority", "status", "assignee", "created_at"}},
			{Name: "我创建的工单", Desc: "我提交的工单", IsShared: false, Columns: []string{"id", "title", "priority", "status", "assignee", "created_at"}},
			{Name: "紧急工单", Desc: "紧急和高优先级工单", IsShared: true, Columns: []string{"id", "title", "priority", "status", "assignee", "created_at"}},
			{Name: "未分配工单", Desc: "尚未分配的工单", IsShared: true, Columns: []string{"id", "title", "priority", "status", "creator", "created_at"}},
			{Name: "已关闭工单", Desc: "已完成的工单", IsShared: false, Columns: []string{"id", "title", "priority", "status", "assignee", "closed_at"}},
		},
	}
}

// SeedAll runs all seeding operations.
//
// It is the legacy dev/test convenience: a failing step is logged and the run
// continues. Production initialization uses the audited component DAG, where
// every step propagates its error and the whole component rolls back.
func (s *Seeder) SeedAll(ctx context.Context) {
	attempt := func(step string, fn func(context.Context) error) {
		if err := fn(ctx); err != nil {
			s.sugar.Errorw("seed step failed", "step", step, "error", err)
		}
	}
	// 首先确保 default 租户存在
	s.seedDefaultTenant(ctx)
	attempt("departments", s.seedDepartments)
	attempt("teams", s.seedTeams)
	s.seedRoles(ctx)
	s.seedGroups(ctx)               // 按 config.Groups 建基线组，供审批 candidateGroups 解析
	s.MigrateUserRolesBackfill(ctx) // 回填 user_roles 边
	s.seedPermissions(ctx)          // 初始化权限
	s.seedMenus(ctx)                // 初始化菜单
	if err := s.seedAdmin(ctx); err != nil {
		s.sugar.Warnw("seed admin failed", "error", err)
	}
	// 使用配置的初始化数据
	attempt("sla-definitions", s.seedSLADefinitions)
	s.seedSLAPolicies(ctx)
	attempt("sla-alert-rules", s.seedSLAAlertRules)
	attempt("approval-workflows", s.seedApprovalWorkflows)
	s.seedProcessBindings(ctx)
	attempt("bpmn-workflows", s.seedBPMNWorkflows)
	attempt("workflow-templates", s.seedWorkflowTemplates)
	attempt("ticket-views", s.seedTicketViews)
	attempt("service-catalog", s.seedServiceCatalog)
	attempt("service-catalog-items", s.seedServiceCatalogItems)
	attempt("ticket-types", s.seedTicketTypes)               // 初始化工单类型
	attempt("ci-types", s.seedCITypes)                       // 初始化CI类型
	attempt("cloud-service-types", s.seedCloudServiceTypes)  // 云服务类型：发现执行器按 provider+serviceCode 查这张表
	attempt("incident-categories", s.seedIncidentCategories) // 初始化事件分类
	attempt("standard-changes", s.seedStandardChanges)       // 初始化标准变更模板
	attempt("ticket-tags", s.seedTicketTags)                 // 初始化标签
	attempt("marketplace-items", s.seedMarketplaceItems)     // 市场页依赖这份内置商品目录
	s.seedMenuAndPermissionFixes(ctx)                        // 修复：更新菜单路径和补充缺失权限
	s.seedRolePermissions(ctx)                               // 为角色分配权限
	s.seedBusinessRecords(ctx)                               // 演示业务记录：仅当种子配置包含 Incidents/Problems/Changes/KnowledgeArticles 时生效
}

// SeedProduction applies product defaults and then verifies the minimum
// production invariants. Individual legacy seed helpers log and continue on
// conflict; this fail-closed verification prevents bootstrap from reporting
// success when a required tenant, identity, RBAC, menu, or product template
// was only partially initialized.
func (s *Seeder) SeedProduction(ctx context.Context) error {
	s.SeedAll(ctx)
	return s.VerifyProduction(ctx)
}

// VerifyProduction checks the complete managed baseline without writing data.
func (s *Seeder) VerifyProduction(ctx context.Context) error {
	rootTenant, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("verify baseline tenant: %w", err)
	}

	checks := []struct {
		name  string
		exist func() (bool, error)
	}{
		{
			name: "administrator",
			exist: func() (bool, error) {
				return s.client.User.Query().
					Where(user.UsernameEQ("admin"), user.TenantIDEQ(rootTenant.ID)).
					Exist(ctx)
			},
		},
		{
			name: "roles",
			exist: func() (bool, error) {
				for _, expected := range s.config.Roles {
					exists, err := s.client.Role.Query().
						Where(role.CodeEQ(expected.Code), role.TenantIDEQ(rootTenant.ID)).
						Exist(ctx)
					if err != nil || !exists {
						return exists, err
					}
				}
				return len(s.config.Roles) > 0, nil
			},
		},
		{
			name: "permissions",
			exist: func() (bool, error) {
				count, err := s.client.Permission.Query().
					Where(
						permission.TenantIDEQ(rootTenant.ID),
						permission.CodeIn(s.expectedPermissions...),
					).
					Count(ctx)
				return count == len(s.expectedPermissions) && count > 0, err
			},
		},
		{
			name: "role permission bindings",
			exist: func() (bool, error) {
				roleCodes := make([]string, 0, len(s.config.Roles))
				for _, expected := range s.config.Roles {
					roleCodes = append(roleCodes, expected.Code)
				}
				roles, err := s.client.Role.Query().
					Where(role.TenantIDEQ(rootTenant.ID), role.CodeIn(roleCodes...)).
					All(ctx)
				if err != nil {
					return false, err
				}
				for _, seededRole := range roles {
					expectedCodes, managed := s.expectedRolePermissions[seededRole.Code]
					if !managed {
						continue
					}
					bindings, err := s.client.RolePermission.Query().
						Where(
							rolepermission.TenantIDEQ(rootTenant.ID),
							rolepermission.RoleIDEQ(seededRole.ID),
						).
						All(ctx)
					if err != nil {
						return false, err
					}
					actualCodes := make(map[string]struct{}, len(bindings))
					for _, binding := range bindings {
						p, err := s.client.Permission.Get(ctx, binding.PermissionID)
						if err != nil {
							return false, err
						}
						actualCodes[p.Code] = struct{}{}
					}
					if len(actualCodes) < len(expectedCodes) {
						return false, nil
					}
					for _, code := range expectedCodes {
						if _, ok := actualCodes[code]; !ok {
							return false, nil
						}
					}
				}
				return len(roles) > 0, nil
			},
		},
		{
			name: "menus",
			exist: func() (bool, error) {
				count, err := s.client.Menu.Query().
					Where(
						menu.TenantIDEQ(rootTenant.ID),
						menu.PathIn(s.expectedMenus...),
					).
					Count(ctx)
				return count == len(s.expectedMenus) && count > 0, err
			},
		},
		{
			name: "SLA definitions",
			exist: func() (bool, error) {
				return s.client.SLADefinition.Query().
					Where(sladefinition.TenantIDEQ(rootTenant.ID)).
					Exist(ctx)
			},
		},
		{
			name: "service catalog templates",
			exist: func() (bool, error) {
				return s.client.ServiceCatalog.Query().
					Where(servicecatalog.TenantIDEQ(rootTenant.ID)).
					Exist(ctx)
			},
		},
		{
			name: "standard change templates",
			exist: func() (bool, error) {
				return s.client.StandardChange.Query().
					Where(standardchange.TenantIDEQ(rootTenant.ID)).
					Exist(ctx)
			},
		},
	}

	for _, check := range checks {
		exists, err := check.exist()
		if err != nil {
			return fmt.Errorf("verify %s: %w", check.name, err)
		}
		if !exists {
			return fmt.Errorf("verify %s: required production seed is missing", check.name)
		}
	}
	return nil
}

// seedDefaultTenant ensures default tenant exists
func (s *Seeder) seedDefaultTenant(ctx context.Context) *ent.Tenant {
	rootType := tenantmode.TenantTypeInternal
	rootName := "Default Tenant"
	rootDomain := "localhost"

	switch s.deploymentMode() {
	case tenantmode.DeploymentModeSaaS:
		rootName = "SaaS Platform Tenant"
	case tenantmode.DeploymentModeSaaSMSP:
		rootType = tenantmode.TenantTypeMSPProvider
		rootName = "MSP Provider Tenant"
	}

	existing, err := s.client.Tenant.Query().Where(tenant.CodeEQ(platformTenantCode)).First(ctx)
	if err == nil && existing != nil {
		// 初始化重放/服务重启不得覆盖运维已修改的平台租户配置。
		// name/domain/type/billingEnabled 均可由 PUT /api/v1/tenants/:id 修改
		// （dto.UpdateTenantRequest），属于"管理员自定义配置"。旧实现无条件把这些
		// 字段改回基线值，导致运维配置的域名、租户类型、计费开关在下次启动被静默
		// 重置（违反"初始化脚本不得覆盖客户配置"的基线治理约束）。
		//
		// status 例外：系统默认租户不允许被锁定（handler.blockIfLockingSystemTenant），
		// 保持 active 是自愈语义而非覆盖客户配置，予以保留。
		updated, updateErr := existing.Update().
			SetStatus("active").
			SetUpdatedAt(time.Now()).
			Save(ctx)
		if updateErr == nil {
			existing = updated
		}
		s.sugar.Infow("default tenant already exists, operator config preserved", "tenant_id", existing.ID)
		return existing
	}

	defaultTenant, err := s.client.Tenant.Create().
		SetName(rootName).
		SetCode("default").
		SetDomain(rootDomain).
		SetStatus("active").
		SetType(tenant.Type(rootType)).
		SetBillingEnabled(true).
		SetCurrency("CNY").
		SetServiceTier("enterprise").
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.sugar.Warnw("failed to create default tenant", "error", err)
		return nil
	}
	s.sugar.Infow("default tenant created", "tenant_id", defaultTenant.ID)
	return defaultTenant
}

func (s *Seeder) deploymentMode() string {
	if s.appConfig == nil || s.appConfig.Deployment.Mode == "" {
		return tenantmode.DeploymentModePrivate
	}
	return s.appConfig.Deployment.Mode
}

func nilIfEmpty(value string) *string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return &value
}

func (s *Seeder) seedAdmin(ctx context.Context) error {
	t, err := s.client.Tenant.Query().Where(tenant.CodeEQ(platformTenantCode)).First(ctx)
	if err != nil {
		return fmt.Errorf("seed admin: load default tenant: %w", err)
	}
	existing, err := s.client.User.Query().Where(user.UsernameEQ("admin"), user.TenantIDEQ(t.ID)).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return fmt.Errorf("seed admin: query existing admin: %w", err)
	}
	if existing != nil {
		s.sugar.Infow("seed admin already exists; credentials preserved", "username", "admin")
		return nil
	}

	bootstrapEnabled := os.Getenv("BOOTSTRAP_TOKEN_ENABLED") == "1"
	if bootstrapEnabled {
		s.sugar.Infow("bootstrap mode enabled; use initialize CLI to generate token and create admin")
		return nil
	}

	adminPassword := os.Getenv("ADMIN_PASSWORD")
	if adminPassword == "" {
		return fmt.Errorf("seed admin: ADMIN_PASSWORD env var is required for platform bootstrap")
	}
	if credential.IsWeakAdminPassword(adminPassword) {
		return fmt.Errorf("seed admin: ADMIN_PASSWORD matches a known weak default; set a strong unique password")
	}
	if credential.IsShortAdminPassword(adminPassword) {
		return fmt.Errorf("seed admin: ADMIN_PASSWORD below minimum length %d (got %d)", credential.MinAdminPasswordLength, len(adminPassword))
	}
	passHash, bcryptErr := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.DefaultCost)
	if bcryptErr != nil {
		return fmt.Errorf("seed admin: generate bcrypt hash: %w", bcryptErr)
	}

	if _, err := s.client.User.Create().
		SetUsername("admin").
		SetRole("super_admin").
		SetPasswordHash(string(passHash)).
		SetEmail("admin@example.com").
		SetName("系统管理员").
		SetDepartment("IT部门").
		SetActive(true).
		SetTenantID(t.ID).
		Save(ctx); err != nil {
		return fmt.Errorf("seed admin: create admin user: %w", err)
	}
	s.sugar.Infow("seed admin created", "username", "admin")
	return nil
}

// seedDepartments reconciles the configured organization tree per item:
// missing departments are created and a missing parent link is backfilled,
// so an already-installed tenant can be repaired without a wipe. Existing
// names, descriptions and parent links are never overwritten, which keeps
// customer edits intact.
func (s *Seeder) seedDepartments(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("departments tenant: %w", err)
	}
	if len(s.config.Departments) == 0 {
		return fmt.Errorf("departments baseline is empty")
	}

	idsByCode := make(map[string]int, len(s.config.Departments))
	created := 0
	for _, d := range s.config.Departments {
		existing, err := s.client.Department.Query().
			Where(department.TenantIDEQ(t.ID), department.CodeEQ(d.Code), department.DeletedAtIsNil()).
			First(ctx)
		switch {
		case ent.IsNotFound(err):
			saved, err := s.client.Department.Create().
				SetName(d.Name).
				SetCode(d.Code).
				SetDescription(d.Desc).
				SetTenantID(t.ID).
				Save(ctx)
			if err != nil {
				return fmt.Errorf("seed department %s: %w", d.Code, err)
			}
			idsByCode[d.Code] = saved.ID
			created++
		case err != nil:
			return fmt.Errorf("query department %s: %w", d.Code, err)
		default:
			idsByCode[d.Code] = existing.ID
		}
	}

	repaired := 0
	for _, d := range s.config.Departments {
		if d.ParentCode == "" {
			continue
		}
		existing, err := s.client.Department.Query().
			Where(department.TenantIDEQ(t.ID), department.CodeEQ(d.Code), department.DeletedAtIsNil()).
			Only(ctx)
		if err != nil {
			return fmt.Errorf("reload department %s: %w", d.Code, err)
		}
		if existing.ParentID != 0 {
			continue
		}
		parentID, ok := idsByCode[d.ParentCode]
		if !ok {
			return fmt.Errorf("department %s references unknown parent_code %s", d.Code, d.ParentCode)
		}
		if parentID == existing.ID {
			return fmt.Errorf("department %s cannot be its own parent", d.Code)
		}
		if _, err := s.client.Department.UpdateOneID(existing.ID).SetParentID(parentID).Save(ctx); err != nil {
			return fmt.Errorf("link department %s to parent %s: %w", d.Code, d.ParentCode, err)
		}
		repaired++
	}
	s.sugar.Infow("departments reconciled", "created", created, "parent_links_set", repaired, "total", len(s.config.Departments))
	return nil
}

// seedTeams reconciles the team baseline per tenant and per code. A global
// "any row exists" guard would skip every tenant that owns a partial set, which
// blocks forward-fixing an already-installed environment.
func (s *Seeder) seedTeams(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("teams tenant: %w", err)
	}

	created := 0
	for _, spec := range s.config.Teams {
		code := teamCode(spec)
		exists, err := s.client.Team.Query().
			Where(team.TenantIDEQ(t.ID), team.CodeEQ(code), team.DeletedAtIsNil()).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check team %s: %w", code, err)
		}
		if exists {
			continue
		}
		if _, err := s.client.Team.Create().
			SetName(spec.Name).
			SetCode(code).
			SetDescription(spec.Description).
			SetStatus("active").
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			return fmt.Errorf("seed team %s: %w", code, err)
		}
		created++
	}
	s.sugar.Infow("teams reconciled", "created", created, "total", len(s.config.Teams), "tenant_id", t.ID)
	return nil
}

// teamCode resolves a team's stable key the same way for seeding and tests:
// code fields live in user-supplied manifests, so the fallback must be a single
// shared rule instead of two drifting copies.
func teamCode(spec TeamSeed) string {
	if spec.Code != "" {
		return spec.Code
	}
	return strings.ToLower(strings.ReplaceAll(spec.Name, " ", "-"))
}

// BuiltinGroups 返回内置审批组种子。
// 组名是 BPMN candidateGroups / assignee_type(group) 的查询键，
// 见 ExpandGroupsToUsers 与 resolveLegacyApprovalAssignee。
func BuiltinGroups() []GroupSeed {
	return []GroupSeed{
		{Name: "approvers-l1", Description: "一线审批组：从 agent 角色人员中拉人组成"},
		{Name: "approvers-l2", Description: "二线审批组：从 technician / it_admin 角色人员中拉人组成"},
		{Name: "approvers-l3", Description: "三线审批组：从 it_admin / security_admin 角色人员中拉人组成"},
		{Name: "approvers-managers", Description: "管理审批组：从 manager 角色人员中拉人组成"},
		{Name: "approvers-security", Description: "安全审批组：从 security_admin 角色人员中拉人组成"},
		{Name: "approvers-change", Description: "变更审批组：从 change_manager / manager 角色人员中拉人组成（变更委员会）"},
	}
}

// seedGroups 审批组种子：新装环境 groups 表为空时 candidateGroups 解析为空候选集，
// 任务无人可见。组名以 approvers- 前缀避开全部角色 code，
// 防止「同名组优先」语义下空组挡住角色回退。幂等：组已存在则跳过，不覆盖描述。
func (s *Seeder) seedGroups(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip groups seed", "error", err)
		return
	}

	var created, updated int
	for _, gs := range s.config.Groups {
		existing, err := s.client.Group.Query().
			Where(group.NameEQ(gs.Name), group.TenantIDEQ(t.ID)).
			Only(ctx)
		if ent.IsNotFound(err) {
			if _, err := s.client.Group.Create().
				SetName(gs.Name).
				SetDescription(gs.Description).
				SetTenantID(t.ID).
				Save(ctx); err != nil {
				s.sugar.Warnw("seed group failed", "error", err, "name", gs.Name)
				continue
			}
			created++
			continue
		}
		if err != nil {
			s.sugar.Warnw("check existing group failed", "error", err, "name", gs.Name)
			continue
		}
		if existing.Description != gs.Description {
			if _, err := s.client.Group.UpdateOne(existing).
				SetDescription(gs.Description).
				Save(ctx); err != nil {
				s.sugar.Warnw("update group description failed", "error", err, "name", gs.Name)
				continue
			}
			updated++
		}
	}
	if created > 0 || updated > 0 {
		s.sugar.Infow("groups seeded", "created", created, "updated", updated, "total", len(s.config.Groups))
	} else {
		s.sugar.Infow("groups already seeded")
	}
}

// BuiltinRoles 返回 users.role 主角色词表（domain/role.All）的内置角色种子。
// 契约：users.role 枚举值必须都能在 roles 表找到对应实体——
// MigrateUserRolesBackfill 与按角色解析审批人（M2M 边）都依赖这一点。
// ITIL 实践角色与 MSP 协作角色由 PracticeRoles 提供，只通过 user_roles 边叠加。
func BuiltinRoles() []RoleSeed {
	return []RoleSeed{
		{Code: domainrole.SuperAdmin, Name: "超级管理员", Description: "全部权限，跨租户引导", IsSystem: true},
		{Code: domainrole.Admin, Name: "租户管理员", Description: "租户内业务与配置全量管理", IsSystem: true},
		{Code: domainrole.SysAdmin, Name: "系统管理员", Description: "等保三员①：系统与集成运维", IsSystem: true},
		{Code: domainrole.SecurityAdmin, Name: "安全管理员", Description: "等保三员②：安全策略与合规，L3 审批人", IsSystem: true},
		{Code: domainrole.AuditAdmin, Name: "安全审计员", Description: "等保三员③：全域只读与审计轨迹", IsSystem: true},
		{Code: domainrole.ITAdmin, Name: "IT管理员", Description: "ITIL 流程运营，L2 审批人", IsSystem: true},
		{Code: domainrole.Manager, Name: "部门经理", Description: "部门审批与 L1 审批人", IsSystem: true},
		{Code: domainrole.Agent, Name: "服务台坐席", Description: "一线支持与工单处理", IsSystem: true},
		{Code: domainrole.Technician, Name: "技术员", Description: "二线技术处理", IsSystem: true},
		{Code: domainrole.EndUser, Name: "最终用户", Description: "服务请求与查看本人工单", IsSystem: true},
	}
}

// PracticeRoles 返回 ITIL 实践角色与 MSP 协作角色种子：通过 user_roles 边叠加，
// 不进入 users.role 主角色枚举（词表见 domain/role.Practice 与 domain/role.MSP）。
// is_system=false 是有意的：租户可按需增删这些协作身份，但内置主角色受保护。
func PracticeRoles() []RoleSeed {
	return []RoleSeed{
		{Code: domainrole.ChangeManager, Name: "变更经理", Description: "变更生命周期、CAB 与发布联动", IsSystem: false},
		{Code: domainrole.ProblemManager, Name: "问题经理", Description: "根因分析、已知错误与变通方案", IsSystem: false},
		{Code: domainrole.KnowledgeManager, Name: "知识管理员", Description: "知识文章生命周期与评审发布", IsSystem: false},
		{Code: domainrole.CmdbAdmin, Name: "配置管理员", Description: "CI 类型/实例/关系与对账", IsSystem: false},
		{Code: domainrole.ServiceCatalogAdmin, Name: "服务目录管理员", Description: "服务目录、请求模板与工单模板配置", IsSystem: false},
		{Code: domainrole.MspViewer, Name: "MSP查看者", Description: "MSP 客户工单只读协作", IsSystem: false},
		{Code: domainrole.MspTech, Name: "MSP技术员", Description: "MSP 派单处理协作", IsSystem: false},
		{Code: domainrole.MspSpecialist, Name: "MSP专家", Description: "MSP 专家级处理与客户维护", IsSystem: false},
		{Code: domainrole.MspManager, Name: "MSP经理", Description: "MSP 交付与资源分配管理", IsSystem: false},
		{Code: domainrole.MspAdmin, Name: "MSP管理员", Description: "MSP 全量协作管理", IsSystem: false},
	}
}

// reconcileRolesIDSequence 把 roles_id_seq 对齐到 max(roles.id)。
// 20260501_enable_rbac_from_db.sql 以显式 id(100-112) 插入平台内置角色但不推进
// 序列；串行分配追上 100（第 4 个引导租户之后）即撞 roles_pkey，且 PostgreSQL
// 序列不随事务回滚，重试永远停在同一个冲突值上，租户引导随之死信。SQLite 按
// max(rowid)+1 分配，不存在该缺陷类，因此仅在 Postgres 方言执行。幂等：每次
// 种子/租户引导都会重新对齐，同时修复已脱序的存量库。
func (s *Seeder) reconcileRolesIDSequence(ctx context.Context) {
	if s.sqlDriver == nil || s.sqlDriver.Dialect() != dialect.Postgres {
		return
	}
	if err := s.sqlDriver.Exec(ctx, `
		SELECT setval(
			pg_get_serial_sequence('roles', 'id'),
			GREATEST((SELECT COALESCE(MAX(id), 0) FROM roles), 1),
			true
		)`, []any{}, nil); err != nil {
		s.sugar.Warnw("reconcile roles_id_seq failed (non-fatal)", "error", err)
	}
}

func (s *Seeder) seedRoles(ctx context.Context) {
	s.reconcileRolesIDSequence(ctx)
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip roles seed", "error", err)
		return
	}

	// 内置主角色在前，ITIL/MSP 实践角色其次，config Roles 在后；按 code 去重，前者优先。
	merged := append(BuiltinRoles(), PracticeRoles()...)
	seen := make(map[string]bool, len(merged))
	for _, r := range merged {
		seen[r.Code] = true
	}
	for _, r := range s.config.Roles {
		if seen[r.Code] {
			continue
		}
		seen[r.Code] = true
		merged = append(merged, r)
	}

	for _, r := range merged {
		existing, err := s.client.Role.Query().
			Where(role.CodeEQ(r.Code), role.TenantIDEQ(t.ID)).
			Only(ctx)
		if err == nil {
			if _, err := existing.Update().
				SetName(r.Name).
				SetDescription(r.Description).
				SetIsSystem(r.IsSystem).
				Save(ctx); err != nil {
				s.sugar.Warnw("update role failed", "error", err, "code", r.Code)
			}
			continue
		}
		if !ent.IsNotFound(err) {
			s.sugar.Warnw("query role failed", "error", err, "code", r.Code)
			continue
		}
		if _, err := s.client.Role.Create().
			SetName(r.Name).
			SetCode(r.Code).
			SetDescription(r.Description).
			SetTenantID(t.ID).
			SetIsSystem(r.IsSystem).
			Save(ctx); err != nil {
			s.sugar.Warnw("seed role failed", "error", err, "name", r.Name)
		}
	}
	s.sugar.Infow("roles seeded", "count", len(merged), "builtin", len(BuiltinRoles()), "config", len(s.config.Roles))
}

// MigrateUserRolesBackfill 回填 user_roles 边。
// 问题：user.role 字段是单角色主角色，user_roles m2m 边用于多角色并集。
// 现网存量用户仅有 user.role，无 user_roles 记录，导致 RBACMiddleware
// 加载 WithRoles() 时 Edge.Roles 为空，多角色并集判定失效。
// 迁移：对所有 user.role 非空的用户，将对应 Role 实体写入 user_roles 边。
// 调用时机：在 seedRoles 之后、seedUsers 之前（或单独调用）。
func (s *Seeder) MigrateUserRolesBackfill(ctx context.Context) {
	// 查询所有用户及其 roles 边
	users, err := s.client.User.Query().
		WithRoles(). // 加载现有 roles 边
		All(ctx)
	if err != nil {
		s.sugar.Warnw("回填 user_roles 失败：查询用户错误", "error", err)
		return
	}

	backfilled := 0
	for _, u := range users {
		// 已有关联的 roles 边则跳过（避免覆盖）
		if len(u.Edges.Roles) > 0 {
			continue
		}
		// user.Role 为空则跳过（无需回填）
		if u.Role == "" {
			continue
		}

		// 根据 user.role 字段查找对应 Role 实体
		roleEntity, err := s.client.Role.Query().
			Where(role.CodeEQ(string(u.Role)), role.TenantIDEQ(u.TenantID)).
			Only(ctx)
		if err != nil {
			s.sugar.Warnw("回填 user_roles 失败：找不到角色实体",
				"user_id", u.ID, "role", u.Role, "tenant_id", u.TenantID, "error", err)
			continue
		}

		// 写入 user_roles 边（追加模式）
		if _, err := s.client.User.UpdateOne(u).
			AddRoles(roleEntity).
			Save(ctx); err != nil {
			s.sugar.Warnw("回填 user_roles 失败：写入错误",
				"user_id", u.ID, "role", u.Role, "error", err)
			continue
		}
		backfilled++
	}
	s.sugar.Infow("user_roles 边回填完成", "backfilled_count", backfilled)
}

// 以下是使用配置文件的初始化函数

// seedSLADefinitions 按条目补齐受管 SLA 定义：整批 skip 会让存量库永远补不上
// 清单新增条目。
func (s *Seeder) seedSLADefinitions(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("SLA definitions tenant: %w", err)
	}

	created := 0
	for _, sla := range s.config.SLADefinitions {
		exists, err := s.client.SLADefinition.Query().
			Where(sladefinition.TenantIDEQ(t.ID), sladefinition.NameEQ(sla.Name)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check SLA definition %s: %w", sla.Name, err)
		}
		if exists {
			continue
		}
		if _, err := s.client.SLADefinition.Create().
			SetName(sla.Name).
			SetDescription(sla.Description).
			SetServiceType(sla.ServiceType).
			SetPriority(sla.Priority).
			SetResponseTime(sla.ResponseTime).
			SetResolutionTime(sla.ResolutionTime).
			SetIsActive(true).
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			return fmt.Errorf("seed SLA definition %s: %w", sla.Name, err)
		}
		created++
	}
	s.sugar.Infow("SLA definitions reconciled", "created", created, "total", len(s.config.SLADefinitions), "tenant_id", t.ID)
	return nil
}

func (s *Seeder) seedSLAPolicies(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip SLA policies seed", "error", err)
		return
	}

	policies := s.config.SLAPolicies
	if len(policies) == 0 {
		policies = defaultSLAPolicySeeds()
		s.sugar.Warnw("SLA policies not found in seed config; using built-in defaults")
	}

	created := 0
	updated := 0
	for _, sla := range policies {
		existing, err := s.client.SLAPolicy.Query().
			Where(slapolicy.TenantIDEQ(t.ID), slapolicy.NameEQ(sla.Name)).
			First(ctx)
		if err == nil {
			_, err = existing.Update().
				SetDescription(sla.Description).
				SetPriority(sla.Priority).
				SetResponseTimeMinutes(sla.ResponseTimeMinutes).
				SetResolutionTimeMinutes(sla.ResolutionTimeMinutes).
				SetExcludeWeekends(sla.ExcludeWeekends).
				SetExcludeHolidays(sla.ExcludeHolidays).
				SetIsActive(sla.IsActive).
				SetPriorityScore(sla.PriorityScore).
				Save(ctx)
			if err != nil {
				s.sugar.Warnw("update SLA policy failed", "error", err, "name", sla.Name)
				continue
			}
			updated++
			continue
		}

		_, err = s.client.SLAPolicy.Create().
			SetName(sla.Name).
			SetDescription(sla.Description).
			SetPriority(sla.Priority).
			SetResponseTimeMinutes(sla.ResponseTimeMinutes).
			SetResolutionTimeMinutes(sla.ResolutionTimeMinutes).
			SetExcludeWeekends(sla.ExcludeWeekends).
			SetExcludeHolidays(sla.ExcludeHolidays).
			SetIsActive(sla.IsActive).
			SetPriorityScore(sla.PriorityScore).
			SetTenantID(t.ID).
			Save(ctx)
		if err != nil {
			s.sugar.Warnw("seed SLA policy failed", "error", err, "name", sla.Name)
			continue
		}
		created++
	}
	s.sugar.Infow("SLA policies ensured", "total", len(policies), "created", created, "updated", updated)
}

func defaultSLAPolicySeeds() []SLAPolicySeed {
	return []SLAPolicySeed{
		{
			Name:                  "默认P1事件SLA",
			Description:           "高优先级事件响应与解决策略",
			Priority:              "high",
			ResponseTimeMinutes:   30,
			ResolutionTimeMinutes: 240,
			ExcludeWeekends:       false,
			ExcludeHolidays:       false,
			IsActive:              true,
			PriorityScore:         90,
		},
		{
			Name:                  "默认P2事件SLA",
			Description:           "中优先级事件响应与解决策略",
			Priority:              "medium",
			ResponseTimeMinutes:   120,
			ResolutionTimeMinutes: 1440,
			ExcludeWeekends:       true,
			ExcludeHolidays:       true,
			IsActive:              true,
			PriorityScore:         60,
		},
		{
			Name:                  "默认服务请求SLA",
			Description:           "标准服务请求履约策略",
			Priority:              "low",
			ResponseTimeMinutes:   240,
			ResolutionTimeMinutes: 2880,
			ExcludeWeekends:       true,
			ExcludeHolidays:       true,
			IsActive:              true,
			PriorityScore:         30,
		},
	}
}

// seedSLAAlertRules derives the alert baseline from the tenant's actual SLA
// definitions instead of a hardcoded name list, so a seed config that renames
// or replaces SLA definitions cannot silently produce zero rules. Idempotent
// per definition: a definition that already owns rules is left untouched.
func (s *Seeder) seedSLAAlertRules(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("SLA alert rules tenant: %w", err)
	}

	slas, err := s.client.SLADefinition.Query().
		Where(sladefinition.TenantIDEQ(t.ID)).
		All(ctx)
	if err != nil {
		return fmt.Errorf("query SLA definitions: %w", err)
	}
	if len(slas) == 0 {
		return fmt.Errorf("no SLA definitions in default tenant; seed SLA definitions before alert rules")
	}

	created := 0
	for _, sla := range slas {
		existing, err := s.client.SLAAlertRule.Query().
			Where(slaalertrule.TenantIDEQ(t.ID), slaalertrule.SLADefinitionIDEQ(sla.ID)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check SLA alert rules for %s: %w", sla.Name, err)
		}
		if existing {
			continue
		}
		channels := []string{"email"}
		if sla.Priority == "urgent" {
			channels = append(channels, "sms")
		}
		rules := []struct {
			Name       string
			AlertLevel string
			Threshold  int
		}{
			{Name: sla.Name + "-响应告警", AlertLevel: "warning", Threshold: 50},
			{Name: sla.Name + "-解决告警", AlertLevel: "critical", Threshold: 80},
		}
		for _, rule := range rules {
			if _, err := s.client.SLAAlertRule.Create().
				SetName(rule.Name).
				SetSLADefinitionID(sla.ID).
				SetAlertLevel(rule.AlertLevel).
				SetThresholdPercentage(rule.Threshold).
				SetNotificationChannels(channels).
				SetEscalationEnabled(true).
				SetIsActive(true).
				SetTenantID(t.ID).
				Save(ctx); err != nil {
				return fmt.Errorf("seed SLA alert rule %s: %w", rule.Name, err)
			}
			created++
		}
	}
	s.sugar.Infow("SLA alert rules ensured", "created", created, "sla_definitions", len(slas))
	return nil
}

func (s *Seeder) seedApprovalWorkflows(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("approval workflows tenant: %w", err)
	}

	created := 0
	for _, wf := range s.config.ApprovalWorkflows {
		exists, err := s.client.ApprovalWorkflow.Query().
			Where(approvalworkflow.TenantIDEQ(t.ID), approvalworkflow.NameEQ(wf.Name)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check approval workflow %s: %w", wf.Name, err)
		}
		if exists {
			continue
		}
		if _, err := s.client.ApprovalWorkflow.Create().
			SetName(wf.Name).
			SetDescription(wf.Desc).
			SetTicketType(wf.TicketType).
			SetPriority(wf.Priority).
			SetNodes(wf.Nodes).
			SetIsActive(true).
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			return fmt.Errorf("seed approval workflow %s: %w", wf.Name, err)
		}
		created++
	}
	s.sugar.Infow("approval workflows reconciled", "created", created, "total", len(s.config.ApprovalWorkflows), "tenant_id", t.ID)
	return nil
}

func (s *Seeder) seedProcessBindings(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip process bindings seed", "error", err)
		return
	}

	for _, b := range s.config.ProcessBindings {
		subTypePredicate := processbinding.BusinessSubTypeEQ(b.BusinessSubType)
		if b.BusinessSubType == "" {
			subTypePredicate = processbinding.Or(
				processbinding.BusinessSubTypeEQ(""),
				processbinding.BusinessSubTypeIsNil(),
			)
		}
		existing, err := s.client.ProcessBinding.Query().Where(
			processbinding.TenantIDEQ(t.ID),
			processbinding.BusinessTypeEQ(b.BusinessType),
			subTypePredicate,
			processbinding.DepartmentIDEQ(0),
			processbinding.TeamIDEQ(0),
			processbinding.ScenarioEQ(""),
			processbinding.CategoryEQ(""),
			processbinding.IsActiveEQ(true),
		).First(ctx)
		if err == nil {
			_, err = existing.Update().
				SetProcessDefinitionKey(b.ProcessDefinitionKey).
				SetIsDefault(b.IsDefault).
				Save(ctx)
			if err != nil {
				s.sugar.Warnw("reconcile process binding failed", "error", err, "business_type", b.BusinessType)
			}
			continue
		}
		if !ent.IsNotFound(err) {
			s.sugar.Warnw("query process binding failed", "error", err, "business_type", b.BusinessType)
			continue
		}
		_, err = s.client.ProcessBinding.Create().
			SetBusinessType(b.BusinessType).
			SetNillableBusinessSubType(nilIfEmpty(b.BusinessSubType)).
			SetProcessDefinitionKey(b.ProcessDefinitionKey).
			SetIsDefault(b.IsDefault).
			SetIsActive(true).
			SetTenantID(t.ID).
			Save(ctx)
		if err != nil {
			s.sugar.Warnw("seed process binding failed", "error", err, "business_type", b.BusinessType)
		}
	}
	s.sugar.Infow("process bindings seeded", "count", len(s.config.ProcessBindings))
}

// seedBPMNWorkflows 部署BPMN工作流模板
func (s *Seeder) seedBPMNWorkflows(ctx context.Context) error {
	if s.config == nil || !s.config.SeedWorkflows {
		s.sugar.Infow("workflow seeding is disabled in config")
		return nil
	}
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("BPMN workflows tenant: %w", err)
	}
	templates, err := s.bpmnTemplateService.LoadAndDeployTemplates(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("deploy BPMN templates: %w", err)
	}
	s.sugar.Infow("BPMN workflows seeded", "count", len(templates))
	return nil
}

// seedWorkflowTemplates 初始化工作流模板目录（workflow_templates 表）
func (s *Seeder) seedWorkflowTemplates(ctx context.Context) error {
	if s.sqlDriver == nil {
		return fmt.Errorf("workflow template SQL driver is required")
	}
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("workflow templates tenant: %w", err)
	}
	tenantID := t.ID
	creator, err := s.baselineCreator(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("workflow templates creator: %w", err)
	}
	createdBy := creator.ID

	for _, tpl := range workflowTemplateDefinitions() {
		bpmnXML, err := fs.ReadFile(seedWorkflowTemplateFS, tpl.bpmnFile)
		if err != nil {
			return fmt.Errorf("read workflow template %s: %w", tpl.key, err)
		}
		rows := &entsql.Rows{}
		if err := s.sqlDriver.Query(ctx, "SELECT COUNT(*) FROM workflow_templates WHERE tenant_id=$1 AND key=$2", []any{tenantID, tpl.key}, rows); err != nil {
			return fmt.Errorf("query workflow template %s: %w", tpl.key, err)
		}
		count, err := entsql.ScanInt(rows)
		closeErr := rows.Close()
		if err != nil {
			return fmt.Errorf("scan workflow template %s: %w", tpl.key, err)
		}
		if closeErr != nil {
			return closeErr
		}
		encoded, err := json.Marshal(string(bpmnXML))
		if err != nil {
			return err
		}
		if count > 0 {
			// Preserve tenant-edited BPMN; repair only legacy placeholders without diagram coordinates.
			err = s.sqlDriver.Exec(ctx,
				`UPDATE workflow_templates SET bpmn_xml=$1,updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$2 AND key=$3 AND CAST(bpmn_xml AS TEXT) NOT LIKE '%BPMNDiagram%'`,
				[]any{string(encoded), tenantID, tpl.key}, nil)
		} else {
			err = s.sqlDriver.Exec(ctx,
				`INSERT INTO workflow_templates (key,name,description,domain,form_schema,approval_policy,ontology_bindings,sla_config,bpmn_xml,version,status,is_public,tenant_id,created_by,created_at,updated_at) VALUES ($1,$2,$3,$4,'{}','{}','{}','{}',$5,'1.0.0','published',true,$6,$7,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
				[]any{tpl.key, tpl.name, tpl.desc, tpl.domain, string(encoded), tenantID, createdBy}, nil)
		}
		if err != nil {
			return fmt.Errorf("write workflow template %s: %w", tpl.key, err)
		}
	}
	s.sugar.Infow("workflow templates seeded", "count", len(workflowTemplateDefinitions()))
	return nil
}

func (s *Seeder) seedTicketViews(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("ticket views tenant: %w", err)
	}

	admin, err := s.client.User.Query().Where(user.UsernameEQ("admin"), user.TenantIDEQ(t.ID)).First(ctx)
	if err != nil {
		s.sugar.Warnw("admin user not found; skip ticket views seed", "tenant_id", t.ID)
		return nil
	}

	created := 0
	for _, v := range s.config.TicketViews {
		exists, err := s.client.TicketView.Query().
			Where(ticketview.TenantIDEQ(t.ID), ticketview.NameEQ(v.Name)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check ticket view %s: %w", v.Name, err)
		}
		if exists {
			continue
		}

		filters := map[string]interface{}{}
		if v.Name == "我的待办工单" {
			filters = map[string]interface{}{"assignee_id": admin.ID, "status": []string{"open", "in_progress", "pending"}}
		} else if v.Name == "我创建的工单" {
			filters = map[string]interface{}{"creator_id": admin.ID}
		} else if v.Name == "紧急工单" {
			filters = map[string]interface{}{"priority": []string{"urgent", "high"}}
		} else if v.Name == "未分配工单" {
			filters = map[string]interface{}{"assignee_id": nil, "status": []string{"open"}}
		} else if v.Name == "已关闭工单" {
			filters = map[string]interface{}{"status": []string{"closed", "resolved"}}
		}

		if _, err := s.client.TicketView.Create().
			SetName(v.Name).
			SetDescription(v.Desc).
			SetFilters(filters).
			SetColumns(v.Columns).
			SetIsShared(v.IsShared).
			SetCreatedBy(admin.ID).
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			return fmt.Errorf("seed ticket view %s: %w", v.Name, err)
		}
		created++
	}
	s.sugar.Infow("ticket views reconciled", "created", created, "total", len(s.config.TicketViews), "tenant_id", t.ID)
	return nil
}

// seedPermissions 初始化系统权限
// permissionDefinitions 返回权限定义种子清单（Permission 权威表的码空间）。
// 定义已抽到 internal/authz.Definitions()，本函数为 shim。
// 守卫：pkg/seeder/role_permission_guard_test.go 锁定 builtinRolePermissionCodes() 引用的码必须都在此清单中。
// AllDefinedPermissionCodes 返回权限码权威源（authz.Definitions）的全部码。
//
// 供 CI 守卫测试校验「路由声明的 (resource, action) ⊆ 码空间」：
// checkPermissionMatch 只做精确匹配，路由引用了码空间不存在的码时，
// 该路由对除 super_admin 外的所有角色永久 403。
func AllDefinedPermissionCodes() []string {
	defs := permissionDefinitions()
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.Code)
	}
	return out
}

// permissionDef 类型别名指向 catalog 的 PermissionDef（保持下游代码兼容）。
type permissionDef = authz.PermissionDef

// permissionDefinitions shim：实际定义已迁到 internal/authz.Definitions()。
// 保留本函数仅为 seeder 内部 seedPermissions 调用方最小改动。
func permissionDefinitions() []permissionDef {
	return authz.Definitions()
}

// builtinRolePermissionCodes shim：实际权威源已迁到 internal/authz.BuiltinRolePermissionCodes()。
// 保留本函数仅为 role_permission_guard_test 等校验位点最小改动。
func builtinRolePermissionCodes() map[string][]string {
	return authz.BuiltinRolePermissionCodes()
}

func (s *Seeder) seedPermissions(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip permissions seed", "error", err)
		return
	}

	// 定义所有权限。permissionDefinitions() 只在**初始化**时读一次；
	// 运行期真源是 DB 里的 permissions 行（含版本化策略信封）。
	permissions := permissionDefinitions()

	created, migrated := 0, 0
	for _, p := range permissions {
		existing, err := s.client.Permission.Query().
			Where(permission.CodeEQ(p.Code), permission.TenantIDEQ(t.ID)).
			First(ctx)
		if err == nil {
			// 关键：已经是 v1 信封的行说明管理员在运行期配置过（或上次启动迁移过），
			// 重启绝不能覆盖 —— 否则「DB 运行期可配」被 seeder 每次启动冲掉。
			if authz.IsDefinitionEnvelope(existing.Description) {
				continue
			}
			// 存量纯文本描述：一次性升级为信封，人类描述原样保留，
			// 策略取派生初值（AllowedPrincipals=["human"]，即 AI 零权限）。
			policy := authz.DerivePolicy(p.Resource, p.Action)
			encoded, encErr := authz.EncodeDefinition(existing.Description, policy)
			if encErr != nil {
				s.sugar.Errorw("permission envelope encode failed", "code", p.Code, "error", encErr)
				continue
			}
			if _, err := existing.Update().
				SetResource(p.Resource).
				SetAction(p.Action).
				SetDescription(encoded).
				Save(ctx); err != nil {
				s.sugar.Warnw("permission envelope migration failed", "error", err, "code", p.Code)
				continue
			}
			migrated++
			continue
		}
		if !ent.IsNotFound(err) {
			s.sugar.Warnw("query permission failed", "error", err, "code", p.Code)
			continue
		}
		policy := authz.DerivePolicy(p.Resource, p.Action)
		encoded, encErr := authz.EncodeDefinition(p.Description, policy)
		if encErr != nil {
			s.sugar.Errorw("permission envelope encode failed", "code", p.Code, "error", encErr)
			continue
		}
		if _, err := s.client.Permission.Create().
			SetCode(p.Code).
			SetName(p.Name).
			SetResource(p.Resource).
			SetAction(p.Action).
			SetDescription(encoded).
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			s.sugar.Warnw("seed permission failed", "error", err, "code", p.Code)
			continue
		}
		created++
	}
	authz.Shared().Invalidate(t.ID)
	s.sugar.Infow("permissions ensured", "total", len(permissions),
		"created", created, "legacy_envelopes_migrated", migrated)
}

// menuDefinitions 委托到 pkg/menubaseline 的权威基线定义。
func menuDefinitions() []menuSpec {
	return menubaseline.MenuDefinitions()
}

// seedMenus 初始化系统菜单（层级化：父菜单在前，子菜单通过 parent_path 关联）。
func (s *Seeder) seedMenus(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip menus seed", "error", err)
		return
	}
	specs := menuDefinitions()

	// 第一遍：创建所有顶级菜单（ParentPath 为空）
	// 必须先保证父菜单有 ID，才能在第二遍反查创建子菜单
	for _, m := range specs {
		if m.ParentPath != "" {
			continue
		}
		s.upsertMenu(ctx, t.ID, m, nil)
	}

	// 第二遍：创建所有子菜单，按 ParentPath 在数据库中反查父菜单 ID
	for _, m := range specs {
		if m.ParentPath == "" {
			continue
		}
		parent, perr := s.client.Menu.Query().
			Where(menu.Path(m.ParentPath), menu.TenantIDEQ(t.ID)).
			Only(ctx)
		if perr != nil {
			s.sugar.Warnw("parent menu not found, skip child menu",
				"parent_path", m.ParentPath, "child_path", m.Path, "error", perr)
			continue
		}
		s.upsertMenu(ctx, t.ID, m, &parent.ID)
	}

	s.sugar.Infow("menus seeded (hierarchical)", "count", len(specs))
}

// upsertMenu 按 (tenant, path) 创建或更新菜单。
// 当 parentID 不为 nil 时写入父菜单关联。description 为空时更新不会清空数据库原值。
func (s *Seeder) upsertMenu(ctx context.Context, tenantID int, m menuSpec, parentID *int) {
	existing, err := s.client.Menu.Query().
		Where(menu.PathEQ(m.Path), menu.TenantIDEQ(tenantID)).
		Only(ctx)
	if err == nil {
		// Visibility and enablement are operator-owned: a tenant that hid a
		// managed menu must stay hidden across re-initialization. The manifest
		// only sets them when the row is created.
		updateBuilder := existing.Update().
			SetName(m.Name).
			SetIcon(m.Icon).
			SetSortOrder(m.SortOrder).
			SetPermissionCode(m.PermissionCode)
		if parentID != nil {
			updateBuilder = updateBuilder.SetParentID(*parentID)
		} else {
			updateBuilder = updateBuilder.ClearParentID()
		}
		if m.Description != "" {
			updateBuilder = updateBuilder.SetDescription(m.Description)
		}
		if _, uerr := updateBuilder.Save(ctx); uerr != nil {
			s.sugar.Warnw("update menu failed", "error", uerr, "path", m.Path)
		}
		return
	}
	if !ent.IsNotFound(err) {
		s.sugar.Warnw("query menu failed", "error", err, "path", m.Path)
		return
	}

	createBuilder := s.client.Menu.Create().
		SetName(m.Name).
		SetPath(m.Path).
		SetIcon(m.Icon).
		SetTenantID(tenantID).
		SetSortOrder(m.SortOrder).
		SetIsVisible(true).
		SetIsEnabled(true).
		SetPermissionCode(m.PermissionCode)
	if parentID != nil {
		createBuilder = createBuilder.SetParentID(*parentID)
	}
	if m.Description != "" {
		createBuilder = createBuilder.SetDescription(m.Description)
	}
	if _, cerr := createBuilder.Save(ctx); cerr != nil {
		s.sugar.Warnw("seed menu failed", "error", cerr, "name", m.Name)
	}
}

// seedMenuAndPermissionFixes 兼容历史菜单路径 & 补充缺失权限
//
// 仅保留两类职责：
//  1. 历史菜单路径迁移（/admin/sla → /admin/sla-definitions 等），避免旧租户升级后
//     出现重复 path 冲突。新的菜单种子已经包含正确路径，这里只负责把遗留数据迁移过去。
//  2. 补充标准权限列表之外的少量辅助权限（group/email intake 等），供 RBAC 兜底。
//
// 不再补录菜单本身：seedMenus 现在覆盖完整菜单树（含子菜单、parent_id 层级），
// 不需要在此处再追加缺失菜单条目。
func (s *Seeder) seedMenuAndPermissionFixes(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip fixes", "error", err)
		return
	}

	// 1. 修复菜单路径：迁移历史租户可能遗留的旧 path。
	//
	// 策略：所有列出的「旧路径」在当前的 seedMenus 规范中都不复存在。
	// 迁移采用 UPDATE 优先；若目标路径已被 seedMenus 新条目占位（说明 fresh seed 已在），
	// 则删除旧条目，避免 (tenant_id, path) 唯一键冲突。
	menuPathFixes := map[string]string{
		// —— 历史兼容（v1.0 → v1.1 早期重命名）——
		"/admin/sla":                "/admin/sla-definitions",
		"/admin/system":             "/admin/system-config",
		"/admin/tickets/assignment": "/admin/tickets/assignment-rules",
		"/admin/tickets/automation": "/admin/tickets/automation-rules",
		"/admin/ticket-types":       "/admin/ticket-categories",
		"/admin/sla-config":         "/workflow/sla",
		"/admin/escalation-matrix":  "/admin/escalation-matrices",
		"/sla-dashboard":            "/sla-monitor",
		// 菜单 path 与 Next.js App Router 对齐，否则点击 404。
		// 以下 16 条在存量数据中的 path 是错的：
		//   a) 11 条 xxx/list 子菜单：新版 specs 已删除这些冗余条目（顶级菜单点击即进入列表首页），
		//      因此把它们的 path UPDATE 到对应的模块根路径；若根路径已被顶级菜单占用，
		//      迁移循环会命中 dupCount>0 分支，直接删除旧条目。
		//   b) 5 条命名错误或独立路由缺失的子菜单项：UPDATE 到正确的、已在新版 specs 中存在的 path。
		"/service-requests/list":      "/service-requests",
		"/incidents/list":             "/incidents",
		"/problems/list":              "/problems",
		"/changes/list":               "/changes",
		"/knowledge/list":             "/knowledge",
		"/service-catalog/list":       "/service-catalog",
		"/assets/list":                "/assets",
		"/workflow/list":              "/workflow",
		"/ai/chat/list":               "/ai/chat",
		"/msp/list":                   "/msp",
		"/releases/list":              "/releases",
		"/admin/index":                "/admin",
		"/knowledge/articles/create":  "/knowledge/articles/new",
		"/sla/overview":               "/sla",
		"/email-intake/conversations": "/email-intake",
		"/knowledge/articles":         "/knowledge",
		// D34：客户主数据/值班排班迁出 /email-intake 技术路径，URL 与业务名对齐。
		// 新版 specs 已包含目标路径，存量数据走 dupCount>0 分支删除旧条目；
		// 旧 URL 由 next.config redirects 兜底跳转。
		"/email-intake/customers": "/customers",
		"/email-intake/contracts": "/support-contracts",
		"/email-intake/sources":   "/source-organizations",
		"/email-intake/on-call":   "/on-call",
		// 审批待办去重（2026-10-26）：/approvals/pending 只是 redirect 到 /approvals 的兼容壳，
		// 基线已删除该菜单；存量数据里它仍以顶级「待我审批」存在，会与新「我的待办」重复。
		// 目标 /approvals 一定存在 → 走 dupCount>0 分支删除旧条目。
		"/approvals/pending": "/approvals",
	}

	for oldPath, newPath := range menuPathFixes {
		// 目标 path 若已被 seedMenus 占位，直接删除旧条目，避免 unique 冲突
		dupCount, qerr := s.client.Menu.Query().
			Where(menu.Path(newPath), menu.TenantIDEQ(t.ID)).
			Count(ctx)
		if qerr != nil {
			s.sugar.Warnw("check menu path collision failed", "error", qerr, "new_path", newPath)
			continue
		}
		if dupCount > 0 {
			if _, derr := s.client.Menu.Delete().
				Where(menu.Path(oldPath), menu.TenantIDEQ(t.ID)).
				Exec(ctx); derr != nil {
				s.sugar.Warnw("remove legacy menu path failed", "error", derr, "old_path", oldPath)
			}
			continue
		}
		_, uerr := s.client.Menu.Update().
			Where(menu.Path(oldPath), menu.TenantIDEQ(t.ID)).
			SetPath(newPath).
			Save(ctx)
		if uerr != nil {
			s.sugar.Warnw("fix menu path failed", "error", uerr, "old_path", oldPath, "new_path", newPath)
		} else {
			s.sugar.Debugw("menu path fixed", "old_path", oldPath, "new_path", newPath)
		}
	}

	// 2. 补充缺失的权限（标准 RBAC 列表之外的兜底）
	missingPermissions := []struct {
		Code        string
		Name        string
		Resource    string
		Action      string
		Description string
	}{
		{"cmdb:read", "查看CMDB", "cmdb", "read", "查看配置项"},
		{"report:read", "查看报表", "report", "read", "查看报表"},
		{"group:read", "查看组", "groups", "read", "查看组列表和详情"},
		{"msp:read", "查看MSP", "msp", "read", "查看MSP状态和上下文"},
	}

	for _, p := range missingPermissions {
		existing, err := s.client.Permission.Query().
			Where(permission.Code(p.Code), permission.TenantIDEQ(t.ID)).
			Count(ctx)
		if err != nil {
			s.sugar.Warnw("check permission failed", "error", err, "code", p.Code)
			continue
		}
		if existing > 0 {
			continue
		}
		_, err = s.client.Permission.Create().
			SetCode(p.Code).
			SetName(p.Name).
			SetResource(p.Resource).
			SetAction(p.Action).
			SetDescription(p.Description).
			SetTenantID(t.ID).
			Save(ctx)
		if err != nil {
			s.sugar.Warnw("create missing permission failed", "error", err, "code", p.Code)
		} else {
			s.sugar.Infow("missing permission created", "code", p.Code)
		}
	}
}

// seedRolePermissions 为角色分配权限关联。
//
// 收敛契约：只增不减。播种只补齐内置码集缺失的授权行，
// 不再反向删除清单外的授权——运维手工热修在下一次播种后必须仍然存活；
// 唯一的收缩通道是显式退役清单（applyRetiredRolePermissions）。
// 码集权威源：internal/authz BuiltinRolePermissionCodes()；
// 守卫：pkg/seeder/role_permission_guard_test.go 锁定与 middleware.RolePermissions 的对齐。
func (s *Seeder) seedRolePermissions(ctx context.Context) {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		s.sugar.Warnw("baseline tenant not found; skip role permissions seed", "error", err)
		return
	}

	// 查询所有权限，构建 code -> id 映射
	perms, err := s.client.Permission.Query().Where(permission.TenantIDEQ(t.ID)).All(ctx)
	if err != nil {
		s.sugar.Warnw("query permissions failed; skip role permissions seed", "error", err)
		return
	}
	if len(perms) == 0 {
		s.sugar.Infow("no permissions found; skip role permissions seed")
		return
	}

	permByCode := make(map[string]int, len(perms))
	for _, p := range perms {
		permByCode[p.Code] = p.ID
	}

	rolePermissionMap := authz.BuiltinRolePermissionCodes()

	// 查询所有角色并为每个角色分配权限
	roles, err := s.client.Role.Query().Where(role.TenantIDEQ(t.ID)).All(ctx)
	if err != nil {
		s.sugar.Warnw("query roles failed; skip role permissions seed", "error", err)
		return
	}

	assigned := 0
	for _, r := range roles {
		codes, ok := rolePermissionMap[r.Code]
		if !ok {
			continue // 未定义的角色跳过
		}

		// 收集该角色应拥有的权限ID
		permIDs := make([]int, 0, len(codes))
		for _, code := range codes {
			if id, exists := permByCode[code]; exists {
				permIDs = append(permIDs, id)
			}
		}

		// 为角色添加权限（直接写入 role_permissions 联表）——只增不减：
		// 内置清单之外的既有授权（含运维手工热修）不得在播种时被撤销；
		// 收缩只允许走显式退役清单。
		created := 0
		for _, pid := range permIDs {
			exists, err := s.client.RolePermission.Query().
				Where(rolepermission.RoleID(r.ID), rolepermission.PermissionID(pid), rolepermission.TenantID(t.ID)).
				Exist(ctx)
			if err != nil {
				s.sugar.Warnw("check role-permission failed", "error", err, "role", r.Code, "permission_id", pid)
				continue
			}
			if exists {
				continue
			}
			_, err = s.client.RolePermission.Create().
				SetRoleID(r.ID).
				SetPermissionID(pid).
				SetTenantID(t.ID).
				Save(ctx)
			if err != nil {
				s.sugar.Warnw("create role-permission failed", "error", err, "role", r.Code, "permission_id", pid)
			} else {
				created++
			}
		}
		if created > 0 {
			s.sugar.Infow("role permissions ensured", "role", r.Code, "created", created)
			assigned++
		}

		s.applyRetiredRolePermissions(ctx, r, t.ID, permByCode)
	}
	s.sugar.Infow("role permissions seed completed", "roles_assigned", assigned)
}

// applyRetiredRolePermissions 删除显式退役清单内的授权行——「只增不减」契约下
// 播种器唯一的收缩通道。清单由 authz.RetiredRolePermissionCodes() 权威定义并经
// NewSeeder 注入；清单外的授权（无论来自内置码集演化还是运维手工热修）不受影响。
func (s *Seeder) applyRetiredRolePermissions(ctx context.Context, r *ent.Role, tenantID int, permByCode map[string]int) {
	retired, ok := s.retiredRolePermissions[r.Code]
	if !ok || len(retired) == 0 {
		return
	}
	retiredIDs := make([]int, 0, len(retired))
	for _, code := range retired {
		if id, exists := permByCode[code]; exists {
			retiredIDs = append(retiredIDs, id)
		}
	}
	if len(retiredIDs) == 0 {
		return
	}
	if _, err := s.client.RolePermission.Delete().
		Where(
			rolepermission.RoleIDEQ(r.ID),
			rolepermission.TenantIDEQ(tenantID),
			rolepermission.PermissionIDIn(retiredIDs...),
		).
		Exec(ctx); err != nil {
		s.sugar.Warnw("remove retired role permissions failed", "error", err, "role", r.Code)
		return
	}
	s.sugar.Infow("retired role permissions applied", "role", r.Code, "codes", retired)
}

func (s *Seeder) seedServiceCatalog(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("service catalog tenant: %w", err)
	}
	if len(s.config.ServiceCatalog) == 0 {
		return fmt.Errorf("service catalog baseline is empty")
	}

	created := 0
	for _, svc := range s.config.ServiceCatalog {
		exists, err := s.client.ServiceCatalog.Query().Where(
			servicecatalog.TenantIDEQ(t.ID),
			servicecatalog.NameEQ(svc.Name),
		).Exist(ctx)
		if err != nil {
			return fmt.Errorf("check service catalog %s: %w", svc.Name, err)
		}
		if exists {
			// Existing rows may contain tenant-owned customizations. Initialization
			// repairs missing managed templates but does not overwrite them.
			continue
		}
		_, err = s.client.ServiceCatalog.Create().
			SetName(svc.Name).
			SetDescription(svc.Description).
			SetCategory(svc.Category).
			SetServiceType(svc.ServiceType).
			SetRequiresApproval(svc.RequiresApproval).
			SetDeliveryTime(svc.DeliveryTime).
			SetStatus("enabled").
			SetIsActive(true).
			SetTenantID(t.ID).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("seed service catalog %s: %w", svc.Name, err)
		}
		created++
	}
	s.sugar.Infow("service catalog reconciled", "expected", len(s.config.ServiceCatalog), "created", created)
	return nil
}

// seedServiceCatalogItems refuses to skip an item whose parent catalog is
// missing: a silently dropped item is indistinguishable from a completed
// baseline, which is how the manifest drift went unnoticed.
func (s *Seeder) seedServiceCatalogItems(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("service catalog items tenant: %w", err)
	}
	if len(s.config.ServiceCatalogItems) == 0 {
		return fmt.Errorf("service catalog item baseline is empty")
	}

	catalogs, err := s.client.ServiceCatalog.Query().Where(
		servicecatalog.TenantIDEQ(t.ID),
	).All(ctx)
	if err != nil {
		return fmt.Errorf("query service catalogs: %w", err)
	}
	parentIDs := make(map[string]int, len(catalogs))
	for _, c := range catalogs {
		parentIDs[c.Name] = c.ID
	}

	created := 0
	for _, item := range s.config.ServiceCatalogItems {
		parentID, ok := parentIDs[item.CatalogName]
		if !ok {
			return fmt.Errorf("service catalog item %s references unknown catalog %s", item.Name, item.CatalogName)
		}

		exists, err := s.client.ServiceCatalogItem.Query().Where(
			servicecatalogitem.TenantIDEQ(t.ID),
			servicecatalogitem.CatalogIDEQ(parentID),
			servicecatalogitem.NameEQ(item.Name),
		).Exist(ctx)
		if err != nil {
			return fmt.Errorf("check service catalog item %s: %w", item.Name, err)
		}
		if exists {
			continue
		}

		builder := s.client.ServiceCatalogItem.Create().
			SetCatalogID(parentID).
			SetName(item.Name).
			SetDescription(item.Description).
			SetRequiresApproval(item.RequiresApproval).
			SetEstimatedDays(item.EstimatedDays).
			SetIsActive(true).
			SetTenantID(t.ID)
		if item.BusinessSubType != "" {
			builder = builder.SetBusinessSubType(item.BusinessSubType)
		}
		if item.ProcessDefinitionKey != "" {
			builder = builder.SetProcessDefinitionKey(item.ProcessDefinitionKey)
		}
		if _, err := builder.Save(ctx); err != nil {
			return fmt.Errorf("seed service catalog item %s: %w", item.Name, err)
		}
		created++
	}
	s.sugar.Infow("service catalog items reconciled", "expected", len(s.config.ServiceCatalogItems), "created", created)
	return nil
}

// seedTicketTypes 初始化默认工单类型
func (s *Seeder) seedTicketTypes(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("ticket types tenant: %w", err)
	}
	creator, err := s.baselineCreator(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("ticket types creator: %w", err)
	}

	// 定义默认工单类型（与前端ticket-type-presets.ts保持一致）
	created := 0
	for _, tt := range ticketTypeDefinitions() {
		exists, err := s.client.TicketType.Query().
			Where(tickettype.TenantIDEQ(int64(t.ID)), tickettype.CodeEQ(tt.Code)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check ticket type %s: %w", tt.Code, err)
		}
		if exists {
			continue
		}
		_, err = s.client.TicketType.Create().
			SetCode(tt.Code).SetName(tt.Name).SetDescription(tt.Description).
			SetIcon(tt.Icon).SetColor(tt.Color).SetStatus("active").
			SetCustomFields(map[string]interface{}{}).SetApprovalChain([]interface{}{}).
			SetAssignmentRules([]interface{}{}).SetNotificationConfig(map[string]interface{}{}).
			SetPermissionConfig(map[string]interface{}{}).
			SetCreatedBy(int64(creator.ID)).SetTenantID(int64(t.ID)).
			SetCreatedAt(time.Now()).SetUpdatedAt(time.Now()).Save(ctx)
		if err != nil {
			return fmt.Errorf("seed ticket type %s: %w", tt.Code, err)
		}
		created++
	}
	s.sugar.Infow("ticket types reconciled", "created", created, "total", len(ticketTypeDefinitions()), "tenant_id", t.ID)
	return nil
}

// seedCITypes 初始化CI类型种子数据
// seedCITypes reconciles the CI type baseline for the baseline tenant. The
// existence check is per tenant and per type: a global "any row exists" guard
// silently skips every tenant installed after the first one.
func (s *Seeder) seedCITypes(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("CI types tenant: %w", err)
	}

	created := 0
	for _, ciType := range s.expectedCITypes() {
		existing, err := s.client.CIType.Query().
			Where(citype.TenantIDEQ(t.ID), citype.NameEQ(ciType.Name)).
			Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return fmt.Errorf("check CI type %s: %w", ciType.Name, err)
		}
		if err == nil {
			// 存量升级（QA-0332）：r86 之前装好的租户已有这 14 类但没有属性模板。
			// 只在模板为空时回填内置模板；租户已自定义过的模板一律保留，
			// 否则每次 cmdb-core 重放都会覆盖运营人员改过的字段。
			if existing.AttributeSchema == "" && ciType.AttributeSchema != "" {
				// attribute_schema 是可空列：未设置的行在库里是 NULL（Go 侧读成 ""），
				// 因此回填条件必须用 IsNil，用 EQ("") 会漏掉所有存量空模板行。
				if err := s.client.CIType.Update().
					Where(
						citype.ID(existing.ID),
						citype.TenantIDEQ(t.ID),
						citype.AttributeSchemaIsNil(),
					).
					SetAttributeSchema(ciType.AttributeSchema).
					Exec(ctx); err != nil {
					return fmt.Errorf("backfill CI type %s attribute template: %w", ciType.Name, err)
				}
			}
			continue
		}
		builder := s.client.CIType.Create().
			SetName(ciType.Name).
			SetDescription(ciType.Description).
			SetIcon(ciType.Icon).
			SetColor(ciType.Color).
			SetTenantID(t.ID)
		// 内置模板随类型一起落地：前端 CI 表单以 CIType.attributeSchema 为权威来源。
		if ciType.AttributeSchema != "" {
			builder.SetAttributeSchema(ciType.AttributeSchema)
		}
		// 仅在配置显式声明时覆盖；省略时保持 schema 默认 is_active=true，
		// 避免 Go 零值 false 把预置类型隐式种为禁用。
		if ciType.IsActive != nil {
			builder.SetIsActive(*ciType.IsActive)
		}
		if _, err := builder.Save(ctx); err != nil {
			return fmt.Errorf("seed CI type %s: %w", ciType.Name, err)
		}
		created++
	}
	s.sugar.Infow("CI types reconciled", "created", created, "tenant_id", t.ID)
	return nil
}

// seedStandardChanges 初始化标准变更模板种子数据
// seedStandardChanges reconciles the standard change templates per tenant and
// per title, preserving rows a tenant already owns.
func (s *Seeder) seedStandardChanges(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("standard changes tenant: %w", err)
	}
	creator, err := s.baselineCreator(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("standard changes creator: %w", err)
	}

	created := 0
	for _, sc := range s.expectedStandardChanges() {
		exists, err := s.client.StandardChange.Query().
			Where(standardchange.TenantIDEQ(t.ID), standardchange.TitleEQ(sc.Title)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check standard change %s: %w", sc.Title, err)
		}
		if exists {
			continue
		}
		_, err = s.client.StandardChange.Create().
			SetTitle(sc.Title).
			SetDescription(sc.Description).
			SetImplementationPlan(sc.ImplementationPlan).
			SetRollbackPlan(sc.RollbackPlan).
			SetJustification(sc.Justification).
			SetCategory(sc.Category).
			SetRiskLevel(sc.RiskLevel).
			SetImpactScope(sc.ImpactScope).
			SetExpectedDuration(sc.ExpectedDuration).
			SetApprovalRequired(sc.ApprovalRequired).
			SetAffectedCis(sc.AffectedCIs).
			SetPrerequisites(sc.Prerequisites).
			SetRemarks(sc.Remarks).
			SetCreatedBy(creator.ID).
			SetTenantID(t.ID).
			SetIsActive(true).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now()).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("seed standard change %s: %w", sc.Title, err)
		}
		created++
	}
	s.sugar.Infow("standard changes reconciled", "created", created, "tenant_id", t.ID)
	return nil
}

// seedTicketTags 初始化工单标签种子数据。
//
// 写入 ticket_tags 表（工单标签域的唯一事实源，service.TicketTagService 的
// CRUD 与 ResolveTagIDsByNames 全部读写这张表，前端 /admin/tags 页消费
// 的也是它）。此前这里写的是 tags 表（组织标签）——那张表没有任何管理面
// 与读取方（BindTagToEntity 无调用方，五张 join 表 prod 实测全 0），等于
// 每个新环境都把 15 个工单标签种进一张死表，而工单标签页打开是空的。
// 2026-10-30 修正（tag 域 pilotReason「两套标签模型并存」的账实分离面）。
//
// ticket_tags 无 code 列（对账键是 name），组织标签表里那批错放的行
// 不做迁移：目标表以 name 幂等补种即可，历史错放行的清理见
// initialization_adapter 的对账注释。
func (s *Seeder) seedTicketTags(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("ticket tags tenant: %w", err)
	}

	created := 0
	for _, ticketTag := range s.expectedTicketTags() {
		// 幂等键用 (tenant_id, name)：ticket_tags 没有 code 列，
		// 且 name 是该域对外的唯一标识（创建/更新/解析全按 name）。
		exists, err := s.client.TicketTag.Query().
			Where(tickettag.TenantIDEQ(t.ID), tickettag.NameEQ(ticketTag.Name)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check ticket tag %s: %w", ticketTag.Name, err)
		}
		if exists {
			continue
		}
		if _, err := s.client.TicketTag.Create().
			SetName(ticketTag.Name).
			SetDescription(ticketTag.Description).
			SetColor(ticketTag.Color).
			SetIsActive(true).
			SetTenantID(t.ID).
			Save(ctx); err != nil {
			return fmt.Errorf("seed ticket tag %s: %w", ticketTag.Name, err)
		}
		created++
	}
	s.sugar.Infow("ticket tags reconciled", "created", created, "tenant_id", t.ID)
	return nil
}

// seedIncidentCategories 初始化事件分类种子数据
// seedIncidentCategories reconciles the incident category baseline per tenant
// and per code.
func (s *Seeder) seedIncidentCategories(ctx context.Context) error {
	t, err := s.baselineTenant(ctx)
	if err != nil {
		return fmt.Errorf("incident categories tenant: %w", err)
	}

	created := 0
	for _, cat := range s.expectedIncidentCategories() {
		code := cat.Code
		if code == "" {
			code = strings.ToLower(strings.ReplaceAll(cat.Name, " ", "_"))
		}
		exists, err := s.client.TicketCategory.Query().
			Where(ticketcategory.TenantIDEQ(t.ID), ticketcategory.CodeEQ(code)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check incident category %s: %w", code, err)
		}
		if exists {
			continue
		}
		if _, err := s.client.TicketCategory.Create().
			SetName(cat.Name).
			SetCode(code).
			SetDescription(cat.Description).
			SetTenantID(t.ID).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now()).
			Save(ctx); err != nil {
			return fmt.Errorf("seed incident category %s: %w", code, err)
		}
		created++
	}
	s.sugar.Infow("incident categories reconciled", "created", created, "tenant_id", t.ID)
	return nil
}

// seedMarketplaceItems reconciles the marketplace item baseline.
//
// MarketplaceItem 表是全局商品目录（无 tenant_id），name 唯一，因此不存在跨租户隔离：
// 每个 seed 项全局唯一。
//
// 对已存在的记录只对齐「发布状态 + 首个版本行」，不改名称也不改内容：目录项被租户
// 安装记录与审计引用。停用（deprecated）是内置商品退出交付的唯一手段，删除会让存量
// 记录指向不存在的商品。
func (s *Seeder) seedMarketplaceItems(ctx context.Context) error {
	created := 0
	reconciled := 0
	versioned := 0
	for _, item := range s.expectedMarketplaceItems() {
		desiredStatus, err := marketplaceSeedStatus(item.Status)
		if err != nil {
			return fmt.Errorf("seed marketplace item %s: %w", item.Name, err)
		}
		if err := validateMarketplaceSeed(item); err != nil {
			return fmt.Errorf("seed marketplace item %s: %w", item.Name, err)
		}

		existing, err := s.client.MarketplaceItem.Query().
			Where(marketplaceitem.NameEQ(item.Name)).
			Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return fmt.Errorf("check marketplace item %s: %w", item.Name, err)
		}
		if existing != nil {
			// 只对齐发布状态，不改名称、不改内容：目录项被租户安装记录与审计引用，
			// 重命名或改名会让历史指向错误的商品。
			if existing.Status != desiredStatus {
				if _, err := s.client.MarketplaceItem.UpdateOne(existing).
					SetStatus(desiredStatus).
					SetUpdatedAt(time.Now()).
					Save(ctx); err != nil {
					return fmt.Errorf("reconcile marketplace item %s status: %w", item.Name, err)
				}
				reconciled++
			}
			added, err := s.seedMarketplaceItemVersion(ctx, existing, item)
			if err != nil {
				return err
			}
			versioned += added
			continue
		}

		builder := s.client.MarketplaceItem.Create().
			SetName(item.Name).
			SetType(marketplaceitem.Type(item.Type)).
			SetTitle(item.Title).
			SetProvider(item.Provider).
			SetDescription(item.Description).
			SetLongDescription(item.LongDescription).
			SetIconURL(item.IconURL).
			SetTags(item.Tags).
			SetCategory(item.Category).
			SetCapabilities(item.Capabilities).
			SetRequiredPermissions(item.RequiredPerms).
			SetLatestVersion(item.LatestVersion).
			SetMinSystemVersion(item.MinSystemVersion).
			SetStatus(desiredStatus).
			SetIsOfficial(item.IsOfficial).
			SetIsFree(item.IsFree).
			SetPrice(item.Price).
			SetLicense(item.License).
			SetHomepage(item.Homepage).
			SetRepository(item.Repository).
			SetRating(0).
			SetInstallCount(0).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now())
		createdItem, err := builder.Save(ctx)
		if err != nil {
			return fmt.Errorf("seed marketplace item %s: %w", item.Name, err)
		}
		created++
		// 条目与首个版本行必须同时存在：latest_version 只是「目录当前指向」，
		// 依赖声明、交付定位符、以及「能不能升到这个版本」的判断都以版本行为准。
		// 缺版本行的内置商品会让安装（技能）与升级（所有类型）在运行时失败。
		added, err := s.seedMarketplaceItemVersion(ctx, createdItem, item)
		if err != nil {
			return err
		}
		versioned += added
	}
	s.sugar.Infow("marketplace items reconciled",
		"created", created, "status_reconciled", reconciled,
		"versions_created", versioned, "total_expected", len(s.expectedMarketplaceItems()))
	return nil
}

// marketplaceSeedStatus 解析种子声明的发布状态，留空按 published。
func marketplaceSeedStatus(raw string) (marketplaceitem.Status, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return marketplaceitem.StatusPublished, nil
	}
	status := marketplaceitem.Status(trimmed)
	switch status {
	case marketplaceitem.StatusDraft,
		marketplaceitem.StatusReviewing,
		marketplaceitem.StatusPublished,
		marketplaceitem.StatusRejected,
		marketplaceitem.StatusDeprecated:
		return status, nil
	default:
		return "", fmt.Errorf("未知的 status %q", raw)
	}
}

// validateMarketplaceSeed 在写库前挡住无法交付的种子：技能必须有命中运行时技能码的定位符。
//
// 写一条 latest_version 指向空定位符的技能条目，等于在目录里挂一个「装不上也升不了」的商品，
// 而且失败要到用户点安装时才暴露——种子阶段报错才是这里正确的失败位置。
func validateMarketplaceSeed(item MarketplaceItemSeed) error {
	if !strings.EqualFold(strings.TrimSpace(item.Type), "skill") {
		return nil
	}
	locator := strings.TrimSpace(item.ManifestPath)
	if locator == "" {
		return fmt.Errorf("技能商品缺少 manifest_path（应形如 skill://ai.triage）")
	}
	if !strings.HasPrefix(locator, "skill://") {
		return fmt.Errorf("技能商品的 manifest_path 必须是 skill://<技能码>，当前为 %q", locator)
	}
	if strings.TrimSpace(strings.TrimPrefix(locator, "skill://")) == "" {
		return fmt.Errorf("技能商品的 manifest_path 缺少技能码：%q", locator)
	}
	return nil
}

// seedMarketplaceItemVersion 幂等写入商品在 latest_version 上的版本行。
func (s *Seeder) seedMarketplaceItemVersion(ctx context.Context, item *ent.MarketplaceItem, seed MarketplaceItemSeed) (int, error) {
	version := strings.TrimSpace(item.LatestVersion)
	if version == "" {
		return 0, fmt.Errorf("marketplace item %s 没有 latest_version，无法写版本行", item.Name)
	}
	exists, err := s.client.ItemVersion.Query().
		Where(itemversion.ItemID(item.ID), itemversion.Version(version)).
		Exist(ctx)
	if err != nil {
		return 0, fmt.Errorf("check marketplace version %s@%s: %w", item.Name, version, err)
	}
	if exists {
		return 0, nil
	}
	create := s.client.ItemVersion.Create().
		SetItemID(item.ID).
		SetVersion(version).
		SetStatus(itemversion.StatusPublished).
		SetMinSystemVersion(seed.MinSystemVersion).
		SetReleasedAt(time.Now())
	if locator := strings.TrimSpace(seed.ManifestPath); locator != "" {
		create = create.SetManifestPath(locator)
	}
	if deps := seed.Dependencies; len(deps) > 0 {
		create = create.SetDependencies(deps)
	}
	if _, err := create.Save(ctx); err != nil {
		return 0, fmt.Errorf("seed marketplace version %s@%s: %w", item.Name, version, err)
	}
	return 1, nil
}
