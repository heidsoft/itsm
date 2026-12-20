package bpmn

import (
	"github.com/gin-gonic/gin"
	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/middleware"
)

// AIGeneratorHandler AI BPMN生成控制器
type AIGeneratorHandler struct {
	aiGeneratorService AIGeneratorCatalog
}

// NewAIGeneratorHandler 创建控制器实例
func NewAIGeneratorHandler(aiGeneratorService AIGeneratorCatalog) *AIGeneratorHandler {
	return &AIGeneratorHandler{
		aiGeneratorService: aiGeneratorService,
	}
}

// GenerateBPMN 生成BPMN流程
// @Summary 生成BPMN流程
// @Description 根据用户输入的业务需求自动生成BPMN工作流定义。仅产出流程草稿，不自动部署；携带 autoDeploy=true 会被拒绝（400）。
// @Tags BPMN AI
// @Accept json
// @Produce json
// @Param request body dto.GenerateBPMNRequest true "生成请求"
// @Success 200 {object} common.Response{data=dto.GenerateBPMNResponse}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/bpmn/ai/generate [post]
func (c *AIGeneratorHandler) GenerateBPMN(ctx *gin.Context) {
	var req dto.GenerateBPMNRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	tenantID, err := middleware.GetTenantID(ctx)
	if err != nil {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return
	}
	req.TenantID = tenantID

	// AI 生成只产出草稿：自动部署会绕过人工预览与发布评审，把未确认的流程直接
	// 推进生产。路由层显式拒绝自动部署请求（兼容旧参数名 auto_deploy），
	// 不再把该开关透传给 service。
	if ctx.Query("autoDeploy") == "true" || ctx.Query("auto_deploy") == "true" {
		common.ParamError(ctx, "AI 生成仅产出流程草稿，不支持自动部署；请预览确认后通过流程发布接口人工发布")
		return
	}

	resp, err := c.aiGeneratorService.GenerateBPMN(ctx.Request.Context(), &req, false)
	if err != nil {
		common.Fail(ctx, common.ServiceUnavailableCode, "AI工作流生成服务暂不可用")
		return
	}
	// 防御：service 返 nil（边界场景，理论上不应该）会让响应 data 为 null、
	// 前端访问 null.bpmnXml 报错。这里直接以 5003 返回，避免前端出现
	// "Cannot read properties of null (reading 'bpmnXml')"。
	if resp == nil || resp.BPMNXML == "" {
		common.Fail(ctx, common.ServiceUnavailableCode, "AI工作流生成服务暂不可用")
		return
	}

	common.Success(ctx, resp)
}

// PreviewBPMN 预览流程结构
// @Summary 预览流程结构
// @Description 根据用户输入的业务需求预览流程结构，不生成完整XML
// @Tags BPMN AI
// @Accept json
// @Produce json
// @Param request body dto.PreviewBPMNRequest true "预览请求"
// @Success 200 {object} common.Response{data=dto.PreviewBPMNResponse}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/bpmn/ai/preview [post]
func (c *AIGeneratorHandler) PreviewBPMN(ctx *gin.Context) {
	var req dto.PreviewBPMNRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	if _, err := middleware.GetTenantID(ctx); err != nil {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return
	}

	resp, err := c.aiGeneratorService.PreviewBPMN(ctx.Request.Context(), &req)
	if err != nil {
		common.Fail(ctx, common.ServiceUnavailableCode, "AI工作流预览服务暂不可用")
		return
	}

	common.Success(ctx, resp)
}

// GetTemplateSuggestions 获取流程模板建议
// @Summary 获取流程模板建议
// @Description 根据用户输入的关键词推荐相关的流程模板
// @Tags BPMN AI
// @Accept json
// @Produce json
// @Param keyword query string true "搜索关键词"
// @Param process_type query string false "流程类型过滤"
// @Success 200 {object} common.Response{data=[]string}
// @Failure 400 {object} common.Response
// @Failure 500 {object} common.Response
// @Router /api/v1/bpmn/ai/templates/suggestions [get]
func (c *AIGeneratorHandler) GetTemplateSuggestions(ctx *gin.Context) {
	keyword := ctx.Query("keyword")
	if keyword == "" {
		common.Fail(ctx, 1001, "关键词不能为空")
		return
	}

	tenantID, err := middleware.GetTenantID(ctx)
	if err != nil {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return
	}
	suggestions, err := c.aiGeneratorService.SuggestTemplates(ctx.Request.Context(), tenantID, keyword, ctx.Query("processType"))
	if err != nil {
		common.Fail(ctx, common.ServiceUnavailableCode, "工作流模板目录暂不可用")
		return
	}

	common.Success(ctx, suggestions)
}

func (c *AIGeneratorHandler) RegisterRoutes(r *gin.RouterGroup) {
	bpmnAI := r.Group("/bpmn/ai")
	{
		// 生成BPMN流程
		bpmnAI.POST("/generate", middleware.RequirePermission("workflow", "write"), c.GenerateBPMN)
		// 预览流程结构
		bpmnAI.POST("/preview", middleware.RequirePermission("workflow", "read"), c.PreviewBPMN)
		// 获取模板建议
		bpmnAI.GET("/templates/suggestions", middleware.RequirePermission("workflow", "read"), c.GetTemplateSuggestions)
	}
}
