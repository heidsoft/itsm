package router

import (
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
)

// SetupCommonSystemRoutes 注册 Common & System 域路由（auth/me、users、groups、org、
// projects、applications、system、RBAC roles/permissions/menus、tenants、notifications）。
// 需要 *gin.Engine 是因为 auth 子组挂在 /api/v1/auth（r 层）而非 tenant 层。
func SetupCommonSystemRoutes(r *gin.Engine, tenant *gin.RouterGroup, config *RouterConfig) {
	if config.CommonHandler != nil {
		// Auth scoped
		// auth/me、auth/tenants、auth/menus 挂在 r 层而不是 tenant 分组：
		// tenant 分组的 RBAC 中间件会拦端用户，layout 取不到身份就崩
		authGrp := r.Group("/api/v1/auth")
		// 身份类敏感操作（登出、切换租户）必须在审计里留痕：它们改变会话与
		// 可见数据边界，是事后追责的第一现场。tenant 分组的审计覆盖不到这里。
		// 审计挂在分组最前面，POST 失败（401/403）同样会被记录。
		authGrp.Use(middleware.AuditMiddleware(config.Client))
		{
			authGrp.GET("/me", middleware.AuthMiddleware(config.JWTSecret), config.CommonHandler.GetMe)
			authGrp.GET("/tenants", middleware.AuthMiddleware(config.JWTSecret), config.CommonHandler.GetUserTenants)
			// 会话真相唯一入口：身份 + 可切换租户 + 服务端时钟给出的剩余有效期。
			authGrp.GET("/session", middleware.AuthMiddleware(config.JWTSecret), config.CommonHandler.GetSession)
			// 登出刻意不挂 AuthMiddleware：access token 过期（15 分钟）后前端仍必须能
			// 清掉 7 天的 refresh cookie，否则旧会话会被自动续签「复活」。
			authGrp.POST("/logout", config.CommonHandler.Logout)
			if config.AuthHandler != nil {
				authGrp.POST("/switch-tenant", middleware.AuthMiddleware(config.JWTSecret), config.AuthHandler.SwitchTenant)
			}
		}

		// User Menu (no permission required, will be filtered by role)
		if config.RBACHandler != nil {
			authGrp.GET("/menus", middleware.AuthMiddleware(config.JWTSecret), config.RBACHandler.GetUserMenus)
		}

		// Users
		if config.UserHandler != nil {
			users := tenant.Group("/users")
			{
				users.GET("", middleware.RequirePermission("user", "read"), config.UserHandler.ListUsers)
				users.POST("", middleware.RequirePermission("user", "write"), config.UserHandler.CreateUser)
				// 静态段 export 必须先于 /:id 语义被前端契约锁定：前端 UserApi.exportUsers
				// 调 GET /users/export，缺失时 Gin 落入 /users/:id 返回「用户ID格式错误」。
				users.GET("/export", middleware.RequirePermission("user", "read"), config.UserHandler.ExportUsers)
				users.GET("/profile", middleware.AuthMiddleware(config.JWTSecret), config.CommonHandler.GetMe) // 获取当前用户信息（需认证）
				users.GET("/me", middleware.AuthMiddleware(config.JWTSecret), config.CommonHandler.GetMe)      // alias of /profile
				users.GET("/:id", middleware.RequirePermission("user", "read"), config.UserHandler.GetUser)
				users.PUT("/:id", middleware.RequirePermission("user", "write"), config.UserHandler.UpdateUser)
				users.DELETE("/:id", middleware.RequirePermission("user", "delete"), config.UserHandler.DeleteUser)
				users.PUT("/:id/status", middleware.RequirePermission("user", "write"), config.UserHandler.ChangeUserStatus)
				users.PUT("/:id/reset-password", middleware.RequirePermission("user", "write"), config.UserHandler.ResetPassword)
				users.GET("/stats", middleware.RequirePermission("user", "read"), config.UserHandler.GetUserStats)
				users.POST("/batch", middleware.RequirePermission("user", "write"), config.UserHandler.BatchUpdateUsers)
			}
		} else {
			users := tenant.Group("/users")
			{
				users.GET("", middleware.RequirePermission("user", "read"), config.CommonHandler.ListUsers)
			}
		}

		// Groups
		if config.GroupHandler != nil {
			groups := tenant.Group("/groups")
			{
				groups.GET("", middleware.RequirePermission("group", "read"), config.GroupHandler.ListGroups)
				groups.POST("", middleware.RequirePermission("group", "write"), config.GroupHandler.CreateGroup)
				groups.GET("/:id", middleware.RequirePermission("group", "read"), config.GroupHandler.GetGroup)
				groups.PUT("/:id", middleware.RequirePermission("group", "write"), config.GroupHandler.UpdateGroup)
				groups.DELETE("/:id", middleware.RequirePermission("group", "write"), config.GroupHandler.DeleteGroup)
				groups.POST("/:id/members", middleware.RequirePermission("group", "write"), config.GroupHandler.AddUserToGroup)
				groups.DELETE("/:id/members", middleware.RequirePermission("group", "write"), config.GroupHandler.RemoveUserFromGroup)
				groups.GET("/:id/members", middleware.RequirePermission("group", "read"), config.GroupHandler.GetGroupMembers)
				// 只读引用诊断：复用 group:read 权限码，不新增权限码；
				// 供管理员在改名/删除前查看「谁在用这个组」。
				groups.GET("/:id/references", middleware.RequirePermission("group", "read"), config.GroupHandler.GetGroupReferences)
			}
		}

		// Organization
		org := tenant.Group("/org")
		{
			org.GET("/departments/tree", middleware.RequirePermission("department", "read"), config.CommonHandler.GetDepartmentTree)
			org.GET("/departments/:id", middleware.RequirePermission("department", "read"), config.CommonHandler.GetDepartment)
			org.POST("/departments", middleware.RequirePermission("department", "create"), config.CommonHandler.CreateDepartment)
			org.PUT("/departments/:id", middleware.RequirePermission("department", "update"), config.CommonHandler.UpdateDepartment)
			org.DELETE("/departments/:id", middleware.RequirePermission("department", "delete"), config.CommonHandler.DeleteDepartment)
			org.GET("/teams", middleware.RequirePermission("team", "read"), config.CommonHandler.ListTeams)
			org.GET("/teams/:id", middleware.RequirePermission("team", "read"), config.CommonHandler.GetTeam)
			org.POST("/teams", middleware.RequirePermission("team", "write"), config.CommonHandler.CreateTeam)
			org.PUT("/teams/:id", middleware.RequirePermission("team", "write"), config.CommonHandler.UpdateTeam)
			org.DELETE("/teams/:id", middleware.RequirePermission("team", "write"), config.CommonHandler.DeleteTeam)
			org.GET("/teams/:id/members", middleware.RequirePermission("team", "read"), config.CommonHandler.ListTeamMembers)
			org.POST("/teams/:id/members", middleware.RequirePermission("team", "write"), config.CommonHandler.AddTeamMember)
			org.DELETE("/teams/:id/members", middleware.RequirePermission("team", "write"), config.CommonHandler.RemoveTeamMember)
		}

		// Applications
		if config.ApplicationHandler != nil {
			applications := tenant.Group("/applications")
			{
				applications.GET("", middleware.RequirePermission("application", "read"), config.ApplicationHandler.ListApplications)
				applications.POST("", middleware.RequirePermission("application", "write"), config.ApplicationHandler.CreateApplication)
				applications.GET("/microservices", middleware.RequirePermission("application", "read"), config.ApplicationHandler.ListMicroservices)
				applications.POST("/microservices", middleware.RequirePermission("application", "write"), config.ApplicationHandler.CreateMicroservice)
				// 写操作路由（handler 早已存在，2026-10-14 前漏注册：前端编辑/删除恒 404）
				applications.PUT("/:id", middleware.RequirePermission("application", "write"), config.ApplicationHandler.UpdateApplication)
				applications.DELETE("/:id", middleware.RequirePermission("application", "write"), config.ApplicationHandler.DeleteApplication)
				applications.PUT("/microservices/:id", middleware.RequirePermission("application", "write"), config.ApplicationHandler.UpdateMicroservice)
				applications.DELETE("/microservices/:id", middleware.RequirePermission("application", "write"), config.ApplicationHandler.DeleteMicroservice)
			}
		}

		// Projects
		if config.ProjectHandler != nil {
			projects := tenant.Group("/projects")
			{
				projects.GET("", middleware.RequirePermission("project", "read"), config.ProjectHandler.ListProjects)
				projects.POST("", middleware.RequirePermission("project", "write"), config.ProjectHandler.CreateProject)
				projects.GET("/:id", middleware.RequirePermission("project", "read"), config.ProjectHandler.GetProject)
				projects.PUT("/:id", middleware.RequirePermission("project", "write"), config.ProjectHandler.UpdateProject)
				projects.DELETE("/:id", middleware.RequirePermission("project", "delete"), config.ProjectHandler.DeleteProject)
			}
		}

		sys := tenant.Group("/system")
		{
			sys.GET("/tags", middleware.RequirePermission("ticket_tag", "read"), config.CommonHandler.ListTags)
			sys.GET("/audit-logs", middleware.RequirePermission("audit", "read"), config.CommonHandler.GetAuditLogs)
		}

		// B7/Bug10: 顶层路由别名（兼容前端 /api/v1/{departments,teams,tags,admin/tenants} 旧路径）
		// 实际业务仍在 /org/* 与 /system/* 与 /tenants，旧路径保持只读 GET，避免破坏现有调用方
		{
			tenant.GET("/departments", middleware.RequirePermission("department", "read"), config.CommonHandler.ListDepartments)
			tenant.GET("/departments/tree", middleware.RequirePermission("department", "read"), config.CommonHandler.GetDepartmentTree)
			tenant.GET("/teams", middleware.RequirePermission("team", "read"), config.CommonHandler.ListTeams)
			tenant.GET("/tags", middleware.RequirePermission("ticket_tag", "read"), config.CommonHandler.ListTags)
		}
		if config.TenantHandler != nil {
			admin := tenant.Group("/admin")
			{
				admin.GET("/tenants", middleware.RequirePermission("tenant", "read"), config.TenantHandler.ListTenants)
			}
		}

		// Role & Permission Controllers (database-backed with tenant isolation)
		if config.RBACHandler != nil {
			roles := tenant.Group("/roles")
			{
				roles.GET("", middleware.RequirePermission("role", "read"), config.RBACHandler.ListRoles)
				roles.POST("", middleware.RequirePermission("role", "write"), config.RBACHandler.CreateRole)
				roles.GET("/:id", middleware.RequirePermission("role", "read"), config.RBACHandler.GetRole)
				roles.PUT("/:id", middleware.RequirePermission("role", "write"), config.RBACHandler.UpdateRole)
				roles.DELETE("/:id", middleware.RequirePermission("role", "delete"), config.RBACHandler.DeleteRole)
				roles.POST("/:id/permissions", middleware.RequirePermission("role", "write"), config.RBACHandler.AssignPermissions)
			}
		}

		if config.RBACHandler != nil {
			permissions := tenant.Group("/permissions")
			{
				permissions.GET("", middleware.RequirePermission("permission", "read"), config.RBACHandler.ListPermissions)
				permissions.GET("/meta", middleware.RequirePermission("permission", "read"), config.RBACHandler.GetPermissionCatalogMeta)
				permissions.GET("/:id", middleware.RequirePermission("permission", "read"), config.RBACHandler.GetPermission)
				permissions.POST("", middleware.RequirePermission("role", "write"), config.RBACHandler.CreatePermission)
				permissions.POST("/init", middleware.RequirePermission("role", "write"), config.RBACHandler.InitDefaultPermissions)
				// 运行期策略配置：改风险等级/主体授权/审批强度，改完即时生效。
				permissions.PUT("/:id", middleware.RequirePermission("role", "write"), config.RBACHandler.UpdatePermission)
				permissions.DELETE("/:id", middleware.RequirePermission("role", "write"), config.RBACHandler.DeletePermission)
			}
		}

		// Menu Controllers (database-backed with tenant isolation)
		if config.RBACHandler != nil {
			menus := tenant.Group("/menus")
			{
				menus.GET("", middleware.RequirePermission("system_config", "read"), config.RBACHandler.ListMenus)
				menus.POST("", middleware.RequirePermission("system_config", "write"), config.RBACHandler.CreateMenu)
				menus.GET("/export", middleware.RequirePermission("system_config", "read"), config.RBACHandler.ExportMenus)
				menus.GET("/:id", middleware.RequirePermission("system_config", "read"), config.RBACHandler.GetMenu)
				menus.PUT("/:id", middleware.RequirePermission("system_config", "write"), config.RBACHandler.UpdateMenu)
				menus.DELETE("/:id", middleware.RequirePermission("system_config", "write"), config.RBACHandler.DeleteMenu)
				menus.POST("/init", middleware.RequirePermission("system_config", "write"), config.RBACHandler.InitDefaultMenus)
			}
		}

		// Tenant Management (admin only)
		if config.TenantHandler != nil {
			tenants := tenant.Group("/tenants")
			{
				tenants.GET("", middleware.RequirePermission("tenant", "read"), config.TenantHandler.ListTenants)
				tenants.POST("", middleware.RequirePermission("tenant", "write"), config.TenantHandler.CreateTenant)
				tenants.GET("/:id", middleware.RequirePermission("tenant", "read"), config.TenantHandler.GetTenant)
				tenants.PUT("/:id", middleware.RequirePermission("tenant", "write"), config.TenantHandler.UpdateTenant)
				tenants.DELETE("/:id", middleware.RequirePermission("tenant", "write"), config.TenantHandler.DeleteTenant)
				tenants.PUT("/:id/status", middleware.RequirePermission("tenant", "write"), config.TenantHandler.UpdateTenantStatus)
				tenants.GET("/:id/initialization", middleware.RequirePermission("tenant", "read"), config.TenantHandler.GetInitializationStatus)
			}
		}

		// Notification Preferences
		if config.NotificationHandler != nil {
			config.Logger.Info("Registering notification-preferences routes")
			notifPrefs := tenant.Group("/notification-preferences")
			{
				notifPrefs.GET("", middleware.RequirePermission("notification", "read"), config.NotificationHandler.ListPreferences)
				notifPrefs.GET("/event-types", middleware.RequirePermission("notification", "read"), config.NotificationHandler.ListEventTypes)
				notifPrefs.GET("/:event_type", middleware.RequirePermission("notification", "read"), config.NotificationHandler.GetPreference)
				notifPrefs.POST("", middleware.RequirePermission("notification", "create"), config.NotificationHandler.CreateOrUpdatePreference)
				notifPrefs.PUT("", middleware.RequirePermission("notification", "write"), config.NotificationHandler.BulkUpdatePreferences)
				notifPrefs.DELETE("/:event_type", middleware.RequirePermission("notification", "write"), config.NotificationHandler.DeletePreference)
				notifPrefs.POST("/reset", middleware.RequirePermission("notification", "write"), config.NotificationHandler.ResetPreferences)
				notifPrefs.POST("/init", middleware.RequirePermission("notification", "create"), config.NotificationHandler.InitializeDefaultPreferences)
			}
		}

		// Notifications
		if config.NotificationHandler != nil {
			notifications := tenant.Group("/notifications")
			{
				notifications.GET("", middleware.RequirePermission("notification", "read"), config.NotificationHandler.GetNotifications)
				notifications.GET("/unread-count", middleware.RequirePermission("notification", "read"), config.NotificationHandler.GetUnreadCount)
				notifications.PUT("/:id/read", middleware.RequirePermission("notification", "write"), config.NotificationHandler.MarkNotificationRead)
				notifications.PUT("/read-all", middleware.RequirePermission("notification", "write"), config.NotificationHandler.MarkAllNotificationsRead)
				notifications.PUT("/batch/read", middleware.RequirePermission("notification", "write"), config.NotificationHandler.MarkNotificationsRead)
				notifications.DELETE("/batch", middleware.RequirePermission("notification", "write"), config.NotificationHandler.DeleteNotifications)
				notifications.DELETE("/:id", middleware.RequirePermission("notification", "write"), config.NotificationHandler.DeleteNotification)
				notifications.POST("", middleware.RequirePermission("notification", "create"), config.NotificationHandler.CreateNotification)
				// 渠道诊断：回答「为什么我没收到通知」——渠道是否装配、是否健康、
				// 当前用户是否配置了收件目标。只读，不触发真实发送。
				if config.NotificationChannelHandler != nil {
					notifications.GET("/channels", middleware.RequirePermission("notification", "read"), config.NotificationChannelHandler.GetChannels)
				}
			}
		}

		// Notification deliveries（投递审计读面）
		//
		// 独立一级前缀而非 /notifications/deliveries：后者会与已注册的
		// /notifications/:id 参数路由在同一路径段上产生静态/通配冲突。
		if config.NotificationDeliveryHandler != nil {
			deliveries := tenant.Group("/notification-deliveries")
			{
				deliveries.GET("", middleware.RequirePermission("notification", "read"), config.NotificationDeliveryHandler.ListDeliveries)
				deliveries.GET("/stats", middleware.RequirePermission("notification", "read"), config.NotificationDeliveryHandler.GetDeliveryStats)
				deliveries.POST("/:id/retry", middleware.RequirePermission("notification", "write"), config.NotificationDeliveryHandler.RetryDelivery)
			}
		}
	}
}
