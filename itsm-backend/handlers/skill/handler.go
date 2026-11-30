// Skill Registry v1: 技能管理与市场 API.
//
// 本包提供 SkillRegistry 的 HTTP 入口：
//
//   - GET    /api/v1/skills                       列出全部 Skill（市场发现）
//   - GET    /api/v1/skills/:code                 拉取单个 Skill 的可序列化视图
//   - GET    /api/v1/admin/skills                 管理端列表（与市场发现共享筛选/分页契约）
//   - GET    /api/v1/admin/skills/:code           管理端按 code 读取单个 Skill
//   - POST   /api/v1/admin/skills                 注册（运行时）自定义 Skill
//   - PUT    /api/v1/admin/skills/:code           更新版本号 / 描述 / 权限
//   - POST   /api/v1/admin/skills/:code/promote   将 Skill 从 pilot 晋升为 ga
//   - DELETE /api/v1/admin/skills/:code           禁用 / 卸载 Skill
//   - POST   /api/v1/admin/skills/:code/invoke   统一调用入口（pilot）
//
// 权限口径（与 RegisterRoutes 实际声明一致，勿凭本注释外的旧文档接线）：
// 市场/管理端读用 marketplace:read，写用 marketplace:write，
// 调用入口 invoke 用 ai:read（Skill 调用会触发 AI 推理/RAG，与"列元数据"不同）。
// 注意历史上没有 skill:read / skill:write 权限码，catalog.go 亦未声明——
// manifest 的 RequiredPermissions 请填 catalog 中真实存在的码。
package skill

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/handlerctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/middleware"
	"itsm-backend/service/marketplace"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Handler 持有 SkillRegistry 与 Service 依赖。
//
// 设计要点：
//   - 仅持有共享层技能注册表（域内窄接口 SkillRegistryCatalog）；注册表本身 thread-safe。
//   - 写操作（POST/PUT/DELETE）通过 admin 路径与 skill:write 权限保护；
//     读操作（GET）通过 /skills 与 /skills/:code 路径与 skill:read 权限保护。
//   - 调用入口（POST /:code/invoke）需要单独的 ai:read 权限——因为 Skill 调用时
//     会执行 AI 推理或 RAG，与"列出元数据"权限不同。
//   - ai:read 只是入口权限：skill manifest 声明的 RequiredPermissions 由
//     Invoke 在执行前逐条校验（见 enforceRequiredPermissions），
//     否则声明形同虚设——任何持 ai:read 的角色都能调用声明了
//     ticket:write 的 skill，等于把 skill 变成绕过路由级权限的后门。
type Handler struct {
	registry SkillRegistryCatalog
	logger   *zap.SugaredLogger
	client   *ent.Client
	// entitlements 由市场服务注入：目录里由商品交付的技能，只有该租户装了对应
	// 组件才能调。未注入（nil）时不施加该门禁——生产入口由 bootstrap 强制装配，
	// 单测与未启用市场的部署形态保持原行为。
	entitlements SkillEntitlements
	// audits 是 Skill 调用的决策底账写口：每次成功/失败 Invoke 落一条
	// scenario="skill:<code>" 的 ai_audit 行，让「谁在什么时候调了哪个 skill、
	// 结果如何、耗时多少」可追溯，与 AI 建议底账同一张表、同一采纳翻转入口。
	// 失败也留痕（带稳定错误分类）——失败的调用同样是审计素材。
	// 未注入（nil）时跳过写入：保持未装配部署形态与既有测试的原行为。
	audits DecisionAuditWriter

	// store 是 skill 元数据持久化写口（skill_definitions 表）：自定义技能的
	// 注册/更新/删除双写持久层，内置技能由 bootstrap 启动时幂等 seed。
	// DB 是持久化真源——重启后自定义技能从这里恢复。未注入（nil）时跳过
	// 持久化：行为退化为旧版纯内存形态（既有测试与未装配部署）。
	store DefinitionStore
}

// DecisionAuditWriter 是 Skill 调用写 AI 决策底账所需的窄契约。
// 生产实现是 internal/services.AITelemetryService（bootstrap 注入）——
// 与 handlers/ai 的决策底账共用同一张表、同一写入口；包内定义接口，
// 避免 handlers/skill 直接依赖 handlers/ai 或 internal/services。
type DecisionAuditWriter interface {
	RecordDecisionAudit(ctx context.Context, tenantID, userID int, reqID, scenario, inputRef, promptVersion, model string, confidence float64, suggestion map[string]interface{}) (int64, error)
}

// SetDecisionAuditWriter 注入决策底账写口。见 Handler.audits。
func (h *Handler) SetDecisionAuditWriter(w DecisionAuditWriter) {
	h.audits = w
}

// SetDefinitionStore 注入 skill 元数据持久化写口。见 Handler.store。
func (h *Handler) SetDefinitionStore(store DefinitionStore) {
	h.store = store
}

// SkillEntitlements 市场侧的技能开通判定，由 service/marketplace.Service 实现。
type SkillEntitlements interface {
	SkillInvocationEntitlement(ctx context.Context, tenantID int, code string) (marketplace.SkillEntitlement, error)
}

// SetSkillEntitlements 注入技能交付判定。见 Handler.entitlements。
func (h *Handler) SetSkillEntitlements(e SkillEntitlements) {
	h.entitlements = e
}

// NewHandler 构造技能管理 Handler。
// client 用于 Invoke 时按 DB 授权数据校验 skill 声明的 RequiredPermissions；
// 传 nil 时权限判定退化为无 DB 数据源的模式结果，生产装配必须传入真实 client。
func NewHandler(registry SkillRegistryCatalog, logger *zap.SugaredLogger, client *ent.Client) *Handler {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	return &Handler{registry: registry, logger: logger, client: client}
}

// ----------------------------------------------------------------------------
// DTOs
// ----------------------------------------------------------------------------

// SkillUpsertRequest 注册 / 更新 Skill 的请求体（admin）。
//
// Description / Capabilities / Tags / RequiredPermissions 字段均可选——
// 留空表示保留既有值（PUT 语义）或使用 BaseSkill 默认值（POST 语义）。
type SkillUpsertRequest struct {
	Code                string                 `json:"code" binding:"required"`
	Version             string                 `json:"version"`
	Title               string                 `json:"title"`
	Description         string                 `json:"description"`
	LongDescription     string                 `json:"longDescription"`
	Category            string                 `json:"category"`
	Tags                []string               `json:"tags"`
	Capabilities        []string               `json:"capabilities"`
	RequiredPermissions []string               `json:"requiredPermissions"`
	Provider            string                 `json:"provider"`
	Author              string                 `json:"author"`
	InputSchema         map[string]interface{} `json:"inputSchema"`
	OutputSchema        map[string]interface{} `json:"outputSchema"`
	Executor            map[string]interface{} `json:"executor"`
}

// SkillInvokeRequest 统一调用入口的请求体。
//
// 调用方传入 Skill 执行所需的参数；具体字段由各 Skill 的 manifest.InputSchema 决定。
type SkillInvokeRequest struct {
	Input map[string]interface{} `json:"input"`
}

// SkillInvokeResponse 统一调用入口的响应体，附带延迟与指标追踪状态。
type SkillInvokeResponse struct {
	Code           string      `json:"code"`
	Output         interface{} `json:"output"`
	LatencyMs      int64       `json:"latencyMs"`
	MetricsTracked bool        `json:"metricsTracked"`
	IsPilot        bool        `json:"isPilot"`
}

// ----------------------------------------------------------------------------
// Routes
// ----------------------------------------------------------------------------

// requestTenantID 取当前请求的租户 ID。
//
// AuthMiddleware/TenantMiddleware 已把 tenant_id 写入上下文；这里只做读取，
// 不接受 query/body 指定租户——否则一次请求就能以别的租户身份读技能。
func requestTenantID(c *gin.Context) int {
	return c.GetInt("tenant_id")
}

// RegisterRoutes 会把技能管理路由挂到传入的 tenant-scoped router group。
//
// 调用方应在已通过 JWT + tenant 中间件的 group 上调用本方法。
//
// - /api/v1/skills（GET）         → skill:read
// - /api/v1/skills/:code（GET）   → skill:read
// - /api/v1/admin/skills/:code/invoke（POST） → ai:read（便于调用方复用 ai 权限）
// - /api/v1/admin/skills（POST/PUT/DELETE）  → skill:write
func (h *Handler) RegisterRoutes(rg *gin.RouterGroup) {
	if rg == nil {
		return
	}

	// 读路径
	markets := rg.Group("/skills")
	markets.Use(middleware.RequirePermission("marketplace", "read"))
	{
		markets.GET("", h.List)
		markets.GET("/:code", h.Get)
	}

	// 写路径（admin 子路径）
	admin := rg.Group("/admin/skills")
	admin.Use(middleware.RequirePermission("marketplace", "write"))
	{
		admin.GET("", h.List)
		admin.GET("/:code", h.Get)
		admin.POST("", h.Create)
		admin.PUT("/:code", h.Update)
		admin.POST("/:code/promote", h.Promote)
		admin.DELETE("/:code", h.Delete)
	}

	// 统一调用入口（admin 子路径，沿用 ai:read 权限即可）。
	// 这里放在 admin/skills/... 之下，便于后端审计所有"运行时调用"。
	invoke := rg.Group("/admin/skills")
	invoke.Use(middleware.RequirePermission("ai", "read"))
	{
		invoke.POST("/:code/invoke", h.Invoke)
	}
}

// ----------------------------------------------------------------------------
// Handlers
// ----------------------------------------------------------------------------

// List GET /api/v1/skills 与 GET /api/v1/admin/skills 共享实现。
//
// 可选 query：
//   - tag：按 tag 过滤
//   - category：按 category 过滤（ga / pilot / experimental）
//   - status：按 status 过滤（active / disabled）
//   - q：按 code/name/description 模糊匹配
//   - page：1-based 页码，默认 1；非法值与非正数（≤0/非数字）回退到 1
//   - pageSize：每页条数，默认 20；页长唯一所有者是 common.GetPaginationFromQuery，
//     只采纳 [1,100]，越界（如 150/5000）与非数字一律回退 20，本 handler 不再另做截断
//
// 返回统一列表契约：{ items, total, page, pageSize, totalPages }。
func (h *Handler) List(c *gin.Context) {
	tag := strings.TrimSpace(c.Query("tag"))
	category := strings.TrimSpace(c.Query("category"))
	status := strings.TrimSpace(c.Query("status"))
	q := strings.TrimSpace(strings.ToLower(c.Query("q")))

	// 只能看到「平台内置 + 本租户注册」的技能；其它租户的自定义技能不出现。
	tenantID := requestTenantID(c)
	entries := h.registry.ListEntriesScoped(tenantID)
	if tag != "" {
		entries = h.registry.ListEntriesByTagScoped(tenantID, tag)
	}

	filtered := make([]dto.SkillEntry, 0, len(entries))
	for _, e := range entries {
		if category != "" && !strings.EqualFold(e.Category, category) {
			continue
		}
		if status != "" && !strings.EqualFold(e.Status, status) {
			continue
		}
		if q != "" {
			hay := strings.ToLower(strings.Join([]string{e.Code, e.Name, e.Description, e.LongDescription}, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		filtered = append(filtered, e)
	}

	pg := common.GetPaginationFromQuery(c)
	page, pageSize := pg.Page, pg.PageSize
	total := len(filtered)
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	start := (page - 1) * pageSize
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}

	common.Success(c, gin.H{
		"items":      filtered[start:end],
		"total":      total,
		"page":       page,
		"pageSize":   pageSize,
		"totalPages": totalPages,
	})
}

// Get GET /api/v1/skills/:code
func (h *Handler) Get(c *gin.Context) {
	code := c.Param("code")
	entry, err := h.registry.GetEntryScoped(requestTenantID(c), code)
	if err != nil {
		common.Fail(c, common.NotFoundCode, "skill not found: "+code)
		return
	}
	common.Success(c, entry)
}

// Create POST /api/v1/admin/skills
//
// 行为：
//  1. 校验必填字段（code/version/requiredPermissions）；
//  2. 构造一个最小可用的 CustomSkill（运行时注册，不持久化）；
//  3. 注册到 SkillRegistry；code 冲突时返回 409 ConflictCode。
func (h *Handler) Create(c *gin.Context) {
	var req SkillUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}
	if req.Code == "" {
		common.Fail(c, common.ParamErrorCode, "code is required")
		return
	}
	if req.Version == "" {
		common.Fail(c, common.ParamErrorCode, "version is required")
		return
	}
	if len(req.RequiredPermissions) == 0 {
		common.Fail(c, common.ParamErrorCode, "requiredPermissions must be declared (at least one)")
		return
	}

	category := req.Category
	if category == "" {
		category = "pilot"
	}
	tags := req.Tags
	if len(tags) == 0 {
		tags = []string{"custom"}
	}

	skill := NewCustomSkill(CustomSkillConfig{
		Code:                req.Code,
		Version:             req.Version,
		Title:               req.Title,
		Description:         req.Description,
		LongDescription:     req.LongDescription,
		Category:            category,
		Tags:                tags,
		Capabilities:        req.Capabilities,
		RequiredPermissions: req.RequiredPermissions,
		Provider:            req.Provider,
		Author:              req.Author,
		InputSchema:         req.InputSchema,
		OutputSchema:        req.OutputSchema,
		Executor:            req.Executor,
	})

	// 自定义技能必须归属到具体租户：tenantID=0 会被当成全局技能对所有租户可见，
	// 那是提权。缺租户上下文直接拒绝，不做「默认全局」的兜底。
	tenantID := requestTenantID(c)
	if tenantID <= 0 {
		common.Fail(c, common.ForbiddenCode, "缺少租户上下文，无法注册技能")
		return
	}
	if err := h.registry.RegisterScoped(tenantID, skill); err != nil {
		if errors.Is(err, dto.ErrSkillAlreadyRegistered) {
			common.Fail(c, common.ConflictCode, "skill already registered: "+req.Code)
			return
		}
		common.FailWithErr(c, err, "操作失败")
		return
	}
	// 双写持久层：DB 是持久化真源（重启后自定义技能从这里恢复）。
	// 写库失败必须回滚内存注册，否则内存与持久层分叉——本次能用、重启丢失，
	// 调用方却以为注册成功了。
	if h.store != nil {
		row, err := rowFromSkill(int64(tenantID), skill)
		if err == nil {
			if _, _, err := h.store.UpsertDefinition(c.Request.Context(), row); err != nil {
				if rbErr := h.registry.UnregisterScoped(tenantID, req.Code); rbErr != nil {
					h.logger.Errorw("rollback in-memory skill registration failed",
						"code", req.Code, "tenant_id", tenantID, "error", rbErr)
				}
				common.FailWithErr(c, err, "技能持久化失败，已回滚注册")
				return
			}
		} else {
			h.logger.Errorw("flatten skill for persistence failed", "code", req.Code, "error", err)
		}
	}
	h.logger.Infow("skill registered", "code", req.Code, "version", req.Version, "category", category)

	entry, err := h.registry.GetEntryScoped(tenantID, req.Code)
	if err != nil {
		common.Success(c, gin.H{"code": req.Code, "registered": true})
		return
	}
	common.Success(c, entry)
}

// Update PUT /api/v1/admin/skills/:code
//
// 限制：
//   - 只允许更新现有 Skill 的元数据（version / description / category / permissions）。
//   - 不允许修改 Executor：执行器一旦上线就不应在管线外替换，避免审计漂移。
//   - 当前实现：先 Unregister，然后以新元数据重新 Register。
//     未来 Sprint 可改为原地 patch，已注册的 in-flight 调用通过 defer 兼容。
func (h *Handler) Update(c *gin.Context) {
	code := c.Param("code")
	var req SkillUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(c, err, "请求参数错误")
		return
	}

	tenantID := requestTenantID(c)
	existing, err := h.registry.GetScoped(tenantID, code)
	if err != nil {
		common.Fail(c, common.NotFoundCode, "skill not found: "+code)
		return
	}

	existingManifest := existing.Manifest()
	newManifest := existingManifest

	if req.Version != "" {
		newManifest.Version = req.Version
	}
	if req.Title != "" {
		newManifest.Title = req.Title
	} else {
		newManifest.Title = existing.Name()
	}
	if req.Description != "" {
		newManifest.Description = req.Description
	}
	if req.LongDescription != "" {
		newManifest.LongDescription = req.LongDescription
	}
	if req.Category != "" {
		newManifest.Category = req.Category
	}
	if req.Provider != "" {
		newManifest.Provider = req.Provider
	}
	if req.Author != "" {
		newManifest.Author = req.Author
	}
	if len(req.RequiredPermissions) > 0 {
		newManifest.RequiredPermissions = req.RequiredPermissions
	}
	if len(req.Capabilities) > 0 {
		newManifest.Capabilities = req.Capabilities
	}
	if req.InputSchema != nil {
		newManifest.InputSchema = req.InputSchema
	}
	if req.OutputSchema != nil {
		newManifest.OutputSchema = req.OutputSchema
	}
	newManifest.Checksum = newManifest.ComputeChecksum()

	// 当前 builtin skill 是只读的；仅允许更新用户自定义 skill。
	// 通过 BaseSkill 上预留的 capabilities 标识识别：自定义 skill 的 capabilities
	// 通常包含 "custom.executor" 前缀（由 CustomSkill 注入）。
	isCustom := false
	for _, c := range newManifest.Capabilities {
		if strings.HasPrefix(c, "custom.") {
			isCustom = true
			break
		}
	}
	if !isCustom {
		common.Fail(c, common.ForbiddenCode, "builtin skills are immutable; create a custom skill instead")
		return
	}

	// 替换：先 Unregister 再以新元数据 Register。
	if err := h.registry.UnregisterScoped(tenantID, code); err != nil {
		common.FailWithErr(c, err, "unregister failed")
		return
	}
	updated := NewCustomSkill(manifestToConfig(newManifest))
	if err := h.registry.RegisterScoped(tenantID, updated); err != nil {
		common.FailWithErr(c, err, "re-register failed")
		return
	}
	// 双写持久层：更新失败必须回滚到旧版（内存与持久层不得分叉）。
	if h.store != nil {
		row, err := rowFromSkill(int64(tenantID), updated)
		if err == nil {
			if _, _, err := h.store.UpsertDefinition(c.Request.Context(), row); err != nil {
				if rbErr := h.registry.UnregisterScoped(tenantID, code); rbErr == nil {
					_ = h.registry.RegisterScoped(tenantID, existing)
				}
				common.FailWithErr(c, err, "技能更新持久化失败，已回滚到旧版")
				return
			}
		} else {
			h.logger.Errorw("flatten updated skill for persistence failed", "code", code, "error", err)
		}
	}
	h.logger.Infow("skill updated", "code", code, "version", newManifest.Version)
	common.Success(c, gin.H{"code": code, "updated": true, "manifest": newManifest})
}

// Promote POST /api/v1/admin/skills/:code/promote
//
// 行为：
//   - 将 Skill 的 category 从 pilot 提升为 ga；
//   - 其它元数据保持不变。
//   - 仅允许自定义 skill promote；builtin Skill 视为不可变。
func (h *Handler) Promote(c *gin.Context) {
	code := c.Param("code")
	tenantID := requestTenantID(c)
	existing, err := h.registry.GetScoped(tenantID, code)
	if err != nil {
		common.Fail(c, common.NotFoundCode, "skill not found: "+code)
		return
	}
	m := existing.Manifest()
	if !categoryIsCustom(m) {
		common.Fail(c, common.ForbiddenCode, "builtin skills cannot be promoted")
		return
	}
	if strings.EqualFold(m.Category, "ga") {
		common.Success(c, gin.H{"code": code, "category": m.Category, "note": "already ga"})
		return
	}
	m.Category = "ga"
	m.Checksum = m.ComputeChecksum()
	if err := h.registry.UnregisterScoped(tenantID, code); err != nil {
		common.FailWithErr(c, err, "unregister failed")
		return
	}
	updated := NewCustomSkill(manifestToConfig(m))
	if err := h.registry.RegisterScoped(tenantID, updated); err != nil {
		common.FailWithErr(c, err, "re-register failed")
		return
	}
	h.logger.Infow("skill promoted", "code", code)
	common.Success(c, gin.H{"code": code, "category": "ga", "promoted": true})
}

// Delete DELETE /api/v1/admin/skills/:code
//
// 行为（以实现为准，勿凭「禁用」措辞理解）：
//   - 从内存注册表 UnregisterScoped，并**硬删** skill_definitions 中的行
//     （persistence.go:DeleteDefinition 执行 DELETE），不是软删/置 disabled；
//     skill_definitions 无状态列，保留行会让技能在重启后「复活」。
//   - 调用历史（tool_invocations / ai_feedbacks 决策底账）不随删除清理，
//     审计与指标历史仍可回溯。
//   - builtin Skill 拒绝删除。
//
// 响应保留历史契约 {"code","disabled":true}（前端 skill-api.ts 依赖该字段），
// 语义是「该技能不再可用」，不代表数据库里仍有 disabled 行。
func (h *Handler) Delete(c *gin.Context) {
	code := c.Param("code")
	tenantID := requestTenantID(c)
	existing, err := h.registry.GetScoped(tenantID, code)
	if err != nil {
		common.Fail(c, common.NotFoundCode, "skill not found: "+code)
		return
	}
	m := existing.Manifest()
	if !categoryIsCustom(m) {
		common.Fail(c, common.ForbiddenCode, "builtin skills cannot be deleted")
		return
	}
	if err := h.registry.UnregisterScoped(tenantID, code); err != nil {
		common.FailWithErr(c, err, "unregister failed")
		return
	}
	// 双写持久层：删库失败必须恢复内存注册（否则重启后技能「复活」，
	// 与删除意图矛盾——那是持久化失败的静默降级，不可接受）。
	if h.store != nil {
		deleted, err := h.store.DeleteDefinition(c.Request.Context(), int64(tenantID), code)
		if err != nil {
			_ = h.registry.RegisterScoped(tenantID, existing)
			common.FailWithErr(c, err, "技能删除持久化失败，已恢复注册")
			return
		}
		if !deleted {
			h.logger.Infow("skill delete had no persisted row (legacy in-memory only)", "code", code)
		}
	}
	h.logger.Infow("skill deleted (hard delete; invocation history retained)", "code", code)
	common.Success(c, gin.H{"code": code, "disabled": true})
}

// Invoke POST /api/v1/admin/skills/:code/invoke
//
// 统一调用入口。
//
// 行为：
//   - 校验 Skill 存在；
//   - 校验输入通过 Skill.Validate；
//   - 调用 SkillRegistry.InvokeWithMetrics，返回 Output + LatencyMs；
//   - 返回的 metricsTracked 标识是否被 BaseSkill 自动累计。
//
// 错误码：
//   - 404：Skill 不存在
//   - 400：参数错误 / Validate 失败
//   - 403：运行期工具策略拒绝（AI 主体未被授权执行该工具，见 dto.ErrToolPermissionDenied）
//   - 500：执行失败（其它内部错误）
func (h *Handler) Invoke(c *gin.Context) {
	code := c.Param("code")
	var req SkillInvokeRequest
	// 调用方可不带 body；此时按 nil 处理。
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			common.ParamErrorWithErr(c, err, "请求参数错误")
			return
		}
	}

	input := req.Input
	if input == nil {
		// 兜底：把整张 body 当作 input map（兼容简化调用）。
		// 解析失败时回退到 nil，忽略（由 Skill.Validate 兜底）。
		var body map[string]interface{}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err == nil {
			input = body
		}
	}
	if input == nil {
		input = map[string]interface{}{}
	}

	// 身份与角色只能来自认证中间件上下文：无条件覆盖请求体同名字段。
	// 若用 if-absent 注入，调用方可伪造 tenantId/userId/role 造成跨租户
	// 访问或 Gate 2（工具级 RBAC）提权。
	tenantID, ok := handlerctx.ResolveTenantID(c)
	if !ok {
		return
	}
	userID := c.GetInt("user_id")

	// 归属门禁（第一道）：任何后续判定之前先确定执行对象的租户视角。
	// 注册表进程级共享，租户 A 注册的自定义技能对租户 B 必须表现为「不存在」。
	// 查不到即 404 并返回——否则旧路径会带着 entryErr != nil 继续往下走，
	// 第二道 requiredPermissions 门禁被整段跳过，执行入口按全局 code 命中
	// 别人的技能，形成跨租户执行 + 权限声明双重绕过。
	entry, entryErr := h.registry.GetEntryScoped(tenantID, code)
	if entryErr != nil {
		h.logger.Infow("skill invoke denied by tenant scope",
			"skill", code, "tenant_id", tenantID)
		// 查不到（含跨租户探测）也是一次被拒的调用，沿用执行失败的底账口径：
		// ok=false + errorClass=not_found；响应不区分「不存在」与「不属于你」。
		h.recordInvokeAudit(c.Request.Context(), tenantID, userID, code, "", false, 0,
			classifyInvokeError(entryErr))
		failInvoke(c, code, entryErr)
		return
	}

	// InputSchema 执行前校验（第三道）：manifest 声明的 required/type/enum
	// 此前只在发现面暴露、从不消费。必须在身份字段注入**之前**校验原始入参——
	// 否则注入的 tenantId/userId/role 会污染调用方入参，让 additionalProperties
	// 之类的约束误判，也让「调用方少传了必填字段」被注入字段掩盖。
	// 校验失败按 validation 分类落失败底账并返回 400，不执行技能。
	if schemaErr := validateSkillInput(entry.Manifest.InputSchema, input); schemaErr != nil {
		h.logger.Infow("skill invoke rejected by inputSchema",
			"skill", code, "tenant_id", tenantID, "error", schemaErr.Error())
		h.recordInvokeAudit(c.Request.Context(), tenantID, userID, code, entry.Version, false, 0,
			classifyInvokeError(schemaErr))
		failInvoke(c, code, schemaErr)
		return
	}

	// 身份字段注入放在 InputSchema 校验之后：只覆盖认证上下文来源的值，
	// 且不会被 schema 校验误当作调用方入参。
	input["tenantId"] = tenantID
	input["userId"] = userID
	input["role"] = c.GetString("role")

	// 市场交付门禁：由商品目录交付的技能，租户必须先装上。
	// 判定本身出错（DB/查询失败）按拒绝处理——「查不动就放行」会让安装记录
	// 变成装饰，也让「卸载即撤权」这条契约失效。
	if h.entitlements != nil {
		entitlement, err := h.entitlements.SkillInvocationEntitlement(c.Request.Context(), tenantID, code)
		if err != nil {
			h.logger.Warnw("skill entitlement check failed", "skill", code, "tenant_id", tenantID, "error", err)
			common.RespondError(c, err, "技能交付状态校验失败")
			return
		}
		if !entitlement.Allowed {
			h.logger.Infow("skill invoke denied by marketplace delivery",
				"skill", code, "tenant_id", tenantID, "item", entitlement.ItemName, "reason", entitlement.Reason)
			common.Forbidden(c, entitlement.Reason)
			return
		}
	}

	// 执行前校验 skill 声明的 RequiredPermissions（第二道，无条件执行）。
	// 该字段此前只存不验：manifests 里声明了 ticket:write 之类的 skill，
	// 任何持 ai:read 的角色都能调用，声明等于装饰。
	// 空列表不校验（字段可选，保持向后兼容）。
	if !h.enforceRequiredPermissions(c, entry, tenantID) {
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()

	// skill 版本进底账 prompt_version 列：技能无 prompt 语义，版本是最近的口径标识。
	entryVersion := entry.Version

	result, err := h.registry.InvokeWithMetrics(ctx, tenantID, code, input)
	if err != nil {
		// 失败也留痕：稳定错误分类进 suggestion，不写错误原文（可能携带
		// LLM provider 或内部细节）。审计是 best-effort，写失败不改变响应语义。
		h.recordInvokeAudit(ctx, tenantID, userID, code, entryVersion, false, 0, classifyInvokeError(err))
		failInvoke(c, code, err)
		return
	}
	h.recordInvokeAudit(ctx, tenantID, userID, code, entryVersion, true, result.LatencyMs, "")

	resp := SkillInvokeResponse{
		Code:           code,
		Output:         result.Output,
		LatencyMs:      result.LatencyMs,
		MetricsTracked: !result.SkippedMetrics,
		IsPilot:        strings.EqualFold(entry.Category, "pilot"),
	}
	common.Success(c, resp)
}

// enforceRequiredPermissions 校验调用方是否持有 skill manifest 声明的全部权限码。
// 任一不满足即返回 false（响应已写入），全部满足或列表为空返回 true。
// tenantID 由 Invoke 显式传入（已通过 ResolveTenantID 解析），不从 gin context
// 二次读取，避免归属判定与权限判定用上不同的租户。
//
// 权限码格式为 "resource:action"（如 ticket:write），与 catalog.go 一致；
// 拆分后走 middleware.HasResourcePermission 单一真源，避免本地再实现一套匹配。
// 格式非法的码按不满足处理（fail-closed）：声明了无法解析的权限码，
// 说明 manifest 本身有问题，不应放行。
func (h *Handler) enforceRequiredPermissions(c *gin.Context, entry dto.SkillEntry, tenantID int) bool {
	if len(entry.RequiredPerms) == 0 {
		return true
	}
	role := c.GetString("role")
	ctx := c.Request.Context()
	for _, perm := range entry.RequiredPerms {
		resource, action, ok := strings.Cut(perm, ":")
		if !ok || resource == "" || action == "" {
			h.logger.Warnw("skill declares malformed requiredPermission",
				"skill", entry.Code, "permission", perm)
			common.Forbidden(c, "skill 权限声明格式错误: "+perm)
			return false
		}
		if !middleware.HasResourcePermission(ctx, h.client, role, resource, action, tenantID) {
			h.logger.Warnw("skill invoke denied by requiredPermissions",
				"skill", entry.Code, "permission", perm, "role", role, "tenant_id", tenantID)
			common.Forbidden(c, "无权限调用该 skill: 缺少 "+perm)
			return false
		}
	}
	return true
}

// failInvoke 翻译 SkillRegistry 调用错误为合适的 HTTP 响应码。
// recordInvokeAudit 把一次 Skill 调用（成功或失败）写入决策底账。
//
// 与 handlers/ai 的 AI 建议底账同表同写口：scenario="skill:<code>"、
// inputRef="skill:<code>"、prompt_version 填技能版本（skill 无 prompt/model
// 语义，confidence 恒 0——合法值），suggestion 只带最小事实（skill、ok、
// latencyMs、errorClass），不落输入输出正文（可能含私有工单内容）。
// best-effort：写失败仅告警，不影响调用结果返回。
func (h *Handler) recordInvokeAudit(ctx context.Context, tenantID, userID int, code, version string, ok bool, latencyMs int64, errClass string) {
	if h.audits == nil {
		return
	}
	suggestion := map[string]interface{}{
		"skill": code,
		"ok":    ok,
		// 0ms 也是事实（快路径技能），总是写入，消费方无需判 key 缺失。
		"latencyMs": latencyMs,
	}
	if errClass != "" {
		suggestion["errorClass"] = errClass
	}
	_, err := h.audits.RecordDecisionAudit(ctx, tenantID, userID,
		invokeRequestID(ctx, code),
		"skill:"+code, "skill:"+code,
		version, "", 0, suggestion)
	if err != nil {
		h.logger.Warnw("skill invoke audit write failed (best-effort)",
			"skill", code, "tenant_id", tenantID, "error", err)
	}
}

// invokeRequestID 为 skill 调用底账生成 request ID。
// 与 handlers/ai trace.go 的 ledgerRequestID 同口径：优先复用请求链路注入的
// X-Request-Id，无链路 ID 时 128-bit 随机兜底——禁止用时间戳拼身份（AGENTS.md
// 幂等规则：时间戳不稳定且同刻碰撞）。
func invokeRequestID(ctx context.Context, code string) string {
	prefix := "skill_" + code
	if rid, ok := middleware.RequestIDFromContext(ctx); ok && rid != "" {
		return prefix + "_" + rid
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败极罕见；退化为空 hex，仍不带时间语义。
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

// classifyInvokeError 把 Invoke 失败收敛为稳定错误分类（底账/日志用）。
// 不返回错误原文：skill 执行错误可能携带 LLM provider 细节或内部实现信息。
func classifyInvokeError(err error) string {
	switch {
	case errors.Is(err, dto.ErrSkillNotFound):
		return "not_found"
	case errors.Is(err, dto.ErrSkillValidation):
		return "validation"
	case errors.Is(err, errCustomSkillExecutorUnavailable):
		return "executor_unavailable"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "internal"
	}
}

func failInvoke(c *gin.Context, code string, err error) {
	switch {
	case errors.Is(err, dto.ErrSkillNotFound):
		common.Fail(c, common.NotFoundCode, "skill not found: "+code)
	case errors.Is(err, dto.ErrSkillValidation):
		common.ParamErrorWithErr(c, err, "请求参数错误")
	case errors.Is(err, errCustomSkillExecutorUnavailable):
		common.Fail(c, common.ServiceUnavailableCode, "技能执行器未配置或不可用")
	case errors.Is(err, dto.ErrToolPermissionDenied):
		// 拒绝是策略判定结果，不是服务故障：必须给 403 而不是 500。
		// 原文（哪个主体缺哪个码）只进日志，不进响应，避免泄漏内部授权细节。
		zap.S().Warnw("skill invoke denied by tool policy",
			"skill", code, "error", err.Error())
		common.Forbidden(c, "无权执行该 AI 工具：当前主体未获运行期授权")
	default:
		// ErrSkillInvoke 与其它内部错误都映射为 500，但保留 err 链路便于排查。
		common.FailWithErr(c, err, "操作失败")
	}
}

// categoryIsCustom 检查 manifest 是否来自自定义 Skill（即可变）。
func categoryIsCustom(m dto.SkillManifest) bool {
	for _, c := range m.Capabilities {
		if strings.HasPrefix(c, "custom.") {
			return true
		}
	}
	return false
}

// manifestToConfig 把 SkillManifest 转换为 CustomSkillConfig，便于 re-register。
func manifestToConfig(m dto.SkillManifest) CustomSkillConfig {
	return CustomSkillConfig{
		Code:                m.Name,
		Version:             m.Version,
		Title:               m.Title,
		Description:         m.Description,
		LongDescription:     m.LongDescription,
		Category:            m.Category,
		Tags:                m.Tags,
		Capabilities:        m.Capabilities,
		RequiredPermissions: m.RequiredPermissions,
		Provider:            m.Provider,
		Author:              m.Author,
		InputSchema:         asMap(m.InputSchema),
		OutputSchema:        asMap(m.OutputSchema),
		Executor:            nil,
	}
}

// asMap 接受 interface{}（多为 map[string]any），强转为 map[string]interface{}。
// 解析失败时返回 nil，由上游落空。
func asMap(v interface{}) map[string]interface{} {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	if m, ok := v.(map[string]any); ok {
		out := make(map[string]interface{}, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	return nil
}
