package tenant

import (
	"strconv"

	"itsm-backend/common"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/dto"
	"itsm-backend/ent"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Handler HTTP handler for tenant domain
type Handler struct {
	svc            Service
	initialization *InitializationService
	logger         *zap.SugaredLogger
}

// NewHandler creates a new tenant handler
func NewHandler(svc Service, initialization *InitializationService, logger *zap.SugaredLogger) *Handler {
	return &Handler{svc: svc, initialization: initialization, logger: logger}
}

// GetInitializationStatus 返回租户产品基线的真实安装状态：
// 逐组件只读验证 + outbox 命令状态 + 历史版本标记。只读，不写任何数据。

// @Summary 获取租户初始化状态
// @Description 只读验证租户产品基线各组件的安装状态与 outbox 命令状态，不写任何数据。权限码 tenant:read。
// @Tags 租户管理
// @Produce json
// @Param id path int true "租户ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response "无效ID"
// @Failure 403 {object} common.Response "缺少 tenant:read 权限"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants/{id}/initialization [get]
func (h *Handler) GetInitializationStatus(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "无效的租户ID")
		return
	}
	if h.initialization == nil {
		common.Fail(c, common.ServerErrorCode, "初始化状态服务未配置")
		return
	}
	status, err := h.initialization.Status(c.Request.Context(), id)
	if err != nil {
		h.logger.Errorf("读取租户初始化状态失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, status)
}

// protectedSystemTenantCode 是平台默认/系统租户的稳定标识。它一旦被暂停或过期，
// 租户中间件会对所有请求 fail-closed（2003），连「恢复」入口自身都会 403，导致整站锁死。
const protectedSystemTenantCode = "default"

// isLockingTenantStatus 报告某状态是否会把租户移出服务（暂停/过期/删除）。
func isLockingTenantStatus(status string) bool {
	switch status {
	case "suspended", "expired", "deleted":
		return true
	default:
		return false
	}
}

// allowedTenantStatusTransitions 状态白名单：deleted 不在其中——软删除必须走
// DELETE /tenants/:id（带「租户下还有用户拒绝删除」守卫），经 status 接口直写
// "deleted" 会绕过该守卫。
var allowedTenantStatusTransitions = map[string]bool{
	"active":    true,
	"suspended": true,
	"expired":   true,
}

// ensureTenantScope 非平台超管只能管理自身租户：越权写其他租户（暂停/软删/改计划域名）
// 写入 HTTP 403 并返回 true（调用方据此中止）。
func (h *Handler) ensureTenantScope(c *gin.Context, targetTenantID int) bool {
	callerRole := c.GetString("role")
	if domainrole.IsSuperAdmin(callerRole) {
		return false
	}
	if callerTenant := c.GetInt("tenant_id"); callerTenant != 0 && callerTenant == targetTenantID {
		return false
	}
	common.Forbidden(c, "无权限操作其他租户")
	return true
}

// blockIfLockingSystemTenant 加载目标租户，若为系统默认租户且操作会将其锁定，
// 写入 HTTP 409 并返回 true（调用方据此中止）。加载失败时不拦截，交由后续用例处理。
func (h *Handler) blockIfLockingSystemTenant(c *gin.Context, tenantID int, status, verb string) bool {
	target, err := h.svc.GetTenant(c.Request.Context(), tenantID)
	if err != nil || target == nil {
		return false
	}
	if target.Code == protectedSystemTenantCode && isLockingTenantStatus(status) {
		common.Conflict(c, "系统默认租户不允许"+verb, gin.H{"tenantId": tenantID, "code": target.Code})
		return true
	}
	return false
}

// CreateTenant creates a new tenant

// @Summary 创建租户
// @Description 新建租户；编码需符合 字母数字开头+字母数字下划线连字符 约束。权限码 tenant:write。
// @Tags 租户管理
// @Produce json
// @Param body body dto.CreateTenantRequest true "租户创建请求"
// @Success 200 {object} common.Response{data=dto.TenantResponse}
// @Failure 400 {object} common.Response "参数错误或编码非法"
// @Failure 403 {object} common.Response "缺少 tenant:write 权限"
// @Failure 409 {object} common.Response "租户编码已存在"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants [post]
func (h *Handler) CreateTenant(c *gin.Context) {
	var req dto.CreateTenantRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	if !common.IsValidTenantCode(req.Code) {
		common.Fail(c, common.ParamErrorCode, "租户编码只能包含字母、数字、下划线或连字符，且需以字母或数字开头")
		return
	}

	tenant, err := h.svc.CreateTenant(c.Request.Context(), &req)
	if err != nil {
		h.logger.Errorf("创建租户失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	h.recordAudit(c, "tenant.create", tenant.ID, "tenant_code", req.Code, "tenant_name", req.Name)
	common.Success(c, dto.ToTenantResponse(tenant))
}

// ListTenants lists tenants with pagination

// @Summary 列出租户
// @Description 分页列出可见租户。平台超管可读全量，其余按自身租户范围收敛；兼容 /admin/tenants 旧路径。权限码 tenant:read。
// @Tags 租户管理
// @Produce json
// @Param page query int false "页码" default(1)
// @Param pageSize query int false "页长" default(10)
// @Success 200 {object} common.Response{data=dto.TenantListResponse}
// @Failure 403 {object} common.Response "缺少 tenant:read 权限"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants [get]
func (h *Handler) ListTenants(c *gin.Context) {
	h.listTenants(c)
}

// UpdateTenantStatus updates a tenant's status

// @Summary 更新租户状态
// @Description 变更租户状态。白名单仅 active/suspended/expired；deleted 必须走 DELETE 以保留「仍有用户拒绝删除」守卫。系统默认租户禁止锁定为 suspended/expired，返回 409。
// @Tags 租户管理
// @Produce json
// @Param id path int true "租户ID"
// @Param body body map[string]interface{} true "含 status 字段"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response "无效ID或非法状态"
// @Failure 403 {object} common.Response "越权或缺少 tenant:write 权限"
// @Failure 404 {object} common.Response "租户不存在"
// @Failure 409 {object} common.Response "系统默认租户禁止锁定"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants/{id}/status [put]
func (h *Handler) UpdateTenantStatus(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "无效的租户ID")
		return
	}

	var req map[string]string
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	status, exists := req["status"]
	if !exists {
		common.Fail(c, 1001, "缺少状态参数")
		return
	}
	if !allowedTenantStatusTransitions[status] {
		common.Fail(c, common.ParamErrorCode, "无效的租户状态，允许值: active/suspended/expired")
		return
	}

	if h.ensureTenantScope(c, id) {
		return
	}

	if h.blockIfLockingSystemTenant(c, id, status, "暂停或过期") {
		return
	}

	err = h.svc.UpdateTenantStatus(c.Request.Context(), id, status)
	if err != nil {
		h.logger.Errorf("更新租户状态失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	h.recordAudit(c, "tenant.status.update", id, "new_status", status)
	common.Success(c, nil)
}

// GetTenant gets a tenant by ID

// @Summary 获取租户详情
// @Description 按 ID 读取租户详情。非平台超管只能读自身租户。权限码 tenant:read。
// @Tags 租户管理
// @Produce json
// @Param id path int true "租户ID"
// @Success 200 {object} common.Response{data=dto.TenantResponse}
// @Failure 400 {object} common.Response "无效ID"
// @Failure 403 {object} common.Response "越权或缺少 tenant:read 权限"
// @Failure 404 {object} common.Response "租户不存在"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants/{id} [get]
func (h *Handler) GetTenant(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "无效的租户ID")
		return
	}

	// 与写路径同一道租户收口：租户详情含计费/套餐等经营元数据，
	// 非平台超管读他租户详情必须 fail-closed（2026-12-05 多租户实测泄漏）。
	if h.ensureTenantScope(c, id) {
		return
	}

	tenant, err := h.svc.GetTenant(c.Request.Context(), id)
	if err != nil {
		h.logger.Errorf("获取租户详情失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, dto.ToTenantResponse(tenant))
}

// UpdateTenant updates a tenant

// @Summary 更新租户
// @Description 按 ID 更新租户信息。非平台超管只能改自身租户。权限码 tenant:write。
// @Tags 租户管理
// @Produce json
// @Param id path int true "租户ID"
// @Param body body dto.UpdateTenantRequest true "租户更新请求"
// @Success 200 {object} common.Response{data=dto.TenantResponse}
// @Failure 400 {object} common.Response "参数错误"
// @Failure 403 {object} common.Response "越权或缺少 tenant:write 权限"
// @Failure 404 {object} common.Response "租户不存在"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants/{id} [put]
func (h *Handler) UpdateTenant(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "无效的租户ID")
		return
	}

	var req dto.UpdateTenantRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	if h.ensureTenantScope(c, id) {
		return
	}

	if req.Status != nil && h.blockIfLockingSystemTenant(c, id, *req.Status, "暂停或过期") {
		return
	}

	tenant, err := h.svc.UpdateTenant(c.Request.Context(), id, &req)
	if err != nil {
		h.logger.Errorf("更新租户失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	h.recordAudit(c, "tenant.update", id, "tenant_code", tenant.Code)
	common.Success(c, dto.ToTenantResponse(tenant))
}

// DeleteTenant deletes a tenant

// @Summary 删除租户
// @Description 软删除租户；仍有用户时拒绝删除（409）。系统默认租户禁止删除。权限码 tenant:write。
// @Tags 租户管理
// @Produce json
// @Param id path int true "租户ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response "无效ID"
// @Failure 403 {object} common.Response "越权或缺少 tenant:write 权限"
// @Failure 404 {object} common.Response "租户不存在"
// @Failure 409 {object} common.Response "仍有用户或系统默认租户"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/tenants/{id} [delete]
func (h *Handler) DeleteTenant(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.Fail(c, 1001, "无效的租户ID")
		return
	}

	if h.ensureTenantScope(c, id) {
		return
	}

	if h.blockIfLockingSystemTenant(c, id, "deleted", "删除") {
		return
	}

	err = h.svc.DeleteTenant(c.Request.Context(), id)
	if err != nil {
		h.logger.Errorf("删除租户失败: %v", err)
		common.FailWithErr(c, err, "操作失败")
		return
	}

	h.recordAudit(c, "tenant.delete", id)
	common.Success(c, nil)
}

// recordAudit emits a structured audit log entry for a tenant write action.
func (h *Handler) recordAudit(c *gin.Context, action string, tenantID int, fields ...any) {
	args := []any{
		"action", action,
		"tenant_id", tenantID,
		"operator_id", c.GetInt("user_id"),
		"operator_role", c.GetString("role"),
		"client_ip", c.ClientIP(),
	}
	args = append(args, fields...)
	h.logger.Infow("tenant audit", args...)
}

// ListTenantsAdmin lists all tenants for admin (no tenant middleware required)
func (h *Handler) ListTenantsAdmin(c *gin.Context) {
	h.listTenants(c)
}

// listTenants 是两个租户列表端点的共享实现（普通租管面 / 平台管理面）。
//
// 合并原因：两处此前是逐字重复的 30 行响应构造，导致任何列表口径改动
// 都要同步改两遍——缺陷 O8 的「资源使用恒 0」就是这样漏掉的。
func (h *Handler) listTenants(c *gin.Context) {
	var req dto.ListTenantsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		h.logger.Errorf("参数绑定失败: %v", err)
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	ctx := c.Request.Context()
	var tenants []*ent.Tenant
	var total int
	if domainrole.IsSuperAdmin(c.GetString("role")) {
		var err error
		tenants, total, err = h.svc.ListTenants(ctx, &req)
		if err != nil {
			h.logger.Errorf("获取租户列表失败: %v", err)
			common.FailWithErr(c, err, "操作失败")
			return
		}
	} else {
		// 非平台超管只能看到本租户：租户列表带他租户的计费/套餐等经营元数据，
		// 列表读面必须与 GetTenant 同一口径收口（2026-12-05 多租户实测泄漏）。
		callerTenantID := c.GetInt("tenant_id")
		if callerTenantID <= 0 {
			common.Forbidden(c, "缺少租户上下文")
			return
		}
		own, err := h.svc.GetTenant(ctx, callerTenantID)
		if err != nil {
			h.logger.Errorf("获取本租户失败: %v", err)
			common.FailWithErr(c, err, "操作失败")
			return
		}
		tenants, total = ownTenantPage(own, &req)
	}

	tenantResponses := make([]dto.TenantResponse, len(tenants))
	tenantIDs := make([]int, 0, len(tenants))
	for i, tenant := range tenants {
		response := dto.ToTenantResponse(tenant)
		if response == nil {
			continue
		}
		tenantResponses[i] = *response
		tenantIDs = append(tenantIDs, tenant.ID)
	}

	// 资源使用读数（缺陷 O8）。聚合失败**不**让列表整体失败——租户管理页
	// 的核心价值是租户本身，统计数字缺失不应把页面打空；此时字段保持 nil
	// （前端显示「—」而非 0），并在日志留痕。
	var usage map[int]dto.TenantUsageStat
	var usageErr error
	if len(tenantIDs) > 0 {
		usage, usageErr = h.svc.TenantUsageStats(ctx, tenantIDs)
	}
	if usageErr != nil {
		h.logger.Warnw("聚合租户资源使用失败，响应不含统计读数", "error", usageErr)
	}
	for i := range tenantResponses {
		if tenantResponses[i].ID == 0 {
			continue
		}
		if stat, ok := usage[tenantResponses[i].ID]; ok {
			userCount, ticketCount := stat.UserCount, stat.TicketCount
			tenantResponses[i].UserCount = &userCount
			tenantResponses[i].TicketCount = &ticketCount
		}
	}

	response := &dto.TenantListResponse{
		Items:      tenantResponses,
		Total:      total,
		Page:       req.Page,
		PageSize:   req.PageSize,
		TotalPages: computeTotalPages(total, req.PageSize),
	}

	common.Success(c, response)
}

// computeTotalPages 与 users 域同一分页口径：ceil(total/pageSize)。
// 此前该字段从未被赋值，租户管理页的响应恒为 totalPages=0。
func computeTotalPages(total, pageSize int) int {
	if pageSize <= 0 {
		if total > 0 {
			return 1
		}
		return 0
	}
	return (total + pageSize - 1) / pageSize
}

// GetTenantSettings returns settings for the current tenant (from JWT context)

// @Summary 获取当前租户设置
// @Description 从 JWT 上下文解析当前租户并返回其设置快照（含套餐/层级/计费标识）。权限码 tenant:read。
// @Tags 租户管理
// @Produce json
// @Success 200 {object} common.Response
// @Failure 401 {object} common.Response "租户上下文缺失"
// @Failure 403 {object} common.Response "缺少 tenant:read 权限"
// @Failure 404 {object} common.Response "租户不存在"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/system-configs/settings [get]
func (h *Handler) GetTenantSettings(c *gin.Context) {
	tenantID, ok := c.Get("tenant_id")
	if !ok {
		// 租户上下文缺失属认证问题，统一为 401（对齐上游 TenantMiddleware 与项目多数派）。
		common.Fail(c, common.AuthFailedCode, "无法获取租户信息")
		return
	}
	tenant, err := h.svc.GetTenant(c.Request.Context(), tenantID.(int))
	if err != nil {
		common.FailWithErr(c, err, "获取租户设置失败")
		return
	}
	common.Success(c, gin.H{
		"id":       tenant.ID,
		"name":     tenant.Name,
		"code":     tenant.Code,
		"domain":   tenant.Domain,
		"type":     tenant.Type,
		"status":   tenant.Status,
		"plan":     tenant.PlanCode,
		"tier":     tenant.ServiceTier,
		"owner":    tenant.OwnerContact,
		"billing":  tenant.BillingEnabled,
		"currency": tenant.Currency,
	})
}

// UpdateTenantSettings updates settings for the current tenant

// @Summary 更新当前租户设置
// @Description 从 JWT 上下文解析当前租户并更新设置。状态字段被拒绝（必须走 /tenants/:id/status 以保留系统租户锁定防护）。权限码 tenant:write。
// @Tags 租户管理
// @Produce json
// @Param body body dto.UpdateTenantRequest true "租户设置更新请求（不含 status）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response "参数错误或携带 status 字段"
// @Failure 401 {object} common.Response "租户上下文缺失"
// @Failure 403 {object} common.Response "缺少 tenant:write 权限"
// @Failure 500 {object} common.Response "后端故障"
// @Security BearerAuth
// @Router /api/v1/system-configs/settings [put]
func (h *Handler) UpdateTenantSettings(c *gin.Context) {
	tenantID, ok := c.Get("tenant_id")
	if !ok {
		// 租户上下文缺失属认证问题，统一为 401（对齐上游 TenantMiddleware 与项目多数派）。
		common.Fail(c, common.AuthFailedCode, "无法获取租户信息")
		return
	}
	var req dto.UpdateTenantRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	// settings 面向当前租户自助配置；Status 变更必须走受 blockIfLockingSystemTenant
	// 守卫的专用端点（/tenants/:id/status、DELETE），这里直改会绕过系统租户锁定防护。
	if req.Status != nil {
		common.Fail(c, common.ParamErrorCode, "租户状态请通过状态管理接口变更")
		return
	}
	updated, err := h.svc.UpdateTenant(c.Request.Context(), tenantID.(int), &req)
	if err != nil {
		common.FailWithErr(c, err, "更新租户设置失败")
		return
	}
	common.Success(c, gin.H{
		"id":     updated.ID,
		"name":   updated.Name,
		"code":   updated.Code,
		"domain": updated.Domain,
		"status": updated.Status,
		"plan":   updated.PlanCode,
		"tier":   updated.ServiceTier,
		"owner":  updated.OwnerContact,
	})
}
