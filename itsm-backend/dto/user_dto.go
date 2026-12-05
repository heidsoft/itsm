package dto

import (
	"errors"
	"time"
)

// ErrTenantLastAdministrator 租户内已无其他存活管理员，不允许删除/停用/降级
// 最后一名管理员。handler 统一映射为 403 + 可行动文案（先新增或提升管理员）。
var ErrTenantLastAdministrator = errors.New("租户必须至少保留一名启用的管理员，请先新增或提升其他用户")

// CreateUserRequest 创建用户请求
type CreateUserRequest struct {
	Username   string `json:"username" binding:"required,min=3,max=50"`
	Email      string `json:"email" binding:"required,email"`
	Name       string `json:"name" binding:"required,min=1,max=100"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Password   string `json:"password" binding:"required,min=12,max=128"`
	TenantID   int    `json:"tenantId"`
	// 角色，可选；不提供时使用后端默认值（end_user）
	// 词表单一源=domain/role（封闭词表；user 为前端别名归一为 end_user，legacy security 已退役）
	Role string `json:"role,omitempty" binding:"omitempty,oneof=super_admin admin sysadmin security_admin audit_admin it_admin manager agent technician end_user user"`
	// RBAC 多角色（roles 表实体 ID，写入 user_roles M2M 边）；与 Role 主角色并存取并集
	RoleIDs []int `json:"roleIds,omitempty"`
	// MSP角色，仅当用户属于MSP租户时使用
	MSPRole string `json:"mspRole,omitempty" binding:"omitempty,oneof=provider_admin provider_agent customer_user"`
}

// UpdateUserRequest 更新用户请求
type UpdateUserRequest struct {
	Username string `json:"username,omitempty" binding:"omitempty,min=3,max=50"`
	Email    string `json:"email,omitempty" binding:"omitempty,email"`
	Name     string `json:"name,omitempty" binding:"omitempty,min=1,max=100"`
	// Department/Phone 用指针：PATCH 需区分「未传」与「传空串清空」——非指针下
	// 空串被 omitempty 当未传，字段永远清不掉（AGENTS.md PATCH 指针规则）。
	Department *string `json:"department,omitempty"`
	Phone      *string `json:"phone,omitempty"`
	// 角色更新，仅管理员有权限更新
	Role string `json:"role,omitempty" binding:"omitempty,oneof=super_admin admin sysadmin security_admin audit_admin it_admin manager agent technician end_user user"`
	// RBAC 多角色替换集（非 nil 时整体替换 user_roles 边）；空数组表示清空
	RoleIDs []int `json:"roleIds,omitempty"`
	// MSP 员工身份（provider_admin|provider_agent|customer_user）。
	//
	// 指针语义：nil=保持不变；空串=清空；非空=设为该身份。
	// 它与 RoleIDs 里的「MSP管理员」附加角色是两条互不相通的链路：MSP 工作台
	// 门控只认本字段（middleware.IsMSPStaff），不认附加角色。编辑用户时必须
	// 能写它，否则「把某人设为 MSP 员工」在产品上无法完成（prod 实测 O4）。
	MSPRole *string `json:"mspRole,omitempty" binding:"omitempty,oneof=provider_admin provider_agent customer_user"`
}

// UpdateOwnProfileRequest 用户自助更新本人资料的请求。
//
// 与管理面 UpdateUserRequest 的区别不是字段子集而是权限面：自助路由只挂认证
// （user:write 是管理员语义，用它端用户改不了自己的资料），因此这里**刻意不定义**
// username/role/roleIds/active/mspRole/tenantId —— JSON 绑定会丢弃请求体里的同名字段，
// 该端点不构成提权或改他人数据的路径。
type UpdateOwnProfileRequest struct {
	Name  string `json:"name" binding:"required,min=1,max=100"`
	Email string `json:"email" binding:"required,email"`
	// 指针：区分「未传」与「传空串清空」，避免只改姓名的表单抹掉电话/部门。
	Phone      *string `json:"phone,omitempty"`
	Department *string `json:"department,omitempty"`
}

// ListUsersRequest 获取用户列表请求
//
// 租户范围不在请求参数中：handler 从认证上下文取 tenantID 后单独传给 service，
// 避免出现可被调用方覆盖的租户字段（跨租户 IDOR）。
type ListUsersRequest struct {
	Page       int    `form:"page,default=1" binding:"min=1"`
	PageSize   int    `form:"pageSize,default=10" binding:"min=1,max=1000"`
	Status     string `form:"status"` // active, inactive
	Department string `form:"department"`
	Search     string `form:"search"`
}

// UserDetailResponse 用户详细响应
type UserDetailResponse struct {
	ID         int    `json:"id"`
	Username   string `json:"username"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Active     bool   `json:"active"`
	TenantID   int    `json:"tenantId"`
	Role       string `json:"role"`
	// RBAC 多角色（user_roles M2M 边），供前端编辑表单回填
	RoleIDs   []int     `json:"roleIds,omitempty"`
	RoleNames []string  `json:"roleNames,omitempty"`
	MSPRole   *string   `json:"mspRole,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// PagedUsersResponse 分页用户响应（标准列表信封）
type PagedUsersResponse struct {
	Items      []*UserDetailResponse `json:"items"`
	Total      int64                 `json:"total"`
	Page       int                   `json:"page"`
	PageSize   int                   `json:"pageSize"`
	TotalPages int                   `json:"totalPages"`
}

// ChangeUserStatusRequest 更改用户状态请求
type ChangeUserStatusRequest struct {
	Active bool `json:"active"`
}

// ResetPasswordRequest 重置密码请求
type ResetPasswordRequest struct {
	NewPassword string `json:"newPassword" binding:"required,min=12,max=128"`
}

// UserStatsResponse 用户统计响应
type UserStatsResponse struct {
	Total          int            `json:"total"`
	Active         int            `json:"active"`
	Online         int            `json:"online"`
	ByRole         map[string]int `json:"byRole"`
	ByDepartment   map[string]int `json:"byDepartment"`
	LoginToday     int            `json:"loginToday"`
	ActiveThisWeek int            `json:"activeThisWeek"`
	NewThisMonth   int            `json:"newThisMonth"`
}

// SystemStatsResponse 系统统计响应
//
// 指标一律来自运行时采集（进程 CPU/内存、文件系统、Prometheus 注册表、数据库连接池、
// Redis INFO）。Availability 标注每项是否真的测到，前端不得把未接入的指标渲染成 0。
type SystemStatsResponse struct {
	Uptime               float64                  `json:"uptime"`
	CPUUsage             float64                  `json:"cpuUsage"`
	MemoryUsage          float64                  `json:"memoryUsage"`
	DiskUsage            float64                  `json:"diskUsage"`
	AvgResponseTime      float64                  `json:"avgResponseTime"`
	RequestsPerSecond    float64                  `json:"requestsPerSecond"`
	ErrorRate            float64                  `json:"errorRate"`
	MetricsWindowSeconds float64                  `json:"metricsWindowSeconds"`
	DBConnections        int                      `json:"dbConnections"`
	DBSize               int64                    `json:"dbSize"`
	CacheHitRate         float64                  `json:"cacheHitRate"`
	Cores                int                      `json:"cores"`
	Goroutines           int                      `json:"goroutines"`
	SampledAt            time.Time                `json:"sampledAt"`
	Availability         SystemMetricAvailability `json:"availability"`
}

// SystemMetricAvailability 取值：measured / unavailable / unconfigured。
type SystemMetricAvailability struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	Disk   string `json:"disk"`
	HTTP   string `json:"http"`
	DBSize string `json:"dbSize"`
	Cache  string `json:"cache"`
}

// BatchUpdateUsersRequest 批量更新用户请求
type BatchUpdateUsersRequest struct {
	UserIDs    []int  `json:"userIds" binding:"required,min=1"`
	Action     string `json:"action" binding:"required,oneof=activate deactivate department"`
	Department string `json:"department,omitempty"`
	OperatorID int    `json:"-"`
}

// SearchUsersRequest 搜索用户请求
//
// 不含租户字段：租户范围由 handler 从认证上下文取出后单独传给 service，
// 避免出现可被调用方覆盖的租户谓词（跨租户 IDOR）。
type SearchUsersRequest struct {
	Keyword  string `json:"keyword" form:"keyword" binding:"omitempty,min=1"`
	PageSize int    `json:"pageSize" form:"pageSize,default=10" binding:"min=1,max=50"`
}

// ImportUsersRequest 批量导入用户请求
type ImportUsersRequest struct {
	Users    []CreateUserRequest `json:"users" binding:"required,min=1,max=100"`
	TenantID int                 `json:"tenantId" binding:"required,min=1"`
}

// ImportUsersResponse 批量导入用户响应
type ImportUsersResponse struct {
	Success   []UserDetailResponse `json:"success"`
	Failed    []ImportError        `json:"failed"`
	Total     int                  `json:"total"`
	Processed int                  `json:"processed"`
}

// ImportError 导入错误
type ImportError struct {
	Index int               `json:"index"`
	User  CreateUserRequest `json:"user"`
	Error string            `json:"error"`
}
