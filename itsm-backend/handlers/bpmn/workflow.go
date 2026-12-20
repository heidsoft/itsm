package bpmn

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/middleware"
	"itsm-backend/service/bpmn"

	"github.com/gin-gonic/gin"
)

// WorkflowHandler BPMN工作流控制器
type WorkflowHandler struct {
	processEngine  WorkflowEngine
	versionService VersionCatalog
}

// NewWorkflowHandler 创建BPMN工作流控制器。
//
// 版本号一律按数据库列的原始字符串透传（见 VersionCatalog）：此前 handler 把
// 路径/查询参数解析成 int 再交给 service，而 service 又按字符串精确匹配版本列，
// 于是 "1.1.0" 被解析成 1、查询落空，激活/回滚/比较/详情全部报「版本不存在」。
func NewWorkflowHandler(processEngine WorkflowEngine, versionService VersionCatalog) *WorkflowHandler {
	return &WorkflowHandler{
		processEngine:  processEngine,
		versionService: versionService,
	}
}

func getBPMNTenantContext(ctx *gin.Context) (context.Context, int, bool) {
	tenantID := ctx.GetInt("tenant_id")
	userID := ctx.GetInt("user_id")

	// F-5 修复：tenant_id 必须 > 0。原实现仅拒绝 <0，允许 tenant_id=0 透传，
	// 导致引擎内 `if tenantID > 0 { ...TenantID(tenantID) }` 过滤被整体跳过，
	// 可跨租户读流程定义/实例/任务/变量。正常鉴权用户必带 >0 租户；0 视为异常令牌，直接拒绝。
	// 注意:不得为 super_admin 回退默认租户 1 —— 无租户上下文必须 fail-closed(ADR 0001)。
	if tenantID <= 0 {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return nil, 0, false
	}
	reqCtx := context.WithValue(ctx.Request.Context(), bpmn.BPMNTenantIDContextKey, tenantID)
	if userID > 0 {
		reqCtx = context.WithValue(reqCtx, bpmn.BPMNUserIDContextKey, userID)
	}
	return reqCtx, tenantID, true
}

// RegisterRoutes 注册路由
//
// 授权契约：
//   - 流程定义 / 实例 / 版本 的读写删 → bpmn:read / bpmn:write / bpmn:delete
//     （与 middleware.ResourceActionMap 的 /api/v1/bpmn/* 预检条目同一资源名）
//   - 任务（本人待办与操作）→ task:read / task:update；跨用户全量任务视图 → task:admin
//     task 与 bpmn 必须分开：bpmn:write 意味着「能设计并发布流程」，不应连带
//     「能对任意任务下决策」。归属/候选人校验在 BPMN 引擎 authorizeTaskActor 二次收口，
//     请求链路未携带 user_id 时引擎按未授权拒绝，后台任务须显式使用 tenantctx 系统上下文。
//   - 本文件所有写路由必须显式挂 RequirePermission；守卫测试
//     router/route_permission_guard_test.go 会拦截新增的裸奔写路由。
func (c *WorkflowHandler) RegisterRoutes(r *gin.RouterGroup) {
	bpmn := r.Group("/bpmn")
	{
		// 流程定义管理
		bpmn.POST("/process-definitions", middleware.RequirePermission("bpmn", "write"), c.CreateProcessDefinition)
		bpmn.GET("/process-definitions", middleware.RequirePermission("bpmn", "read"), c.ListProcessDefinitions)
		bpmn.GET("/process-definitions/:key", middleware.RequirePermission("bpmn", "read"), c.GetProcessDefinition)
		bpmn.PUT("/process-definitions/:key", middleware.RequirePermission("bpmn", "write"), c.UpdateProcessDefinition)
		bpmn.PUT("/process-definitions/:key/publish", middleware.RequirePermission("bpmn", "write"), c.PublishProcessDefinition)
		bpmn.DELETE("/process-definitions/:key", middleware.RequirePermission("bpmn", "delete"), c.DeleteProcessDefinition)
		bpmn.GET("/process-definitions/:key/export", middleware.RequirePermission("bpmn", "read"), c.ExportProcessDefinition)
		bpmn.POST("/process-definitions/:key/clone", middleware.RequirePermission("bpmn", "write"), c.CloneProcessDefinition)
		bpmn.PUT("/process-definitions/:key/active", middleware.RequirePermission("bpmn", "write"), c.SetProcessDefinitionActive)

		// 流程实例管理
		bpmn.POST("/process-instances", middleware.RequirePermission("bpmn", "write"), c.StartProcess)
		bpmn.GET("/process-instances", middleware.RequirePermission("bpmn", "read"), c.ListProcessInstances)
		bpmn.GET("/process-instances/:id", middleware.RequirePermission("bpmn", "read"), c.GetProcessInstance)
		bpmn.GET("/process-instances/:id/approval-history", middleware.RequirePermission("bpmn", "read"), c.GetApprovalHistory)
		// 实例详情的「节点任务」读面：按实例全量返回（含已完成/已取消），与
		// 「执行历史」口径一致。此前前端复用 /bpmn/tasks（“我的任务”语义，按
		// 当前用户过滤）导致管理员恒见 0 条并与执行历史自相矛盾（2026-12-05 实测）。
		// 闸门用 bpmn:read（与实例详情同权限），不放宽到 task:admin。
		bpmn.GET("/process-instances/:id/tasks", middleware.RequirePermission("bpmn", "read"), c.ListInstanceTasks)
		bpmn.PUT("/process-instances/:id/variables", middleware.RequirePermission("bpmn", "write"), c.SetProcessInstanceVariables)
		bpmn.PUT("/process-instances/:id/suspend", middleware.RequirePermission("bpmn", "write"), c.SuspendProcess)
		bpmn.PUT("/process-instances/:id/resume", middleware.RequirePermission("bpmn", "write"), c.ResumeProcess)
		bpmn.PUT("/process-instances/:id/terminate", middleware.RequirePermission("bpmn", "write"), c.TerminateProcess)

		// 任务管理
		bpmn.GET("/tasks", middleware.RequirePermission("task", "read"), c.ListUserTasks)
		bpmn.GET("/tasks/all", middleware.RequirePermission("task", "admin"), c.ListAllTasks)
		bpmn.GET("/tasks/:id", middleware.RequirePermission("task", "read"), c.GetTask)
		bpmn.PUT("/tasks/:id/assign", middleware.RequirePermission("task", "update"), c.AssignTask)
		bpmn.PUT("/tasks/:id/claim", middleware.RequirePermission("task", "update"), c.ClaimTask)
		bpmn.PUT("/tasks/:id/complete", middleware.RequirePermission("task", "update"), c.CompleteTask)
		bpmn.POST("/tasks/:id/decisions", middleware.RequirePermission("task", "update"), c.SubmitTaskDecision)
		bpmn.PUT("/tasks/:id/cancel", middleware.RequirePermission("task", "update"), c.CancelTask)
		bpmn.PUT("/tasks/:id/variables", middleware.RequirePermission("task", "update"), c.SetTaskVariables)

		// 会签管理
		bpmn.POST("/tasks/:id/counter-sign", middleware.RequirePermission("task", "update"), c.CreateCounterSignTasks)
		bpmn.GET("/tasks/:id/counter-sign-status", middleware.RequirePermission("task", "read"), c.GetCounterSignStatus)
		bpmn.PUT("/tasks/:id/vote", middleware.RequirePermission("task", "update"), c.Vote)

		// 统计
		bpmn.GET("/stats/instances", middleware.RequirePermission("bpmn", "read"), c.GetInstanceStats)
		bpmn.GET("/stats/tasks", middleware.RequirePermission("task", "read"), c.GetTaskStats)

		// 版本管理
		bpmn.GET("/versions", middleware.RequirePermission("bpmn", "read"), c.ListVersions)
		bpmn.GET("/versions/:key/:version", middleware.RequirePermission("bpmn", "read"), c.GetVersion)
		bpmn.POST("/versions", middleware.RequirePermission("bpmn", "write"), c.CreateVersion)
		bpmn.PUT("/versions/:key/:version/activate", middleware.RequirePermission("bpmn", "write"), c.ActivateVersion)
		bpmn.PUT("/versions/:key/:version/rollback", middleware.RequirePermission("bpmn", "write"), c.RollbackVersion)
		bpmn.GET("/versions/:key/compare", middleware.RequirePermission("bpmn", "read"), c.CompareVersions)

		// 版本变更日志 (注意：:id 路由必须在 :key 之前定义)
		bpmn.GET("/process-definitions/changelogs/:id", middleware.RequirePermission("bpmn", "read"), c.GetVersionChangeLogsByID)
		bpmn.GET("/process-definitions/:key/changelogs", middleware.RequirePermission("bpmn", "read"), c.GetVersionChangeLogs)

		// /bpmn/definitions 别名 (兼容旧路径，透传到 /bpmn/process-definitions)
		bpmn.GET("/definitions", middleware.RequirePermission("bpmn", "read"), c.ListProcessDefinitions)
		bpmn.POST("/definitions", middleware.RequirePermission("bpmn", "write"), c.CreateProcessDefinition)
		bpmn.GET("/definitions/:key", middleware.RequirePermission("bpmn", "read"), c.GetProcessDefinition)
		bpmn.PUT("/definitions/:key", middleware.RequirePermission("bpmn", "write"), c.UpdateProcessDefinition)
	}
}

func (c *WorkflowHandler) PublishProcessDefinition(ctx *gin.Context) {
	key, version := ctx.Param("key"), ctx.Query("version")
	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "版本参数不能为空")
		return
	}
	var req dto.UpdateProcessDefinitionRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	definition, err := c.processEngine.ProcessDefinitionService().PublishProcessDefinition(workflowCtx, key, version, &req)
	if err != nil {
		common.RespondError(ctx, err, "发布流程定义失败")
		return
	}
	common.SuccessWithMessage(ctx, "流程定义发布成功", dto.ToBPMNProcessDefinitionResponse(definition))
}

func (c *WorkflowHandler) GetApprovalHistory(ctx *gin.Context) {
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	decisions, err := c.processEngine.TaskService().ListApprovalDecisions(workflowCtx, ctx.Param("id"))
	if err != nil {
		common.RespondError(ctx, err, "查询审批历史失败")
		return
	}
	common.Success(ctx, dto.ToProcessApprovalDecisionResponseList(decisions))
}

// SubmitTaskDecision records an explicit approval decision and advances the BPMN task.
func (c *WorkflowHandler) SubmitTaskDecision(ctx *gin.Context) {
	taskID := ctx.Param("id")
	var req struct {
		Action            string                 `json:"action" binding:"required,oneof=approve reject delegate add_approver"`
		Comment           string                 `json:"comment"`
		Variables         map[string]interface{} `json:"variables"`
		DelegateToUserID  *int                   `json:"delegateToUserId"`
		AddApproverUserID *int                   `json:"addApproverUserId"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	// Use the same ID interpretation as GetTask and CompleteTask: numeric IDs
	// are database primary keys, not BPMN task IDs belonging to another task.
	id, parseErr := strconv.Atoi(taskID)
	var task *ent.ProcessTask
	var taskErr error
	if parseErr == nil {
		task, taskErr = c.processEngine.TaskService().GetTaskByID(workflowCtx, id)
	} else {
		task, taskErr = c.processEngine.TaskService().GetTask(workflowCtx, taskID)
	}
	if taskErr != nil {
		common.NotFound(ctx, "审批任务不存在")
		return
	}

	if req.Action == "delegate" {
		if req.DelegateToUserID == nil || *req.DelegateToUserID <= 0 {
			common.Fail(ctx, common.ParamErrorCode, "委托必须指定目标用户")
			return
		}
		newAssignee := strconv.Itoa(*req.DelegateToUserID)
		var err error
		if parseErr == nil {
			err = c.processEngine.TaskService().DelegateTaskByID(workflowCtx, id, newAssignee)
		} else {
			err = c.processEngine.TaskService().DelegateTask(workflowCtx, taskID, newAssignee)
		}
		if err != nil {
			common.RespondError(ctx, err, "委托失败")
			return
		}
		common.SuccessWithMessage(ctx, "任务已委托", nil)
		return
	}

	if req.Action == "add_approver" {
		if req.AddApproverUserID == nil || *req.AddApproverUserID <= 0 {
			common.Fail(ctx, common.ParamErrorCode, "加签必须指定目标用户")
			return
		}
		newApprover := strconv.Itoa(*req.AddApproverUserID)
		var err error
		if parseErr == nil {
			err = c.processEngine.TaskService().AddApproverTaskByID(workflowCtx, id, newApprover)
		} else {
			err = c.processEngine.TaskService().AddApproverTask(workflowCtx, taskID, newApprover)
		}
		if err != nil {
			common.RespondError(ctx, err, "加签失败")
			return
		}
		common.SuccessWithMessage(ctx, "加签成功", nil)
		return
	}

	commentRequired, configured := task.TaskVariables["commentRequiredOnReject"].(bool)
	if req.Action == "reject" && configured && commentRequired && strings.TrimSpace(req.Comment) == "" {
		common.Fail(ctx, common.ParamErrorCode, "该审批节点要求拒绝时填写意见")
		return
	}
	variables := req.Variables
	if variables == nil {
		variables = make(map[string]interface{})
	}
	variables["approvalAction"] = req.Action
	variables["approvalResult"] = map[string]string{"approve": "approved", "reject": "rejected"}[req.Action]
	variables["approvalComment"] = strings.TrimSpace(req.Comment)

	var err error
	if id, parseErr := strconv.Atoi(taskID); parseErr == nil {
		err = c.processEngine.TaskService().CompleteTaskByID(workflowCtx, id, variables)
	} else {
		err = c.processEngine.TaskService().CompleteTask(workflowCtx, taskID, variables)
	}
	if err != nil {
		common.RespondError(ctx, err, "提交审批决策失败")
		return
	}
	common.SuccessWithMessage(ctx, "审批决策提交成功", nil)
}

// CreateProcessDefinition 创建流程定义
func (c *WorkflowHandler) CreateProcessDefinition(ctx *gin.Context) {
	// 获取租户上下文。租户缺失时 fail-closed，禁止回退默认租户(ADR 0001)。
	tenantIDFromCtx := ctx.GetInt("tenant_id")
	if tenantIDFromCtx <= 0 {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return
	}

	// 预先设置 TenantID 到请求中，避免 binding 验证失败
	// 注意：binding:"required" 只在字段缺失时生效，如果字段值为0则不会触发
	// 我们使用 PostWithContext 来手动控制 TenantID
	var req map[string]interface{}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 设置 TenantID
	req["tenantId"] = tenantIDFromCtx

	// 重新序列化为 CreateProcessDefinitionRequest
	reqBytes, _ := json.Marshal(req)
	var finalReq dto.CreateProcessDefinitionRequest
	if err := json.Unmarshal(reqBytes, &finalReq); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数解析错误")
		return
	}

	// 使用带租户上下文的 ctx
	workflowCtx := context.WithValue(ctx.Request.Context(), bpmn.BPMNTenantIDContextKey, tenantIDFromCtx)
	if userID := ctx.GetInt("user_id"); userID > 0 {
		workflowCtx = context.WithValue(workflowCtx, bpmn.BPMNUserIDContextKey, userID)
	}
	definition, err := c.processEngine.ProcessDefinitionService().CreateProcessDefinition(workflowCtx, &finalReq)
	if err != nil {
		common.RespondError(ctx, err, "创建流程定义失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程定义创建成功", dto.ToBPMNProcessDefinitionResponse(definition))
}

// ListProcessDefinitions 获取流程定义列表
func (c *WorkflowHandler) ListProcessDefinitions(ctx *gin.Context) {
	var req dto.ListProcessDefinitionsRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 注入 BPMN 租户上下文（service 层 requireBPMNTenantContext fail-closed，缺失会 401/2001）
	workflowCtx, tenantID, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	req.TenantID = tenantID

	// 页长/页码只有 common.GetPaginationFromQuery 一个所有者：缺省 1/20，
	// 只采纳 [1,100]，越界与非数字回落缺省（与 dashboard.go 审计列表同口径）。
	// 手写 <=0 兜底不设上界，pageSize=100000 会原样下传到 SQL LIMIT。
	pg := common.GetPaginationFromQuery(ctx)
	req.Page = pg.Page
	req.PageSize = pg.PageSize

	definitions, total, err := c.processEngine.ProcessDefinitionService().ListProcessDefinitions(workflowCtx, &req)
	if err != nil {
		common.RespondError(ctx, err, "获取流程定义列表失败")
		return
	}

	// 使用统一响应格式，转换为 camelCase DTO
	listResponse := common.NewListResponse(
		dto.ToBPMNProcessDefinitionListResponse(definitions),
		common.NewPaginationResponse(int(req.Page), int(req.PageSize), int64(total)),
	)
	common.Success(ctx, listResponse)
}

// GetProcessDefinition 获取流程定义
func (c *WorkflowHandler) GetProcessDefinition(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	var definition *ent.ProcessDefinition
	var err error

	if version != "" {
		definition, err = c.processEngine.ProcessDefinitionService().GetProcessDefinition(workflowCtx, key, version)
	} else {
		definition, err = c.processEngine.ProcessDefinitionService().GetLatestProcessDefinition(workflowCtx, key)
	}

	if err != nil {
		common.NotFoundWithErr(ctx, err, "流程定义不存在")
		return
	}

	common.Success(ctx, dto.ToBPMNProcessDefinitionResponse(definition))
}

// UpdateProcessDefinition 更新流程定义
func (c *WorkflowHandler) UpdateProcessDefinition(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")
	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "版本参数不能为空")
		return
	}

	var req dto.UpdateProcessDefinitionRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	definition, err := c.processEngine.ProcessDefinitionService().UpdateProcessDefinition(workflowCtx, key, version, &req)
	if err != nil {
		common.RespondError(ctx, err, "更新流程定义失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程定义更新成功", dto.ToBPMNProcessDefinitionResponse(definition))
}

// DeleteProcessDefinition 删除流程定义
func (c *WorkflowHandler) DeleteProcessDefinition(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")
	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "版本参数不能为空")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.ProcessDefinitionService().DeleteProcessDefinition(workflowCtx, key, version)
	if err != nil {
		common.RespondError(ctx, err, "删除流程定义失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程定义删除成功", nil)
}

// ExportProcessDefinition 导出流程定义
func (c *WorkflowHandler) ExportProcessDefinition(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 缺省导出最新版本，而非硬编码 1.0.0：前端导出入口不传 version，
	// 流程发布过多次后 1.0.0 可能已不是当前版本，硬编码会导出旧定义甚至 404。
	// 与 GetProcessDefinition 的缺省口径保持一致（version 列是原始字符串）。
	var definition *ent.ProcessDefinition
	var err error
	if version == "" {
		definition, err = c.processEngine.ProcessDefinitionService().GetLatestProcessDefinition(workflowCtx, key)
	} else {
		definition, err = c.processEngine.ProcessDefinitionService().GetProcessDefinition(workflowCtx, key, version)
	}
	if err != nil {
		common.NotFoundWithErr(ctx, err, "获取流程定义失败")
		return
	}

	// 导出格式
	exportData := map[string]interface{}{
		"workflow": map[string]interface{}{
			"key":         definition.Key,
			"name":        definition.Name,
			"description": definition.Description,
			"category":    definition.Category,
			"version":     definition.Version,
			"bpmn_xml":    string(definition.BpmnXML),
		},
		"exportTime":    time.Now().Format(time.RFC3339),
		"exportVersion": "1.0",
	}

	common.Success(ctx, exportData)
}

// CloneProcessDefinition 复制流程定义
func (c *WorkflowHandler) CloneProcessDefinition(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")

	var req struct {
		NewKey  string `json:"newKey" binding:"required"`
		NewName string `json:"newName" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, tenantID, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 获取原流程定义：缺省克隆最新版本，而非硬编码 1.0.0。
	// 管理页克隆入口不传 version，流程发布过多次后硬编码会克隆到旧版本，
	// 且克隆结果没有任何提示。与 GetProcessDefinition 缺省口径一致。
	var definition *ent.ProcessDefinition
	var err error
	if version == "" {
		definition, err = c.processEngine.ProcessDefinitionService().GetLatestProcessDefinition(workflowCtx, key)
	} else {
		definition, err = c.processEngine.ProcessDefinitionService().GetProcessDefinition(workflowCtx, key, version)
	}
	if err != nil {
		common.NotFoundWithErr(ctx, err, "获取流程定义失败")
		return
	}

	// 创建新流程定义
	bpmnXML := string(definition.BpmnXML)
	newDefinition := &dto.CreateProcessDefinitionRequest{
		Key:         req.NewKey,
		Name:        req.NewName,
		Description: definition.Description,
		Category:    definition.Category,
		BPMNXML:     bpmnXML,
		TenantID:    tenantID,
	}

	created, err := c.processEngine.ProcessDefinitionService().CreateProcessDefinition(workflowCtx, newDefinition)
	if err != nil {
		common.RespondError(ctx, err, "复制流程定义失败")
		return
	}

	common.Success(ctx, dto.ToBPMNProcessDefinitionResponse(created))
}

// SetProcessDefinitionActive 激活/停用流程定义
func (c *WorkflowHandler) SetProcessDefinitionActive(ctx *gin.Context) {
	key := ctx.Param("key")
	version := ctx.Query("version")
	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "版本参数不能为空")
		return
	}

	var req struct {
		Active *bool `json:"active" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.Fail(ctx, common.ParamErrorCode, "Key: 'Active' Error:Field validation for 'Active'")
		return
	}
	if req.Active == nil {
		common.Fail(ctx, common.BadRequestCode, "active 字段不能为空")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.ProcessDefinitionService().SetProcessDefinitionActive(workflowCtx, key, version, *req.Active)
	if err != nil {
		common.RespondError(ctx, err, "设置流程定义状态失败")
		return
	}

	status := "激活"
	if !*req.Active {
		status = "停用"
	}

	common.SuccessWithMessage(ctx, "流程定义"+status+"成功", nil)
}

// StartProcess 启动流程实例
func (c *WorkflowHandler) StartProcess(ctx *gin.Context) {
	var req struct {
		ProcessDefinitionKey string                 `json:"processDefinitionKey" binding:"required"`
		ProcessVersion       string                 `json:"processVersion"`
		BusinessKey          string                 `json:"businessKey"`
		Variables            map[string]interface{} `json:"variables"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 手动起流的首个任务归属及审批回避规则都依赖发起人，不能使用请求体代发起。
	userID := ctx.GetInt("user_id")
	if userID <= 0 {
		common.AuthFailed(ctx, "缺少有效的流程发起人")
		return
	}
	if req.Variables == nil {
		req.Variables = make(map[string]interface{})
	}
	req.Variables["triggered_by"] = userID
	if _, supplied := req.Variables["requester_id"]; supplied {
		req.Variables["requester_id"] = userID
	}

	// 指定版本用于「试运行此版本」：引擎只在 active 定义中按版本精确匹配，
	// 未指定时保持 active+latest 的默认选版。
	var instance *ent.ProcessInstance
	version := strings.TrimSpace(req.ProcessVersion)
	var err error
	if version == "" {
		instance, err = c.processEngine.StartProcess(workflowCtx, req.ProcessDefinitionKey, req.BusinessKey, req.Variables)
	} else if starter, ok := c.processEngine.(VersionedProcessStarter); ok {
		instance, err = starter.StartProcessWithVersion(workflowCtx, req.ProcessDefinitionKey, version, req.BusinessKey, req.Variables)
	} else {
		common.Fail(ctx, 1001, "当前流程引擎不支持按指定版本启动")
		return
	}
	if err != nil {
		common.RespondError(ctx, err, "启动流程实例失败")
		return
	}

	// 与 GET/List 同族契约：统一返回 DTO，寻址键 instanceId（PI-*）在 camelCase 字段中透出。
	resp := dto.ToBPMNProcessInstanceResponse(instance)
	c.backfillInstanceDefinitionNames(workflowCtx, []*dto.BPMNProcessInstanceResponse{resp})
	common.SuccessWithMessage(ctx, "流程实例启动成功", resp)
}

// backfillInstanceDefinitionNames 批量回填流程定义显示名。
//
// 实例表只存 processDefinitionKey（工程标识如 ticket_general_flow），中文显示名
// 在 process_definitions.name；实例 DTO 由纯 mapper 生成、拿不到定义表，回填只能
// 放在 handler 出口。定义服务缺席（测试 fake 返回 nil）或单 key 查询失败时留空，
// 前端回退显示 Key —— 名称回填是读面增强，不得拖垮实例列表/详情主请求。
func (c *WorkflowHandler) backfillInstanceDefinitionNames(ctx context.Context, responses []*dto.BPMNProcessInstanceResponse) {
	if len(responses) == 0 {
		return
	}
	defSvc := c.processEngine.ProcessDefinitionService()
	if defSvc == nil {
		return
	}
	// 同页多实例常落在同一 key 上，按 key 去重后逐个取最新定义（页容量 20，
	// 唯一 key 通常个位数；catalog 无批量 KeyIn 方法，不为此扩接口）。
	nameByKey := make(map[string]string, len(responses))
	for _, resp := range responses {
		key := strings.TrimSpace(resp.ProcessDefinitionKey)
		if key == "" {
			continue
		}
		if _, seen := nameByKey[key]; seen {
			continue
		}
		nameByKey[key] = ""
		def, err := defSvc.GetLatestProcessDefinition(ctx, key)
		if err != nil || def == nil {
			continue // 定义已删/查询失败：保持空串，前端回退 Key
		}
		nameByKey[key] = def.Name
	}
	for _, resp := range responses {
		resp.ProcessDefinitionName = nameByKey[resp.ProcessDefinitionKey]
	}
}

// ListProcessInstances 获取流程实例列表
func (c *WorkflowHandler) ListProcessInstances(ctx *gin.Context) {
	var req dto.ListProcessInstancesRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 从 JWT 取租户 ID 并注入 BPMN 租户上下文（引擎侧 fail-closed）。
	reqCtx, tenantID, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	req.TenantID = tenantID

	// 页长/页码只有 common.GetPaginationFromQuery 一个所有者：缺省 1/20，
	// 只采纳 [1,100]，越界与非数字回落缺省（与 dashboard.go 审计列表同口径）。
	// 手写 <=0 兜底不设上界，pageSize=100000 会原样下传到 SQL LIMIT。
	pg := common.GetPaginationFromQuery(ctx)
	req.Page = pg.Page
	req.PageSize = pg.PageSize

	instances, total, err := c.processEngine.ProcessInstanceService().ListProcessInstances(reqCtx, &req)
	if err != nil {
		common.RespondError(ctx, err, "获取流程实例列表失败")
		return
	}

	// 使用统一响应格式
	items := dto.ToBPMNProcessInstanceListResponse(instances)
	c.backfillInstanceDefinitionNames(reqCtx, items)
	listResponse := common.NewListResponse(
		items,
		common.NewPaginationResponse(int(req.Page), int(req.PageSize), int64(total)),
	)
	common.Success(ctx, listResponse)
}

// GetProcessInstance 获取流程实例
func (c *WorkflowHandler) GetProcessInstance(ctx *gin.Context) {
	processInstanceID := ctx.Param("id")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	instance, err := c.processEngine.ProcessInstanceService().GetProcessInstance(workflowCtx, processInstanceID)
	if err != nil {
		common.NotFoundWithErr(ctx, err, "流程实例不存在")
		return
	}

	resp := dto.ToBPMNProcessInstanceResponse(instance)
	c.backfillInstanceDefinitionNames(workflowCtx, []*dto.BPMNProcessInstanceResponse{resp})
	common.Success(ctx, resp)
}

// SetProcessInstanceVariables 设置流程实例变量
func (c *WorkflowHandler) SetProcessInstanceVariables(ctx *gin.Context) {
	processInstanceID := ctx.Param("id")

	var req struct {
		Variables map[string]interface{} `json:"variables" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.ProcessInstanceService().SetProcessInstanceVariables(workflowCtx, processInstanceID, req.Variables)
	if err != nil {
		common.RespondError(ctx, err, "设置流程实例变量失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程实例变量设置成功", nil)
}

// SuspendProcess 暂停流程实例
func (c *WorkflowHandler) SuspendProcess(ctx *gin.Context) {
	processInstanceID := ctx.Param("id")

	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.SuspendProcess(workflowCtx, processInstanceID, req.Reason)
	if err != nil {
		common.RespondError(ctx, err, "暂停流程实例失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程实例暂停成功", nil)
}

// ResumeProcess 恢复流程实例
func (c *WorkflowHandler) ResumeProcess(ctx *gin.Context) {
	processInstanceID := ctx.Param("id")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.ResumeProcess(workflowCtx, processInstanceID)
	if err != nil {
		common.RespondError(ctx, err, "恢复流程实例失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程实例恢复成功", nil)
}

// TerminateProcess 终止流程实例
func (c *WorkflowHandler) TerminateProcess(ctx *gin.Context) {
	processInstanceID := ctx.Param("id")

	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.TerminateProcess(workflowCtx, processInstanceID, req.Reason)
	if err != nil {
		common.RespondError(ctx, err, "终止流程实例失败")
		return
	}

	common.SuccessWithMessage(ctx, "流程实例终止成功", nil)
}

// ListUserTasks 获取用户任务列表（默认「我的待办」语义）
func (c *WorkflowHandler) ListUserTasks(ctx *gin.Context) {
	var req dto.ListUserTasksRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 从JWT获取租户ID
	tenantID, exists := ctx.Get("tenant_id")
	if !exists {
		common.AuthFailed(ctx, "未授权访问")
		return
	}
	req.TenantID = tenantID.(int)

	// “我的任务”的身份只能来自认证上下文。忽略客户端提交的 assignee、
	// candidateUsers、candidateGroups 和 userId，避免借此读取其他用户任务。
	req.UserID = ctx.GetInt("user_id")
	req.Assignee = ""
	req.CandidateUsers = ""
	req.CandidateGroups = ""
	if req.UserID <= 0 {
		common.AuthFailed(ctx, "未授权访问：缺少有效用户上下文")
		return
	}

	// 页长/页码只有 common.GetPaginationFromQuery 一个所有者：缺省 1/20，
	// 只采纳 [1,100]，越界与非数字回落缺省（与 dashboard.go 审计列表同口径）。
	// 手写 <=0 兜底不设上界，pageSize=100000 会原样下传到 SQL LIMIT。
	pg := common.GetPaginationFromQuery(ctx)
	req.Page = pg.Page
	req.PageSize = pg.PageSize

	tasks, total, err := c.processEngine.TaskService().ListUserTaskViews(ctx.Request.Context(), &req)
	if err != nil {
		common.RespondError(ctx, err, "获取用户任务列表失败")
		return
	}

	// 使用统一响应格式
	listResponse := common.NewListResponse(tasks, common.NewPaginationResponse(int(req.Page), int(req.PageSize), int64(total)))
	common.Success(ctx, listResponse)
}

// ListAllTasks 获取当前租户全部任务。生产路由必须先通过 task:admin 权限校验。
func (c *WorkflowHandler) ListAllTasks(ctx *gin.Context) {
	var req dto.ListUserTasksRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	tenantID := ctx.GetInt("tenant_id")
	if tenantID <= 0 {
		common.AuthFailed(ctx, "未授权访问：缺少有效租户上下文")
		return
	}
	req.TenantID = tenantID
	req.UserID = 0
	req.AllTasks = true
	// 页长/页码只有 common.GetPaginationFromQuery 一个所有者（同 ListMyTasks）。
	pg := common.GetPaginationFromQuery(ctx)
	req.Page = pg.Page
	req.PageSize = pg.PageSize

	tasks, total, err := c.processEngine.TaskService().ListUserTaskViews(ctx.Request.Context(), &req)
	if err != nil {
		common.RespondError(ctx, err, "获取全部任务列表失败")
		return
	}
	common.Success(ctx, common.NewListResponse(tasks, common.NewPaginationResponse(req.Page, req.PageSize, int64(total))))
}

// ListInstanceTasks 获取指定流程实例的全部节点任务（含已完成/已取消）。
// 与 ListAllTasks 的区别：只读单实例、不要求 task:admin，闸门是 bpmn:read
// （与实例详情同权限）。租户收口由 service 层按实例键 + 租户谓词保证。
func (c *WorkflowHandler) ListInstanceTasks(ctx *gin.Context) {
	var req dto.ListUserTasksRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	workflowCtx, tenantID, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	pg := common.GetPaginationFromQuery(ctx)
	// 与实例详情共用业务键和数字 ID 解析。不存在和跨租访问均返回空列表。
	instance, err := c.processEngine.ProcessInstanceService().GetProcessInstance(workflowCtx, ctx.Param("id"))
	if ent.IsNotFound(err) {
		common.Success(ctx, common.NewListResponse([]*dto.BPMNTaskResponse{}, common.NewPaginationResponse(pg.Page, pg.PageSize, 0)))
		return
	}
	if err != nil {
		common.RespondError(ctx, err, "获取流程实例失败")
		return
	}
	req.ProcessInstanceKey = ""
	req.TenantID = tenantID
	req.UserID = 0
	req.AllTasks = true
	req.ProcessInstanceID = instance.ID
	req.Page = pg.Page
	req.PageSize = pg.PageSize

	tasks, total, err := c.processEngine.TaskService().ListUserTaskViews(workflowCtx, &req)
	if err != nil {
		common.RespondError(ctx, err, "获取实例任务列表失败")
		return
	}
	common.Success(ctx, common.NewListResponse(tasks, common.NewPaginationResponse(req.Page, req.PageSize, int64(total))))
}

// GetTask 获取任务
func (c *WorkflowHandler) GetTask(ctx *gin.Context) {
	taskID := ctx.Param("id")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 先尝试解析为数字ID（数据库自增ID）
	id, err := strconv.Atoi(taskID)
	var task *ent.ProcessTask
	if err == nil {
		// 数字ID，使用GetTaskByID
		task, err = c.processEngine.TaskService().GetTaskByID(workflowCtx, id)
	} else {
		// 字符串ID（BPMN标准task_id），使用GetTask
		task, err = c.processEngine.TaskService().GetTask(workflowCtx, taskID)
	}
	if err != nil {
		common.NotFoundWithErr(ctx, err, "任务不存在")
		return
	}
	if err := c.processEngine.TaskService().AuthorizeTaskAccess(workflowCtx, task, false); err != nil {
		common.RespondError(ctx, err, "任务不可访问")
		return
	}

	common.Success(ctx, dto.ToBPMNTaskResponse(task, nil))
}

// AssignTask 分配任务
func (c *WorkflowHandler) AssignTask(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req struct {
		Assignee string `json:"assignee" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.TaskService().AssignTask(workflowCtx, taskID, req.Assignee)
	if err != nil {
		common.RespondError(ctx, err, "分配任务失败")
		return
	}

	common.SuccessWithMessage(ctx, "任务分配成功", nil)
}

// ReassignTask performs an audited tenant-scoped recovery of an active task.
func (c *WorkflowHandler) ReassignTask(ctx *gin.Context) {
	var req struct {
		NewAssigneeID int    `json:"newAssigneeId" binding:"required"`
		Reason        string `json:"reason" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	if err := c.processEngine.TaskService().ReassignTask(workflowCtx, ctx.Param("id"), req.NewAssigneeID, req.Reason); err != nil {
		common.RespondError(ctx, err, "重新分配任务失败")
		return
	}
	common.SuccessWithMessage(ctx, "任务重新分配成功", nil)
}

// TerminateTask terminates the owning BPMN instance and all of its open tasks.
func (c *WorkflowHandler) TerminateTask(ctx *gin.Context) {
	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	if err := c.processEngine.TaskService().TerminateTask(workflowCtx, ctx.Param("id"), req.Reason); err != nil {
		common.RespondError(ctx, err, "终止任务失败")
		return
	}
	common.SuccessWithMessage(ctx, "任务所属流程终止成功", nil)
}

// ClaimTask 认领任务
func (c *WorkflowHandler) ClaimTask(ctx *gin.Context) {
	taskID := ctx.Param("id")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 从上下文获取用户ID
	userID, exists := ctx.Get("user_id")
	if !exists {
		common.AuthFailed(ctx, "未授权访问")
		return
	}

	// 尝试解析为数字ID
	id, err := strconv.Atoi(taskID)
	var claimErr error
	if err == nil {
		// 数字ID
		claimErr = c.processEngine.TaskService().ClaimTaskByID(workflowCtx, id, userID.(int))
	} else {
		// 字符串ID，使用ClaimTask
		claimErr = c.processEngine.TaskService().ClaimTask(workflowCtx, taskID, fmt.Sprintf("%d", userID))
	}
	if claimErr != nil {
		common.RespondError(ctx, claimErr, "认领任务失败")
		return
	}

	common.SuccessWithMessage(ctx, "任务认领成功", nil)
}

// CompleteTask 完成任务
func (c *WorkflowHandler) CompleteTask(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req struct {
		Variables map[string]interface{} `json:"variables"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	// 尝试解析为数字ID
	id, err := strconv.Atoi(taskID)
	if err == nil {
		// 数字ID，使用CompleteTaskByID
		err = c.processEngine.TaskService().CompleteTaskByID(workflowCtx, id, req.Variables)
	} else {
		// 字符串ID，使用原来的CompleteTask
		err = c.processEngine.TaskService().CompleteTask(workflowCtx, taskID, req.Variables)
	}
	if err != nil {
		common.RespondError(ctx, err, "完成任务失败")
		return
	}

	common.SuccessWithMessage(ctx, "任务完成成功", nil)
}

// CancelTask 取消任务
func (c *WorkflowHandler) CancelTask(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.TaskService().CancelTask(workflowCtx, taskID, req.Reason)
	if err != nil {
		common.RespondError(ctx, err, "取消任务失败")
		return
	}

	common.SuccessWithMessage(ctx, "任务取消成功", nil)
}

// SetTaskVariables 设置任务变量
func (c *WorkflowHandler) SetTaskVariables(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req struct {
		Variables map[string]interface{} `json:"variables" binding:"required"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.TaskService().SetTaskVariables(workflowCtx, taskID, req.Variables)
	if err != nil {
		common.RespondError(ctx, err, "设置任务变量失败")
		return
	}

	common.SuccessWithMessage(ctx, "任务变量设置成功", nil)
}

// ListVersions 获取版本列表
func (c *WorkflowHandler) ListVersions(ctx *gin.Context) {
	processKey := ctx.Query("processKey")
	tenantID := ctx.GetInt("tenant_id")

	if processKey == "" {
		common.Fail(ctx, common.BadRequestCode, "缺少process_key参数")
		return
	}

	// 如果 process_key 是数字ID，尝试查找对应的流程定义key
	if id, err := strconv.Atoi(processKey); err == nil {
		workflowCtx, _, ok := getBPMNTenantContext(ctx)
		if !ok {
			return
		}
		def, err := c.processEngine.ProcessDefinitionService().GetProcessDefinitionByID(workflowCtx, id)
		if err != nil {
			common.NotFound(ctx, "流程定义不存在")
			return
		}
		processKey = def.Key
	}

	versions, err := c.versionService.ListVersions(ctx, processKey, tenantID)
	if err != nil {
		common.RespondError(ctx, err, "获取版本列表失败")
		return
	}

	common.Success(ctx, versions)
}

// GetVersion 获取指定版本详情
func (c *WorkflowHandler) GetVersion(ctx *gin.Context) {
	processKey := ctx.Param("key")
	version := ctx.Param("version")
	tenantID := ctx.GetInt("tenant_id")

	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "无效的版本号")
		return
	}

	versionInfo, err := c.versionService.GetVersion(ctx, processKey, version, tenantID)
	if err != nil {
		common.NotFound(ctx, "版本不存在")
		return
	}

	common.Success(ctx, versionInfo)
}

// CreateVersion 创建新版本
func (c *WorkflowHandler) CreateVersion(ctx *gin.Context) {
	var req dto.CreateVersionRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	req.TenantID = ctx.GetInt("tenant_id")
	// user_id 由中间件写成 int（middleware/auth.go），GetString 对 int 值返回 ""，
	// 会让 process_deployments.deployed_by 恒为空、版本变更日志的 created_by 变成 0
	// 并撞 Positive() 校验——审计行静默丢失而接口仍返回成功。
	req.CreatedBy = strconv.Itoa(ctx.GetInt("user_id"))

	version, err := c.versionService.CreateVersion(ctx, &req)
	if err != nil {
		common.RespondError(ctx, err, "创建版本失败")
		return
	}

	common.Success(ctx, version)
}

// ActivateVersion 激活指定版本
func (c *WorkflowHandler) ActivateVersion(ctx *gin.Context) {
	processKey := ctx.Param("key")
	version := ctx.Param("version")
	tenantID := ctx.GetInt("tenant_id")

	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "无效的版本号")
		return
	}

	err := c.versionService.ActivateVersion(ctx, processKey, version, tenantID)
	if err != nil {
		common.RespondError(ctx, err, "激活版本失败")
		return
	}

	common.Success(ctx, nil)
}

// RollbackVersion 回滚到指定版本
func (c *WorkflowHandler) RollbackVersion(ctx *gin.Context) {
	processKey := ctx.Param("key")
	version := ctx.Param("version")
	tenantID := ctx.GetInt("tenant_id")

	if version == "" {
		common.Fail(ctx, common.BadRequestCode, "无效的版本号")
		return
	}

	var req struct {
		Reason string `json:"reason"`
	}
	// 绑定失败必须显式拦截：非法 body 会让回滚理由为空串，回滚却仍成功
	// （gosec G104）。
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	err := c.versionService.RollbackToVersion(ctx, processKey, version, tenantID, req.Reason)
	if err != nil {
		common.RespondError(ctx, err, "回滚版本失败")
		return
	}

	common.Success(ctx, nil)
}

// CompareVersions 比较两个版本
func (c *WorkflowHandler) CompareVersions(ctx *gin.Context) {
	processKey := ctx.Param("key")
	baseVersion := ctx.Query("baseVersion")
	targetVersion := ctx.Query("targetVersion")
	tenantID := ctx.GetInt("tenant_id")

	// 如果没有提供版本参数，返回友好错误
	if baseVersion == "" || targetVersion == "" {
		common.Fail(ctx, common.BadRequestCode, "请提供 base_version 和 target_version 参数")
		return
	}

	// 相同版本无需比较：版本是字符串，必须整体比较——旧实现按主版本号比，
	// "1.0.0" 与 "1.1.0" 都被解析成 1，比较按钮恒定返回「无需比较」。
	if baseVersion == targetVersion {
		common.SuccessWithMessage(ctx, "版本相同，无需比较", nil)
		return
	}

	comparison, err := c.versionService.CompareVersions(ctx, processKey, baseVersion, targetVersion, tenantID)
	if err != nil {
		common.RespondError(ctx, err, "版本比较失败")
		return
	}

	common.Success(ctx, comparison)
}

// GetInstanceStats 获取实例统计
func (c *WorkflowHandler) GetInstanceStats(ctx *gin.Context) {
	var req dto.InstanceStatisticsRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 从 JWT 取租户 ID 并注入 BPMN 租户上下文（引擎侧 fail-closed）。
	reqCtx, tenantID, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}
	req.TenantID = tenantID

	stats, err := c.processEngine.ProcessInstanceService().GetInstanceStatistics(reqCtx, &req)
	if err != nil {
		common.RespondError(ctx, err, "获取实例统计失败")
		return
	}

	common.Success(ctx, stats)
}

// GetTaskStats 获取任务统计
func (c *WorkflowHandler) GetTaskStats(ctx *gin.Context) {
	var req dto.TaskStatisticsRequest
	if err := ctx.ShouldBindQuery(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}

	// 从JWT获取租户ID
	tenantID, exists := ctx.Get("tenant_id")
	if !exists {
		common.AuthFailed(ctx, "未授权访问")
		return
	}
	req.TenantID = tenantID.(int)

	stats, err := c.processEngine.TaskService().GetTaskStatistics(ctx, &req)
	if err != nil {
		common.RespondError(ctx, err, "获取任务统计失败")
		return
	}

	common.Success(ctx, stats)
}

// CreateCounterSignTasks 创建会签任务
func (c *WorkflowHandler) CreateCounterSignTasks(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req dto.CounterSignRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	tasks, err := c.processEngine.TaskService().CreateCounterSignTasks(workflowCtx, taskID, &req)
	if err != nil {
		common.RespondError(ctx, err, "创建会签任务失败")
		return
	}

	common.Success(ctx, tasks)
}

// GetCounterSignStatus 获取会签状态
func (c *WorkflowHandler) GetCounterSignStatus(ctx *gin.Context) {
	taskID := ctx.Param("id")
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	status, err := c.processEngine.TaskService().GetCounterSignStatus(workflowCtx, taskID)
	if err != nil {
		common.RespondError(ctx, err, "获取会签状态失败")
		return
	}

	common.Success(ctx, status)
}

// Vote 投票
func (c *WorkflowHandler) Vote(ctx *gin.Context) {
	taskID := ctx.Param("id")

	var req dto.VoteRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		common.ParamErrorWithErr(ctx, err, "请求参数错误")
		return
	}
	workflowCtx, _, ok := getBPMNTenantContext(ctx)
	if !ok {
		return
	}

	err := c.processEngine.TaskService().Vote(workflowCtx, taskID, &req)
	if err != nil {
		common.RespondError(ctx, err, "投票失败")
		return
	}

	common.Success(ctx, nil)
}

// GetVersionChangeLogs 获取流程定义的版本变更日志列表
func (c *WorkflowHandler) GetVersionChangeLogs(ctx *gin.Context) {
	processKey := ctx.Param("key")
	tenantID := ctx.GetInt("tenant_id")

	changelogs, err := c.versionService.GetChangeLogsByProcessKey(ctx, processKey, tenantID)
	if err != nil {
		common.RespondError(ctx, err, "获取变更日志失败")
		return
	}

	common.Success(ctx, changelogs)
}

// GetVersionChangeLogsByID 根据流程定义ID获取版本变更日志
func (c *WorkflowHandler) GetVersionChangeLogsByID(ctx *gin.Context) {
	processDefIDStr := ctx.Param("id")
	processDefID, err := strconv.Atoi(processDefIDStr)
	if err != nil {
		common.Fail(ctx, common.ParamErrorCode, "无效的流程定义ID")
		return
	}
	tenantID := ctx.GetInt("tenant_id")

	changelogs, err := c.versionService.GetChangeLogsByProcessDefinitionID(ctx, processDefID, tenantID)
	if err != nil {
		common.RespondError(ctx, err, "获取变更日志失败")
		return
	}

	common.Success(ctx, changelogs)
}
