package incident

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/handlerctx"
	"itsm-backend/dto"
	"itsm-backend/ent"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// IncidentHandler HTTP handlers for incident domain
type IncidentHandler struct {
	service *Service
}

func NewHandler(service *Service) *IncidentHandler {
	return &IncidentHandler{service: service}
}

func failIncidentOperation(c *gin.Context, err error) {
	var businessErr *common.BusinessError
	if errors.As(err, &businessErr) {
		common.Fail(c, businessErr.Code, businessErr.Message)
		return
	}
	// 行级守卫的 403 AppError 必须分流到 ForbiddenCode，不能掉进 InternalError 兜底成 500。
	var appErr *common.AppError
	if errors.As(err, &appErr) {
		common.Fail(c, common.ForbiddenCode, appErr.Message)
		return
	}
	if ent.IsNotFound(err) {
		common.NotFound(c, "事件不存在")
		return
	}
	common.InternalError(c, "事件操作失败")
}

// respondIncidentLookupError 是事件详情/子资源只读端点的统一错误映射。
// 只有真不存在才返回 404；DB 故障必须走 500，避免前端把查询故障误判成
// 「事件已删除」并隐藏刷新入口。
func respondIncidentLookupError(c *gin.Context, err error) {
	if ent.IsNotFound(err) {
		common.Fail(c, common.NotFoundErrorCode, "Incident not found")
		return
	}
	common.RespondError(c, err, "事件操作失败")
}

// Acknowledge 事件管理-确认事件
// @Summary 确认事件
// @Description 确认（受理）指定事件
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/acknowledge [post]
func (h *IncidentHandler) Acknowledge(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	if err := h.service.Acknowledge(c.Request.Context(), id, c.GetInt("user_id"), c.GetInt("tenant_id"), c.GetString("role")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// Resolve 事件管理-解决事件
// @Summary 解决事件
// @Description 提供解决方案与根因并解决指定事件
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body object true "解决事件请求（resolution、rootCause）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/resolve [post]
func (h *IncidentHandler) Resolve(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req struct {
		Resolution string `json:"resolution"`
		RootCause  string `json:"rootCause"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	if err := h.service.Resolve(c.Request.Context(), id, c.GetInt("user_id"), c.GetInt("tenant_id"), req.Resolution, req.RootCause, c.GetString("role")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// Close 事件管理-关闭事件
// @Summary 关闭事件
// @Description 关闭指定事件并记录关闭备注
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body object true "关闭事件请求（closeNotes）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/close [post]
func (h *IncidentHandler) Close(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req struct {
		CloseNotes string `json:"closeNotes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	if err := h.service.Close(c.Request.Context(), id, c.GetInt("user_id"), c.GetInt("tenant_id"), req.CloseNotes, c.GetString("role")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// Reopen 事件管理-重开事件
// @Summary 重开事件
// @Description 将已解决/关闭的事件重新打开
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/reopen [post]
func (h *IncidentHandler) Reopen(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	if err := h.service.Reopen(c.Request.Context(), id, c.GetInt("user_id"), c.GetInt("tenant_id"), c.GetString("role")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// Assign 事件管理-指派事件
// @Summary 指派事件
// @Description 将指定事件指派给处理人
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body object true "指派请求（assigneeId）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/assign [post]
func (h *IncidentHandler) Assign(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req struct {
		AssigneeID int `json:"assigneeId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	if err := h.service.Assign(c.Request.Context(), id, req.AssigneeID, c.GetInt("tenant_id")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// Delete 事件管理-删除事件
// @Summary 删除事件
// @Description 删除指定事件
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 404 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id} [delete]
func (h *IncidentHandler) Delete(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	if err := h.service.Delete(c.Request.Context(), id, c.GetInt("tenant_id"), c.GetInt("user_id"), c.GetString("role")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// PauseSLA 事件管理-暂停SLA
// @Summary 暂停事件SLA
// @Description 暂停指定事件的 SLA 计时
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/sla/pause [put]
func (h *IncidentHandler) PauseSLA(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	if err := h.service.PauseSLA(c.Request.Context(), id, c.GetInt("tenant_id")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

// GetIncidentSLA 事件管理-读取SLA
//
// @Summary 获取事件SLA
// @Description 读取事件的 SLA 状态（2026-12-08 新增读面）。bound=false 表示该事件没有绑定任何 SLA 定义——「没配 SLA」与「SLA 正常且未超时」是两种语义，调用方不得混淆；status 取值 unbound/active/warning/breached/paused/met
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response{data=dto.IncidentSLAResponse}
// @Failure 400 {object} common.Response
// @Failure 401 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/sla [get]
func (h *IncidentHandler) GetIncidentSLA(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	resp, err := h.service.GetIncidentSLA(c.Request.Context(), id, c.GetInt("tenant_id"))
	if err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, resp)
}

// PauseSLA 事件管理-暂停SLA
// @Summary 恢复事件SLA
// @Description 恢复指定事件的 SLA 计时
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/sla/resume [put]
func (h *IncidentHandler) ResumeSLA(c *gin.Context) {
	if c.GetInt("tenant_id") <= 0 || c.GetInt("user_id") <= 0 {
		common.AuthFailed(c, "缺少有效租户或用户上下文")
		return
	}

	id, ok := incidentID(c)
	if !ok {
		return
	}

	if err := h.service.ResumeSLA(c.Request.Context(), id, c.GetInt("tenant_id")); err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, nil)
}

func incidentID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return 0, false
	}
	return id, true
}

// Create 事件管理-创建事件
// @Summary 创建事件
// @Description 创建新的 IT 事件工单
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body dto.CreateIncidentRequest true "创建事件请求"
// @Success 200 {object} common.Response{data=dto.IncidentResponse}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents [post]
func (h *IncidentHandler) Create(c *gin.Context) {
	var req dto.CreateIncidentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")
	if userID == 0 {
		common.Fail(c, common.AuthErrorCode, "User ID missing")
		return
	}

	incident := &Incident{
		Title:          req.Title,
		Description:    req.Description,
		Priority:       req.Priority,
		Severity:       req.Severity,
		Impact:         req.Impact,
		Urgency:        req.Urgency,
		Category:       req.Category,
		Subcategory:    req.Subcategory,
		ImpactAnalysis: dto.StructToMap(req.ImpactAnalysis),
		Source:         req.Source,
		Metadata:       req.Metadata,
		ReporterID:     userID,
		IsAutomated:    false,
	}

	if req.AssigneeID != nil {
		incident.AssigneeID = req.AssigneeID
	}
	if req.DetectedAt != nil {
		incident.DetectedAt = *req.DetectedAt
	}
	if incident.Priority == "" {
		incident.Priority = autoPriorityByKeyword(req.Title, req.Description)
	}

	created, err := h.service.Create(c.Request.Context(), tenantID, incident)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	slaSt, _ := h.service.GetSLAState(c.Request.Context(), tenantID, created.ID)
	common.Success(c, h.toDTO(created, slaSt))
}

// Get 事件管理-获取事件详情
// @Summary 获取事件详情
// @Description 根据 ID 获取事件详情
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response{data=dto.IncidentResponse}
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id} [get]
func (h *IncidentHandler) Get(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	incident, err := h.service.Get(c.Request.Context(), id, tenantID)
	if err != nil {
		if ent.IsNotFound(err) {
			common.Fail(c, common.NotFoundErrorCode, "Incident not found")
		} else {
			common.FailWithErr(c, err, "操作失败")
		}
		return
	}

	slaSt, _ := h.service.GetSLAState(c.Request.Context(), tenantID, incident.ID)
	common.Success(c, h.toDTO(incident, slaSt))
}

// parseIncidentTimeFilter 兼容纯日期与 RFC3339 两种前端时间写法。
func parseIncidentTimeFilter(v string) (time.Time, error) {
	if ts, err := time.Parse(time.RFC3339, v); err == nil {
		return ts, nil
	}
	return time.Parse("2006-01-02", v)
}

// Lists 事件管理-获取事件列表
// @Summary 获取事件列表
// @Description 分页获取事件列表，支持状态、优先级、关键词、来源、类型、分类、处理人、重大事件与创建时间过滤
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param page query int false "页码（下界 1，非正值回落 1）" default(1)
// @Param pageSize query int false "每页数量（只采纳 1-100，越界或非数字回落平台缺省 20）" default(20)
// @Param status query string false "状态过滤"
// @Param priority query string false "优先级过滤"
// @Param keyword query string false "搜索关键词"
// @Param source query string false "来源过滤"
// @Param type query string false "事件类型过滤"
// @Param category query string false "事件分类过滤"
// @Param assigneeId query int false "处理人过滤"
// @Param isMajorIncident query bool false "仅重大事件（true）/仅非重大事件（false），未传表示不过滤"
// @Param dateFrom query string false "创建时间下界（RFC3339 或 YYYY-MM-DD）"
// @Param dateTo query string false "创建时间上界（RFC3339 或 YYYY-MM-DD）"
// @Param scope query string false "范围过滤（me 表示仅我处理的事件）"
// @Success 200 {object} common.Response{data=dto.IncidentListResponse}
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents [get]
func (h *IncidentHandler) Lists(c *gin.Context) {
	// 分页只有 common.GetPaginationFromQuery 一个所有者：缺省 20、只采纳 1-100、
	// 越界与非数字回落缺省。自建 DefaultQuery("pageSize","10") 并把未校验的解析结果
	// 直接下传给 Offset/Limit，会让 pageSize=abc/0 走成整表读取、page=0 走成负偏移。
	pg := common.GetPaginationFromQuery(c)
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	// 行级数据权限：从鉴权中间件注入的 user_id/role 取得，下传给 service 判定 DataScope。
	currentUserID := c.GetInt("user_id")
	currentRole := c.GetString("role")

	// filters 的 key 是仓储层/数据库列名（snake_case），不是 HTTP 契约；
	// HTTP 侧统一读取 camelCase。
	filters := make(map[string]interface{})
	if v := c.Query("status"); v != "" {
		filters["status"] = v
	}
	if v := c.Query("priority"); v != "" {
		filters["priority"] = v
	}
	if v := c.Query("keyword"); v != "" {
		filters["keyword"] = v
	}
	if v := c.Query("source"); v != "" {
		filters["source"] = v
	}
	if v := c.Query("type"); v != "" {
		filters["type"] = v
	}
	if v := c.Query("category"); v != "" {
		filters["category"] = v
	}
	// 用「参数是否存在」区分未传与 false/0，禁止用真值判断推断字段提交。
	if v := c.Query("isMajorIncident"); v != "" {
		major, err := strconv.ParseBool(v)
		if err != nil {
			common.Fail(c, common.ParamErrorCode, "isMajorIncident 必须是布尔值")
			return
		}
		filters["is_major_incident"] = major
	}
	if v := c.Query("assigneeId"); v != "" {
		assigneeID, err := strconv.Atoi(v)
		if err != nil || assigneeID <= 0 {
			common.Fail(c, common.ParamErrorCode, "assigneeId 格式错误")
			return
		}
		filters["assignee_id"] = assigneeID
	}
	if v := c.Query("dateFrom"); v != "" {
		ts, err := parseIncidentTimeFilter(v)
		if err != nil {
			common.Fail(c, common.ParamErrorCode, "dateFrom 格式错误（RFC3339 或 YYYY-MM-DD）")
			return
		}
		filters["date_from"] = ts
	}
	if v := c.Query("dateTo"); v != "" {
		ts, err := parseIncidentTimeFilter(v)
		if err != nil {
			common.Fail(c, common.ParamErrorCode, "dateTo 格式错误（RFC3339 或 YYYY-MM-DD）")
			return
		}
		filters["date_to"] = ts
	}

	// Scope handling (optional, if we want my incidents)
	if c.Query("scope") == "me" || strings.Contains(c.Request.URL.Path, "/me") {
		if currentUserID <= 0 {
			common.Fail(c, common.AuthFailedCode, "缺少认证上下文，无法按我的事件过滤")
			return
		}
		filters["assignee_id"] = currentUserID
	}

	incidents, total, err := h.service.List(c.Request.Context(), tenantID, pg.Page, pg.PageSize, filters, currentUserID, currentRole)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	// 切读：批量加载 SLA 状态，避免 N+1。
	incidentIDs := make([]int, 0, len(incidents))
	for _, i := range incidents {
		incidentIDs = append(incidentIDs, i.ID)
	}
	slaStates, _ := h.service.BatchGetSLAStates(c.Request.Context(), tenantID, incidentIDs)

	// 空列表必须是 []，不能是 null：前端列表页直接 map 渲染
	dtos := make([]*dto.IncidentResponse, 0, len(incidents))
	for _, i := range incidents {
		dtos = append(dtos, h.toDTO(i, slaStates[i.ID]))
	}

	// 批量回填 reporterName/assigneeName：一次 IN 查询避免 N+1，
	// 前端列表直接显示姓名而非裸用户 ID。
	userIDs := make([]int, 0, len(incidents)*2)
	seen := make(map[int]struct{}, len(incidents)*2)
	for _, i := range incidents {
		if i.ReporterID > 0 {
			if _, ok := seen[i.ReporterID]; !ok {
				seen[i.ReporterID] = struct{}{}
				userIDs = append(userIDs, i.ReporterID)
			}
		}
		if i.AssigneeID != nil && *i.AssigneeID > 0 {
			if _, ok := seen[*i.AssigneeID]; !ok {
				seen[*i.AssigneeID] = struct{}{}
				userIDs = append(userIDs, *i.AssigneeID)
			}
		}
	}
	if len(userIDs) > 0 {
		nameMap, nameErr := h.service.GetUserNames(c.Request.Context(), tenantID, userIDs)
		if nameErr == nil {
			for _, d := range dtos {
				if d.ReporterID > 0 {
					d.ReporterName = nameMap[d.ReporterID]
				}
				if d.AssigneeID != nil {
					d.AssigneeName = nameMap[*d.AssigneeID]
				}
			}
		}
		// 姓名回填是增强信息：失败不阻断列表返回，前端回退显示用户 ID
	}

	// 标准信封：data.items + total/page/pageSize/totalPages
	// 回显的是实际采纳的读取参数，信封声称的页长与数据库 LIMIT 必须同源。
	common.SuccessWithPagination(c, dtos, pg.Page, pg.PageSize, int64(total))
}

// CreateAlert 事件管理-创建事件告警
// @Summary 创建事件告警
// @Description 为事件创建告警记录
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body dto.CreateIncidentAlertRequest true "创建事件告警请求"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/alerts [post]
func (h *IncidentHandler) CreateAlert(c *gin.Context) {
	var req dto.CreateIncidentAlertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.CreateIncidentAlert(c.Request.Context(), &req, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// CreateComment 事件管理-创建事件评论
// @Summary 创建事件评论
// @Description 为指定事件添加评论
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body object true "创建评论请求（content、isInternal）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/comments [post]
func (h *IncidentHandler) CreateComment(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req struct {
		Content    string `json:"content" binding:"required"`
		IsInternal bool   `json:"isInternal"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")
	if userID == 0 {
		common.Fail(c, common.AuthErrorCode, "User ID missing")
		return
	}
	result, err := h.service.productionService.CreateIncidentEvent(c.Request.Context(), &dto.CreateIncidentEventRequest{
		IncidentID: id, EventType: "comment", EventName: "用户评论", Description: req.Content,
		Status: "active", Data: map[string]interface{}{"isInternal": req.IsInternal}, UserID: &userID, Source: "user",
	}, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// CreateEvent 事件管理-创建事件活动记录
// @Summary 创建事件活动记录
// @Description 创建事件活动/审计记录
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body dto.CreateIncidentEventRequest true "创建事件活动记录请求"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/events [post]
func (h *IncidentHandler) CreateEvent(c *gin.Context) {
	var req dto.CreateIncidentEventRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.CreateIncidentEvent(c.Request.Context(), &req, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// DeleteComment 事件管理-删除事件评论
// @Summary 删除事件评论
// @Description 删除指定事件下的评论
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param commentId path int true "评论ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/comments/{commentId} [delete]
func (h *IncidentHandler) DeleteComment(c *gin.Context) {
	incidentID, ok := incidentID(c)
	if !ok {
		return
	}
	commentID, err := strconv.Atoi(c.Param("commentId"))
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid comment id")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	if err := h.service.productionService.DeleteIncidentComment(c.Request.Context(), incidentID, commentID, tenantID); err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, nil)
}

// GetAlerts 事件管理-获取事件告警列表
// @Summary 获取事件告警列表
// @Description 获取指定事件的告警列表
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/alerts [get]
func (h *IncidentHandler) GetAlerts(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.GetIncidentAlerts(c.Request.Context(), id, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// GetComments 事件管理-获取事件评论列表
// @Summary 获取事件评论列表
// @Description 获取指定事件的评论列表
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/comments [get]
func (h *IncidentHandler) GetComments(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.GetIncidentComments(c.Request.Context(), id, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// GetEvents 事件管理-获取事件活动列表
// @Summary 获取事件活动列表
// @Description 获取指定事件的活动记录列表
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/events [get]
func (h *IncidentHandler) GetEvents(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.GetIncidentEvents(c.Request.Context(), id, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// GetMetrics 事件管理-获取事件指标
// @Summary 获取事件指标
// @Description 获取指定事件的监控指标
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/metrics [get]
func (h *IncidentHandler) GetMetrics(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.GetIncidentMetrics(c.Request.Context(), id, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// GetMonitoring 事件管理-事件监控查询
// @Summary 事件监控查询
// @Description 按条件查询事件监控数据
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body dto.IncidentMonitoringRequest true "事件监控查询请求"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/monitoring [post]
func (h *IncidentHandler) GetMonitoring(c *gin.Context) {
	var req dto.IncidentMonitoringRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	result, err := h.service.productionService.GetIncidentMonitoring(c.Request.Context(), &req, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, result)
}

// ResolveAlert 事件管理-解决事件告警
// @Summary 解决事件告警
// @Description 解决指定的事件告警
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "告警ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/alerts/{id}/resolve [post]
func (h *IncidentHandler) ResolveAlert(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")
	if userID == 0 {
		common.Fail(c, common.AuthErrorCode, "User ID missing")
		return
	}
	if err := h.service.productionService.ResolveIncidentAlert(c.Request.Context(), id, userID, tenantID); err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, nil)
}

// EscalateMajor 事件管理-升级为重大事件
// @Summary 升级为重大事件
// @Description 将指定事件升级为重大事件
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body dto.EscalateMajorIncidentRequest true "升级重大事件请求"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/major-incident [post]
func (h *IncidentHandler) EscalateMajor(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req dto.EscalateMajorIncidentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")
	if userID == 0 {
		common.Fail(c, common.AuthErrorCode, "User ID missing")
		return
	}
	if err := h.service.productionService.EscalateToMajorIncident(c.Request.Context(), id, userID, tenantID, &req); err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}
	common.Success(c, nil)
}

// AcknowledgeAlert 事件管理-确认事件告警
// @Summary 确认事件告警
// @Description 确认指定的事件告警
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "告警ID"
// @Success 200 {object} common.Response
// @Failure 404 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/alerts/{id}/acknowledge [post]
func (h *IncidentHandler) AcknowledgeAlert(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	err := h.service.alertingSvc.AcknowledgeAlert(c.Request.Context(), id, c.GetInt("user_id"), tenantID)
	if err != nil {
		if err.Error() == "alert not found" {
			common.Fail(c, common.NotFoundErrorCode, "告警不存在")
			return
		}
		h.service.logger.Errorw("Failed to acknowledge alert", "error", err, "id", id)
		common.Fail(c, common.InternalErrorCode, "确认告警失败")
		return
	}
	common.SuccessWithMessage(c, "确认告警成功", nil)
}

// GetAlertStatistics 事件管理-获取告警统计
// @Summary 获取告警统计
// @Description 按时间范围获取告警统计数据
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param startTime query string true "开始时间（RFC3339）"
// @Param endTime query string true "结束时间（RFC3339）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/alerts/statistics [get]
func (h *IncidentHandler) GetAlertStatistics(c *gin.Context) {
	startTimeStr := c.Query("startTime")
	endTimeStr := c.Query("endTime")
	if startTimeStr == "" || endTimeStr == "" {
		common.Fail(c, common.ParamErrorCode, "开始时间和结束时间不能为空")
		return
	}
	startTime, err := time.Parse(time.RFC3339, startTimeStr)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "开始时间格式无效")
		return
	}
	endTime, err := time.Parse(time.RFC3339, endTimeStr)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "结束时间格式无效")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	statistics, err := h.service.alertingSvc.GetAlertStatistics(c.Request.Context(), tenantID, startTime, endTime)
	if err != nil {
		h.service.logger.Errorw("Failed to get alert statistics", "error", err)
		common.Fail(c, common.InternalErrorCode, "获取告警统计失败")
		return
	}
	common.Success(c, statistics)
}

// GetActiveAlerts 事件管理-获取活跃告警列表
// @Summary 获取活跃告警列表
// @Description 分页获取当前活跃的事件告警
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param page query int false "页码（下界 1，非正值回落 1）" default(1)
// @Param pageSize query int false "每页数量（只采纳 1-100，越界或非数字回落平台缺省 20）" default(20)
// @Success 200 {object} common.Response{data=dto.IncidentAlertListResponse}
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/alerts/active [get]
func (h *IncidentHandler) GetActiveAlerts(c *gin.Context) {
	pg := common.GetPaginationFromQuery(c)
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	alerts, total, err := h.service.alertingSvc.GetActiveAlerts(c.Request.Context(), tenantID, pg.Page, pg.PageSize)
	if err != nil {
		h.service.logger.Errorw("Failed to get active alerts", "error", err)
		common.Fail(c, common.InternalErrorCode, "获取活跃告警失败")
		return
	}
	common.Success(c, dto.IncidentAlertListResponse{
		Items:      alerts,
		Total:      total,
		Page:       pg.Page,
		PageSize:   pg.PageSize,
		TotalPages: (total + pg.PageSize - 1) / pg.PageSize,
	})
}

// AnalyzeImpact 事件管理-分析事件影响
// @Summary 分析事件影响
// @Description 分析指定事件的影响范围
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/impact [get]
func (h *IncidentHandler) AnalyzeImpact(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	analysis, err := h.service.monitoringService.AnalyzeIncidentImpact(c.Request.Context(), id, tenantID)
	if err != nil {
		h.service.logger.Errorw("Failed to analyze incident impact", "error", err, "id", id)
		common.Fail(c, common.InternalErrorCode, "分析事件影响失败")
		return
	}
	common.Success(c, analysis)
}

// ConvertToProblem 事件管理-事件转问题
// @Summary 事件转问题
// @Description 将指定事件转换为问题工单
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body dto.ConvertIncidentToProblemRequest true "事件转问题请求"
// @Success 200 {object} common.Response{data=dto.ProblemResponse}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/convert-to-problem [post]
func (h *IncidentHandler) ConvertToProblem(c *gin.Context) {
	id, ok := incidentID(c)
	if !ok {
		return
	}
	var req dto.ConvertIncidentToProblemRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	problem, err := h.service.rootCauseSvc.CreateProblemFromIncident(c.Request.Context(), id, c.GetInt("user_id"), tenantID, &req)
	if err != nil {
		h.service.logger.Errorw("Failed to convert incident to problem", "error", err, "incident_id", id)
		common.RespondError(c, err, "转换失败")
		return
	}
	common.Success(c, dto.ToProblemResponse(problem))
}

// Update 事件管理-更新事件
// @Summary 更新事件
// @Description 更新指定事件的基本信息或状态（同时挂载在 PUT /{id} 与 PUT /{id}/status）
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body dto.UpdateIncidentRequest true "更新事件请求"
// @Success 200 {object} common.Response{data=dto.IncidentResponse}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id} [put]
// @Router /api/v1/incidents/{id}/status [put]
func (h *IncidentHandler) Update(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req dto.UpdateIncidentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	updates := &Incident{}
	if req.Title != nil {
		updates.Title = *req.Title
	}
	if req.Description != nil {
		updates.Description = *req.Description
	}
	if req.Status != nil {
		updates.Status = *req.Status
	}
	if req.Priority != nil {
		updates.Priority = *req.Priority
	}
	if req.Severity != nil {
		updates.Severity = *req.Severity
	}
	if req.AssigneeID != nil {
		updates.AssigneeID = req.AssigneeID
	}
	if req.Category != nil {
		updates.Category = *req.Category
	}
	if req.Subcategory != nil {
		updates.Subcategory = *req.Subcategory
	}
	if req.Metadata != nil {
		updates.Metadata = req.Metadata
	}
	if req.ImpactAnalysis != nil {
		updates.ImpactAnalysis = dto.StructToMap(req.ImpactAnalysis)
	}
	if req.RootCause != nil {
		updates.RootCause = dto.StructToMap(req.RootCause)
	}
	if req.ResolutionSteps != nil {
		updates.ResolutionSteps = dto.StructSliceToMapSlice(req.ResolutionSteps)
	}
	// 乐观锁版本透传：Version 是可选契约（0 = 客户端未提供），是否参与冲突判定由
	// 领域层 Update 的 `> 0` 守卫决定，与 legacy incident/ticket service 一致。
	updates.Version = req.Version

	updated, err := h.service.Update(c.Request.Context(), tenantID, id, updates, c.GetInt("user_id"), c.GetString("role"))
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}

	slaSt, _ := h.service.GetSLAState(c.Request.Context(), tenantID, updated.ID)
	common.Success(c, h.toDTO(updated, slaSt))
}

// Escalate 事件管理-升级事件
// @Summary 升级事件
// @Description 按指定升级级别和原因升级事件
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Param request body dto.IncidentEscalationRequest true "事件升级请求"
// @Success 200 {object} common.Response{data=dto.IncidentResponse}
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/escalate [post]
func (h *IncidentHandler) Escalate(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req dto.IncidentEscalationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	updated, err := h.service.Escalate(c.Request.Context(), tenantID, id, req.EscalationLevel, req.Reason, c.GetInt("user_id"), c.GetString("role"))
	if err != nil {
		failIncidentOperation(c, err)
		return
	}

	slaSt, _ := h.service.GetSLAState(c.Request.Context(), tenantID, updated.ID)
	common.Success(c, h.toDTO(updated, slaSt))
}

func (h *IncidentHandler) toDTO(i *Incident, slaState *ent.SLAState) *dto.IncidentResponse {
	if i == nil {
		return nil
	}

	var impactAnalysis *dto.ImpactAnalysis
	if i.ImpactAnalysis != nil {
		impactAnalysis = &dto.ImpactAnalysis{}
		dto.MapToStruct(i.ImpactAnalysis, impactAnalysis)
	}

	var rootCause *dto.RootCause
	if i.RootCause != nil {
		rootCause = &dto.RootCause{}
		dto.MapToStruct(i.RootCause, rootCause)
	}

	var resolutionSteps []dto.ResolutionStep
	if i.ResolutionSteps != nil {
		dto.MapSliceToStructSlice(i.ResolutionSteps, &resolutionSteps)
	}

	// 事件→问题闭环的事件侧可见性。domain 层的 Problems 由 repository.Get
	// 预加载并按租户过滤；无关联时仍是空 slice，序列化为 [] 而非 null。
	problems := make([]*dto.AssociatedItemResponse, 0, len(i.Problems))
	for _, p := range i.Problems {
		problems = append(problems, &dto.AssociatedItemResponse{
			ID:     p.ID,
			Title:  p.Title,
			Status: p.Status,
			Number: p.Number,
		})
	}

	// 切读：SLA 字段从 sla_states 读取，降级到内联字段。
	var slaDefinitionID *int
	var slaResponseDeadline *time.Time
	var slaResolutionDeadline *time.Time
	var slaFirstResponseAt *time.Time
	var slaResolvedAt *time.Time
	var slaStatus string
	var slaPausedAt *time.Time
	var slaPauseReason string

	if slaState != nil {
		if slaState.SLADefinitionID > 0 {
			id := slaState.SLADefinitionID
			slaDefinitionID = &id
		}
		if !slaState.ResponseDeadline.IsZero() {
			slaResponseDeadline = &slaState.ResponseDeadline
		}
		if !slaState.ResolutionDeadline.IsZero() {
			slaResolutionDeadline = &slaState.ResolutionDeadline
		}
		if !slaState.FirstResponseAt.IsZero() {
			slaFirstResponseAt = &slaState.FirstResponseAt
		}
		if !slaState.ResolvedAt.IsZero() {
			slaResolvedAt = &slaState.ResolvedAt
		}
		slaStatus = slaState.Status
		if !slaState.PausedAt.IsZero() {
			slaPausedAt = &slaState.PausedAt
		}
		slaPauseReason = slaState.PauseReason
	} else {
		// 降级：使用内联字段
		slaDefinitionID = i.SLADefinitionID
		slaResponseDeadline = i.SLAResponseDeadline
		slaResolutionDeadline = i.SLAResolutionDeadline
		slaFirstResponseAt = i.SLAFirstResponseAt
		slaResolvedAt = i.SLAResolvedAt
		slaStatus = i.SLAStatus
		slaPausedAt = i.SLAPausedAt
		slaPauseReason = i.SLAPauseReason
	}

	return &dto.IncidentResponse{
		ID:                    i.ID,
		Title:                 i.Title,
		Description:           i.Description,
		Status:                i.Status,
		Priority:              i.Priority,
		Severity:              i.Severity,
		Impact:                i.Impact,
		Urgency:               i.Urgency,
		IncidentNumber:        i.IncidentNumber,
		Problems:              problems,
		ReporterID:            i.ReporterID,
		AssigneeID:            i.AssigneeID,
		Category:              i.Category,
		Subcategory:           i.Subcategory,
		ServiceType:           i.ServiceType,
		FailureType:           i.FailureType,
		Version:               i.Version,
		IsMajorIncident:       i.IsMajorIncident,
		ImpactAnalysis:        impactAnalysis,
		RootCause:             rootCause,
		ResolutionSteps:       resolutionSteps,
		Resolution:            resolutionText(resolutionSteps),
		DetectedAt:            i.DetectedAt,
		ResolvedAt:            i.ResolvedAt,
		SLADefinitionID:       slaDefinitionID,
		SLAResponseDeadline:   slaResponseDeadline,
		SLAResolutionDeadline: slaResolutionDeadline,
		SLAFirstResponseAt:    slaFirstResponseAt,
		SLAResolvedAt:         slaResolvedAt,
		SLAStatus:             slaStatus,
		SLAPausedAt:           slaPausedAt,
		SLAPauseReason:        slaPauseReason,
		ClosedAt:              i.ClosedAt,
		EscalatedAt:           i.EscalatedAt,
		EscalationLevel:       i.EscalationLevel,
		IsAutomated:           i.IsAutomated,
		Source:                i.Source,
		Metadata:              i.Metadata,
		TenantID:              i.TenantID,
		CreatedAt:             i.CreatedAt,
		UpdatedAt:             i.UpdatedAt,
	}
}

// resolutionText 从解决步骤里取「最后一条已完成步骤」的描述，作为平字段
// resolution 下发。事件没有独立 resolution 列：resolve 动作把说明写成最后一条
// status=completed 的步骤，因此两者同源；这里只做派生，不新建存储副本。
// 仍处于 pending / in_progress 的步骤不算解决说明。
func resolutionText(steps []dto.ResolutionStep) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Status != "completed" {
			continue
		}
		if text := strings.TrimSpace(steps[i].Description); text != "" {
			return text
		}
	}
	return ""
}

// GetStats 获取事件统计数据（兼容前端）。
// handler 不直接访问 ent.Client，仓储调用在 service 层；仓储以单次
// COUNT(*) FILTER + AVG 聚合查询取回全部指标。字段口径见 dto.IncidentStats /
// repository.IncidentStats。
// GetStats 事件管理-获取事件统计
// @Summary 获取事件统计
// @Description 获取当前租户的事件统计数据（兼容前端）
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Success 200 {object} common.Response
// @Failure 401 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/stats [get]
func (h *IncidentHandler) GetStats(c *gin.Context) {
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	stats, err := h.service.GetStats(c.Request.Context(), tenantID)
	if err != nil {
		zap.S().Errorw("GetStats: failed to query incident stats", "tenant_id", tenantID, "error", err)
		common.Fail(c, common.InternalErrorCode, "Failed to retrieve incident statistics")
		return
	}

	common.Success(c, stats)
}

// GetReport 事件管理-获取事件趋势报表
// @Summary 获取事件趋势报表
// @Description 按创建/解决时间窗口返回事件的状态分布、优先级分布与每日新建/解决趋势；窗口默认最近 30 天，dateFrom/dateTo 需成对提供且最长 366 天
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param dateFrom query string false "窗口起始日（YYYY-MM-DD 或 RFC3339，需与 dateTo 同时提供）"
// @Param dateTo query string false "窗口结束日（闭区间，YYYY-MM-DD 或 RFC3339）"
// @Success 200 {object} common.Response{data=incident.IncidentReport}
// @Failure 400 {object} common.Response
// @Failure 401 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/stats/report [get]
func (h *IncidentHandler) GetReport(c *gin.Context) {
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	report, err := h.service.GetReport(c.Request.Context(), tenantID, c.Query("dateFrom"), c.Query("dateTo"))
	if err != nil {
		failIncidentOperation(c, err)
		return
	}
	common.Success(c, report)
}

// GetRootCause 事件管理-获取根因分析
// @Summary 获取根因分析
// @Description 获取指定事件的根因分析信息
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/root-cause [get]
func (h *IncidentHandler) GetRootCause(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	incident, err := h.service.Get(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	common.Success(c, gin.H{
		"incidentId":        incident.ID,
		"rootCause":         incident.RootCause,
		"rootCauseAnalysis": incident.ImpactAnalysis,
	})
}

// UpdateRootCause 事件管理-更新根因分析
// @Summary 更新根因分析
// @Description 更新指定事件的根因分析（同时挂载在 POST /root-cause、POST /{id}/root-cause 与 PUT /{id}/root-cause）
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int false "事件ID（/{id}/root-cause 路由时必填）"
// @Param request body object true "更新根因分析请求（rootCause）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/root-cause [post]
// @Router /api/v1/incidents/{id}/root-cause [put]
// @Router /api/v1/incidents/root-cause [post]
func (h *IncidentHandler) UpdateRootCause(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req struct {
		RootCause map[string]interface{} `json:"rootCause"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	updates := &Incident{}
	if req.RootCause != nil {
		updates.RootCause = req.RootCause
	}

	_, err = h.service.Update(c.Request.Context(), tenantID, id, updates, c.GetInt("user_id"), c.GetString("role"))
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}

	common.Success(c, gin.H{"message": "根因分析已更新"})
}

// GetImpactAssessment 事件管理-获取影响评估
// @Summary 获取影响评估
// @Description 获取指定事件的影响评估信息
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/impact-assessment [get]
func (h *IncidentHandler) GetImpactAssessment(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	incident, err := h.service.Get(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	common.Success(c, gin.H{
		"incidentId":     incident.ID,
		"impactAnalysis": incident.ImpactAnalysis,
	})
}

// UpdateImpactAssessment 事件管理-更新影响评估
// @Summary 更新影响评估
// @Description 更新指定事件的影响评估（同时挂载在 POST /impact-assessment 与 PUT /{id}/impact-assessment）
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int false "事件ID（/{id}/impact-assessment 路由时必填）"
// @Param request body object true "更新影响评估请求（impactAnalysis）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/impact-assessment [put]
// @Router /api/v1/incidents/impact-assessment [post]
func (h *IncidentHandler) UpdateImpactAssessment(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req struct {
		ImpactAnalysis map[string]interface{} `json:"impactAnalysis"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	updates := &Incident{}
	if req.ImpactAnalysis != nil {
		updates.ImpactAnalysis = req.ImpactAnalysis
	}

	_, err = h.service.Update(c.Request.Context(), tenantID, id, updates, c.GetInt("user_id"), c.GetString("role"))
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}

	common.Success(c, gin.H{"message": "影响评估已更新"})
}

// GetClassification 事件管理-获取事件分类
// @Summary 获取事件分类
// @Description 获取指定事件的分类信息
// @Tags 事件管理
// @Produce json
// @Security BearerAuth
// @Param id path int true "事件ID"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 404 {object} common.Response
// @Router /api/v1/incidents/{id}/classification [get]
func (h *IncidentHandler) GetClassification(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	incident, err := h.service.Get(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	common.Success(c, gin.H{
		"incidentId":  incident.ID,
		"category":    incident.Category,
		"subcategory": incident.Subcategory,
		"serviceType": incident.ServiceType,
		"failureType": incident.FailureType,
		"urgency":     incident.Urgency,
		"impact":      incident.Impact,
	})
}

// UpdateClassification 事件管理-更新事件分类
// @Summary 更新事件分类
// @Description 更新指定事件的分类信息（同时挂载在 POST /classification 与 PUT /{id}/classification）
// @Tags 事件管理
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int false "事件ID（/{id}/classification 路由时必填）"
// @Param request body object true "更新分类请求（category、subcategory）"
// @Success 200 {object} common.Response
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/incidents/{id}/classification [put]
// @Router /api/v1/incidents/classification [post]
func (h *IncidentHandler) UpdateClassification(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req struct {
		Category    string `json:"category"`
		Subcategory string `json:"subcategory"`
		ServiceType string `json:"serviceType"`
		FailureType string `json:"failureType"`
		Urgency     string `json:"urgency"`
		Impact      string `json:"impact"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	updates := &Incident{
		Category:    req.Category,
		Subcategory: req.Subcategory,
		ServiceType: req.ServiceType,
		FailureType: req.FailureType,
		Urgency:     req.Urgency,
		Impact:      req.Impact,
	}

	_, err = h.service.Update(c.Request.Context(), tenantID, id, updates, c.GetInt("user_id"), c.GetString("role"))
	if err != nil {
		common.RespondError(c, err, "操作失败")
		return
	}

	common.Success(c, gin.H{"message": "分类已更新"})
}

// GetIncidentEvents 获取事件活动记录
func (h *IncidentHandler) GetIncidentEvents(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	events, err := h.service.GetIncidentEvents(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	var result []gin.H
	for _, e := range events {
		result = append(result, gin.H{
			"id":          e.ID,
			"incidentId":  e.IncidentID,
			"eventType":   e.EventType,
			"eventName":   e.EventName,
			"description": e.Description,
			"occurredAt":  e.OccurredAt,
			"createdAt":   e.CreatedAt,
		})
	}

	common.Success(c, result)
}

// GetIncidentAlerts 获取事件告警
func (h *IncidentHandler) GetIncidentAlerts(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	alerts, err := h.service.GetIncidentAlerts(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	var result []gin.H
	for _, a := range alerts {
		result = append(result, gin.H{
			"id":           a.ID,
			"incident_id":  a.IncidentID,
			"alert_name":   a.AlertName,
			"alert_type":   a.AlertType,
			"severity":     a.Severity,
			"status":       a.Status,
			"triggered_at": a.TriggeredAt,
		})
	}

	common.Success(c, result)
}

// GetIncidentMetrics 获取事件指标
func (h *IncidentHandler) GetIncidentMetrics(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	inc, err := h.service.GetIncidentMetricsData(c.Request.Context(), id, tenantID)
	if err != nil {
		respondIncidentLookupError(c, err)
		return
	}

	// 计算指标
	now := time.Now()
	var resolutionTime float64

	if !inc.ResolvedAt.IsZero() {
		resolutionTime = inc.ResolvedAt.Sub(inc.CreatedAt).Hours()
	}

	// 获取 SLA 违规数（按租户过滤）
	// 注意：SLAViolation 关联的是 ticket，如需关联 incident 需要通过 ticket 过滤
	violations := h.service.CountTenantSLAViolations(c.Request.Context(), tenantID)

	result := gin.H{
		"incident_id":           inc.ID,
		"resolution_time_hours": resolutionTime,
		"sla_violations":        violations,
		"uptime_percentage":     99.9,
		"metrics_count":         inc.MetricsCount,
		"checked_at":            now,
	}

	common.Success(c, result)
}

// GetIncidentComments 获取事件评论列表
func (h *IncidentHandler) GetIncidentComments(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}

	// 验证事件存在且属于该租户
	if _, err := h.service.GetIncidentEvents(c.Request.Context(), id, tenantID); err != nil {
		if ent.IsNotFound(err) {
			common.Fail(c, common.NotFoundErrorCode, "Incident not found")
		} else {
			common.FailWithErr(c, err, "操作失败")
		}
		return
	}

	// 查询评论（使用 IncidentEvent with event_type=comment）
	events, err := h.service.ListIncidentComments(c.Request.Context(), id, tenantID)
	if err != nil {
		common.FailWithErr(c, err, "操作失败")
		return
	}

	var result []gin.H
	for _, e := range events {
		item := gin.H{
			"id":          e.ID,
			"incident_id": e.IncidentID,
			"content":     e.Description,
			"event_type":  e.EventType,
			"is_internal": false,
			"occurred_at": e.OccurredAt,
			"created_at":  e.CreatedAt,
		}
		if e.Data != nil {
			if v, ok := e.Data["isInternal"].(bool); ok {
				item["is_internal"] = v
			}
		}
		result = append(result, item)
	}

	common.Success(c, result)
}

// CreateIncidentComment 创建事件评论
func (h *IncidentHandler) CreateIncidentComment(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.Atoi(idParam)
	if err != nil {
		common.Fail(c, common.ParamErrorCode, "invalid id")
		return
	}

	var req struct {
		Content    string `json:"content" binding:"required"`
		IsInternal bool   `json:"isInternal"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")

	event, err := h.service.CreateIncidentComment(c.Request.Context(), id, tenantID, userID, req.Content, req.IsInternal)
	if err != nil {
		if ent.IsNotFound(err) {
			common.Fail(c, common.NotFoundErrorCode, "Incident not found")
		} else {
			common.FailWithErr(c, err, "操作失败")
		}
		return
	}

	common.Success(c, gin.H{
		"id":          event.ID,
		"incident_id": event.IncidentID,
		"content":     event.Description,
		"is_internal": req.IsInternal,
		"created_at":  event.CreatedAt,
	})
}

func autoPriorityByKeyword(title, description string) string {
	text := strings.ToLower(title + " " + description)
	switch {
	case containsAny(text, []string{"down", "outage", "critical", "production", "宕机", "严重", "紧急"}):
		return "critical"
	case containsAny(text, []string{"high", "urgent", "高", "高优先"}):
		return "high"
	case containsAny(text, []string{"slow", "error", "bug", "issue", "故障", "异常", "问题"}):
		return "medium"
	default:
		return "low"
	}
}

func containsAny(text string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}
