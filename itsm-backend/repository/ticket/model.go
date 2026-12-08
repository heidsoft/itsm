// Package ticket 提供工单领域模型和 Repository 接口
package ticket

import (
	"time"

	"itsm-backend/common"
	"itsm-backend/internal/datascope"
)

// Status 工单状态类型
type Status string

const (
	StatusNew        Status = "new"
	StatusOpen       Status = "open"
	StatusInProgress Status = "in_progress"
	StatusPending    Status = "pending"
	StatusResolved   Status = "resolved"
	StatusClosed     Status = "closed"
	StatusCancelled  Status = "cancelled"
)

// Priority 工单优先级类型
type Priority string

const (
	PriorityLow      Priority = "low"
	PriorityMedium   Priority = "medium"
	PriorityHigh     Priority = "high"
	PriorityUrgent   Priority = "urgent"
	PriorityCritical Priority = "critical"
)

// Type 工单类型
type Type string

const (
	TypeIncident       Type = "incident"
	TypeProblem        Type = "problem"
	TypeChange         Type = "change"
	TypeServiceRequest Type = "service_request"
)

// Ticket 工单领域模型
// 表示 ITSM 系统中的工单实体
type Ticket struct {
	ID                    int
	TicketNumber          string
	Title                 string
	Description           string
	Status                Status
	Type                  Type
	TicketTypeID          *int
	TicketTypeCode        string
	TicketTypeName        string
	FormFields            map[string]interface{}
	Priority              Priority
	RequesterID           int
	AssigneeID            *int
	TenantID              int
	TemplateID            *int
	CategoryID            *int
	DepartmentID          *int
	ParentTicketID        *int
	SLADefinitionID       *int
	SLAResponseDeadline   *time.Time
	SLAResolutionDeadline *time.Time
	FirstResponseAt       *time.Time
	ResolvedAt            *time.Time
	ClosedAt              *time.Time
	Resolution            *string
	Rating                *int
	RatingComment         *string
	RatedAt               *time.Time
	RatedBy               *int
	Version               int
	IsManagedByMSP        bool
	MSPProviderID         *int
	ManagedByUserID       *int
	MSPTicketID           *string
	CreatedAt             time.Time
	UpdatedAt             time.Time
	DeletedAt             *time.Time
}

// IsFinalState 判断是否为终态
func (t *Ticket) IsFinalState() bool {
	return t.Status == StatusClosed || t.Status == StatusCancelled
}

// CanTransitionTo 判断是否可以转换到目标状态。
// 统一委托 common.IsValidTicketStatusTransition，使其成为全系统唯一的工单状态机事实来源。
// 禁止在此处或其他层内联状态转换表（否则会出现不同入口判定不一致的漏洞）。
func (t *Ticket) CanTransitionTo(target Status) bool {
	return common.IsValidTicketStatusTransition(string(t.Status), string(target))
}

// Assign 分配工单给处理人
func (t *Ticket) Assign(assigneeID int) error {
	if t.IsFinalState() {
		return &StateError{
			CurrentStatus: t.Status,
			Message:       "cannot assign ticket in final state",
		}
	}
	t.AssigneeID = &assigneeID
	if t.Status == StatusNew {
		t.Status = StatusOpen
	}
	return nil
}

// Resolve 解决工单
func (t *Ticket) Resolve(resolution string) error {
	if !t.CanTransitionTo(StatusResolved) {
		return &StateError{
			CurrentStatus: t.Status,
			Message:       "cannot resolve ticket from current status",
		}
	}
	now := time.Now()
	t.Status = StatusResolved
	t.Resolution = &resolution
	t.ResolvedAt = &now
	return nil
}

// Close 关闭工单
func (t *Ticket) Close() error {
	if !t.CanTransitionTo(StatusClosed) {
		return &StateError{
			CurrentStatus: t.Status,
			Message:       "cannot close ticket from current status",
		}
	}
	t.Status = StatusClosed
	return nil
}

// Reopen 重开工单
func (t *Ticket) Reopen() error {
	if t.Status != StatusResolved {
		return &StateError{
			CurrentStatus: t.Status,
			Message:       "can only reopen resolved tickets",
		}
	}
	t.Status = StatusOpen
	t.ResolvedAt = nil
	return nil
}

// StateError 状态错误
type StateError struct {
	CurrentStatus Status
	Message       string
}

func (e *StateError) Error() string {
	return e.Message
}

// DataScope 行级数据权限范围的单一事实源在 internal/datascope。
// 本包不再定义自己的副本：历史上此处有一份 2 值子集（All / OwnedOrAssigned），
// 与 datascope 包的 3 值版（另含 Department）各自演化，
// FilterParams.DataScope 与 repository 内的判定已统一改用 datascope.DataScope。

// FilterParams 工单查询过滤参数
type FilterParams struct {
	Status         *Status
	Priority       *Priority
	Type           *Type
	RequesterID    *int
	AssigneeID     *int
	CategoryID     *int
	DepartmentID   *int
	ParentTicketID *int
	TemplateID     *int
	IsOverdue      bool
	Keyword        string
	// Unassigned 为真时只返回**尚未分配给任何人**的工单（assignee_id IS NULL）。
	//
	// 这是前端「待领取」页签的谓词，与 DataScope 是两件事：DataScope 决定
	// 「我能看见谁的单据」，Unassigned 决定「这一屏只要没人接的单据」。
	// 二者叠加后，坐席的待领取队列 = 本租户内未分配 ∪ 其他可见范围之外的补集，
	// 因此 Unassigned 单独使用时**仍受 DataScope 约束**，不会因加了这个过滤
	// 就让非坐席角色看见本租户全部未分配单。
	//
	// 判定用 AssigneeIDIsNil 而非 AssigneeIDEQ(0)：该列是 Optional（可空），
	// 未分配在库里是 NULL 而不是 0；用 0 会比较不到任何行，让「待领取」永远空。
	Unassigned bool
	DateFrom   *time.Time
	DateTo     *time.Time
	// DataScope 行级数据权限（阻断8），类型取自单一事实源 internal/datascope。
	// DataScopeOwnedOrAssigned 时，CurrentUserID 必须非零，
	// repository 会强制追加 Or(RequesterIDEQ(uid), AssigneeIDEQ(uid)) 谓词。
	DataScope     datascope.DataScope
	CurrentUserID int
}

// StatsWindow 工单统计的时间窗口，语义与 FilterParams.DateFrom/DateTo 一致：
// 按 created_at 落在 [From, To] 内收窄。调用方负责把 To 补齐到当日 23:59:59，
// 否则「今天」这一天的工单会被排除（列比较是 LTE，不含时分秒的当日零点）。
type StatsWindow struct {
	From time.Time
	To   time.Time
}

// TrendPoint 按天聚合的工单趋势读数。
// Created 按 created_at 落桶，Resolved 按 resolved_at 落桶，两者都受同一窗口与
// 行级数据范围约束；序列独立，因此窗口外的老工单在本窗口内解决仍会出现在 Resolved。
type TrendPoint struct {
	Date     string `json:"date"`
	Created  int    `json:"created"`
	Resolved int    `json:"resolved"`
}

// CreateParams 工单创建参数
type CreateParams struct {
	Title          string
	Description    string
	Type           Type
	TicketTypeID   *int
	TicketTypeCode string
	TicketTypeName string
	FormFields     map[string]interface{}
	Priority       Priority
	RequesterID    int
	AssigneeID     *int
	CategoryID     *int
	TemplateID     *int
	ParentTicketID *int
	TagIDs         []int
	Tags           []string
	// TicketNumber 可选的预生成工单号。非空时仓储直接使用，不在事务内再生成。
	//
	// 为什么需要它：工单号走 Redis 序列，撞上 tickets 表唯一索引的概率不为零。
	// 一旦在事务内撞约束，PostgreSQL 会把整条事务标记为 aborted(25P02)，
	// 此后事务内任何语句（含 COMMIT）都会失败——「捕获冲突再 INSERT 一次」必然失败，
	// 还会把同事务内的通知入箱连坐回滚。因此 CreateTicket 在事务外预生成号码，
	// 撞号时回滚并**重开事务**重试，而不是在脏事务里重试。详见 ErrTicketNumberConflict。
	TicketNumber string
}

// UpdateParams 工单更新参数
type UpdateParams struct {
	Title       *string
	Description *string
	Status      *Status
	Type        *Type
	Priority    *Priority
	AssigneeID  *int
	CategoryID  *int
	ReplaceTags bool
	TagIDs      []int
	Resolution  *string
	FormFields  *map[string]interface{}
	Version     int // 乐观锁版本号
}
