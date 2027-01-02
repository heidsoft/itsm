package service_catalog

import (
	"time"
)

// ServiceCatalog represents the core domain entity
type ServiceCatalog struct {
	ID               int
	Name             string
	Category         string
	Description      string
	Icon             string
	ServiceType      string
	Price            float64
	DeliveryTime     int
	Unit             string
	RequiresApproval bool
	ApprovalLevel    int
	Approvers        []int
	// ApprovalChainID 是目录专属审批链绑定。0 = 未绑定（服务请求回退租户激活链）。
	ApprovalChainID   int
	SLAResponseTime   int
	SLAResolutionTime int
	CITypeID          int
	CloudServiceID    int
	FormSchema        map[string]interface{}
	AvailableRegions  []string
	AvailableSpecs    []string
	Status            string
	TenantID          int
	IsActive          bool
	SortOrder         int
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// ApprovalChainBindingStatus 描述目录专属审批链绑定的可用性。
//
// 失效绑定不得静默降级成「未绑定」：绑定一旦显式配置，它就是审批策略的第一优先级，
// 静默回退等于绕过管理员配置。状态值用于管理页如实披露问题。
const (
	// ApprovalChainBindingNone 表示未绑定目录专属链（走租户激活链 / 系统默认）。
	ApprovalChainBindingNone = ""
	// ApprovalChainBindingOK 表示绑定有效且可用于服务请求审批。
	ApprovalChainBindingOK = "ok"
	// ApprovalChainBindingMissing 表示绑定的审批链已不存在。
	ApprovalChainBindingMissing = "missing"
	// ApprovalChainBindingInactive 表示绑定的审批链已停用。
	ApprovalChainBindingInactive = "inactive"
	// ApprovalChainBindingWrongEntityType 表示绑定的审批链不属于 service_request 实体类型。
	ApprovalChainBindingWrongEntityType = "wrong_entity_type"
	// ApprovalChainBindingCrossTenant 表示绑定的审批链属于其他租户。
	ApprovalChainBindingCrossTenant = "cross_tenant"
	// ApprovalChainBindingTooManyLevels 表示绑定的审批链层级超出服务请求的执行能力。
	//
	// 服务请求的状态机只建模到三级（manager→it→security），超限的链在员工
	// 提交阶段才会 409 —— 那是「管理员配置成功、员工申请失败」的业务断点。
	// 绑定是服务请求审批策略的第一优先级，绑定即承诺「这条链能被执行」，
	// 因此在绑定时就判定为不可用（K1.3 INV-09）。
	//
	// 注意这是**服务请求域**的能力约束，不是全局多级审批限制：change 域
	// 支持任意层级，不受影响。
	ApprovalChainBindingTooManyLevels = "too_many_levels"
)

// ApprovalChainBinding 是目录专属审批链绑定的只读视图。
type ApprovalChainBinding struct {
	// ChainID 是绑定的审批链 ID；0 表示未绑定。
	ChainID int
	// Status 是绑定可用性，取值见 ApprovalChainBinding* 常量。
	Status string
	// Name 是审批链名称；仅在 Status=ok 时有值。
	Name string
}

// ListFilters defines available filters for listing catalogs
type ListFilters struct {
	Category string
	Status   string
	// Keyword 匹配 name 或 description，与 Search 同一口径。
	Keyword string
	// CiTypeID / CloudServiceID 为 0 表示不过滤。管理页的关联筛选必须服务端生效，
	// 否则只能对「已加载的第一页」二次过滤再冒充全量结果。
	CiTypeID       int
	CloudServiceID int
	Page           int
	PageSize       int
}

// CatalogPatch 是服务目录的显式部分更新意图：nil 表示调用方未提交该字段，保持原值；
// 非 nil 表示按携带的值写入，包括 0、false、空串这类合法业务值。
type CatalogPatch struct {
	Name              *string
	Category          *string
	Description       *string
	Icon              *string
	ServiceType       *string
	Price             *float64
	DeliveryTime      *int
	Unit              *string
	RequiresApproval  *bool
	ApprovalLevel     *int
	SLAResponseTime   *int
	SLAResolutionTime *int
	CITypeID          *int
	CloudServiceID    *int
	FormSchema        *map[string]interface{}
	Status            *string
	SortOrder         *int

	// ApprovalChainID 是目录专属审批链绑定的显式更新意图：
	// nil = 未提交该字段（保持原值）；非 nil = 按携带值写入，0 表示显式清除绑定。
	ApprovalChainID *int

	// 指针切片区分「未提交」与「显式空数组」：nil 保持原值，非 nil 指针（含空切片）按值写入。
	Approvers        *[]int
	AvailableRegions *[]string
	AvailableSpecs   *[]string
}

// ServiceStats holds statistics for service catalog
type ServiceStats struct {
	TotalServices     int            `json:"totalServices"`
	PublishedServices int            `json:"publishedServices"`
	Categories        map[string]int `json:"categories"`
}
