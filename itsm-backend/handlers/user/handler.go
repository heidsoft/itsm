package user

import (
	"bytes"
	"encoding/csv"
	"errors"
	"strconv"
	"strings"

	"itsm-backend/common"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/dto"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// UserHandler HTTP handlers for user domain
type UserHandler struct {
	userService Service
	logger      *zap.SugaredLogger
}

// NewHandler creates a new UserHandler
func NewHandler(userService Service, logger *zap.SugaredLogger) *UserHandler {
	return &UserHandler{
		userService: userService,
		logger:      logger,
	}
}

// mapUserServiceError 把 service 层已分类的输入校验错误映射为 400（业务码 1002）并透出原因。
// 未分类错误返回 false，由调用方按内部错误处理，避免把驱动层细节透给客户端。
func mapUserServiceError(c *gin.Context, err error) bool {
	var appErr *common.AppError
	if !errors.As(err, &appErr) {
		return false
	}
	if appErr.Code != common.ErrCodeValidation {
		return false
	}
	common.Fail(c, common.ValidationError, appErr.Message)
	return true
}

// mapLastAdminError 把「租户最后管理员保护」哨兵映射为 403 + 可行动文案。
// 必须放在通用 FailWithErr 之前：后者会把领域文案折叠成「操作失败」，
// 管理员无从知道应先新增或提升另一名管理员。
func mapLastAdminError(c *gin.Context, err error) bool {
	if errors.Is(err, dto.ErrTenantLastAdministrator) {
		common.Fail(c, common.ForbiddenCode, dto.ErrTenantLastAdministrator.Error())
		return true
	}
	return false
}

// mainRoleVocabulary 是 users.role 接受的主角色词表，与 dto.CreateUserRequest 的
// oneof 校验保持一致；文案用它告诉调用方到底能填什么。
const mainRoleVocabulary = "super_admin/admin/sysadmin/security_admin/audit_admin/it_admin/manager/agent/technician/end_user"

// userExportMaxRows 是用户 CSV 导出的单次上限。ListUsers 有内存分页，
// 导出取全量口径但必须封顶，防止无界查询。
const userExportMaxRows = 5000

// userCreateBindingMessage 把「role 字段不合法」从通用「请求参数错误」里拆出来。
// 实践角色（knowledge_manager、cmdb_admin 等）本就不在 users.role 词表里，只能通过
// roleIds 以 M2M 叠加；只回一句「请求参数错误」会让调用方以为服务端故障，无从知道
// 该换字段还是换值。
func userCreateBindingMessage(req dto.CreateUserRequest, bindErr error) string {
	if bindErr == nil || !strings.Contains(bindErr.Error(), "CreateUserRequest.Role") {
		return "请求参数错误"
	}
	if practice := strings.TrimSpace(req.Role); domainrole.IsPracticeCode(practice) {
		return practice + " 是实践角色，不能写在 role 字段：请通过 roleIds 分配；role 只接受主角色（" + mainRoleVocabulary + "）"
	}
	return "role 必须是主角色（" + mainRoleVocabulary + "）；实践角色请通过 roleIds 分配"
}

// CreateUser 创建用户
// @Summary 创建用户
// @Description 创建新用户
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param user body dto.CreateUserRequest true "用户信息"
// @Success 200 {object} common.Response{data=dto.UserResponse}
// @Failure 400 {object} common.Response
// @Router /api/v1/users [post]
func (h *UserHandler) CreateUser(c *gin.Context) {
	var req dto.CreateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, userCreateBindingMessage(req, err))
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	// 跨租户创建用户仅允许 super_admin（MSP 场景）。
	// 提前为独立前置校验，判据用请求里的 req.TenantID（调用方的真实意图），
	// 不依赖 req.Role / req.RoleIDs 是否填写——原实现把该检查嵌在
	// if req.Role != "" 分支内，且判据是 targetTenantID != tenantID，
	// 而 targetTenantID 只可能在下面 super_admin 分支被改写，条件恒假，
	// 等于没有这道检查。
	callerRole := c.GetString("role")
	if req.TenantID > 0 && req.TenantID != tenantID && callerRole != "super_admin" {
		common.Forbidden(c, "无权限跨租户创建用户")
		return
	}

	// 确定目标租户：对于super_admin且请求中指定了tenant_id，使用请求中的；否则使用上下文中的
	targetTenantID := tenantID
	if callerRole == "super_admin" && req.TenantID > 0 {
		targetTenantID = req.TenantID
	}

	// 角色越权防护（C3 修复）：调用者不能分配高于自身权限的角色。
	// Rank/IsBuiltinCode 单一事实源在 domain/role——sysadmin/security_admin/audit_admin
	// 必须高于 admin，否则持 user:write 的 admin 可铸造等价超管账号。
	if strings.TrimSpace(req.Role) != "" {
		targetRole := normalizeRole(req.Role)
		if !domainrole.IsBuiltinCode(targetRole) {
			common.Forbidden(c, "无效的用户角色")
			return
		}
		if domainrole.Rank(targetRole) > domainrole.Rank(callerRole) {
			common.Forbidden(c, "无权限分配高于自身角色的用户角色")
			return
		}
	}
	// RoleIDs 越权防护：roleIds 中的角色不得高于调用者自身权限等级
	if len(req.RoleIDs) > 0 {
		if err := h.userService.CanGrantRoles(c.Request.Context(), targetTenantID, req.RoleIDs, callerRole); err != nil {
			common.ForbiddenWithErr(c, err, "权限不足")
			return
		}
	}

	user, err := h.userService.CreateUser(c.Request.Context(), &req, targetTenantID)
	if err != nil {
		h.logger.Errorf("创建用户失败: %v", err)
		if mapUserServiceError(c, err) {
			return
		}
		// 业务错误：用户名/邮箱重复
		if strings.Contains(err.Error(), "已存在") {
			common.ParamErrorWithErr(c, err, "请求参数错误")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	response := dto.ToUserDetailResponse(user)

	common.Success(c, response)
}

// ListUsers 获取用户列表
// @Summary 获取用户列表
// @Description 分页获取用户列表
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param page query int false "页码" default(1)
// @Param pageSize query int false "每页数量" default(10)
// @Param status query string false "状态过滤" Enums(active, inactive)
// @Param department query string false "部门过滤"
// @Param search query string false "搜索关键词"
// @Success 200 {object} common.Response{data=dto.PagedUsersResponse}
// @Failure 400 {object} common.Response
// @Router /api/v1/users [get]
func (h *UserHandler) ListUsers(c *gin.Context) {
	var req dto.ListUsersRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	// 设置默认值
	if req.Page <= 0 {
		req.Page = 1
	}
	if req.PageSize <= 0 {
		req.PageSize = 10
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	result, err := h.userService.ListUsers(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorf("获取用户列表失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, result)
}

// GetUser 获取用户详情
// @Summary 获取用户详情
// @Description 根据ID获取用户详情
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param id path int true "用户ID"
// @Success 200 {object} common.Response{data=dto.UserResponse}
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/users/{id} [get]
func (h *UserHandler) GetUser(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "用户ID格式错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	user, err := h.userService.GetUserByID(c.Request.Context(), id, tenantID)
	if err != nil {
		h.logger.Errorf("获取用户详情失败: %v", err)
		if strings.Contains(err.Error(), "用户不存在") {
			common.NotFound(c, "用户不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	response := dto.ToUserDetailResponse(user)

	common.Success(c, response)
}

// UpdateUser 更新用户信息
// @Summary 更新用户信息
// @Description 更新用户信息
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param id path int true "用户ID"
// @Param user body dto.UpdateUserRequest true "用户信息"
// @Success 200 {object} common.Response{data=dto.UserResponse}
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/users/{id} [put]
func (h *UserHandler) UpdateUser(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "用户ID格式错误")
		return
	}

	var req dto.UpdateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	// 角色越权防护（C3 修复）
	callerRole := c.GetString("role")
	if strings.TrimSpace(req.Role) != "" {
		targetRole := normalizeRole(req.Role)
		if !domainrole.IsBuiltinCode(targetRole) {
			common.Forbidden(c, "无效的用户角色")
			return
		}
		if domainrole.Rank(targetRole) > domainrole.Rank(callerRole) {
			common.Forbidden(c, "无权限分配高于自身角色的用户角色")
			return
		}
	}
	// RoleIDs 越权防护：roleIds 中的角色不得高于调用者自身权限等级
	if len(req.RoleIDs) > 0 {
		if err := h.userService.CanGrantRoles(c.Request.Context(), tenantID, req.RoleIDs, callerRole); err != nil {
			common.ForbiddenWithErr(c, err, "权限不足")
			return
		}
	}

	user, err := h.userService.UpdateUser(c.Request.Context(), id, &req, tenantID)
	if err != nil {
		h.logger.Errorf("更新用户失败: %v", err)
		if mapLastAdminError(c, err) {
			return
		}
		if strings.Contains(err.Error(), "用户不存在") {
			common.NotFound(c, "用户不存在")
			return
		}
		if strings.Contains(err.Error(), "已存在") {
			common.ParamErrorWithErr(c, err, "请求参数错误")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	response := dto.ToUserDetailResponse(user)

	common.Success(c, response)
}

// DeleteUser 删除用户
// @Summary 删除用户
// @Description 删除用户（软删除）
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param id path int true "用户ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/users/{id} [delete]
// ensureTargetRankNotAboveCaller 越权防护：目标用户的角色层级不得高于调用者
// （如 admin 不得删除/停用同租户 sysadmin/super_admin——Rank 单一源在 domain/role）。
// 目标不存在时放行，交由后续用例统一报「用户不存在」。
func (h *UserHandler) ensureTargetRankNotAboveCaller(c *gin.Context, targetID, tenantID int) bool {
	target, err := h.userService.GetUserByID(c.Request.Context(), targetID, tenantID)
	if err != nil {
		return false
	}
	callerRole := c.GetString("role")
	if domainrole.Rank(string(target.Role)) > domainrole.Rank(callerRole) {
		common.Forbidden(c, "无权限操作高于自身角色的用户")
		return true
	}
	return false
}

// ensureBatchTargetsRankNotAboveCaller 批量越权防护：逐个目标复用单用户秩守卫，
// 任一目标层级高于调用者即整批拒绝（fail-closed，service 零写入）。
// 目标不存在时单用户守卫放行，交由 BatchUpdateUsers service 按既有语义报
// 「部分用户不存在或不属于当前租户」，错误契约不变。
func (h *UserHandler) ensureBatchTargetsRankNotAboveCaller(c *gin.Context, ids []int, tenantID int) bool {
	for _, id := range ids {
		if h.ensureTargetRankNotAboveCaller(c, id, tenantID) {
			return true
		}
	}
	return false
}

func (h *UserHandler) DeleteUser(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "用户ID格式错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	if h.ensureTargetRankNotAboveCaller(c, id, tenantID) {
		return
	}

	err = h.userService.DeleteUser(c.Request.Context(), id, tenantID)
	if err != nil {
		h.logger.Errorf("删除用户失败: %v", err)
		if mapLastAdminError(c, err) {
			return
		}
		if strings.Contains(err.Error(), "用户不存在") {
			common.NotFound(c, "用户不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, nil)
}

// ChangeUserStatus 更改用户状态
// @Summary 更改用户状态
// @Description 激活或禁用用户
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param id path int true "用户ID"
// @Param status body dto.ChangeUserStatusRequest true "状态信息"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/users/{id}/status [put]
func (h *UserHandler) ChangeUserStatus(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "用户ID格式错误")
		return
	}

	var req dto.ChangeUserStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	// 获取当前登录用户ID
	currentUserID := c.GetInt("user_id")
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	if h.ensureTargetRankNotAboveCaller(c, id, tenantID) {
		return
	}

	err = h.userService.ChangeUserStatus(c.Request.Context(), id, req.Active, currentUserID, tenantID)
	if err != nil {
		h.logger.Errorf("更改用户状态失败: %v", err)
		if mapLastAdminError(c, err) {
			return
		}
		if strings.Contains(err.Error(), "用户不存在") {
			common.NotFound(c, "用户不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, nil)
}

// ResetPassword 重置用户密码
// @Summary 重置用户密码
// @Description 管理员重置用户密码
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param id path int true "用户ID"
// @Param password body dto.ResetPasswordRequest true "新密码"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/users/{id}/reset-password [put]
func (h *UserHandler) ResetPassword(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "用户ID格式错误")
		return
	}

	var req dto.ResetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	// 与 DeleteUser / ChangeUserStatus 同源的越权防护：禁止重置角色层级高于自身的账号密码。
	// 缺失此守卫时，admin 可重置同租户 sysadmin/super_admin 的密码并登录接管其权限。
	if h.ensureTargetRankNotAboveCaller(c, id, tenantID) {
		return
	}

	err = h.userService.ResetPassword(c.Request.Context(), id, req.NewPassword, tenantID)
	if err != nil {
		h.logger.Errorf("重置密码失败: %v", err)
		if strings.Contains(err.Error(), "用户不存在") {
			common.NotFound(c, "用户不存在")
			return
		}
		if mapUserServiceError(c, err) {
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, nil)
}

// GetUserStats 获取用户统计
// @Summary 获取用户统计
// @Description 获取用户统计信息
// @Tags 用户管理
// @Accept json
// @Produce json
// @Success 200 {object} common.Response{data=object}
// @Failure 400 {object} common.Response
// @Router /api/v1/users/stats [get]
func (h *UserHandler) GetUserStats(c *gin.Context) {
	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	stats, err := h.userService.GetUserStats(c.Request.Context(), tenantID)
	if err != nil {
		h.logger.Errorf("获取用户统计失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, stats)
}

// BatchUpdateUsers 批量更新用户
// @Summary 批量更新用户
// @Description 批量更新用户状态或部门
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param request body dto.BatchUpdateUsersRequest true "批量更新请求"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Router /api/v1/users/batch [put]
func (h *UserHandler) BatchUpdateUsers(c *gin.Context) {
	var req dto.BatchUpdateUsersRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}
	req.OperatorID = c.GetInt("user_id")

	// 与单用户 Delete/Status/ResetPassword 同源的越权防护：批量操作不得包含层级高于自身的用户。
	// 缺失此守卫时，admin 可批量停用/调部门同租户 sysadmin/super_admin，绕过单用户路径的秩守卫。
	if h.ensureBatchTargetsRankNotAboveCaller(c, req.UserIDs, tenantID) {
		return
	}

	err := h.userService.BatchUpdateUsers(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorf("批量更新用户失败: %v", err)
		if mapLastAdminError(c, err) {
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, nil)
}

// SearchUsers 搜索用户
// @Summary 搜索用户
// @Description 搜索用户
// @Tags 用户管理
// @Accept json
// @Produce json
// @Param keyword query string true "搜索关键词"
// @Param limit query int false "限制数量" default(10)
// @Success 200 {object} common.Response{data=[]dto.UserResponse}
// @Failure 400 {object} common.Response
// @Router /api/v1/users/search [get]
func (h *UserHandler) SearchUsers(c *gin.Context) {
	var req dto.SearchUsersRequest
	// 兼容：测试与部分调用方使用 POST+JSON；也支持 GET+Query
	if c.Request.Method == "POST" {
		if err := c.ShouldBindJSON(&req); err != nil {
			h.logger.Errorf("参数绑定失败: %v", err)
			common.ParamErrorWithErr(c, err, "请求参数错误")
			return
		}
	} else {
		if err := c.ShouldBindQuery(&req); err != nil {
			h.logger.Errorf("参数绑定失败: %v", err)
			common.ParamErrorWithErr(c, err, "请求参数错误")
			return
		}
	}

	if strings.TrimSpace(req.Keyword) == "" {
		common.Fail(c, 1001, "搜索关键词不能为空")
		return
	}

	// 设置默认限制
	if req.PageSize <= 0 {
		req.PageSize = 10
	}

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	users, err := h.userService.SearchUsers(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorf("搜索用户失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, users)
}

// normalizeRole 将前端传入的角色归一化（user -> end_user）
func normalizeRole(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "user" {
		return "end_user"
	}
	return r
}

// ExportUsers handles GET /api/v1/users/export
// @Summary 导出用户
// @Description 按查询条件导出当前租户用户列表为 CSV（含 UTF-8 BOM，Excel 可直接打开）。
// @Description 前端 UserApi.exportUsers 以 Blob 下载；此前后端未注册该路由，
// @Description 请求落入 GET /users/:id 返回「用户ID格式错误」，导出功能不可用（2026-12-05 实测）。
// @Tags 用户管理
// @Produce text/csv
// @Param status query string false "状态过滤" Enums(active, inactive)
// @Param department query string false "部门过滤"
// @Param search query string false "搜索关键词"
// @Success 200 {file} csv
// @Failure 403 {object} common.Response "缺少 user:read 权限"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/users/export [get]
func (h *UserHandler) ExportUsers(c *gin.Context) {
	var req dto.ListUsersRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	// 导出按全量口径，不消费前端分页参数；条数上限防止误操作拖垮内存。
	req.Page = 1
	req.PageSize = userExportMaxRows

	tenantID := c.GetInt("tenant_id")
	if tenantID == 0 {
		common.Fail(c, common.UnauthorizedCode, "租户信息缺失")
		return
	}

	result, err := h.userService.ListUsers(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorf("导出用户列表失败: %v", err)
		common.FailWithErr(c, err, "导出失败")
		return
	}

	var buf bytes.Buffer
	// UTF-8 BOM：没有它 Excel 按本地编码解析，中文表头/姓名乱码。
	buf.WriteString("\xEF\xBB\xBF")
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"用户名", "姓名", "邮箱", "部门", "手机号", "角色", "状态", "创建时间"})
	for _, u := range result.Items {
		status := "禁用"
		if u.Active {
			status = "活跃"
		}
		_ = w.Write([]string{
			u.Username, u.Name, u.Email, u.Department, u.Phone,
			u.Role, status, u.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	w.Flush()

	c.Header("Content-Disposition", `attachment; filename="users.csv"`)
	c.Data(200, "text/csv; charset=utf-8", buf.Bytes())
}
