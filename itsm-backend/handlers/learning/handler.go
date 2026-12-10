package learning

import (
	"errors"
	"strconv"

	"itsm-backend/common"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Handler 是学习控制面的 HTTP 入口。
//
// 本层只做四件事：解析身份、绑定校验、调用一个用例、映射响应/错误。
// 任何门禁判定都不在这里——它们全在 service 层，因为同一用例还会被
// Worker 的 HTTP 调用与后台补偿复用，把判定写在 Handler 会形成第二个判定点。
type Handler struct {
	svc    *Service
	logger *zap.SugaredLogger
}

// NewHandler 构造 Handler。
func NewHandler(svc *Service, logger *zap.SugaredLogger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// RegisterRoutes 挂载学习控制面路由。
//
// 权限口径（复用既有 ai:* 码，不新增权限码）：
//   - 读：ai:read
//   - 写（建版本/数据集/任务、claim、heartbeat、complete、fail、cancel）：ai:write
//   - 审批（reject / publish）：ai:approve —— 与「调用 AI 能力」分离，
//     沿用 Phase A 拆分出的审批权，避免作者既写又批。
func (h *Handler) RegisterRoutes(rg *gin.RouterGroup) {
	if rg == nil {
		return
	}

	read := rg.Group("/learning")
	read.Use(middleware.RequirePermission("ai", "read"))
	{
		read.GET("/skill-versions", h.ListSkillVersions)
		read.GET("/skill-versions/:id", h.GetSkillVersion)
		read.GET("/datasets", h.ListDatasets)
		read.GET("/datasets/:id", h.GetDataset)
		read.GET("/jobs", h.ListJobs)
		read.GET("/jobs/:id", h.GetJob)
		read.GET("/candidates", h.ListCandidates)
		read.GET("/candidates/:id", h.GetCandidate)
	}

	write := rg.Group("/learning")
	write.Use(middleware.RequirePermission("ai", "write"))
	{
		write.POST("/skill-versions", h.CreateSkillVersion)
		write.POST("/datasets", h.CreateDataset)
		write.POST("/jobs", h.CreateJob)
		write.POST("/jobs/claim", h.ClaimJob)
		write.POST("/jobs/:id/cancel", h.CancelJob)
		write.POST("/jobs/:id/heartbeat", h.Heartbeat)
		write.POST("/jobs/:id/complete", h.CompleteJob)
		write.POST("/jobs/:id/fail", h.FailJob)
	}

	approve := rg.Group("/learning")
	approve.Use(middleware.RequirePermission("ai", "approve"))
	{
		approve.POST("/candidates/:id/reject", h.RejectCandidate)
		approve.POST("/candidates/:id/publish", h.PublishCandidate)
	}
}

// ---------------------------------------------------------------------------
// 身份
// ---------------------------------------------------------------------------

// actorFrom 从认证上下文构造 Actor。
//
// 缺失租户 → 401（fail-closed）。缺失用户 ID 不直接拒绝：Worker 可能以
// 服务身份调用，此时 Subject 退化为 role:<role>；但 publish 会再次要求
// 非空 Subject 且不等于创建人，因此退化身份无法完成自批。
func actorFrom(c *gin.Context) (Actor, bool) {
	tenantID, ok := middleware.TenantIDOrUnauthorized(c)
	if !ok {
		return Actor{}, false
	}
	userID, _ := middleware.GetUserID(c)
	return Actor{
		TenantID:  tenantID,
		UserID:    userID,
		Role:      c.GetString("role"),
		RequestID: c.GetString("request_id"),
		IP:        c.ClientIP(),
		Path:      c.Request.URL.Path,
		Method:    c.Request.Method,
	}, true
}

// pathID 解析 :id。
func pathID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.Fail(c, common.ParamErrorCode, "非法的资源 ID")
		return 0, false
	}
	return id, true
}

// respond 统一错误映射：AppError 走 RespondError（保留领域文案与状态码），
// 其余按 500 处理且只把原始错误写日志。
func respond(c *gin.Context, err error, fallback string) {
	var appErr *common.AppError
	if errors.As(err, &appErr) {
		common.RespondError(c, appErr, fallback)
		return
	}
	common.FailWithErr(c, err, fallback)
}

// listEnvelope 输出统一列表契约 { items, total, page, pageSize, totalPages }。
func listEnvelope(c *gin.Context, items interface{}, total, page, pageSize int) {
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	common.Success(c, gin.H{
		"items":      items,
		"total":      total,
		"page":       page,
		"pageSize":   pageSize,
		"totalPages": totalPages,
	})
}

// pagination 统一走 common.GetPaginationFromQuery 这一单一所有者：
// 分页页长的默认值与上界只允许在一个地方定义（common.DefaultPageSize=20、
// common.MaxPageSize=100）。handler 自建 DefaultQuery 读点会让契约分叉
// （tests/contract 的 page_size_owner_ratchet_test.go 即守此约束）。
func pagination(c *gin.Context) (int, int) {
	p := common.GetPaginationFromQuery(c)
	page, pageSize := normalizePagination(p.Page, p.PageSize)
	return page, pageSize
}

// ---------------------------------------------------------------------------
// 技能版本
// ---------------------------------------------------------------------------

// CreateSkillVersion POST /api/v1/learning/skill-versions
func (h *Handler) CreateSkillVersion(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req CreateSkillVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.CreateSkillVersion(c.Request.Context(), actor, req)
	if err != nil {
		respond(c, err, "创建技能版本失败")
		return
	}
	common.Success(c, resp)
}

// GetSkillVersion GET /api/v1/learning/skill-versions/:id
func (h *Handler) GetSkillVersion(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	resp, err := h.svc.GetSkillVersion(c.Request.Context(), actor.TenantID, id)
	if err != nil {
		respond(c, err, "读取技能版本失败")
		return
	}
	common.Success(c, resp)
}

// ListSkillVersions GET /api/v1/learning/skill-versions
func (h *Handler) ListSkillVersions(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	page, pageSize := pagination(c)
	items, total, err := h.svc.ListSkillVersions(c.Request.Context(), actor.TenantID,
		c.Query("skillCode"), c.Query("status"), page, pageSize)
	if err != nil {
		respond(c, err, "列出技能版本失败")
		return
	}
	listEnvelope(c, items, total, page, pageSize)
}

// ---------------------------------------------------------------------------
// 数据集
// ---------------------------------------------------------------------------

// CreateDataset POST /api/v1/learning/datasets
func (h *Handler) CreateDataset(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req CreateDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.CreateDataset(c.Request.Context(), actor, req)
	if err != nil {
		respond(c, err, "创建数据集失败")
		return
	}
	common.Success(c, resp)
}

// GetDataset GET /api/v1/learning/datasets/:id
func (h *Handler) GetDataset(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	resp, err := h.svc.GetDataset(c.Request.Context(), actor.TenantID, id)
	if err != nil {
		respond(c, err, "读取数据集失败")
		return
	}
	common.Success(c, resp)
}

// ListDatasets GET /api/v1/learning/datasets
func (h *Handler) ListDatasets(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	page, pageSize := pagination(c)
	items, total, err := h.svc.ListDatasets(c.Request.Context(), actor.TenantID, c.Query("status"), page, pageSize)
	if err != nil {
		respond(c, err, "列出数据集失败")
		return
	}
	listEnvelope(c, items, total, page, pageSize)
}

// ---------------------------------------------------------------------------
// 训练任务
// ---------------------------------------------------------------------------

// CreateJob POST /api/v1/learning/jobs
func (h *Handler) CreateJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req CreateJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, created, err := h.svc.CreateJob(c.Request.Context(), actor, req)
	if err != nil {
		respond(c, err, "创建训练任务失败")
		return
	}
	// 幂等命中返回既有任务：仍用 200 + 同一响应体，created 标志放进响应头，
	// 让调用方无需解析两套结构即可判断是新建还是复用。
	if !created {
		c.Header("X-Idempotent-Replay", "true")
	}
	common.Success(c, resp)
}

// GetJob GET /api/v1/learning/jobs/:id
func (h *Handler) GetJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	resp, err := h.svc.GetJob(c.Request.Context(), actor.TenantID, id)
	if err != nil {
		respond(c, err, "读取训练任务失败")
		return
	}
	common.Success(c, resp)
}

// ListJobs GET /api/v1/learning/jobs
func (h *Handler) ListJobs(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	page, pageSize := pagination(c)
	items, total, err := h.svc.ListJobs(c.Request.Context(), actor.TenantID, c.Query("status"), page, pageSize)
	if err != nil {
		respond(c, err, "列出训练任务失败")
		return
	}
	listEnvelope(c, items, total, page, pageSize)
}

// ClaimJob POST /api/v1/learning/jobs/claim
//
// 队列为空时返回 data:null（200），不是 404：Worker 轮询需要能区分
// 「没有任务」与「服务异常」。
func (h *Handler) ClaimJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req ClaimJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.ClaimJob(c.Request.Context(), actor, req)
	if err != nil {
		respond(c, err, "抢占训练任务失败")
		return
	}
	if resp == nil {
		common.Success(c, nil)
		return
	}
	common.Success(c, resp)
}

// CancelJob POST /api/v1/learning/jobs/:id/cancel
func (h *Handler) CancelJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	resp, err := h.svc.CancelJob(c.Request.Context(), actor, id)
	if err != nil {
		respond(c, err, "取消训练任务失败")
		return
	}
	common.Success(c, resp)
}

// Heartbeat POST /api/v1/learning/jobs/:id/heartbeat
func (h *Handler) Heartbeat(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req HeartbeatRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.Heartbeat(c.Request.Context(), actor, id, req)
	if err != nil {
		respond(c, err, "上报训练进度失败")
		return
	}
	common.Success(c, resp)
}

// CompleteJob POST /api/v1/learning/jobs/:id/complete
func (h *Handler) CompleteJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req CompleteJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.CompleteJob(c.Request.Context(), actor, id, req)
	if err != nil {
		respond(c, err, "提交训练结果失败")
		return
	}
	common.Success(c, resp)
}

// FailJob POST /api/v1/learning/jobs/:id/fail
func (h *Handler) FailJob(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req FailJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.FailJob(c.Request.Context(), actor, id, req)
	if err != nil {
		respond(c, err, "上报训练失败状态失败")
		return
	}
	common.Success(c, resp)
}

// ---------------------------------------------------------------------------
// 候选技能
// ---------------------------------------------------------------------------

// GetCandidate GET /api/v1/learning/candidates/:id
func (h *Handler) GetCandidate(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	resp, err := h.svc.GetCandidate(c.Request.Context(), actor.TenantID, id)
	if err != nil {
		respond(c, err, "读取候选技能失败")
		return
	}
	common.Success(c, resp)
}

// ListCandidates GET /api/v1/learning/candidates
func (h *Handler) ListCandidates(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	page, pageSize := pagination(c)
	items, total, err := h.svc.ListCandidates(c.Request.Context(), actor.TenantID,
		c.Query("skillCode"), c.Query("status"), page, pageSize)
	if err != nil {
		respond(c, err, "列出候选技能失败")
		return
	}
	listEnvelope(c, items, total, page, pageSize)
}

// RejectCandidate POST /api/v1/learning/candidates/:id/reject
func (h *Handler) RejectCandidate(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req RejectCandidateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.RejectCandidate(c.Request.Context(), actor, id, req)
	if err != nil {
		respond(c, err, "拒绝候选技能失败")
		return
	}
	common.Success(c, resp)
}

// PublishCandidate POST /api/v1/learning/candidates/:id/publish
func (h *Handler) PublishCandidate(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req PublishCandidateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求体非法")
		return
	}
	resp, err := h.svc.PublishCandidate(c.Request.Context(), actor, id, req)
	if err != nil {
		respond(c, err, "发布候选技能失败")
		return
	}
	h.logger.Infow("skill candidate published",
		"tenant_id", actor.TenantID, "candidate_id", id,
		"version", req.Version, "approver", actor.Subject())
	common.Success(c, resp)
}
