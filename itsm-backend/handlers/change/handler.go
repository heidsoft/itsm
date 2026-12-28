package change

import (
	"errors"
	"io"
	"strings"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/internal/datascope"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
)

// tenantIDFromCtx 提取租户ID；缺失时统一响应 401（fail-closed）。
// 历史实现为无保护类型断言 c.Get("tenant_id").(int)，上下文缺失时 panic
// （gin recovery 兜底 500）。统一委托 middleware 助手。
func tenantIDFromCtx(c *gin.Context) (int, bool) {
	return middleware.TenantIDOrUnauthorized(c)
}

// userIDFromCtx 提取用户ID；缺失时统一响应 401（fail-closed，修复 panic 隐患）。
func userIDFromCtx(c *gin.Context) (int, bool) {
	userID, err := middleware.GetUserID(c)
	if err != nil {
		common.Fail(c, common.AuthFailedCode, "用户信息缺失")
		return 0, false
	}
	return userID, true
}

// respondChangeGetError 是变更单读取/前置校验错误的统一分流：
//   - ent.NotFoundError（真不存在/不属于本租户）与 ErrChangeNotFound → 404；
//   - 其余（含 repo.Get 的 First 失败、hydrateUsers 的 DB 故障）→ common.RespondError
//     归 500/5001，原始 driver 错误只进日志。
//
// 不得无条件 common.NotFound：那会把「用户表读失败」这类后端故障伪装成
// 「变更不存在」，既误导调用方也丢失 error 上下文。
func respondChangeGetError(c *gin.Context, err error, fallback string) {
	if ent.IsNotFound(err) || errors.Is(err, ErrChangeNotFound) {
		common.NotFound(c, "Change not found")
		return
	}
	common.RespondError(c, err, fallback)
}

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Map domain to DTO
func toDTO(c *Change) *dto.ChangeResponse {
	if c == nil {
		return nil
	}
	res := &dto.ChangeResponse{
		ID:                 c.ID,
		ChangeNumber:       c.ChangeNumber,
		Title:              c.Title,
		Description:        c.Description,
		Justification:      c.Justification,
		Type:               dto.ChangeType(c.Type),
		Status:             dto.ChangeStatus(c.Status),
		Priority:           dto.ChangePriority(c.Priority),
		ImpactScope:        dto.ChangeImpact(c.ImpactScope),
		RiskLevel:          dto.ChangeRisk(c.RiskLevel),
		AssigneeID:         c.AssigneeID,
		CreatedBy:          c.CreatedBy,
		TenantID:           c.TenantID,
		PlannedStartDate:   c.PlannedStartDate,
		PlannedEndDate:     c.PlannedEndDate,
		ActualStartDate:    c.ActualStartDate,
		ActualEndDate:      c.ActualEndDate,
		ImplementationPlan: c.ImplementationPlan,
		RollbackPlan:       c.RollbackPlan,
		OutcomeNote:        c.OutcomeNote,
		AffectedCIs:        c.AffectedCIs,
		RelatedTickets:     c.RelatedTickets,
		CreatedAt:          c.CreatedAt,
		UpdatedAt:          c.UpdatedAt,
	}
	if c.Assignee != nil {
		res.AssigneeName = &c.Assignee.Name
	}
	if c.CreatedByUser != nil {
		res.CreatedByName = c.CreatedByUser.Name
	}
	return res
}

// CreateChange handles POST /api/v1/changes
//
//	@Summary	创建变更单
//	@Description	创建新的变更请求，初始状态为 draft（草稿）。类型支持 normal / standard / emergency。
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	request	body	dto.CreateChangeRequest	true	"创建变更请求"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	400	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes [post]
func (h *Handler) CreateChange(c *gin.Context) {
	var req dto.CreateChangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	userID, ok := userIDFromCtx(c)
	if !ok {
		return
	}

	changeEntity := &Change{
		Title:              req.Title,
		Description:        req.Description,
		Justification:      req.Justification,
		Type:               string(req.Type),
		Status:             "draft",
		Priority:           string(req.Priority),
		ImpactScope:        string(req.ImpactScope),
		RiskLevel:          string(req.RiskLevel),
		CreatedBy:          userID,
		TenantID:           tenantID,
		PlannedStartDate:   req.PlannedStartDate,
		PlannedEndDate:     req.PlannedEndDate,
		ImplementationPlan: req.ImplementationPlan,
		RollbackPlan:       req.RollbackPlan,
		AffectedCIs:        req.AffectedCIs,
		RelatedTickets:     req.RelatedTickets,
	}

	res, err := h.svc.CreateChange(c.Request.Context(), changeEntity)
	if err != nil {
		common.RespondError(c, err, "创建变更失败")
		return
	}

	common.Success(c, toDTO(res))
}

// GetChange handles GET /api/v1/changes/:id
//
//	@Summary	获取变更详情
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	404	{object}	common.Response
//	@Router	/api/v1/changes/{id} [get]
func (h *Handler) GetChange(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	res, err := h.svc.GetChange(c.Request.Context(), id, tenantID)
	if err != nil {
		// 真不存在 → 404（防探测边界外资源）；DB 故障 → 500，不伪装成 not found。
		respondChangeGetError(c, err, "获取变更失败")
		return
	}

	resp := toDTO(res)
	// 回滚清单随详情下发：前端要据此显示进度、并在清单未走完时禁用「标记已回滚」。
	// 读取失败只降级为空清单并记录日志——详情页还有其他内容要展示，
	// 而真正的门禁在 TransitionStatus 里（读不到清单即拒绝回滚），不依赖本字段。
	if steps, stepErr := h.svc.GetRollbackSteps(c.Request.Context(), id, tenantID); stepErr == nil {
		resp.RollbackSteps = toRollbackStepDTOs(steps)
	} else {
		h.svc.logger.Warnw("GetChange: 读取回滚清单失败，按空清单返回",
			"error", stepErr, "change_id", id, "tenant_id", tenantID)
	}

	common.Success(c, resp)
}

// GetApprovalSummary handles GET /api/v1/changes/:id/approval-summary
//
//	@Summary	获取变更审批摘要
//	@Description	返回该变更的审批链进度摘要（各节点状态与意见）
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/approval-summary [get]
func (h *Handler) GetApprovalSummary(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	summary, err := h.svc.GetApprovalSummary(c.Request.Context(), id, tenantID)
	if err != nil {
		common.RespondError(c, err, "获取审批摘要失败")
		return
	}

	common.Success(c, summary)
}

// GetRiskAssessment handles GET /api/v1/changes/:id/risk-assessment
//
//	@Summary	获取变更风险评估
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response{data=dto.ChangeRiskAssessment}
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/risk-assessment [get]
//	@Router	/api/v1/changes/{id}/risk [get]
func (h *Handler) GetRiskAssessment(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	// 变更不存在必须 404：不能把「变更不存在」伪装成「尚未评估」。
	if _, err := h.svc.GetChange(c.Request.Context(), id, tenantID); err != nil {
		if ent.IsNotFound(err) {
			common.NotFound(c, "变更不存在")
			return
		}
		common.RespondError(c, err, "获取变更失败")
		return
	}

	ra, err := h.svc.GetRisk(c.Request.Context(), id, tenantID)
	if err != nil {
		common.RespondError(c, err, "获取风险评估失败")
		return
	}

	if ra == nil {
		// 未评估是合法领域状态，必须显式表达：历史实现返回 data:null，
		// 调用方无法区分「未评估」与「能力缺失/无权限」，CLI 只能报 ok:true。
		common.Success(c, dto.ChangeRiskAssessment{ChangeID: id, Assessed: false})
		return
	}

	common.Success(c, dto.ChangeRiskAssessment{
		Assessed:           true,
		ID:                 ra.ID,
		ChangeID:           ra.ChangeID,
		RiskLevel:          dto.ChangeRisk(ra.RiskLevel),
		RiskDescription:    ra.RiskDescription,
		ImpactAnalysis:     ra.ImpactAnalysis,
		MitigationMeasures: ra.MitigationMeasures,
		ContingencyPlan:    ra.ContingencyPlan,
		RiskOwner:          ra.RiskOwner,
		RiskReviewDate:     ra.RiskReviewDate,
		CreatedAt:          ra.CreatedAt,
		UpdatedAt:          ra.UpdatedAt,
	})
}

// UpdateRisk handles PUT /api/v1/changes/:id/risk
//
//	@Summary	更新变更风险评估
//	@Description	RiskLevel 仅接受 low / medium / high
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.ChangeRiskAssessment	true	"风险评估内容"
//	@Success	200	{object}	common.Response{data=dto.ChangeRiskAssessment}
//	@Failure	400	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/risk [put]
func (h *Handler) UpdateRisk(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	var req dto.ChangeRiskAssessment
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}
	if req.RiskLevel != dto.ChangeRiskLow &&
		req.RiskLevel != dto.ChangeRiskMedium &&
		req.RiskLevel != dto.ChangeRiskHigh {
		common.ParamError(c, "Invalid risk level")
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	// actorID 取自认证上下文（不信任请求体）：职责分离需要比对「操作人」与
	// 「变更申请人」，两者都必须来自可信来源。
	actorID := c.GetInt("user_id")
	// 评估资格在 handler 层判定（权限判定留在 handler 层：中间件只把主角色写进
	// ctx，service 拿不到 m2m 附加角色，注入回调给 service 会静默丢授权）。
	// 口径对齐 QA-0418 已确认业务规则：评估人须具备变更审批权限且不是创建人。
	if !h.canAssessChangeRisk(c, tenantID) {
		common.Fail(c, common.ForbiddenCode, "缺少变更审批权限，无法完成风险评估")
		return
	}
	assessment, err := h.svc.UpdateRisk(c.Request.Context(), &RiskAssessment{
		ChangeID:           id,
		TenantID:           tenantID,
		RiskLevel:          string(req.RiskLevel),
		RiskDescription:    req.RiskDescription,
		ImpactAnalysis:     req.ImpactAnalysis,
		MitigationMeasures: req.MitigationMeasures,
		ContingencyPlan:    req.ContingencyPlan,
		RiskOwner:          req.RiskOwner,
		RiskReviewDate:     req.RiskReviewDate,
	}, actorID)
	if err != nil {
		common.RespondError(c, err, "更新风险评估失败")
		return
	}
	common.Success(c, dto.ChangeRiskAssessment{
		ID:                 assessment.ID,
		ChangeID:           assessment.ChangeID,
		RiskLevel:          dto.ChangeRisk(assessment.RiskLevel),
		RiskDescription:    assessment.RiskDescription,
		ImpactAnalysis:     assessment.ImpactAnalysis,
		MitigationMeasures: assessment.MitigationMeasures,
		ContingencyPlan:    assessment.ContingencyPlan,
		RiskOwner:          assessment.RiskOwner,
		RiskReviewDate:     assessment.RiskReviewDate,
		CreatedAt:          assessment.CreatedAt,
		UpdatedAt:          assessment.UpdatedAt,
	})
}

// canAssessChangeRisk 判定当前主体是否具备「变更风险评估」资格。
//
// 口径来自 QA-0418 已确认业务规则：评估人须具备变更审批权限。
// 用 GetContextRoles(c) 而不是 c.GetString("role")：后者只有主角色，
// change:approve 可能来自 m2m 附加角色，按主角色判会让这些用户恒被拒。
//
// 探测失败一律退化为「不放行」（fail-closed），而不是把请求打成 500：
// 这里是一次能力判定，判定不了就说明拿不到授权依据，不能因此放行。
func (h *Handler) canAssessChangeRisk(c *gin.Context, tenantID int) bool {
	raw, exists := c.Get("client")
	if !exists {
		return false
	}
	client, ok := raw.(*ent.Client)
	if !ok || client == nil {
		return false
	}
	return middleware.AuthorizeResource(c.Request.Context(), client, middleware.GetContextRoles(c), "change", "approve", tenantID)
}

// GetCMDBImpactSummary handles GET /api/v1/changes/:id/cmdb-impact
//
//	@Summary	获取变更的 CMDB 影响摘要
//	@Description	返回受影响配置项（AffectedCIs）的汇总影响信息
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/cmdb-impact [get]
func (h *Handler) GetCMDBImpactSummary(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	summary, err := h.svc.GetCMDBImpactSummary(c.Request.Context(), id, tenantID)
	if err != nil {
		common.RespondError(c, err, "获取CMDB影响摘要失败")
		return
	}

	common.Success(c, summary)
}

// ListChanges handles GET /api/v1/changes
//
//	@Summary	获取变更列表
//	@Description	分页查询变更，支持状态、关键词与风险等级过滤；含行级数据权限过滤
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	page	query	int	false	"页码（默认 1）"
//	@Param	pageSize	query	int	false	"每页数量（默认 20，超出 (0,100] 回落默认页长）"
//	@Param	status	query	string	false	"状态过滤"	Enums(draft,pending,approved,rejected,scheduled,in_progress,completed,failed,rolled_back,cancelled,closed)
//	@Param	search	query	string	false	"标题/描述关键词"
//	@Param	riskLevel	query	string	false	"风险等级过滤"	Enums(low,medium,high)
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes [get]
func (h *Handler) ListChanges(c *gin.Context) {
	// 分页只有一套夹紧通道：page 缺省 1、pageSize 缺省 20，只有落在 (0,100] 里的查询值会被
	// 采纳。裸 strconv.Atoi 会忽略解析错误，让 pageSize=0 原样进入查询而不加 LIMIT（整表返回），
	// page<=0 则算出负 OFFSET。
	pg := common.GetPaginationFromQuery(c)
	status := c.Query("status")
	search := c.Query("search")
	// 参数名只有 camelCase 一套：同时读 risk_level 属于禁止的多字段兼容，
	// 前端 change-api.ts 发的就是 riskLevel。
	riskLevel := c.Query("riskLevel")
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	// 行级数据权限：从鉴权中间件注入的 user_id/role 取得，下传给 service 判定 DataScope。
	currentUserID := c.GetInt("user_id")
	currentRole := c.GetString("role")

	list, total, err := h.svc.ListChanges(c.Request.Context(), tenantID, pg.Page, pg.PageSize, status, search, riskLevel, currentUserID, currentRole)
	if err != nil {
		common.RespondError(c, err, "查询变更列表失败")
		return
	}

	// 空列表必须序列化为 [] 而非 null，否则前端列表页渲染失败
	dtos := make([]dto.ChangeResponse, 0, len(list))
	for _, item := range list {
		dtos = append(dtos, *toDTO(item))
	}

	common.SuccessWithPagination(c, dtos, pg.Page, pg.PageSize, int64(total))
}

// UpdateChange handles PUT /api/v1/changes/:id
//
//	@Summary	更新变更单
//	@Description	部分更新：仅提交字段生效
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.UpdateChangeRequest	true	"更新变更请求"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	400	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id} [put]
func (h *Handler) UpdateChange(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	actorID := c.GetInt("user_id")
	actorRole := c.GetString("role")

	var req dto.UpdateChangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}

	// First get existing
	existing, err := h.svc.GetChange(c.Request.Context(), id, tenantID)
	if err != nil {
		respondChangeGetError(c, err, "获取变更失败")
		return
	}

	// Update fields if present in request
	if req.Title != nil {
		existing.Title = *req.Title
	}
	if req.Description != nil {
		existing.Description = *req.Description
	}
	if req.Justification != nil {
		existing.Justification = *req.Justification
	}
	if req.Type != nil {
		existing.Type = string(*req.Type)
	}
	if req.Priority != nil {
		existing.Priority = string(*req.Priority)
	}
	if req.ImpactScope != nil {
		existing.ImpactScope = string(*req.ImpactScope)
	}
	if req.RiskLevel != nil {
		existing.RiskLevel = string(*req.RiskLevel)
	}
	if req.PlannedStartDate != nil {
		existing.PlannedStartDate = req.PlannedStartDate
	}
	if req.PlannedEndDate != nil {
		existing.PlannedEndDate = req.PlannedEndDate
	}
	if req.ImplementationPlan != nil {
		existing.ImplementationPlan = *req.ImplementationPlan
	}
	if req.RollbackPlan != nil {
		existing.RollbackPlan = *req.RollbackPlan
	}
	if req.AffectedCIs != nil {
		existing.AffectedCIs = req.AffectedCIs
	}
	if req.RelatedTickets != nil {
		existing.RelatedTickets = req.RelatedTickets
	}

	res, err := h.svc.UpdateChange(c.Request.Context(), existing, actorID, actorRole)
	if err != nil {
		common.RespondError(c, err, "更新变更失败")
		return
	}

	common.Success(c, toDTO(res))
}

// SubmitApproval handles POST /api/v1/changes/:id/approvals
//
//	@Summary	提交变更审批记录
//	@Description	为变更添加审批意见；会触发审批链推进（待审批时自动置为 pending）
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.CreateChangeApprovalRequest	true	"审批意见"
//	@Success	200	{object}	common.Response
//	@Failure	400	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/approvals [post]
func (h *Handler) SubmitApproval(c *gin.Context) {
	changeID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	var req dto.CreateChangeApprovalRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}
	req.ChangeID = changeID

	operatorID, ok := userIDFromCtx(c)
	if !ok {
		return
	}

	record := &ApprovalRecord{
		ChangeID:   req.ChangeID,
		ApproverID: operatorID,
		Comment:    req.Comment,
	}

	res, err := h.svc.SubmitApproval(c.Request.Context(), record, tenantID)
	if err != nil {
		common.RespondError(c, err, "提交审批失败")
		return
	}

	common.Success(c, res)
}

// SubmitChange handles POST /api/v1/changes/:id/submit
//
//	@Summary	提交变更进入审批
//	@Description	将 draft 状态的变更提交审批，创建审批链并把状态推进为 pending
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.SubmitChangeRequest	false	"提交参数（可为空 body）"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	400	{object}	common.Response
//	@Failure	409	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/submit [post]
func (h *Handler) SubmitChange(c *gin.Context) {
	changeID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	userID, ok := userIDFromCtx(c)
	if !ok {
		return
	}

	var req dto.SubmitChangeRequest
	if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}

	res, err := h.svc.SubmitChange(c.Request.Context(), changeID, tenantID, userID, &req)
	if err != nil {
		// 影响分析门禁返回 422 AppError，必须语义分流（RespondError），
		// 不得被 InternalError 兜底吞成 500。
		common.RespondError(c, err, "提交变更失败")
		return
	}

	common.Success(c, toDTO(res))
}

// GetStats handles GET /api/v1/changes/stats
//
//	@Summary	获取变更统计
//	@Description	返回当前租户各状态的变更数量汇总
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	common.Response{data=dto.ChangeStatsResponse}
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/stats [get]
func (h *Handler) GetStats(c *gin.Context) {
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	res, err := h.svc.GetStats(c.Request.Context(), tenantID)
	if err != nil {
		common.RespondError(c, err, "获取统计信息失败")
		return
	}
	// Map domain stats -> DTO so the response shape stays governed by dto.ChangeStatsResponse
	// (Project rule: Controller must return DTO, never the domain struct directly.)
	common.Success(c, ToStatsDTO(res))
}

// ToStatsDTO maps the change.Stats domain struct to dto.ChangeStatsResponse.
// Exported so the service-quality aggregator wiring (internal/bootstrap) can
// reuse the exact same mapping instead of duplicating field copies.
func ToStatsDTO(s *Stats) *dto.ChangeStatsResponse {
	out := &dto.ChangeStatsResponse{ByType: []dto.ChangeTypeCount{}}
	if s == nil {
		return out
	}
	out.Total = s.Total
	out.Draft = s.Draft
	out.Pending = s.Pending
	out.Approved = s.Approved
	out.Scheduled = s.Scheduled
	out.InProgress = s.InProgress
	out.Completed = s.Completed
	out.Failed = s.Failed
	out.RolledBack = s.RolledBack
	out.Rejected = s.Rejected
	out.Cancelled = s.Cancelled
	out.Closed = s.Closed
	for _, t := range s.ByType {
		out.ByType = append(out.ByType, dto.ChangeTypeCount{Type: dto.ChangeType(t.Type), Count: t.Count})
	}
	return out
}

// TransitionStatus handles status transition actions
// POST /api/v1/changes/:id/approve|reject|start|complete|rollback|cancel
//
//	@Summary	变更状态流转
//	@Description	按路径尾段执行状态流转：approve→approved、reject→rejected、schedule→scheduled、start→in_progress、complete→completed、close→closed、rollback→rolled_back、cancel→cancelled。审批类操作需要 change:approve 权限。状态机违规或 CAS 并发冲突返回 409。
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	object	false	"备注（{comment 或 reason}）"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	400	{object}	common.Response
//	@Failure	403	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	409	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/approve [post]
//	@Router	/api/v1/changes/{id}/reject [post]
//	@Router	/api/v1/changes/{id}/schedule [post]
//	@Router	/api/v1/changes/{id}/start [post]
//	@Router	/api/v1/changes/{id}/complete [post]
//	@Router	/api/v1/changes/{id}/close [post]
//	@Router	/api/v1/changes/{id}/rollback [post]
//	@Router	/api/v1/changes/{id}/fail [post]
//	@Router	/api/v1/changes/{id}/cancel [post]
func (h *Handler) TransitionStatus(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	userID, ok := userIDFromCtx(c)
	if !ok {
		return
	}

	// Determine target status from the last path segment
	path := c.FullPath() // e.g. /api/v1/changes/:id/approve
	parts := strings.Split(path, "/")
	action := parts[len(parts)-1]
	statusMap := map[string]string{
		"approve":  "approved",
		"reject":   "rejected",
		"schedule": "scheduled",
		"start":    "in_progress",
		"complete": "completed",
		"close":    "closed",
		"rollback": "rolled_back",
		"fail":     "failed",
		"cancel":   "cancelled",
	}
	targetStatus, ok := statusMap[action]
	if !ok {
		common.ParamError(c, "Unknown action: "+action)
		return
	}

	var body struct {
		Comment string `json:"comment"`
		Reason  string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&body)

	comment := strings.TrimSpace(body.Comment)
	if comment == "" {
		comment = strings.TrimSpace(body.Reason)
	}

	res, err := h.svc.TransitionStatus(c.Request.Context(), id, tenantID, userID, targetStatus, comment, c.GetString("role"))
	if err != nil {
		// 按错误语义分流：业务规则拒绝与并发冲突不得伪装成 500。
		switch {
		case errors.Is(err, ErrInvalidTransition), errors.Is(err, ErrConcurrentModification),
			errors.Is(err, ErrQuorumRequiresWorkflow):
			common.Conflict(c, err.Error(), nil)
		case errors.Is(err, ErrNotApprover):
			common.Fail(c, common.ForbiddenCode, "您不是该变更的待办审批人")
		case isForbiddenAppErr(err):
			common.FailWithErr(c, err, "操作失败")
		case errors.Is(err, ErrChangeNotFound):
			common.Fail(c, common.NotFoundCode, "变更不存在")
		default:
			common.RespondError(c, err, "状态转换失败")
		}
		return
	}
	common.Success(c, toDTO(res))
}

// AssignChange handles POST /api/v1/changes/:id/assign
//
//	@Summary	分配变更处理人
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	object	true	"分配对象（{assigneeId: int, 必填}）"
//	@Success	200	{object}	common.Response{data=dto.ChangeResponse}
//	@Failure	400	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/assign [post]
func (h *Handler) AssignChange(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	var req struct {
		AssigneeID int `json:"assigneeId" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamError(c, "assignee_id is required")
		return
	}

	existing, err := h.svc.GetChange(c.Request.Context(), id, tenantID)
	if err != nil {
		respondChangeGetError(c, err, "获取变更失败")
		return
	}
	actorID := c.GetInt("user_id")
	actorRole := c.GetString("role")
	if !datascope.CanWriteResource(actorID, actorRole, existing.CreatedBy, existing.AssigneeID) {
		common.RespondError(c, common.NewForbiddenError("无权限分配该变更单：仅创建人、受理人或管理员可操作"), "操作失败")
		return
	}
	existing.AssigneeID = &req.AssigneeID
	res, err := h.svc.UpdateChange(c.Request.Context(), existing, actorID, actorRole)
	if err != nil {
		common.RespondError(c, err, "分配变更失败")
		return
	}
	common.Success(c, toDTO(res))
}

// GetApprovals handles GET /api/v1/changes/:id/approvals
//
//	@Summary	获取变更审批历史
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/approvals [get]
func (h *Handler) GetApprovals(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	history, err := h.svc.GetApprovalHistory(c.Request.Context(), id, tenantID)
	if err != nil {
		common.RespondError(c, err, "获取审批历史失败")
		return
	}
	common.Success(c, history)
}

// DeleteChange handles DELETE /api/v1/changes/:id
//
//	@Summary	删除变更单
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id} [delete]
func (h *Handler) DeleteChange(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	actorID := c.GetInt("user_id")
	actorRole := c.GetString("role")

	if err := h.svc.DeleteChange(c.Request.Context(), id, tenantID, actorID, actorRole); err != nil {
		common.RespondError(c, err, "删除变更失败")
		return
	}
	common.Success(c, gin.H{"message": "deleted"})
}

// GetCalendar handles GET /api/v1/changes/calendar
//
//	@Summary	获取变更日历视图
//	@Description	按时间窗口返回变更排期，用于变更日历展示
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	startDate	query	string	true	"开始日期（YYYY-MM-DD）"
//	@Param	endDate	query	string	true	"结束日期（YYYY-MM-DD）"
//	@Param	status	query	string	false	"状态过滤"
//	@Success	200	{object}	common.Response
//	@Failure	400	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/calendar [get]
func (h *Handler) GetCalendar(c *gin.Context) {
	var req dto.ChangeCalendarRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid query parameters")
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	res, err := h.svc.GetCalendarView(c.Request.Context(), tenantID, req.StartDate, req.EndDate, req.Status)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, res)
}

// ==================== PIR (Post-Implementation Review) Handlers ====================

// CreatePIR handles POST /api/v1/changes/:id/pir
//
//	@Summary	创建实施后评审（PIR）
//	@Description	为已完成（completed）的变更创建实施后评审记录；同一变更仅允许一份 PIR，重复创建返回 409
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.CreateChangePIRRequest	true	"PIR 内容"
//	@Success	200	{object}	common.Response
//	@Failure	400	{object}	common.Response
//	@Failure	409	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/pir [post]
func (h *Handler) CreatePIR(c *gin.Context) {
	changeID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	userID, ok := userIDFromCtx(c)
	if !ok {
		return
	}

	var req dto.CreateChangePIRRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}
	req.ChangeID = changeID

	pir, err := h.svc.CreatePIR(c.Request.Context(), &req, userID, tenantID)
	if err != nil {
		if strings.Contains(err.Error(), "已存在") {
			common.Conflict(c, err.Error(), nil)
			return
		}
		// 用 RespondError 而不是 FailWithErr：后者会把 AppError 的领域文案替换成
		// 兜底串，而 PIR 的状态门禁提示（"尚未实施完成，不能做实施后回顾"）正是
		// 使用者需要看到的那句话。
		common.RespondError(c, err, "创建实施后回顾失败")
		return
	}

	common.Success(c, pir)
}

// GetPIR handles GET /api/v1/changes/:id/pir
//
//	@Summary	获取变更的 PIR
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/{id}/pir [get]
func (h *Handler) GetPIR(c *gin.Context) {
	changeID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	pir, err := h.svc.GetPIRByChange(c.Request.Context(), changeID, tenantID)
	if err != nil {
		if strings.Contains(err.Error(), "无PIR记录") {
			common.NotFoundWithErr(c, err, "resource not found")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, pir)
}

// ListPIRs handles GET /api/v1/changes/pirs
//
//	@Summary	获取 PIR 列表
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	page	query	int	false	"页码（默认 1）"
//	@Param	pageSize	query	int	false	"每页数量（默认 20，超出 (0,100] 回落默认页长）"
//	@Param	result	query	string	false	"评审结论过滤"
//	@Success	200	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/pirs [get]
func (h *Handler) ListPIRs(c *gin.Context) {
	// 分页必须走统一的夹紧通道：裸 strconv.Atoi 会把 pageSize=0 原样交给 service，
	// 而 Ent 的 Limit(0) 等于不加 LIMIT（整表返回）；page=0 会算出负 Offset。
	pg := common.GetPaginationFromQuery(c)
	result := c.Query("result")

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	pirs, err := h.svc.ListPIRs(c.Request.Context(), tenantID, pg.Page, pg.PageSize, result)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, pirs)
}

// UpdatePIR handles PUT /api/v1/changes/pir/:id
//
//	@Summary	更新 PIR
//	@Description	注意：路径参数 id 是 PIR 记录 ID，不是变更 ID
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"PIR 记录ID"
//	@Param	request	body	dto.UpdateChangePIRRequest	true	"PIR 更新内容"
//	@Success	200	{object}	common.Response
//	@Failure	400	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/pir/{id} [put]
func (h *Handler) UpdatePIR(c *gin.Context) {
	pirID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	var req dto.UpdateChangePIRRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "Invalid request body")
		return
	}

	pir, err := h.svc.UpdatePIR(c.Request.Context(), pirID, &req, tenantID)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			common.NotFoundWithErr(c, err, "resource not found")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, pir)
}

// DeletePIR handles DELETE /api/v1/changes/pir/:id
//
//	@Summary	删除 PIR
//	@Description	注意：路径参数 id 是 PIR 记录 ID，不是变更 ID
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"PIR 记录ID"
//	@Success	200	{object}	common.Response
//	@Failure	404	{object}	common.Response
//	@Failure	500	{object}	common.Response
//	@Router	/api/v1/changes/pir/{id} [delete]
func (h *Handler) DeletePIR(c *gin.Context) {
	pirID, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}

	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}

	if err := h.svc.DeletePIR(c.Request.Context(), pirID, tenantID); err != nil {
		if strings.Contains(err.Error(), "不存在") {
			common.NotFoundWithErr(c, err, "resource not found")
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}

	common.Success(c, gin.H{"message": "PIR deleted"})
}

// isForbiddenAppErr 判定是否为 403 Forbidden AppError。
func isForbiddenAppErr(err error) bool {
	var appErr *common.AppError
	if errors.As(err, &appErr) {
		return appErr.Code == common.ErrCodeForbidden
	}
	return false
}

// ---------------- 回滚清单（失败可回退的可验证形态） ----------------

// toRollbackStepDTO 把领域步骤映射为响应 DTO。
// Resolved 是派生字段：前端据此算「还剩几步」，不必自己维护状态枚举，
// 后端将来加状态值时前端也不会算错。
func toRollbackStepDTO(step *RollbackStep) dto.RollbackStepResponse {
	return dto.RollbackStepResponse{
		ID:             step.ID,
		StepNo:         step.StepNo,
		Description:    step.Description,
		Status:         step.Status,
		Note:           step.Note,
		Resolved:       step.Resolved(),
		ResolvedBy:     step.ResolvedBy,
		ResolvedByName: step.ResolvedByName,
		ResolvedAt:     step.ResolvedAt,
	}
}

func toRollbackStepDTOs(steps []*RollbackStep) []dto.RollbackStepResponse {
	out := make([]dto.RollbackStepResponse, 0, len(steps))
	for _, step := range steps {
		out = append(out, toRollbackStepDTO(step))
	}
	return out
}

// failableChecklist 把回滚清单相关错误按语义分流：
// 清单未确认 → 422（该走清单，不是改参数）；清单锁/已被确认 → 409；步骤不存在 → 404。
// 走 RespondError 会保留 AppError 的 422/4220 与文案——用 Fail 兜底串会把这句
// 「还差第几步没确认」吞掉，而这正是操作人最需要看到的信息。
func failRollbackChecklist(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, ErrRollbackStepsUnresolved):
		common.RespondError(c, err, fallback)
	case errors.Is(err, ErrRollbackChecklistLocked), errors.Is(err, ErrRollbackStepAlreadyResolved):
		common.RespondError(c, err, fallback)
	case errors.Is(err, ErrRollbackStepNotFound):
		common.Fail(c, common.NotFoundCode, "回滚步骤不存在或不属于该变更")
	case errors.Is(err, ErrChangeNotFound):
		common.Fail(c, common.NotFoundCode, "变更不存在")
	default:
		common.RespondError(c, err, fallback)
	}
}

// GetRollbackSteps handles GET /api/v1/changes/:id/rollback-steps
//
//	@Summary	获取变更回滚清单
//	@Description	返回回滚清单（按执行顺序），含每一步的确认状态、备注、确认人与时间
//	@Tags	变更管理
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Success	200	{object}	common.Response{data=[]dto.RollbackStepResponse}
//	@Failure	404	{object}	common.Response
//	@Router	/api/v1/changes/{id}/rollback-steps [get]
func (h *Handler) GetRollbackSteps(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	steps, err := h.svc.GetRollbackSteps(c.Request.Context(), id, tenantID)
	if err != nil {
		failRollbackChecklist(c, err, "获取回滚清单失败")
		return
	}
	common.Success(c, toRollbackStepDTOs(steps))
}

// ReplaceRollbackSteps handles PUT /api/v1/changes/:id/rollback-steps
//
//	@Summary	编排变更回滚清单（覆盖式）
//	@Description	按执行顺序覆盖整张清单。仅在 draft/pending/approved/scheduled 可编排——
//	@Description	实施开始后清单成为执行依据，要说明偏差请把步骤标记为 skipped 并写依据。
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	request	body	dto.ReplaceRollbackStepsRequest	true	"步骤内容数组"
//	@Success	200	{object}	common.Response{data=[]dto.RollbackStepResponse}
//	@Failure	409	{object}	common.Response
//	@Failure	422	{object}	common.Response
//	@Router	/api/v1/changes/{id}/rollback-steps [put]
func (h *Handler) ReplaceRollbackSteps(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	var req dto.ReplaceRollbackStepsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamError(c, "请求体格式错误：steps 应为字符串数组，例如 {\"steps\":[\"摘除流量\",\"回滚镜像\"]}")
		return
	}
	steps, err := h.svc.ReplaceRollbackSteps(c.Request.Context(), id, tenantID, req.Steps)
	if err != nil {
		failRollbackChecklist(c, err, "保存回滚清单失败")
		return
	}
	common.Success(c, toRollbackStepDTOs(steps))
}

// ResolveRollbackStep handles POST /api/v1/changes/:id/rollback-steps/:stepId
//
//	@Summary	确认某一步的回滚执行结果
//	@Description	status=done 已执行、skipped 不适用（必填备注依据）、failed 执行失败（必填备注现象）、
//	@Description	pending 撤销误操作。只能在 in_progress/failed 状态下确认。
//	@Tags	变更管理
//	@Accept	json
//	@Produce	json
//	@Security	BearerAuth
//	@Param	id	path	int	true	"变更ID"
//	@Param	stepId	path	int	true	"步骤ID"
//	@Param	request	body	dto.ResolveRollbackStepRequest	true	"确认结果"
//	@Success	200	{object}	common.Response{data=dto.RollbackStepResponse}
//	@Failure	409	{object}	common.Response
//	@Failure	422	{object}	common.Response
//	@Router	/api/v1/changes/{id}/rollback-steps/{stepId} [post]
func (h *Handler) ResolveRollbackStep(c *gin.Context) {
	id, ok := common.ParsePositiveID(c, "id")
	if !ok {
		return
	}
	stepID, ok := common.ParsePositiveID(c, "stepId")
	if !ok {
		return
	}
	tenantID, ok := tenantIDFromCtx(c)
	if !ok {
		return
	}
	userID, ok := userIDFromCtx(c)
	if !ok {
		return
	}
	var req dto.ResolveRollbackStepRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamError(c, "请求体格式错误：需要 status（done/skipped/failed/pending），跳过或失败时还需 note")
		return
	}
	step, err := h.svc.ResolveRollbackStep(c.Request.Context(), id, tenantID, stepID, userID, req.Status, req.Note)
	if err != nil {
		failRollbackChecklist(c, err, "确认回滚步骤失败")
		return
	}
	common.Success(c, toRollbackStepDTO(step))
}
