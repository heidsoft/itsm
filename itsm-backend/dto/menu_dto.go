package dto

// MenuDTO 菜单数据传输对象
type MenuDTO struct {
	ID             int       `json:"id"`
	Name           string    `json:"name"`
	Path           string    `json:"path"`
	Icon           string    `json:"icon,omitempty"`
	ParentID       *int      `json:"parentId,omitempty"`
	PermissionCode *string   `json:"permissionCode,omitempty"`
	SortOrder      int       `json:"sortOrder"`
	TenantID       int       `json:"tenantId"`
	IsVisible      bool      `json:"isVisible"`
	IsEnabled      bool      `json:"isEnabled"`
	Description    string    `json:"description,omitempty"`
	Children       []MenuDTO `json:"children,omitempty"`
	// IsNavContainer 标记「这一项是纯导航分组，不是一个可进入的页面」。
	//
	// 唯一来源是回填父项（backfillParentMenus）：父菜单自身权限码不满足、但子菜单
	// 满足，为保住层级才把它补进结果集。它不代表授权，点进去必然 403。
	// 注意不要按「Path 为空 / 以 -group 结尾」再推一遍：当前基线里既没有空 Path
	// 也没有 -group 项（2026-12-08 核验），这条推断规则从来没有被数据验证过，
	// 写上反而会误导后来者以为存在第二种来源。
	//
	// 前端据此对该项只展开、不导航。此前没有这个标记，前端只能按「有没有 children」
	// 判断，于是把回填父项也渲染成可点路由——end_user 因此看见「审计日志」入口并
	// 落到 403 页（2026-12-05 多租户实测 #9）。
	//
	// 为 true 时 Path 仍照原样下发：前端做 key 推导与展开态记忆要用它，
	// 只是不允许把它当作跳转目标。
	IsNavContainer bool `json:"isNavContainer,omitempty"`
}

// CreateMenuRequest 创建菜单请求
type CreateMenuRequest struct {
	Name           string  `json:"name" binding:"required"`
	Path           string  `json:"path" binding:"required"`
	Icon           string  `json:"icon,omitempty"`
	ParentID       *int    `json:"parentId,omitempty"`
	PermissionCode *string `json:"permissionCode,omitempty"`
	SortOrder      int     `json:"sortOrder"`
	IsVisible      *bool   `json:"isVisible,omitempty"`
	IsEnabled      *bool   `json:"isEnabled,omitempty"`
	Description    string  `json:"description,omitempty"`
}

// UpdateMenuRequest 更新菜单请求
type UpdateMenuRequest struct {
	Name           *string `json:"name,omitempty"`
	Path           *string `json:"path,omitempty"`
	Icon           *string `json:"icon,omitempty"`
	ParentID       *int    `json:"parentId,omitempty"`
	PermissionCode *string `json:"permissionCode,omitempty"`
	SortOrder      *int    `json:"sortOrder,omitempty"`
	IsVisible      *bool   `json:"isVisible,omitempty"`
	IsEnabled      *bool   `json:"isEnabled,omitempty"`
	Description    *string `json:"description,omitempty"`
}

// MenuTreeResponse 菜单树响应
type MenuTreeResponse struct {
	Main  []MenuDTO `json:"main"`
	Admin []MenuDTO `json:"admin"`
}

// MenuWithPermission 菜单权限信息
type MenuWithPermission struct {
	MenuDTO
	HasPermission bool `json:"hasPermission"`
}

type MenuListResponse struct {
	Items      []*MenuDTO `json:"items"`
	Total      int        `json:"total"`
	Page       int        `json:"page"`
	PageSize   int        `json:"pageSize"`
	TotalPages int        `json:"totalPages"`
}

type MenuInitResponse struct {
	Message string `json:"message"`
	Count   int    `json:"count,omitempty"`
}

// MenuExportItem 菜单导出项——与 pkg/seeder/menuSpec 字段对齐，
// 用 parentPath 替代 parentId，便于与 menuDefinitions() 基线做 diff。
type MenuExportItem struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	Icon           string `json:"icon,omitempty"`
	ParentPath     string `json:"parentPath,omitempty"`
	PermissionCode string `json:"permissionCode,omitempty"`
	SortOrder      int    `json:"sortOrder"`
	Description    string `json:"description,omitempty"`
}

// MenuInitDiffResponse init 端点返回的 diff 报告
type MenuInitDiffResponse struct {
	Added      []MenuExportItem `json:"added"`
	Unchanged  []MenuExportItem `json:"unchanged"`
	TotalAdded int              `json:"totalAdded"`
}
