package service_request

import (
	"context"
	"time"

	"itsm-backend/ent"
	"itsm-backend/internal/datascope"
)

// ServiceRequest represents the domain entity for a service request
type ServiceRequest struct {
	ID                 int
	TenantID           int
	CatalogID          int
	RequesterID        int
	RequestKey         *string
	CiID               int
	Status             string
	Title              string
	Reason             string
	FormData           map[string]interface{}
	CostCenter         string
	DataClassification string
	// Priority 审批求值上下文用的可信优先级。取值口径与工单 domain 一致：
	// low | medium | high | critical | urgent；缺省为 medium。
	Priority          string
	NeedsPublicIP     bool
	NeedsPublicIPSet  bool
	SourceIPWhitelist []string
	ExpireAt          *time.Time
	ComplianceAck     bool
	ComplianceAckSet  bool
	CurrentLevel      int
	TotalLevels       int
	Version           int
	ProcessorID       *int
	ApprovedAt        *time.Time
	StartedAt         *time.Time
	CompletedAt       *time.Time
	CompletionNote    string
	LastError         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// ServiceRequestApproval represents an approval step for a request
type ServiceRequestApproval struct {
	ID               int
	TenantID         int
	ServiceRequestID int
	Level            int
	Step             string
	Status           string
	ApproverID       *int
	ApproverName     string
	Comment          string
	Action           string
	TimeoutHours     int
	DueAt            *time.Time
	ProcessedAt      *time.Time
	// Node 承载审批链求值结果（审批人ID、会签阈值、已批准ID等），用于 quorum/层级求值。
	Node      map[string]interface{}
	Version   int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ListFilters defines filters for listing service requests
type ListFilters struct {
	Status string
	// Keyword 在 title/reason 上做不区分大小写的包含匹配（服务端过滤，随分页生效）。
	Keyword  string
	UserID   int // Requester ID
	Page     int
	PageSize int
	// 行级数据权限（推广自 ticket DataScope 模式）。
	// DataScopeOwnedOrAssigned 时 repository 强制收窄到本人创建或处理的请求单；
	// DataScopeOwnedOrAssignedOrUnclaimed 时额外放开本租户内**无人受理**的请求单
	// （服务台待受理队列）；CurrentUserID 为调用者身份，<=0 时 repository
	// fail-closed 返回空集。
	DataScope     datascope.DataScope
	CurrentUserID int
	// OnlyUnclaimed 只返回本租户内**无人受理**（processor_id 为空）的请求单，
	// 即服务台「待受理」队列。
	//
	// 与 DataScope 的关系：DataScope 决定「最多能看到什么」，OnlyUnclaimed 决定
	// 「在这批里只要哪一部分」。两者独立生效，先按 DataScope 收窄再按
	// OnlyUnclaimed 取子集——不会出现「队列里混进别人正在处理的单子」。
	//
	// 该过滤**不自行放宽可见性**：调用方必须先用 DataScope 拿到含未分配单的
	// 范围（持有 service_request:provision 的运维角色），否则返回空集而非
	// 全量未分配单。这与 ticket 域 OnlyUnclaimed 的安全前提一致。
	OnlyUnclaimed bool
	// CatalogID 按服务目录项过滤（队列按服务类型/服务项筛选）。
	CatalogID int
	// ServiceType 按服务类型过滤（vm|rds|oss|network|storage|security|custom）。
	// 通过关联目录项的 service_type 判定，需要跨表查询。
	ServiceType string
	// CreatedFrom / CreatedTo 按申请时间过滤（含边界）。零值表示该侧不限。
	CreatedFrom time.Time
	CreatedTo   time.Time
}

// Repository defines the interface for data persistence
type Repository interface {
	Create(ctx context.Context, req *ServiceRequest, approvals []*ServiceRequestApproval) (*ServiceRequest, error)
	// GetByRequestKey 按提交幂等键回查既有申请；未命中返回 (nil, nil)。
	// 严格限定 tenant_id + requester_id + request_key，空 key 不查。
	GetByRequestKey(ctx context.Context, tenantID, requesterID int, requestKey string) (*ServiceRequest, error)
	Get(ctx context.Context, id, tenantID int) (*ServiceRequest, error)
	GetWithApprovals(ctx context.Context, id, tenantID int) (*ServiceRequest, []*ServiceRequestApproval, error)
	List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceRequest, int, error)
	UpdateStatus(ctx context.Context, req *ServiceRequest, status string, actorID int, comment ...string) error
	// AssignProcessor 在租户/状态/版本栅栏下原子改写履约责任人（processor_id）。
	// 版本或状态已变化导致 0 行命中时返回 NotFoundError，由 Service 统一分类为 409 版本冲突。
	AssignProcessor(ctx context.Context, req *ServiceRequest, assigneeID int) error
	Update(ctx context.Context, req *ServiceRequest) error
	Delete(ctx context.Context, req *ServiceRequest) error

	// Approval related
	// GetApprovalWithClient 带 tenantID 纵深防御；非事务版已删除（无调用点）。
	GetApprovalWithClient(ctx context.Context, txc *ent.Client, requestID int, level int, tenantID int) (*ServiceRequestApproval, error)
	UpdateApproval(ctx context.Context, approval *ServiceRequestApproval) error
	UpdateApprovalWithClient(ctx context.Context, txc *ent.Client, approval *ServiceRequestApproval) error
	UpdateRequestAndApproval(ctx context.Context, req *ServiceRequest, approval *ServiceRequestApproval) error
	UpdateRequestAndApprovalWithClient(ctx context.Context, txc *ent.Client, req *ServiceRequest, approval *ServiceRequestApproval) error
	// CancelPendingApprovals 将请求下所有 pending 审批步骤置为 cancelled，返回受影响行数。
	CancelPendingApprovals(ctx context.Context, tenantID, requestID int) (int, error)

	// Pending approvals for approver
	ListPendingApprovals(ctx context.Context, tenantID int, targetLevel int, requiredStatus, requesterDept string, page, size int) ([]*ServiceRequest, int, error)
	// ListApproverPendingRequests 按实际审批人身份返回待办（管理员走 ListPendingApprovals 全量口径）。
	ListApproverPendingRequests(ctx context.Context, tenantID, actorID int, actorRole, actorDept string, page, size int) ([]*ServiceRequest, int, error)
	GetUserContext(ctx context.Context, userID, tenantID int) (department, name string, err error)

	// FindActiveUsersByRole 查找租户内指定角色的活跃用户；department 非空时优先返回同部门用户。
	// 用于服务请求审批人自动分配。
	FindActiveUsersByRole(ctx context.Context, tenantID int, role, department string) ([]int, error)
}
