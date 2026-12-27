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
	NeedsPublicIP      bool
	NeedsPublicIPSet   bool
	SourceIPWhitelist  []string
	ExpireAt           *time.Time
	ComplianceAck      bool
	ComplianceAckSet   bool
	CurrentLevel       int
	TotalLevels        int
	Version            int
	ProcessorID        *int
	ApprovedAt         *time.Time
	StartedAt          *time.Time
	CompletedAt        *time.Time
	CompletionNote     string
	LastError          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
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
	// CurrentUserID 为调用者身份，<=0 时 repository fail-closed 返回空集。
	DataScope     datascope.DataScope
	CurrentUserID int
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
