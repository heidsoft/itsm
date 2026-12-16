package asset

import (
	"errors"
	"strconv"

	"itsm-backend/common"
	"itsm-backend/dto"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Handler 资产与许可证 HTTP 层
type Handler struct {
	svc        *AssetService
	licenseSvc *AssetLicenseService
	logger     *zap.SugaredLogger
}

// NewHandler 创建 asset handler
func NewHandler(svc *AssetService, licenseSvc *AssetLicenseService, logger *zap.SugaredLogger) *Handler {
	return &Handler{
		svc:        svc,
		licenseSvc: licenseSvc,
		logger:     logger,
	}
}

// tenantIDFromCtx 从 gin 上下文提取租户ID（鉴权中间件已注入）。
func tenantIDFromCtx(c *gin.Context) (int, bool) {
	v, ok := c.Get("tenant_id")
	if !ok {
		return 0, false
	}
	tid, ok := v.(int)
	if !ok || tid == 0 {
		return 0, false
	}
	return tid, true
}

// ==================== Asset CRUD ====================

// ListAssets GET /api/v1/assets
func (h *Handler) ListAssets(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	// 页长规则由 common.GetPaginationFromQuery 单点负责：缺省 1/20，只采纳 (0,100]，
	// 越界或写错一律回落默认页长（原实现允许 pageSize 到 200，而服务层又夹到 100，
	// 两套真相同时存在）。
	pagination := common.GetPaginationFromQuery(c)
	assetType := c.Query("type")
	status := c.Query("status")
	category := c.Query("category")

	assets, err := h.svc.ListAssets(c.Request.Context(), tenantID, pagination.Page, pagination.PageSize, assetType, status, category)
	if err != nil {
		h.logger.Errorw("List assets failed", "error", err, "tenant_id", tenantID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, assets)
}

// CreateAsset POST /api/v1/assets
func (h *Handler) CreateAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	var req dto.CreateAssetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	asset, err := h.svc.CreateAsset(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorw("Create asset failed", "error", err, "tenant_id", tenantID)
		// 关联对象越界是领域校验错误，必须透出可操作文案；未分类错误仍回落 generic。
		common.RespondError(c, err, "操作失败")
		return
	}
	common.Success(c, asset)
}

// GetAsset GET /api/v1/assets/:id
func (h *Handler) GetAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	asset, err := h.svc.GetAssetByID(c.Request.Context(), assetID, tenantID)
	if err != nil {
		h.logger.Errorw("Get asset failed", "error", err, "asset_id", assetID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	if asset == nil {
		common.Fail(c, common.NotFoundCode, "资产不存在")
		return
	}
	common.Success(c, asset)
}

// UpdateAsset PUT /api/v1/assets/:id
func (h *Handler) UpdateAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	var req dto.UpdateAssetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	asset, err := h.svc.UpdateAsset(c.Request.Context(), assetID, tenantID, &req)
	if err != nil {
		h.logger.Errorw("Update asset failed", "error", err, "asset_id", assetID)
		common.RespondError(c, err, "操作失败")
		return
	}
	if asset == nil {
		common.Fail(c, common.NotFoundCode, "资产不存在")
		return
	}
	common.Success(c, asset)
}

// UpdateAssetStatus PUT /api/v1/assets/:id/status
func (h *Handler) UpdateAssetStatus(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	var req dto.AssetStatusUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	asset, err := h.svc.UpdateAssetStatus(c.Request.Context(), assetID, tenantID, string(req.Status), req.AssignedTo)
	if err != nil {
		h.logger.Errorw("Update asset status failed", "error", err, "asset_id", assetID)
		common.RespondError(c, err, "操作失败")
		return
	}
	if asset == nil {
		common.Fail(c, common.NotFoundCode, "资产不存在")
		return
	}
	common.Success(c, asset)
}

// DeleteAsset DELETE /api/v1/assets/:id
func (h *Handler) DeleteAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	err = h.svc.DeleteAsset(c.Request.Context(), assetID, tenantID)
	if err != nil {
		h.logger.Errorw("Delete asset failed", "error", err, "asset_id", assetID)
		if errors.Is(err, ErrAssetNotFound) {
			common.Fail(c, common.NotFoundCode, "资产不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, nil)
}

// GetAssetStats GET /api/v1/assets/stats
func (h *Handler) GetAssetStats(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	stats, err := h.svc.GetAssetStats(c.Request.Context(), tenantID)
	if err != nil {
		h.logger.Errorw("Get asset stats failed", "error", err, "tenant_id", tenantID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, stats)
}

// AssignAsset PUT /api/v1/assets/:id/assign
func (h *Handler) AssignAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	var req dto.AssetAssignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	asset, err := h.svc.AssignAsset(c.Request.Context(), assetID, tenantID, req.AssignedTo)
	if err != nil {
		h.logger.Errorw("Assign asset failed", "error", err, "asset_id", assetID)
		if errors.Is(err, ErrAssetNotFound) {
			common.Fail(c, common.NotFoundCode, "资产不存在")
			return
		}
		common.RespondError(c, err, "操作失败")
		return
	}
	common.Success(c, asset)
}

// RetireAsset PUT /api/v1/assets/:id/retire
func (h *Handler) RetireAsset(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	assetID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的资产ID")
		return
	}

	var req dto.AssetRetireRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	asset, err := h.svc.RetireAsset(c.Request.Context(), assetID, tenantID, req.RetireReason)
	if err != nil {
		h.logger.Errorw("Retire asset failed", "error", err, "asset_id", assetID)
		if errors.Is(err, ErrAssetNotFound) {
			common.Fail(c, common.NotFoundCode, "资产不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, asset)
}

// ==================== License CRUD ====================

// ListLicenses GET /api/v1/licenses
func (h *Handler) ListLicenses(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	pagination := common.GetPaginationFromQuery(c)
	licenseType := c.Query("type")
	status := c.Query("status")

	licenses, err := h.licenseSvc.ListLicenses(c.Request.Context(), tenantID, pagination.Page, pagination.PageSize, licenseType, status)
	if err != nil {
		h.logger.Errorw("List licenses failed", "error", err, "tenant_id", tenantID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, licenses)
}

// CreateLicense POST /api/v1/licenses
func (h *Handler) CreateLicense(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	var req dto.CreateLicenseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	license, err := h.licenseSvc.CreateLicense(c.Request.Context(), &req, tenantID)
	if err != nil {
		h.logger.Errorw("Create license failed", "error", err, "tenant_id", tenantID)
		common.RespondError(c, err, "操作失败")
		return
	}
	common.Success(c, license)
}

// GetLicense GET /api/v1/licenses/:id
func (h *Handler) GetLicense(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	licenseID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的许可证ID")
		return
	}

	license, err := h.licenseSvc.GetLicenseByID(c.Request.Context(), licenseID, tenantID)
	if err != nil {
		h.logger.Errorw("Get license failed", "error", err, "license_id", licenseID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	if license == nil {
		common.Fail(c, common.NotFoundCode, "许可证不存在")
		return
	}
	common.Success(c, license)
}

// UpdateLicense PUT /api/v1/licenses/:id
func (h *Handler) UpdateLicense(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	licenseID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的许可证ID")
		return
	}

	var req dto.UpdateLicenseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	license, err := h.licenseSvc.UpdateLicense(c.Request.Context(), licenseID, tenantID, &req)
	if err != nil {
		h.logger.Errorw("Update license failed", "error", err, "license_id", licenseID)
		// RespondError 保留领域错误自带的业务码与文案：直接改已用席位是 4000，
		// 席位不足/并发冲突是 4090，不能都降级成「操作失败」。
		common.RespondError(c, err, "操作失败")
		return
	}
	if license == nil {
		common.Fail(c, common.NotFoundCode, "许可证不存在")
		return
	}
	common.Success(c, license)
}

// DeleteLicense DELETE /api/v1/licenses/:id
func (h *Handler) DeleteLicense(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	licenseID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的许可证ID")
		return
	}

	err = h.licenseSvc.DeleteLicense(c.Request.Context(), licenseID, tenantID)
	if err != nil {
		h.logger.Errorw("Delete license failed", "error", err, "license_id", licenseID)
		if errors.Is(err, ErrLicenseNotFound) {
			common.Fail(c, common.NotFoundCode, "许可证不存在")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, nil)
}

// GetLicenseStats GET /api/v1/licenses/stats
// @Summary 获取许可证统计
// @Description 按当前租户汇总许可证总数与各状态数量，并计算合规率（active/total*100）。采用 fail-closed 语义：total 或任一状态计数查询失败时整体返回错误，绝不以 0 顶替——否则合规率会被伪装成「许可证全部失效」的业务结论。需要 license:read 权限。
// @Tags 资产管理
// @Produce json
// @Success 200 {object} common.Response{data=dto.LicenseStatsResponse} "统计成功，含 total/active/expired/expiringSoon/depleted/complianceRate"
// @Failure 401 {object} common.Response "未授权或租户上下文缺失"
// @Failure 403 {object} common.Response "缺少 license:read 权限"
// @Failure 500 {object} common.Response "统计查询失败（含任一状态维度计数失败）"
// @Security BearerAuth
// @Router /api/v1/licenses/stats [get]
func (h *Handler) GetLicenseStats(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	stats, err := h.licenseSvc.GetLicenseStats(c.Request.Context(), tenantID)
	if err != nil {
		h.logger.Errorw("Get license stats failed", "error", err, "tenant_id", tenantID)
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, stats)
}

// AssignUsers PUT /api/v1/licenses/:id/assign
func (h *Handler) AssignUsers(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		common.Fail(c, common.UnauthorizedCode, "未授权访问")
		return
	}

	licenseID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ParamError(c, "无效的许可证ID")
		return
	}

	var req dto.LicenseAssignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	license, err := h.licenseSvc.AssignUsers(c.Request.Context(), licenseID, tenantID, req.UserIDs)
	if err != nil {
		h.logger.Errorw("Assign users to license failed", "error", err, "license_id", licenseID)
		switch {
		case errors.Is(err, ErrLicenseNotFound):
			common.Fail(c, common.NotFoundCode, "许可证不存在")
		case errors.Is(err, ErrLicenseInsufficient):
			// 席位不足属于业务冲突：当前可用数与请求数都写进日志后给 409。
			common.Conflict(c, "许可证席位不足", nil)
		case errors.Is(err, ErrLicenseSeatRace):
			common.Conflict(c, "席位已被其他请求占用，请重试", nil)
		default:
			common.FailWithErr(c, err, "操作失败")
		}
		return
	}
	common.Success(c, license)
}
