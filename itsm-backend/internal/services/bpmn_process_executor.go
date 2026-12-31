package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/ent/role"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/ticketassignmentrule"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"
	"itsm-backend/service/bpmn"
)

// ---------------------------------------------------------------------------
// bpmn_process_executor.go — 流程执行器（核心状态机）
//
// 职责：流程实例启动、步骤推进（executeStep）、元素分发（handleElement）、
// 网关路由（parallel/inclusive/exclusive）、UserTask 创建与完成、
// ServiceTask 命令入队、条件评估、图导航辅助。
//
// 这是 BPMN 引擎的核心文件。社区贡献者只需理解此文件即可掌握流程如何
// 从 StartEvent 推进到 EndEvent。
// ---------------------------------------------------------------------------

// StartProcess 启动流程实例
func (e *CustomProcessEngine) StartProcess(ctx context.Context, processDefinitionKey string, businessKey string, variables map[string]interface{}) (*ent.ProcessInstance, error) {
	return e.StartProcessWithVersion(ctx, processDefinitionKey, "", businessKey, variables)
}

// StartProcessWithVersion 按指定版本启动流程实例（P2-07）。
//
// version 非空时严格按该版本取定义（不再被 active+latest 覆盖），
// version 为空时与 StartProcess 完全一致（取 active + latest）。
func (e *CustomProcessEngine) StartProcessWithVersion(ctx context.Context, processDefinitionKey string, version string, businessKey string, variables map[string]interface{}) (*ent.ProcessInstance, error) {
	// 租户上下文必须显式有效（>0），缺上下文时不得全局查流程定义。
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}

	// 引擎控制命名空间（_ 前缀）不得由调用方注入：与变量 PATCH 同一条写入边界，
	// 必须在创建实例之前拒绝，被拒绝的启动不得留下任何实例行。
	for key := range variables {
		if strings.HasPrefix(key, "_") {
			return nil, common.NewBadRequestError(fmt.Sprintf("流程内部变量 %s 不允许通过 API 覆盖", key), nil)
		}
	}
	// 身份键 tenant_id 只允许与认证上下文同值（后端 TriggerProcess 写入的副本）；
	// 冲突值会让后续 handler 的变量租户与实例租户分叉（codex 审计 P1-01），
	// 必须在创建实例之前拒绝。
	if raw, ok := variables["tenant_id"]; ok {
		if id, valid := variableInt(raw); valid && id > 0 && id != tenantID {
			return nil, common.NewBadRequestError(
				fmt.Sprintf("流程变量 tenant_id=%d 与当前租户 %d 冲突，拒绝启动", id, tenantID), nil)
		}
	}

	// 2. 获取流程定义（固定使用当前租户过滤，不再存在"无过滤跨租户"分支）
	// 指定版本时严格按版本取（不再叠加 IsLatest，避免路由选中的版本被 latest 覆盖）；
	// 未指定版本时保持原语义：active + latest。
	definitionQuery := e.client.ProcessDefinition.Query().Where(
		processdefinition.Key(processDefinitionKey),
		processdefinition.IsActive(true),
		processdefinition.TenantID(tenantID),
	)
	version = strings.TrimSpace(version)
	if version != "" {
		definitionQuery = definitionQuery.Where(processdefinition.Version(version))
	} else {
		definitionQuery = definitionQuery.Where(processdefinition.IsLatest(true))
	}
	definition, err := definitionQuery.First(ctx)
	if err != nil {
		if ent.IsNotFound(err) && version != "" {
			return nil, fmt.Errorf("流程定义 %s 的指定版本 %s 不存在或未激活", processDefinitionKey, version)
		}
		return nil, fmt.Errorf("获取流程定义失败: %w", err)
	}

	// 3. 解析BPMN
	bpmnDefinitions, err := e.parser.ParseXML(definition.BpmnXML)
	if err != nil {
		return nil, fmt.Errorf("解析BPMN失败: %w", err)
	}

	if len(bpmnDefinitions.Processes) == 0 {
		return nil, fmt.Errorf("BPMN中未找到流程定义")
	}
	process := bpmnDefinitions.Processes[0]

	// 3. 找到开始事件
	if len(process.StartEvents) == 0 {
		return nil, fmt.Errorf("流程缺少开始事件")
	}
	startEvent := process.StartEvents[0]

	tx, err := e.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("开启流程启动事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txc := tx.Client()

	// 4. 创建流程实例
	instance, err := txc.ProcessInstance.Create().
		SetProcessInstanceID(fmt.Sprintf("PI-%s-%d", processDefinitionKey, time.Now().UnixNano())).
		SetBusinessKey(businessKey).
		SetProcessDefinitionKey(processDefinitionKey).
		SetProcessDefinitionID(definition.ID).
		SetStatus("running").
		SetVariables(variables).
		SetStartTime(time.Now()).
		SetTenantID(definition.TenantID).
		SetCurrentActivityID(startEvent.ID).
		SetCurrentActivityName(startEvent.Name).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("创建流程实例失败: %w", err)
	}

	// 5. 执行流程推进（从StartEvent开始）
	if err := e.executeStep(ctx, txc, instance, process, startEvent.ID, variables); err != nil {
		return nil, err
	}

	// executeStep 只把推进结果写进库，不回写入参 instance；响应必须重新加载真实落库行，
	// 否则 currentActivityId 停留在 Start_1、completed 实例缺 endTime，与库里同一行不一致。
	fresh, err := txc.ProcessInstance.Get(ctx, instance.ID)
	if err != nil {
		return nil, fmt.Errorf("重新加载流程实例失败: %w", err)
	}

	// 6. 记录审计日志 - 流程启动
	// 从 typed BPMN context 取认证操作人；userName 在事务内按 ID 反查，
	// 与 recordApprovalDecision 同一模式。
	userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	userName := ""
	if userID > 0 {
		if actor, err := txc.User.Get(ctx, userID); err == nil {
			userName = actor.Name
		}
	}
	if err := NewBPMNAuditService(txc, e.logger).RecordProcessStarted(ctx, instance, userID, userName, variables); err != nil {
		return nil, fmt.Errorf("记录流程启动审计失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交流程启动事务失败: %w", err)
	}
	return fresh, nil
}

// CompleteTask 完成任务。
// 整个「置完成 → 合并变量 → 推进流程 → 记录审批决策」包进单个 ent.Tx，
// 任一步骤失败整体回滚，避免并发下留下半成品状态。
func (e *CustomProcessEngine) CompleteTask(ctx context.Context, taskID string, variables map[string]interface{}) error {
	// 租户上下文必须显式有效（>0），缺上下文时不得全局查任务
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}

	tx, err := e.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	txc := tx.Client()
	// 异常时回滚，保证不会留下半提交状态
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()

	task, err := e.completeTaskWithClient(ctx, txc, tenantID, taskID, variables)
	if err != nil {
		_ = tx.Rollback()
		return err
	}

	// 7. 记录审计日志 - 任务完成（事务内，保证审计与任务状态原子一致；
	//    审计写入失败则回滚整个任务完成操作，避免出现"任务已完成但无审计"的状态）
	if err := e.recordTaskCompletedAudit(ctx, txc, task, variables); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("记录任务完成审计失败: %w", err)
	}

	// 8. 提交事务；任一步骤失败已在上方回滚
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务失败: %w", err)
	}
	return nil
}

// CompleteTaskWithClient 在调用方已经建立的数据库事务中完成任务。
// txc 必须绑定到该事务；本方法不提交、回滚，也不写事务外审计，由事务所有者决定最终结果。
func (e *CustomProcessEngine) CompleteTaskWithClient(ctx context.Context, txc *ent.Client, taskID string, variables map[string]interface{}) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	task, err := e.completeTaskWithClient(ctx, txc, tenantID, taskID, variables)
	if err != nil {
		return err
	}
	// 任务完成审计与完成动作同事务（与 CompleteTask 一致）。此前该路径不记审计，
	// 生命周期推进（acknowledge/resolve/close 等非审批动作）不留操作人痕迹——
	// 审批有决策行兜底，生命周期动作什么都没有，审计链断裂。
	if err := e.recordTaskCompletedAudit(ctx, txc, task, variables); err != nil {
		return fmt.Errorf("记录任务完成审计失败: %w", err)
	}
	return nil
}

// 发起人参与任务分配与审批回避，实例和任务的后续写入不得更换该身份。
func rejectStarterVariableChanges(variables map[string]interface{}) error {
	for _, key := range []string{"triggered_by", "requester_id"} {
		if _, ok := variables[key]; ok {
			return common.NewBadRequestError("不允许修改流程发起人变量 "+key, nil)
		}
	}
	return nil
}

// rejectProtectedCompletionVariables 任务完成边界的变量守卫（codex 审计 P1-02）。
//
// PUT /bpmn/tasks/:id/complete 与业务桥接的完成调用都会走到 completeTaskWithClient，
// 旧实现把客户端 variables 全量合并进实例变量，于是当前任务的操作者可以写入：
//   - `_` 前缀引擎保留键：伪造完成凭据（_serviceTaskCompletedOccurrences 跳过
//     并行 ServiceTask、_done_ 提前满足汇聚），不需要实例变量管理权限；
//   - 身份键 tenant_id：与 P1-01 的变量租户覆盖同一注入面；
//   - 业务归属 business_id/business_type/business_key：实例一旦启动归属即不可变，
//     改写会让审批决策审计与业务对象错位。
//
// 内核写内部变量走 mergeVariablesInTx / updateProcessInstanceVariablesCAS 等
// 类型化路径，不经过本守卫；被拒绝的完成请求在任何库写入之前失败。
func rejectProtectedCompletionVariables(variables map[string]interface{}) error {
	for key := range variables {
		if strings.HasPrefix(key, "_") {
			return common.NewBadRequestError(
				fmt.Sprintf("流程内部变量 %s 不允许通过任务完成写入", key), nil)
		}
		switch key {
		case "tenant_id":
			return common.NewBadRequestError(
				"租户身份变量 tenant_id 不允许通过任务完成改写", nil)
		case "business_id", "business_type", "business_key":
			return common.NewBadRequestError(
				fmt.Sprintf("业务归属变量 %s 不允许通过任务完成改写", key), nil)
		}
	}
	return nil
}

func (e *CustomProcessEngine) completeTaskWithClient(ctx context.Context, txc *ent.Client, tenantID int, taskID string, variables map[string]interface{}) (*ent.ProcessTask, error) {
	// 完成边界守卫放在最前：被拒绝的请求不得产生任何库交互（任务状态、
	// 实例变量、命令、审计全无变化）。
	if err := rejectStarterVariableChanges(variables); err != nil {
		return nil, err
	}
	if err := rejectProtectedCompletionVariables(variables); err != nil {
		return nil, err
	}

	// 1. 获取任务（固定按当前租户过滤，不存在"无过滤跨租户"分支）
	task, err := txc.ProcessTask.Query().
		Where(processtask.TaskID(taskID), processtask.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取任务失败: %w", err)
	}
	if err := e.authorizeTaskActorWithClient(ctx, txc, task); err != nil {
		return nil, err
	}

	if independentTask(task) && task.TaskDefinitionKey == assessmentNode {
		if task.Assignee == "" {
			return nil, common.NewBusinessError(common.ForbiddenCode, "请先认领变更评估任务", "")
		}
		safe := map[string]interface{}{}
		maps.Copy(safe, variables)
		safe["need_approval"] = true
		delete(safe, "approvalAction")
		delete(safe, "approvalResult")
		variables = safe
	}
	// 会签父任务拦截：存在子任务的任务不得通过常规 CompleteTask 路径完成，
	// 必须通过会签投票机制（CompleteCounterSignVote）驱动。
	// 但如果任务状态为 "finalizing"，说明是会签投票机制触发的系统完成，允许通过。
	if task.Status != "finalizing" {
		hasSubTasks, err := txc.ProcessTask.Query().
			Where(processtask.ParentTaskIDEQ(task.TaskID), processtask.TenantID(tenantID)).
			Exist(ctx)
		if err != nil {
			return nil, fmt.Errorf("检查会签子任务失败: %w", err)
		}
		if hasSubTasks {
			return nil, common.NewStateConflictError("会签父任务不得直接完成，请通过会签投票机制处理",
				fmt.Sprintf("task_id=%s", task.TaskID))
		}
	}

	// 2. 获取流程实例 - 使用任务中存储的ProcessInstanceID (ent自动生成的ID)
	// 与 TerminateProcess 保持实例 → 任务的写锁顺序。等待期间若终止已提交，
	// 下方状态检查必须看到新版本，并在任何任务写入前拒绝完成。
	instance, err := txc.ProcessInstance.Query().Where(
		processinstance.ID(task.ProcessInstanceID), processinstance.TenantID(tenantID), forUpdateIfPG,
	).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程实例失败: %w", err)
	}
	// 实例终态守卫：关闭工单会终止实例并取消遗留待办。若残留请求仍能完成
	// 已取消的任务，executeStep 会重新 createUserTask，让「已关闭工单」的待办
	// 再次复活（F1 的循环成因）。必须 fail closed，且用 BusinessError 以免被
	// classifyError 兜底成 500。
	if instance.Status == "terminated" || instance.Status == "completed" {
		return nil, common.NewBusinessError(common.ConflictCode,
			"流程实例已结束，不能继续完成任务",
			fmt.Sprintf("instanceId=%d status=%s", instance.ID, instance.Status))
	}
	// P1-05：暂停实例不得被普通 CompleteTask 推进——否则 suspend 只挡得住
	// 新入口，挡不住仍在飞行的完成请求，恢复后的实际状态与暂停点不一致。
	if instance.Status == "suspended" {
		return nil, common.NewBusinessError(common.ConflictCode,
			"流程实例已暂停，恢复后才能继续完成任务",
			fmt.Sprintf("instanceId=%d status=%s", instance.ID, instance.Status))
	}

	// 3. 获取流程定义并解析
	// A running instance is immutable with respect to its deployed definition.
	// Looking up the latest definition here can silently move an old instance
	// onto a newly published graph halfway through execution.
	definition, err := txc.ProcessDefinition.Query().
		Where(
			processdefinition.ID(instance.ProcessDefinitionID),
			processdefinition.TenantID(instance.TenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程定义失败: %w", err)
	}

	bpmnDefinitions, err := e.parser.ParseXML(definition.BpmnXML)
	if err != nil {
		return nil, fmt.Errorf("解析BPMN失败: %w", err)
	}
	process := bpmnDefinitions.Processes[0]

	// 4. 更新当前任务状态
	if task.Status == "completed" || task.Status == "cancelled" {
		return nil, common.NewStateConflictError("任务已结束，不能重复完成",
			fmt.Sprintf("task_id=%s status=%s", task.TaskID, task.Status))
	}

	update := txc.ProcessTask.Update()
	if independentTask(task) && task.TaskDefinitionKey == assessmentNode {
		update.Where(processtask.Assignee(task.Assignee), processtask.StatusIn(bpmnTaskOpenStatuses...))
	}
	updated, err := backfillStartedTime(update.
		Where(
			processtask.ID(task.ID),
			processtask.TenantID(instance.TenantID),
			processtask.StatusNEQ("completed"),
			processtask.StatusNEQ("cancelled"),
		).
		SetStatus("completed").
		SetCompletedTime(time.Now()), task).
		SetTaskVariables(variables).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("更新任务状态失败: %w", err)
	}
	if updated != 1 {
		// CAS 0 行 = 读取快照与落库之间任务状态被并发写者改写
		// （完成/取消/认领均可能），文案必须如实说「状态已变更」。
		return nil, common.NewStateConflictError("任务状态已变更，请刷新后重试",
			fmt.Sprintf("task_id=%s", task.TaskID))
	}

	e.cancelBoundaryTimers(ctx, instance, process, task.TaskDefinitionKey)
	e.cancelTaskDueTimers(ctx, task.TenantID, task.TaskID)

	// 5. 在事务内合并变量（无并发写者，直接合并即可）
	instance, err = e.mergeVariablesInTx(ctx, txc, instance.ID, variables)
	if err != nil {
		return nil, fmt.Errorf("合并实例变量失败: %w", err)
	}

	// 6. 执行流程推进（从当前UserTask继续）。审批拒绝策略属于节点
	// 运行语义，不能只停留在设计器配置中。
	rejectStrategy, _ := task.TaskVariables["rejectStrategy"].(string)
	approvalAction, _ := variables["approvalAction"].(string)
	commentRequired, _ := task.TaskVariables["commentRequiredOnReject"].(bool)
	approvalComment, _ := variables["approvalComment"].(string)

	if approvalAction == "reject" {
		if commentRequired && strings.TrimSpace(approvalComment) == "" {
			return nil, fmt.Errorf("该审批节点要求拒绝时必须填写意见")
		}
		switch strings.ToLower(strings.TrimSpace(rejectStrategy)) {
		case "terminate":
			if _, err = txc.ProcessInstance.UpdateOneID(instance.ID).
				SetStatus("terminated").SetEndTime(time.Now()).Save(ctx); err != nil {
				return nil, fmt.Errorf("终止被拒绝流程失败: %w", err)
			}
			if _, err = txc.ProcessTask.Update().Where(
				processtask.ProcessInstanceID(instance.ID), processtask.TenantID(instance.TenantID),
				processtask.StatusNEQ("completed"), processtask.StatusNEQ("cancelled"),
			).SetStatus("cancelled").SetCompletedTime(time.Now()).Save(ctx); err != nil {
				return nil, fmt.Errorf("取消被拒绝流程的剩余任务失败: %w", err)
			}
		case "to_requester":
			if _, err = txc.ProcessTask.Update().Where(
				processtask.ProcessInstanceID(instance.ID), processtask.TenantID(instance.TenantID),
				processtask.StatusNEQ("completed"), processtask.StatusNEQ("cancelled"),
				processtask.IDNEQ(task.ID),
			).SetStatus("cancelled").SetCompletedTime(time.Now()).Save(ctx); err != nil {
				return nil, fmt.Errorf("退回发起人时取消其他活动任务失败: %w", err)
			}
			variables["rework_requested"] = true
			variables["rework_requested_by"] = task.Assignee
			if _, err = e.mergeVariablesInTx(ctx, txc, instance.ID, variables); err != nil {
				return nil, fmt.Errorf("写入退回变量失败: %w", err)
			}
			if err := e.executeStep(ctx, txc, instance, process, task.TaskDefinitionKey, instance.Variables); err != nil {
				return nil, err
			}
		case "gateway":
			if _, err = txc.ProcessTask.Update().Where(
				processtask.ProcessInstanceID(instance.ID), processtask.TenantID(instance.TenantID),
				processtask.StatusNEQ("completed"), processtask.StatusNEQ("cancelled"),
				processtask.IDNEQ(task.ID),
			).SetStatus("cancelled").SetCompletedTime(time.Now()).Save(ctx); err != nil {
				return nil, fmt.Errorf("拒绝分支取消其他活动任务失败: %w", err)
			}
			if err := e.executeStep(ctx, txc, instance, process, task.TaskDefinitionKey, instance.Variables); err != nil {
				return nil, err
			}
		default:
			if err := e.executeStep(ctx, txc, instance, process, task.TaskDefinitionKey, instance.Variables); err != nil {
				return nil, err
			}
		}
	} else if err := e.executeStep(ctx, txc, instance, process, task.TaskDefinitionKey, instance.Variables); err != nil {
		return nil, err
	}
	if err := e.recordApprovalDecision(ctx, txc, instance, task, variables); err != nil {
		return nil, err
	}
	return task, nil
}

func (e *CustomProcessEngine) recordTaskCompletedAudit(ctx context.Context, client *ent.Client, task *ent.ProcessTask, variables map[string]interface{}) error {
	// 与 StartProcess 同模式：从 typed BPMN context 取认证操作人，再在事务内反查姓名。
	userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	userName := ""
	if userID > 0 {
		if actor, err := client.User.Get(ctx, userID); err == nil {
			userName = actor.Name
		}
	}
	variablesBefore := task.TaskVariables
	return e.auditService.RecordTaskCompletedWithClient(ctx, client, task, userID, userName, variablesBefore, variables)
}

// mergeVariablesInTx 在事务内合并流程实例变量并返回更新后的实例。
// 与 mergeVariablesWithOptimisticLock 不同：调用方已持有事务，无需再开事务或重试。
// 更新走 VersionEQ 乐观锁 CAS：并发 CompleteTask 会推进版本，Save 返回 NotFound 即版本冲突，
// 必须返回明确错误供调用方重试或回滚，否则变量会静默丢失。
func (e *CustomProcessEngine) mergeVariablesInTx(ctx context.Context, txc *ent.Client, instanceID int, newVars map[string]interface{}) (*ent.ProcessInstance, error) {
	inst, err := txc.ProcessInstance.Get(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("查询流程实例失败: %w", err)
	}
	merged := make(map[string]interface{})
	for k, v := range inst.Variables {
		merged[k] = v
	}
	for k, v := range newVars {
		merged[k] = v
	}
	updated, err := txc.ProcessInstance.UpdateOneID(instanceID).
		Where(processinstance.VersionEQ(inst.Version)).
		SetVariables(merged).
		SetVersion(inst.Version + 1).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewStateConflictError(
				fmt.Sprintf("流程实例版本冲突（当前版本 %d），请重试", inst.Version),
				fmt.Sprintf("instance_id=%d", instanceID))
		}
		return nil, fmt.Errorf("更新实例变量失败: %w", err)
	}
	return updated, nil
}

// updateProcessInstanceVariablesCAS 以 ProcessInstance.version 做条件更新。
//
// 流程变量是 JSON 整体字段，多个并行任务/ServiceTask 同时 read-modify-write
// 时不能用无条件 UpdateOneID；否则后提交者会覆盖先提交者的 _done_、
// occurrence、补偿登记等引擎状态。CAS 冲突时重新读取并重试调用方的 mutate。
func updateProcessInstanceVariablesCAS(
	ctx context.Context,
	client *ent.Client,
	instanceID, tenantID int,
	mutate func(map[string]interface{}) error,
) (*ent.ProcessInstance, error) {
	if client == nil || instanceID <= 0 || tenantID <= 0 || mutate == nil {
		return nil, fmt.Errorf("invalid process instance variable update")
	}
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		inst, err := client.ProcessInstance.Query().
			Where(processinstance.IDEQ(instanceID), processinstance.TenantIDEQ(tenantID)).
			Only(ctx)
		if err != nil {
			return nil, fmt.Errorf("查询流程实例失败: %w", err)
		}
		vars := make(map[string]interface{}, len(inst.Variables)+4)
		for key, value := range inst.Variables {
			vars[key] = value
		}
		if err := mutate(vars); err != nil {
			return nil, err
		}
		updated, err := client.ProcessInstance.UpdateOneID(inst.ID).
			Where(processinstance.VersionEQ(inst.Version)).
			SetVariables(vars).
			SetVersion(inst.Version + 1).
			Save(ctx)
		if err == nil {
			return updated, nil
		}
		if !ent.IsNotFound(err) {
			return nil, fmt.Errorf("更新流程实例变量失败: %w", err)
		}
	}
	return nil, common.NewStateConflictError(
		fmt.Sprintf("流程实例版本冲突（ID=%d），请重试", instanceID),
		fmt.Sprintf("tenant_id=%d attempts=%d", tenantID, maxAttempts))
}

func (e *CustomProcessEngine) recordApprovalDecision(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, task *ent.ProcessTask, variables map[string]interface{}) error {
	action, _ := variables["approvalAction"].(string)
	if action == "" {
		return nil
	}
	decision, _ := variables["approvalResult"].(string)
	comment, _ := variables["approvalComment"].(string)
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	actorName := ""
	auditAction := action
	switch {
	case actorID > 0:
		if actor, err := txc.User.Get(ctx, actorID); err == nil {
			actorName = actor.Name
		}
	case bpmn.IsBPMNSystemAdvance(ctx) || tenantctx.IsSystemBypass(ctx):
		// 系统推进的自动决策（超时 auto_approve/auto_reject 等）：与
		// tryAutoApproveTask 同一口径——actor_id=0、action=system_decision，
		// 决策值照常落 approvalResult。绝不借用某个真人身份签名，也不因为
		// 没有操作人就丢掉这条决策事实（丢弃会让自动决策无审计可查）。
		auditAction = "system_decision"
		actorName = "system"
	default:
		return fmt.Errorf("审批决策缺少认证操作人")
	}
	businessType := fmt.Sprint(instance.Variables["business_type"])
	businessID := fmt.Sprint(instance.Variables["business_id"])
	_, err := txc.ProcessApprovalDecision.Create().
		SetProcessInstanceID(instance.ID).SetProcessTaskID(task.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).SetTaskID(task.TaskID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).SetNodeKey(task.TaskDefinitionKey).
		SetBusinessType(businessType).SetBusinessID(businessID).
		SetActorID(actorID).SetActorName(actorName).SetAction(auditAction).SetDecision(decision).
		SetComment(comment).SetVariablesSnapshot(variables).SetTenantID(instance.TenantID).Save(ctx)
	if err != nil {
		return fmt.Errorf("记录审批决策失败: %w", err)
	}
	return nil
}

// authorizeTaskActor ensures that task actions are performed by the assigned
// user or an explicitly resolved candidate.
//
// 无执行人身份不再视为放行：请求链路只有在认证中间件写入 user_id 后才带
// BPMNUserIDContextKey，缺失即意味着裸奔入口。后台任务必须显式携带
// tenantctx 系统上下文（见 common/tenantctx/system.go）才能免归属执行，
// 这样跨租户批处理与「谁都能点通过」才是两条可区分的链路。
func (e *CustomProcessEngine) authorizeTaskActor(ctx context.Context, task *ent.ProcessTask) error {
	return e.authorizeTaskActorWithClient(ctx, e.client, task)
}

func (e *CustomProcessEngine) authorizeTaskActorWithClient(ctx context.Context, client *ent.Client, task *ent.ProcessTask) error {
	if err := checkChangeTask(ctx, client, task, ""); err != nil {
		return err
	}
	// 系统推进（如交付完成后关闭「执行服务」待办）不校验个人归属，但仍保留操作人用于审计。
	// 只认显式的 BPMN 系统推进标记；tenantctx 系统旁路会要求 RLS 走 BYPASSRLS 连接，
	// 不能拿来绕归属校验。
	if tenantctx.IsSystemBypass(ctx) || bpmn.IsBPMNSystemAdvance(ctx) {
		return nil
	}
	userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if userID <= 0 {
		return common.NewBusinessError(common.UnauthorizedCode, "缺少执行人身份，无法校验任务归属", "")
	}
	actor, err := client.User.Query().Where(user.ID(userID)).Only(ctx)
	if err != nil {
		return fmt.Errorf("审批用户不存在: %w", err)
	}
	// 用户名唯一性是 (tenant_id, username) 组合唯一。跨租户进来的操作人（MSP 员工 /
	// super_admin 经 SwitchTenant 拿到客户租户令牌，users.tenant_id 仍是原租户）若与
	// 任务租户内某个用户同名，按用户名匹配等于顶替对方处理审批。任务租户内存在同名
	// 用户时按歧义拒绝；按用户 ID 指派是显式指向（ID 全局唯一），不受影响。
	usernameUsable := true
	if actor.TenantID != task.TenantID {
		collision, err := client.User.Query().
			Where(user.TenantIDEQ(task.TenantID), user.UsernameEQ(actor.Username)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("校验任务处理人身份失败: %w", err)
		}
		usernameUsable = !collision
	}
	matches := func(csv string) bool {
		for _, candidate := range strings.Split(csv, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == strconv.Itoa(userID) {
				return true
			}
			if usernameUsable && candidate == actor.Username {
				return true
			}
		}
		return false
	}
	// 业务审批桥接路径：业务域（变更审批链 / 发布非创建人 / 服务请求 canApprove）
	// 已完成审批资格校验。老模板没有声明候选人时，引擎会把 triggered_by（创建人）
	// 回落成独占 assignee，与业务审批链身份互斥，导致审批人与创建人都被 403 拒绝。
	// 这里只对「回落来源」放行，用户主动认领的任务仍严格按 assignee 校验；
	// 通用任务端点不带 withBusinessApprovalTrust 标记，归属校验保持不变。
	if businessApprovalTrusted(ctx) {
		if independentTask(task) && task.TaskDefinitionKey == cabNode && task.Assignee == "" {
			return nil
		}
		if source, _ := task.TaskVariables["assignmentSource"].(string); source == "triggered_by" {
			e.logger.Infow("业务审批已由业务域完成资格校验，忽略 BPMN 发起人回落认领态",
				"taskID", task.TaskID, "userID", userID)
			return nil
		}
	}

	// 认领状态区分：已分配（claimed）的任务只允许 assignee 操作，
	// 防止 candidateUsers 绕过 claim 直接完成任务。
	assignee := strings.TrimSpace(task.Assignee)
	if assignee != "" && assignee != "0" {
		if matches(assignee) {
			return nil
		}
		return common.NewBusinessError(common.ForbiddenErrorCode,
			"该任务已被他人认领，当前用户不是认领人，请刷新后查看最新待办", "")
	}
	// 未认领任务：assignee 或 candidateUsers 均可操作
	if matches(task.Assignee) || matches(task.CandidateUsers) {
		return nil
	}
	// 必须用 AppError 而非 fmt.Errorf：调用方（业务审批桥接）会再包一层
	// fmt.Errorf("...: %w")，普通 error 在包装后丢失类型，只能落到
	// handler 的兜底分支 → HTTP 500「操作失败」，把「你不是该节点的审批人」
	// 这条可行动结论整个吞掉。AppError 经 %w 包装仍能被 errors.As 取回，
	// 最终正确落到 403。
	return common.NewBusinessError(common.ForbiddenErrorCode,
		"当前用户不是该任务的审批人或候选人，请确认审批节点配置的审批人", "")
}

// ---------------------------------------------------------------------------
// 核心状态机：executeStep → handleElement → 元素处理
// ---------------------------------------------------------------------------

// maxSyncAdvanceSteps 是单次同步推进（一次 StartProcess / CompleteTask / ServiceTask
// 完成等请求内的 executeStep→handleElement 递归链）的总步数上限。
// 既有 maxGatewayForkDepth 只统计相邻并行/包容网关嵌套，且 dispatch→handleElement
// 与 handleElement→网关两处会丢/重置 depth（codex 审计 P1-11）：排他网关自环、
// parallel→exclusive→parallel 等任意同步环可无限递归，耗尽请求资源、事务连接
// 与调用栈。10000 步对真实流程（模板级 ≤百节点）留有百倍余量，对环路则在
// 有限步内确定性失败。
const maxSyncAdvanceSteps = 10000

type syncAdvanceBudgetKey struct{}

type syncAdvanceBudget struct{ steps int }

// advanceSyncStep 是每次同步推进前的统一闸门：共享、只递增的步数预算 +
// ctx 取消检查（取消请求在下一步立即生效，而不是等环路跑完）。
// 预算通过 ctx 在同一次推进的递归链上共享（首个进入者创建，下游必须继续
// 传返回的 ctx），相互独立的请求各自持有预算互不影响。
// 返回错误即中止本次推进；调用方所在事务随错误回滚，不留半推进状态。
func advanceSyncStep(ctx context.Context) (context.Context, error) {
	budget, _ := ctx.Value(syncAdvanceBudgetKey{}).(*syncAdvanceBudget)
	if budget == nil {
		budget = &syncAdvanceBudget{}
		ctx = context.WithValue(ctx, syncAdvanceBudgetKey{}, budget)
	}
	if err := ctx.Err(); err != nil {
		return ctx, fmt.Errorf("流程推进已取消: %w", err)
	}
	budget.steps++
	if budget.steps > maxSyncAdvanceSteps {
		return ctx, fmt.Errorf(
			"单次流程推进超过步数上限 %d 步，流程图可能存在无等待点的同步环路，已中止本次推进；请检查网关/节点环路，将业务循环改为持久化异步续接",
			maxSyncAdvanceSteps)
	}
	return ctx, nil
}

// executeStep 执行流程步骤
func (e *CustomProcessEngine) executeStep(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, currentElementID string, variables map[string]interface{}) error {
	ctx, err := advanceSyncStep(ctx)
	if err != nil {
		return err
	}

	outgoingFlows := e.findOutgoingFlows(process, currentElementID)

	if len(outgoingFlows) == 0 {
		if e.isEndEvent(process, currentElementID) {
			return e.completeProcess(ctx, txc, instance)
		}
		// 防静默卡死：
		// 0 出边且非结束事件时，先尝试用元素声明的 <bpmn:outgoing> 做一次
		// fallback 匹配（声明与 sourceRef 不一致的模板历史遗留较多）；
		// 仍无可走则将实例显式挂起并返回错误，而不是 return nil 静默成功。
		if flowID, ok := firstOutgoingDeclaration(process, currentElementID); ok {
			if flow := e.findSequenceFlow(process, flowID); flow != nil && flow.TargetRef != "" {
				e.logger.Warnw("executeStep: sourceRef 无出边，使用 outgoing 声明 fallback",
					"instance", instance.ID, "element", currentElementID, "declaredFlow", flowID)
				return e.handleElement(ctx, txc, instance, process, flow.TargetRef)
			}
		}
		return e.suspendOnBrokenGraph(ctx, txc, instance, currentElementID,
			fmt.Sprintf("节点 %s 无可用出边且非结束事件（sourceRef 与 outgoing 声明均未命中），实例已挂起", currentElementID))
	}

	// 排他网关：先求值普通条件流，default 流不参与条件求值（BPMN 语义：
	// default 是「其他流都不成立时」的兜底，而不是一条普通候选流）。
	defaultFlowID := e.exclusiveGatewayDefaultFlowID(process, currentElementID)
	var targetRef string
	for _, flow := range outgoingFlows {
		if defaultFlowID != "" && flow.ID == defaultFlowID {
			continue
		}
		if e.evaluateCondition(flow, variables) {
			targetRef = flow.TargetRef
			break
		}
	}

	// 零命中：按 default 流兜底（P2-02）。
	// BPMN 语义是「正常条件流先求值，全部不成立才走 default」，
	// 旧实现完全不读 DefaultFlow，导致带 default 的网关在条件为假时静默失败。
	if targetRef == "" {
		if defaultFlowID != "" {
			if flow := e.findSequenceFlow(process, defaultFlowID); flow != nil && flow.TargetRef != "" {
				e.logger.Infow("排他网关条件流零命中，按 default 流继续",
					"instance", instance.ID, "gateway", currentElementID,
					"defaultFlow", defaultFlowID, "target", flow.TargetRef)
				targetRef = flow.TargetRef
			} else {
				return e.suspendOnBrokenGraph(ctx, txc, instance, currentElementID,
					fmt.Sprintf("排他网关 %s 声明的 default 流 %s 无效（找不到该序列流或目标为空），实例已挂起",
						currentElementID, defaultFlowID))
			}
		}
	}

	if targetRef == "" {
		// 没有 default 时不能只返回 nil 让实例静默停住：显式挂起并写明原因，
		// 保留恢复入口所需的定位信息（审计 P2-02）。
		return e.suspendOnBrokenGraph(ctx, txc, instance, currentElementID,
			fmt.Sprintf("节点 %s 的所有条件流均不满足且未声明 default 流，实例已挂起待人工修正变量或流程图",
				currentElementID))
	}

	// 记录排他网关路由决策，使「走哪条分支」可审计
	if e.findExclusiveGateway(process, currentElementID) != nil {
		e.recordGatewayHistory(ctx, txc, instance, currentElementID, "exclusive", "fork", []string{targetRef}, variables)
	}

	return e.handleElement(ctx, txc, instance, process, targetRef)
}

func (e *CustomProcessEngine) handleElement(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, elementID string) error {
	// 同步推进预算闸门（P1-11）：与 executeStep 共享同一 ctx 预算，
	// 排他网关等经 executeStep↔handleElement 互递归的环路在此计数收口。
	ctx, err := advanceSyncStep(ctx)
	if err != nil {
		return err
	}

	// 解析节点的展示名写入 CurrentActivityName。
	// 这里必须覆盖所有节点类型，不能只认 userTask/endEvent：prod 实测
	// incident_emergency_flow 停留在 <serviceTask id="Activity_AutoAssign" name="自动分配">，
	// 旧实现只查 userTask 与 endEvent，于是把原始 ID "Activity_AutoAssign" 写进了
	// CurrentActivityName —— 前端实例详情/工单详情/监控看板都直接展示这个字段，
	// 用户看到的是 XML 标识符而不是「自动分配」。
	// 回退口径保持 elementID：元素确实无 name 时才暴露 ID，便于运维定位配置缺失。
	elementName := elementID
	if name := process.FindElementName(elementID); name != "" {
		elementName = name
	}

	_, err = txc.ProcessInstance.UpdateOne(instance).
		SetCurrentActivityID(elementID).
		SetCurrentActivityName(elementName).
		Save(ctx)
	if err != nil {
		return err
	}

	// Debug: log element info
	e.logger.Debugw("handleElement called", "elementID", elementID, "elementName", elementName, "userTasksCount", len(process.UserTasks))

	if task := e.findUserTask(process, elementID); task != nil {
		e.logger.Infow("Found user task, creating task", "taskID", task.ID, "taskName", task.Name)
		return e.createUserTask(ctx, txc, instance, process, task)
	} else if endEvent := e.findEndEvent(process, elementID); endEvent != nil {
		// 补偿结束事件：先逆序补偿已登记活动，再走结束路径。
		// 补偿失败 fail-closed（不 completeProcess，不留半补偿状态）。
		if endEvent.CompensateEventDefinition != nil {
			if err := e.runCompensation(ctx, txc, instance, endEvent.CompensateEventDefinition); err != nil {
				return err
			}
		}
		e.markElementDone(ctx, txc, instance, elementID)
		return e.completeProcess(ctx, txc, instance)
	} else if gateway := e.findParallelGateway(process, elementID); gateway != nil {
		// 并行网关：分叉激活所有出边；汇聚等待所有入边分支完成
		return e.handleParallelGateway(ctx, txc, instance, process, gateway, 0)
	} else if gateway := e.findInclusiveGateway(process, elementID); gateway != nil {
		// 包容网关：分叉激活所有命中条件的出边；汇聚等待所有入边分支完成
		return e.handleInclusiveGateway(ctx, txc, instance, process, gateway, 0)
	} else if gateway := e.findExclusiveGateway(process, elementID); gateway != nil {
		e.markElementDone(ctx, txc, instance, elementID)
		return e.executeStep(ctx, txc, instance, process, elementID, instance.Variables)
	} else if serviceTask := e.findServiceTask(process, elementID); serviceTask != nil {
		// isForCompensation 活动只作为补偿处理器存在，主流程到达时跳过。
		if serviceTask.IsForCompensation {
			e.logger.Debugw("skipping compensation-only service task on main flow",
				"instance", instance.ID, "element", elementID)
			e.markElementDone(ctx, txc, instance, elementID)
			return e.executeStep(ctx, txc, instance, process, elementID, instance.Variables)
		}
		return e.enqueueServiceTaskCommand(ctx, txc, instance, serviceTask)
	} else if intermediateEvent := e.findIntermediateEvent(process, elementID); intermediateEvent != nil {
		return e.handleIntermediateCatchEvent(ctx, txc, instance, process, intermediateEvent)
	}

	e.markElementDone(ctx, txc, instance, elementID)
	return e.executeStep(ctx, txc, instance, process, elementID, instance.Variables)
}

// ---------------------------------------------------------------------------
// ServiceTask 命令入队
// ---------------------------------------------------------------------------

func serviceTaskReference(task *BPMNServiceTask) string {
	// 显式声明的内部处理器类型（metaData service_task_type）拥有最高优先级：
	// 「##WebService」「##Java」等 BPMN 标准实现标注是给外部引擎看的，
	// 不应劫持本引擎的 handler 寻址（曾致 incident 流程全部 dead_letter）。
	if task.ServiceTaskType != "" {
		return task.ServiceTaskType
	}
	serviceRef := task.ID
	if task.Name != "" {
		serviceRef = task.Name
	}
	if task.Implementation != "" && !strings.HasPrefix(task.Implementation, "##") {
		serviceRef = task.Implementation
	} else if task.Class != "" {
		serviceRef = task.Class
	} else if task.DelegateExpression != "" {
		serviceRef = task.DelegateExpression
	} else if task.OperationRef != "" {
		serviceRef = task.OperationRef
	}
	return serviceRef
}

func (e *CustomProcessEngine) enqueueServiceTaskCommand(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, task *BPMNServiceTask) error {
	if instance.TenantID <= 0 {
		return fmt.Errorf("ServiceTask 缺少有效租户")
	}
	if instance.Variables == nil {
		instance.Variables = map[string]interface{}{}
	}
	occurrences := intMapVariable(instance.Variables, "_serviceTaskOccurrences")
	occurrence := occurrences[task.ID] + 1
	updated, err := updateProcessInstanceVariablesCAS(ctx, txc, instance.ID, instance.TenantID, func(vars map[string]interface{}) error {
		current := intMapVariable(vars, "_serviceTaskOccurrences")
		current[task.ID] = occurrence
		vars["_serviceTaskOccurrences"] = current
		return nil
	})
	if err != nil {
		return fmt.Errorf("持久化 ServiceTask occurrence 失败: %w", err)
	}
	instance.Variables = updated.Variables
	idempotencyKey := fmt.Sprintf("%d:workflow.service_task:%d:%s:%d", instance.TenantID, instance.ID, task.ID, occurrence)
	if _, err := commandbus.Enqueue(ctx, txc, commandbus.EnqueueRequest{
		TenantID: instance.TenantID, CommandType: commandbus.CommandExecuteBPMNServiceTask,
		AggregateType: "process_instance", AggregateID: instance.ID,
		IdempotencyKey: idempotencyKey, MaxAttempts: 8,
		Payload: map[string]interface{}{"elementId": task.ID, "serviceRef": serviceTaskReference(task), "occurrence": occurrence},
	}); err != nil {
		return fmt.Errorf("ServiceTask durable command 入队失败: %w", err)
	}
	e.logger.Infow("BPMN ServiceTask durable command enqueued", "tenant_id", instance.TenantID,
		"process_instance_id", instance.ID, "element_id", task.ID, "occurrence", occurrence)
	return nil
}

func intMapVariable(variables map[string]interface{}, key string) map[string]int {
	result := map[string]int{}
	raw, ok := variables[key]
	if !ok {
		return result
	}
	switch values := raw.(type) {
	case map[string]int:
		for name, value := range values {
			result[name] = value
		}
	case map[string]interface{}:
		for name, value := range values {
			switch number := value.(type) {
			case int:
				result[name] = number
			case float64:
				result[name] = int(number)
			}
		}
	}
	return result
}

// serviceTaskBusinessIDAliases 把引擎注入的标准流程变量 business_type 映射到
// 各 ServiceTaskHandler 实际读取的类型化 ID 键。
//
// 背景（2026-10-24 生产栈实测，action 链路修好之后暴露的第二处断点）：
//
//	ProcessTriggerService 写入的流程变量是 business_id / business_type / business_key，
//	而 handler 一律读 incident_id / change_id / ticket_id / request_id：
//	  incident_handler.go:  incidentID := GetIntFromVars(variables, "incident_id")
//	  change_handler.go:    changeID  := GetIntFromVars(variables, "change_id")
//	  ticket_handler.go:    ticketID  := ... "ticket_id"
//	  service_request_handler.go: ... "request_id"
//	两边从来没接上，于是即使 action 解析成功，所有「要操作业务单据」的服务任务
//	都必然报「无效的事件ID: 0」/「无效的变更ID: 0」——看起来像数据问题，其实是键名没对齐。
//
// 只补缺失键，绝不覆盖显式传入的值：调用方在 trigger.variables 里自己写的
// incident_id（比如指向关联事件）必须优先于 business_id。
var serviceTaskBusinessIDAliases = map[string][]string{
	"ticket":          {"ticket_id"},
	"change":          {"change_id"},
	"incident":        {"incident_id"},
	"service_request": {"request_id", "service_request_id"},
	"problem":         {"problem_id"},
	"release":         {"release_id"},
}

// injectBusinessIDAliases 按 business_type 补齐 handler 侧的类型化 ID 键。
func injectBusinessIDAliases(variables map[string]interface{}) {
	businessID, ok := variableInt(variables["business_id"])
	if !ok || businessID <= 0 {
		return
	}
	businessType, _ := variables["business_type"].(string)
	aliases := serviceTaskBusinessIDAliases[strings.ToLower(strings.TrimSpace(businessType))]
	for _, key := range aliases {
		if existing, ok := variableInt(variables[key]); ok && existing > 0 {
			continue // 显式传入的值优先
		}
		variables[key] = businessID
	}
}

// variableInt 把流程变量里的数值转成 int。
// 流程变量经 JSON/jsonb 往返后是 float64，但直接构造（如 process-trigger 的
// variables 或测试）时可能是 int / int64，两种都要认。
func variableInt(value interface{}) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int32:
		return int(number), true
	case int64:
		return int(number), true
	case float64:
		return int(number), true
	case float32:
		return int(number), true
	default:
		return 0, false
	}
}

func mergeServiceTaskVariables(instanceVariables map[string]interface{}, task *BPMNServiceTask) map[string]interface{} {
	variables := make(map[string]interface{}, len(instanceVariables)+12)
	for key, value := range instanceVariables {
		variables[key] = value
	}
	if task == nil {
		return variables
	}
	// 节点声明的 action 优先于流程变量里的同名键：action 是「这个节点要做什么」，
	// 属于节点配置而非流程数据，被历史变量带偏会执行到错误的业务动作。
	// 节点没声明时才保留流程变量里的 action（老流程兼容）。
	if task.Action != "" {
		variables["action"] = task.Action
	}
	injectBusinessIDAliases(variables)
	if task.Type != "" {
		variables["type"] = task.Type
	}
	if task.OperationRef != "" {
		variables["operationRef"] = task.OperationRef
	}
	if task.CCType != "" {
		variables["ccType"] = task.CCType
	}
	if task.CCUserIDs != "" {
		variables["ccUserIds"] = task.CCUserIDs
	}
	if task.CCGroupIDs != "" {
		variables["ccGroupIds"] = task.CCGroupIDs
	}
	if task.CCRoleIDs != "" {
		variables["ccRoleIds"] = task.CCRoleIDs
	}
	if task.CCVariable != "" {
		variables["ccVariable"] = task.CCVariable
	}
	if task.CCNotify != "" {
		variables["ccNotify"] = task.CCNotify
	}
	if task.NotifyChannels != "" {
		variables["notifyChannels"] = task.NotifyChannels
	}
	return variables
}

// ---------------------------------------------------------------------------
// UserTask 创建与分配
// ---------------------------------------------------------------------------

const (
	taskAssignmentAssigned   = "assigned"
	taskAssignmentPool       = "pool"
	taskAssignmentUnassigned = "unassigned"
)

// taskAssignment 是任务分配的结果与证据；state/source/reason 会写入 task_variables，
// 供「待指派」视图、告警和事后排障使用。
type taskAssignment struct {
	assignee       string
	candidateUsers string
	state          string
	source         string
	reason         string
	expansionError string
}

func normalizeTaskPurpose(purpose string) string {
	if p := strings.ToLower(strings.TrimSpace(purpose)); p != "" {
		return p
	}
	return "work"
}

// approvalPlanCandidateUsers 从流程变量 approval_plan 读取指定层级的审批人 CSV。
//
// 变量结构由应用层写入：
//
//	approval_plan = [{level, approver_ids, threshold, step}, ...]
//
// level <= 0 或变量缺失时返回 ok=false，调用方回退原有分配语义。
func approvalPlanCandidateUsers(instance *ent.ProcessInstance, level int) (string, bool) {
	if instance == nil || level <= 0 {
		return "", false
	}
	raw, ok := instance.Variables["approval_plan"]
	if !ok || raw == nil {
		return "", false
	}
	entries, ok := raw.([]interface{})
	if !ok {
		return "", false
	}
	for _, entry := range entries {
		planned, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		plannedLevel, ok := variableInt(planned["level"])
		if !ok || plannedLevel != level {
			continue
		}
		ids, ok := planned["approver_ids"].([]interface{})
		if !ok {
			return "", true
		}
		users := make([]string, 0, len(ids))
		for _, id := range ids {
			if value := variableUserIDFromValue(id); value != "" {
				users = append(users, value)
			}
		}
		return strings.Join(users, ","), true
	}
	return "", false
}

func variableUserIDFromValue(raw interface{}) string {
	switch val := raw.(type) {
	case float64:
		if val > 0 {
			return strconv.FormatFloat(val, 'f', 0, 64)
		}
	case int:
		if val > 0 {
			return strconv.Itoa(val)
		}
	case int64:
		if val > 0 {
			return strconv.FormatInt(val, 10)
		}
	case string:
		return strings.TrimSpace(val)
	}
	return ""
}

// variableUserID 从流程变量提取用户标识；数字按整数格式化，字符串原样返回。
func variableUserID(instance *ent.ProcessInstance, key string) string {
	if instance == nil {
		return ""
	}
	switch val := instance.Variables[key].(type) {
	case float64:
		if val > 0 {
			return strconv.FormatFloat(val, 'f', 0, 64)
		}
	case int:
		if val > 0 {
			return strconv.Itoa(val)
		}
	case string:
		if v := strings.TrimSpace(val); v != "" && v != "0" {
			return v
		}
	}
	return ""
}

// requesterIdentitySet 返回可用于剔除自审批的发起人标识集合（ID/用户名/邮箱）。
// 候选池里可能用用户名写发起人，仅比较 requester_id 会漏过滤，因此数字 ID 需要
// 回查租户内用户资料补全。
func (e *CustomProcessEngine) requesterIdentitySet(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance) map[string]bool {
	identities := map[string]bool{}
	requester := variableUserID(instance, "requester_id")
	if requester == "" {
		requester = variableUserID(instance, "triggered_by")
	}
	if requester != "" {
		identities[requester] = true
	}
	if triggeredBy := variableUserID(instance, "triggered_by"); triggeredBy != "" {
		identities[triggeredBy] = true
	}
	if id, err := strconv.Atoi(requester); err == nil && id > 0 {
		u, err := txc.User.Query().
			Where(user.ID(id), user.TenantID(instance.TenantID)).
			Select(user.FieldUsername, user.FieldEmail).
			Only(ctx)
		if err == nil {
			if u.Username != "" {
				identities[u.Username] = true
			}
			if u.Email != "" {
				identities[u.Email] = true
			}
		}
	}
	return identities
}

// filterCandidateUsers 从逗号分隔的候选用户中剔除发起人；removed 表示确实有剔除。
func filterCandidateUsers(csv string, excluded map[string]bool) (string, bool) {
	if len(excluded) == 0 || strings.TrimSpace(csv) == "" {
		return csv, false
	}
	users := splitNonEmptyCSV(csv)
	kept := make([]string, 0, len(users))
	removed := false
	for _, u := range users {
		if excluded[u] {
			removed = true
			continue
		}
		kept = append(kept, u)
	}
	if !removed {
		return csv, false
	}
	return strings.Join(kept, ","), true
}

// resolveTaskAssignment 按 BPMN 声明解析任务分配。
//
// 优先级：静态 assignee → 声明的候选池 → purpose 兜底。声明了候选池的任务不会
// 被发起人兜底抢占；审批任务在任何路径都不允许落到发起人，没有可用审批人就
// 如实留空待指派，而不是退回发起人。
func (e *CustomProcessEngine) resolveTaskAssignment(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, task *BPMNUserTask) taskAssignment {
	declaredPurpose := strings.ToLower(strings.TrimSpace(task.TaskPurpose))
	purpose := normalizeTaskPurpose(task.TaskPurpose)
	// QA-0405：老模板未声明 itsm:taskPurpose 时，审批节点按与业务桥接共用的
	// inferredTaskPurposeFromNode 推断，避免 Activity_Approval 落进作业兜底把
	// 发起人写成自己的审批人。
	isApproval := declaredPurpose == "approval" ||
		(declaredPurpose == "" && inferredTaskPurposeFromNode(task.ID, task.Name) == "approval")
	declaredCandidates := strings.TrimSpace(task.CandidateUsers) != "" || strings.TrimSpace(task.CandidateGroups) != ""

	result := taskAssignment{candidateUsers: strings.TrimSpace(task.CandidateUsers)}

	if e.groupResolver != nil && strings.TrimSpace(task.CandidateGroups) != "" {
		_, groupUsernames, err := e.groupResolver.ExpandGroupsToUsers(ctx, instance.TenantID, task.CandidateGroups)
		if err != nil {
			result.expansionError = err.Error()
			e.logger.Warnw("候选组展开失败，任务不采用发起人兜底",
				"taskID", task.ID,
				"candidateGroups", task.CandidateGroups,
				"error", err,
			)
		} else {
			result.candidateUsers = e.groupResolver.MergeCandidateUsers(task.CandidateUsers, groupUsernames)
			e.logger.Infow("候选组已展开",
				"taskID", task.ID,
				"candidateGroups", task.CandidateGroups,
				"expandedUsers", groupUsernames,
			)
		}
	}

	var requesterIdentities map[string]bool
	if isApproval {
		requesterIdentities = e.requesterIdentitySet(ctx, txc, instance)
	}

	if assignee := strings.TrimSpace(task.Assignee); assignee != "" {
		if isApproval && requesterIdentities[assignee] {
			result.reason = "self_approval_filtered"
		} else {
			result.assignee = assignee
			result.state = taskAssignmentAssigned
			result.source = "bpmn_assignee"
			return result
		}
	}

	if declaredCandidates {
		result.source = "bpmn_candidates"
		if isApproval {
			filtered, removed := filterCandidateUsers(result.candidateUsers, requesterIdentities)
			result.candidateUsers = filtered
			if removed && result.reason == "" {
				result.reason = "requester_filtered_from_pool"
			}
		}
		if strings.TrimSpace(result.candidateUsers) != "" {
			result.state = taskAssignmentPool
			return result
		}
		if result.expansionError != "" && strings.TrimSpace(task.CandidateGroups) != "" {
			// 展开失败但组已声明：组成员仍可通过 candidateGroups 看到任务，
			// 只是无法精确展开成候选人列表。
			result.state = taskAssignmentPool
			if result.reason == "" {
				result.reason = "candidate_expansion_failed"
			}
			return result
		}
		result.state = taskAssignmentUnassigned
		if result.reason == "" {
			result.reason = "candidate_pool_empty"
		}
		e.logger.Warnw("任务候选池为空，任务待指派",
			"taskID", task.ID, "taskName", task.Name, "purpose", purpose, "reason", result.reason)
		return result
	}

	if isApproval {
		// 变量驱动：审批节点声明了 approvalLevel 时，审批人来自流程变量
		// approval_plan 的对应层级。应用层在启动流程时把审批链解析结果写入变量，
		// 引擎只负责按层级取人；声明了静态 assignee/candidate 的仍以 BPMN 为准。
		if candidates, ok := approvalPlanCandidateUsers(instance, task.ApprovalLevel); ok {
			filtered, removed := filterCandidateUsers(candidates, requesterIdentities)
			result.candidateUsers = filtered
			result.source = "approval_plan"
			if removed && result.reason == "" {
				result.reason = "requester_filtered_from_pool"
			}
			if strings.TrimSpace(filtered) != "" {
				result.state = taskAssignmentPool
				return result
			}
			result.state = taskAssignmentUnassigned
			if result.reason == "" {
				result.reason = "approval_plan_empty_after_filter"
			}
			e.logger.Warnw("审批计划未给出可用审批人，任务待指派",
				"taskID", task.ID, "taskName", task.Name, "approvalLevel", task.ApprovalLevel)
			return result
		}
		if candidate := variableUserID(instance, "assignee_id"); candidate != "" {
			if requesterIdentities[candidate] {
				result.reason = "self_approval_filtered"
			} else {
				result.assignee = candidate
				result.state = taskAssignmentAssigned
				result.source = "assignee_id_variable"
				return result
			}
		}
		if candidate := e.getDefaultAssignee(ctx, txc, instance, task); candidate != "" {
			if requesterIdentities[candidate] {
				result.reason = "self_approval_filtered"
			} else {
				result.assignee = candidate
				result.state = taskAssignmentAssigned
				result.source = "assignment_rule"
				return result
			}
		}
		result.state = taskAssignmentUnassigned
		result.source = "none"
		if result.reason == "" {
			result.reason = "no_approver_available"
		}
		e.logger.Warnw("审批任务没有可用审批人，任务待指派",
			"taskID", task.ID, "taskName", task.Name, "purpose", purpose, "reason", result.reason)
		return result
	}

	// V19 P0-B：服务请求「执行服务」节点（Activity_Execute）的执行责任人
	// 唯一权威来源是 service_requests.processor_id，不是发起人、也不是流程启动
	// 时冻结的变量。未受理时保持待指派（由受理/分派路径在事务内指派并同步），
	// 避免申请人收到自己的履约待办、或任务责任人与业务负责人分叉。
	if isFulfillmentNode, owner := e.serviceRequestFulfillmentOwner(ctx, txc, instance, task.ID); isFulfillmentNode {
		if owner != "" {
			result.assignee = owner
			result.state = taskAssignmentAssigned
			result.source = "service_request_processor"
			return result
		}
		result.state = taskAssignmentUnassigned
		result.source = "none"
		result.reason = "service_request_not_accepted"
		e.logger.Infow("服务请求履约任务等待受理后指派",
			"taskID", task.ID, "businessKey", instance.BusinessKey)
		return result
	}

	// QA-0405（P0 职责分离）：显式派单 → 租户分派规则 → 发起人兜底（仅显式声明用途的节点）。
	// 工单起流必带 requester_id，旧顺序把发起人放在规则之前，导致服务台队列为空、
	// 提交人看到自己的「任务分配」待办，且管理员配置的分配规则静默失效。
	if candidate := variableUserID(instance, "assignee_id"); candidate != "" {
		result.assignee = candidate
		result.state = taskAssignmentAssigned
		result.source = "assignee_id"
		return result
	}
	if candidate := e.getDefaultAssignee(ctx, txc, instance, task); candidate != "" {
		result.assignee = candidate
		result.state = taskAssignmentAssigned
		result.source = "assignment_rule"
		return result
	}
	if declaredPurpose != "" {
		for _, key := range []string{"requester_id", "triggered_by"} {
			if candidate := variableUserID(instance, key); candidate != "" {
				result.assignee = candidate
				result.state = taskAssignmentAssigned
				result.source = key
				return result
			}
		}
	}
	result.state = taskAssignmentUnassigned
	result.source = "none"
	if declaredPurpose == "" && (variableUserID(instance, "requester_id") != "" || variableUserID(instance, "triggered_by") != "") {
		// 未声明用途的节点不得以发起人为默认处理人，留待指派供服务台/管理员认领。
		result.reason = "requester_self_assignment_filtered"
	} else {
		result.reason = "no_assignment_source"
	}
	e.logger.Warnw("任务没有可用处理人，任务待指派",
		"taskID", task.ID, "taskName", task.Name, "purpose", purpose, "reason", result.reason)
	return result
}

func (e *CustomProcessEngine) createUserTask(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, task *BPMNUserTask) error {
	// 纵深防御：终态实例不得再产生用户任务。关闭工单 / 拒绝终止等路径会把实例
	// 置 terminated，此时任何在途的网关推进都必须停在这里，否则会留下永久待办。
	if instance.Status == "terminated" || instance.Status == "completed" {
		return common.NewBusinessError(common.ConflictCode,
			"流程实例已结束，不能新建用户任务",
			fmt.Sprintf("instanceId=%d status=%s", instance.ID, instance.Status))
	}
	// 幂等：同实例同节点已存在未结束任务时直接复用，避免 CompleteTask 流程推进失败重试时重复创建任务
	// 必须使用事务客户端：CompleteTask 事务内刚创建的任务对外不可见，用 e.client 会漏读导致重复创建
	if existing, _ := txc.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(instance.ID),
			processtask.TaskDefinitionKey(task.ID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		First(ctx); existing != nil {
		// 复用路径也做责任人收敛（Worker 重启/重复消息重放时，既有活动任务可能
		// 还是修复前的发起人兜底归属）。只在权威责任人已存在时改写活动任务，
		// 不触碰历史任务。
		if isFulfillmentNode, owner := e.serviceRequestFulfillmentOwner(ctx, txc, instance, task.ID); isFulfillmentNode && owner != "" {
			if err := e.reconcileServiceRequestFulfillmentTask(ctx, txc, existing, owner); err != nil {
				return err
			}
		}
		e.logger.Infow("createUserTask: 复用已存在的活跃任务", "existingTaskID", existing.TaskID, "node", task.ID)
		return nil
	}

	// 分配语义（D5：BPMN 唯一权威）：
	// 1. BPMN 静态 assignee；
	// 2. 声明了 candidateUsers/candidateGroups → 进入候选池，assignee 留空由候选人认领；
	// 3. 两者都没有才按 taskPurpose 兜底，审批节点绝不回退发起人。
	assignment := e.resolveTaskAssignment(ctx, txc, instance, task)
	if instance.ProcessDefinitionKey == normalChangeFlow && strings.HasPrefix(instance.BusinessKey, "change:") {
		switch task.ID {
		case assessmentNode:
			item, err := assessmentChange(ctx, txc, instance.TenantID, instance.BusinessKey)
			if err != nil {
				return err
			}
			pool, err := assessmentPool(ctx, txc, item)
			if err != nil {
				return err
			}
			assignment = taskAssignment{state: taskAssignmentPool, source: "change_assessors", candidateUsers: pool}
			if pool == "" {
				assignment.state = taskAssignmentUnassigned
				assignment.reason = "no_independent_assessor"
			}
		case cabNode:
			assignment = taskAssignment{state: taskAssignmentUnassigned, source: "change_approval_chain"}
		}
	}

	// Use instance.ID (auto-generated integer) for the relationship
	taskConfig := map[string]interface{}{
		"taskPurpose": task.TaskPurpose, "approvalMode": task.ApprovalMode,
		"approvalThreshold": task.ApprovalThreshold, "rejectStrategy": task.RejectStrategy,
		"timeoutAction": task.TimeoutAction, "allowDelegate": task.AllowDelegate,
		"allowAddApprover":        task.AllowAddApprover,
		"commentRequiredOnReject": task.CommentRequiredOnReject,
		"assignmentState":         assignment.state,
		"assignmentSource":        assignment.source,
		"assignmentReason":        assignment.reason,
		"candidateExpansionError": assignment.expansionError,
	}
	create := txc.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("TASK-%s-%d", task.ID, time.Now().UnixNano())).
		SetProcessInstanceID(instance.ID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).
		SetTaskDefinitionKey(task.ID).
		SetTaskName(task.Name).
		SetTaskType("user_task").
		SetStatus("created").
		SetCandidateUsers(assignment.candidateUsers).
		SetCandidateGroups(task.CandidateGroups).
		SetFormKey(task.FormKey).
		SetTaskVariables(taskConfig).
		SetTenantID(instance.TenantID).
		SetCreatedTime(time.Now())
	// 空 assignee 不落库，保持 NULL 语义：认领路径用 AssigneeIsNil() 识别未指派任务。
	if assignment.assignee != "" {
		create.SetAssignee(assignment.assignee)
	}
	createdTask, err := create.Save(ctx)
	if err != nil {
		return fmt.Errorf("创建用户任务失败: %w", err)
	}
	if task.TaskPurpose == "approval" && task.ApprovalMode != "" && task.ApprovalMode != "single" {
		approvers := splitNonEmptyCSV(assignment.candidateUsers)
		if len(approvers) > 1 {
			threshold := task.ApprovalThreshold
			switch task.ApprovalMode {
			case "any":
				threshold = 1
			case "all", "sequential":
				threshold = len(approvers)
			}
			approvalType := "parallel"
			if task.ApprovalMode == "sequential" {
				approvalType = "serial"
			}
			if _, err := createCounterSignTasksWithClient(ctx, txc, createdTask.TaskID, instance.TenantID, &CounterSignRequest{ApprovalType: approvalType, Approvers: approvers, Threshold: threshold}); err != nil {
				return fmt.Errorf("创建会签任务失败: %w", err)
			}
		}
	}
	e.logger.Infow("User task created",
		"taskID", task.ID, "taskName", task.Name,
		"assignee", assignment.assignee,
		"assignmentState", assignment.state,
		"assignmentSource", assignment.source)

	// R1（autoApproveRoles）：流程级审批配置声明 auto_approve_roles 时，
	// 若发起人（requester_id/triggered_by）角色命中名单，任务创建即由系统身份
	// 自动通过——任务照常落库留痕（completed），流程在同一事务内直接推进，
	// 审批人零感知。与 TimeoutScanner.actionAutoApprove 同为系统完成路径。
	// 失败不阻断：降级为普通待办任务（fail-open，可人工补审）。
	autoHandled, autoErr := e.tryAutoApproveTask(ctx, txc, instance, process, task, createdTask)
	if autoErr != nil {
		e.logger.Warnw("auto_approve_roles 自动审批失败，任务降级为普通待办",
			"error", autoErr, "taskID", task.ID, "instanceID", instance.ID)
	} else if autoHandled {
		return nil // 已自动完成并推进，无需继续注册定时器
	}

	// BPMN dueDate 落地：XML 校验过但从不写库的话，TimeoutScanner 扫到的 due_date 永远为空。
	// 日期语义：截止到当日 23:59:59（本地时区）。
	if dueExpr := strings.TrimSpace(task.DueDate); dueExpr != "" {
		if dueDay, err := time.ParseInLocation("2006-01-02", dueExpr, time.Local); err == nil {
			dueAt := time.Date(dueDay.Year(), dueDay.Month(), dueDay.Day(), 23, 59, 59, 0, time.Local)
			if _, err := txc.ProcessTask.UpdateOne(createdTask).SetDueDate(dueAt).Save(ctx); err != nil {
				e.logger.Warnw("failed to persist BPMN dueDate on task",
					"error", err, "task_def_key", task.ID, "due_date", dueExpr)
			} else {
				e.registerTaskDueTimer(ctx, instance, createdTask, dueAt)
			}
		} else {
			e.logger.Warnw("invalid BPMN dueDate format (expect yyyy-mm-dd)",
				"task_def_key", task.ID, "due_date", dueExpr)
		}
	}

	if err := e.registerBoundaryTimers(ctx, instance, process, task.ID); err != nil {
		return err
	}

	return nil
}

// registerTaskDueTimer 为带截止时间的任务注册 task_due 定时器。

// approvalConfig 从流程定义行读取流程级审批配置；未配置返回 nil。
func (e *CustomProcessEngine) approvalConfig(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance) *schema.ApprovalConfig {
	def, err := txc.ProcessDefinition.Query().
		Where(
			processdefinition.ID(instance.ProcessDefinitionID),
			processdefinition.TenantID(instance.TenantID),
		).
		Select(processdefinition.FieldApprovalConfig).
		First(ctx)
	if err != nil || def == nil || def.ApprovalConfig == nil {
		return nil
	}
	return def.ApprovalConfig
}

// requesterUserID 从流程变量提取发起人 ID（requester_id 优先，其次 triggered_by）。
// triggered_by 可能是用户名（TriggerProcess 传字符串）也可能是 ID；用户名无法可靠
// 反查时返回 0（放弃自动审批，不猜测）。
func requesterUserID(instance *ent.ProcessInstance) int {
	extract := func(v interface{}) int {
		switch val := v.(type) {
		case float64:
			if val > 0 {
				return int(val)
			}
		case int:
			if val > 0 {
				return val
			}
		case string:
			if id, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && id > 0 {
				return id
			}
		}
		return 0
	}
	if id := extract(instance.Variables["requester_id"]); id > 0 {
		return id
	}
	return extract(instance.Variables["triggered_by"])
}

// userRolesInTenant 返回用户在租户内的全部角色码（主角色枚举 ∪ M2M roles 边），
// 与 domain/role 词表同源小写比较。
func (e *CustomProcessEngine) userRolesInTenant(ctx context.Context, txc *ent.Client, tenantID, userID int) map[string]bool {
	roles := map[string]bool{}
	u, err := txc.User.Query().
		Where(user.ID(userID), user.TenantID(tenantID)).
		// user_roles 是 M2M 裸边，历史脏边可指向他租角色；按实例租户收窄，
		// 否则他租角色码会命中 auto_approve_roles 触发越权自动审批（QA-0387）。
		WithRoles(func(q *ent.RoleQuery) { q.Where(role.TenantIDEQ(tenantID)).Select(role.FieldCode) }).
		Only(ctx)
	if err != nil || u == nil {
		return roles
	}
	if u.Role != "" {
		roles[strings.ToLower(string(u.Role))] = true
	}
	for _, r := range u.Edges.Roles {
		if r != nil && r.Code != "" {
			roles[strings.ToLower(r.Code)] = true
		}
	}
	return roles
}

// tryAutoApproveTask R1：发起人角色命中流程定义 auto_approve_roles 名单时，
// 以系统身份（actor_id=0, action=system_decision）在同一事务内完成任务并推进流程。
// 返回 true 表示已自动处理（调用方应终止后续任务初始化）。
//
// 判定语义：
//   - 仅对审批类任务生效（TaskPurpose == "approval"），普通任务不受影响；
//   - 名单为空 → 不处理；发起人 ID 未知 → 不处理（fail-open 成人工任务）；
//   - 任何失败仅告警返回 false，任务保持待办，绝不阻断流程创建。
func (e *CustomProcessEngine) tryAutoApproveTask(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, task *BPMNUserTask, createdTask *ent.ProcessTask) (bool, error) {
	if independentTask(createdTask) {
		return false, nil
	}
	if !strings.EqualFold(strings.TrimSpace(task.TaskPurpose), "approval") {
		return false, nil
	}
	cfg := e.approvalConfig(ctx, txc, instance)
	if cfg == nil || len(cfg.AutoApproveRoles) == 0 {
		return false, nil
	}
	requesterID := requesterUserID(instance)
	if requesterID <= 0 {
		e.logger.Infow("auto_approve_roles: 发起人 ID 未知，跳过自动审批",
			"taskID", task.ID, "instanceID", instance.ID)
		return false, nil
	}
	requesterRoles := e.userRolesInTenant(ctx, txc, instance.TenantID, requesterID)
	hit := false
	for _, want := range cfg.AutoApproveRoles {
		want = strings.ToLower(strings.TrimSpace(want))
		if want != "" && requesterRoles[want] {
			hit = true
			break
		}
	}
	if !hit {
		return false, nil
	}

	now := time.Now()
	vars := map[string]interface{}{
		"approvalAction":  "approve",
		"approvalResult":  "approved",
		"approvalComment": "发起人角色命中 auto_approve_roles，系统自动通过",
		"autoAction":      "auto_approve_roles",
		"autoApproveRole": strings.Join(cfg.AutoApproveRoles, ","),
	}

	// 1. 任务置完成（CAS：仅当仍活跃，防并发/幂等重入）
	updated, err := txc.ProcessTask.Update().
		Where(
			processtask.ID(createdTask.ID),
			processtask.StatusNEQ("completed"),
			processtask.StatusNEQ("cancelled"),
		).
		SetStatus("completed").
		SetCompletedTime(now).
		SetAssignee(strconv.Itoa(requesterID)). // 留痕：自动通过视同发起人操作
		SetTaskVariables(vars).
		Save(ctx)
	if err != nil {
		return false, fmt.Errorf("自动审批更新任务状态失败: %w", err)
	}
	if updated != 1 {
		e.logger.Warnw("auto_approve_roles: 任务状态已被并发修改，跳过自动审批",
			"taskID", task.ID)
		return true, nil
	}

	// 2. 推进流程（从该节点继续走条件网关/后续节点）
	merged, err := e.mergeVariablesInTx(ctx, txc, instance.ID, vars)
	if err != nil {
		return false, fmt.Errorf("自动审批合并实例变量失败: %w", err)
	}
	if err := e.executeStep(ctx, txc, merged, process, task.ID, merged.Variables); err != nil {
		return false, fmt.Errorf("自动审批推进流程失败: %w", err)
	}

	// 3. 系统身份审计事实（actor_id=0，action=system_decision）
	businessType := fmt.Sprint(instance.Variables["business_type"])
	businessID := fmt.Sprint(instance.Variables["business_id"])
	if _, err := txc.ProcessApprovalDecision.Create().
		SetProcessInstanceID(instance.ID).SetProcessTaskID(createdTask.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).SetTaskID(createdTask.TaskID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).SetNodeKey(task.ID).
		SetBusinessType(businessType).SetBusinessID(businessID).
		SetActorID(0).SetActorName("system").
		SetAction("system_decision").SetDecision("approved").
		SetComment("发起人角色命中 auto_approve_roles，系统自动通过").
		SetVariablesSnapshot(vars).
		SetTenantID(instance.TenantID).
		Save(ctx); err != nil {
		return false, fmt.Errorf("自动审批写系统决策审计失败: %w", err)
	}

	e.logger.Infow("auto_approve_roles: 任务已系统自动通过",
		"taskID", task.ID, "instanceID", instance.ID,
		"requesterID", requesterID, "requesterRoles", requesterRoles)
	return true, nil
}

// 到期由 TimerEventHandler 分发 TimeoutScanner 四动作；已过期的截止时间不注册
// （由恢复兜底扫描处理）。best-effort：注册失败仅告警，扫描器仍在兜底。
func (e *CustomProcessEngine) registerTaskDueTimer(ctx context.Context, instance *ent.ProcessInstance, task *ent.ProcessTask, dueAt time.Time) {
	if e.timerStore == nil || !dueAt.After(time.Now()) {
		return
	}
	instanceID := instance.ID
	if _, err := e.timerStore.Create(ctx, &CreateTimerRequest{
		TimerType:            TimerTypeTaskDue,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessInstanceID:    &instanceID,
		ActivityID:           task.TaskID, // task_due 语义：ActivityID 承载唯一任务 ID
		TimerExpression:      dueAt.Format(time.RFC3339),
		ExpressionType:       ExprTypeDate,
		FireAt:               dueAt,
		ContextVariables: map[string]interface{}{
			"task_id":        task.TaskID,
			"task_def_key":   task.TaskDefinitionKey,
			"timeout_action": task.TaskVariables["timeoutAction"],
		},
		TenantID: instance.TenantID,
	}); err != nil {
		e.logger.Warnw("failed to register task_due timer",
			"error", err, "task_id", task.TaskID, "due_at", dueAt)
		return
	}
	e.logger.Infow("task_due timer registered",
		"task_id", task.TaskID, "due_at", dueAt, "instance_id", instance.ID)
}

func splitNonEmptyCSV(value string) []string {
	var values []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			values = append(values, item)
		}
	}
	return values
}

// getDefaultAssignee 按优先级解析任务默认分配人：
// 1. 流程变量显式指定 assignee
// 2. 数据库 ticket_assignment_rules 规则匹配
// 均无匹配时返回空字符串，由 candidateUsers/candidateGroups 或手动分配兜底。
//
// txc 必须是调用方当前事务的 client（QA-0388）：CompleteTask 在事务内创建
// 下一节点时若用根客户端读规则，会二次借连接；池容量=1 时自锁，池容量>1 时
// 可能读到事务外的旧规则。这里不接受 nil，调用方必须显式传事务句柄。
func (e *CustomProcessEngine) getDefaultAssignee(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, task *BPMNUserTask) string {
	taskName := task.Name

	if instance.Variables != nil {
		if assignee, ok := instance.Variables["assignee"]; ok {
			switch val := assignee.(type) {
			case float64:
				if val > 0 {
					return strconv.FormatFloat(val, 'f', 0, 64)
				}
			case int:
				if val > 0 {
					return strconv.Itoa(val)
				}
			case string:
				if val != "" && val != "0" {
					return val
				}
			}
		}
	}

	if assigneeFromRule := e.getAssigneeFromDBRules(ctx, txc, instance, taskName); assigneeFromRule != "" {
		return assigneeFromRule
	}

	return ""
}

// getAssigneeFromDBRules 在调用方事务内从 ticket_assignment_rules 查询匹配规则。
// 与 createUserTask 共用 txc，保证「任务推进 + 下一节点分配」读到同一事务快照，
// 并且不会在事务内再借一条池连接（QA-0388）。
func (e *CustomProcessEngine) getAssigneeFromDBRules(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, taskName string) string {
	if txc == nil {
		e.logger.Warnw("分配规则查询缺少事务客户端，拒绝返回规则分配结果", "taskName", taskName)
		return ""
	}
	// 查询当前租户下所有激活的分配规则，按优先级降序排列
	rules, err := txc.TicketAssignmentRule.Query().
		Where(
			ticketassignmentrule.TenantID(instance.TenantID),
			ticketassignmentrule.IsActive(true),
		).
		Order(ent.Desc(ticketassignmentrule.FieldPriority)).
		All(ctx)
	if err != nil {
		e.logger.Warnw("查询分配规则失败", "error", err)
		return ""
	}

	// 在内存中匹配规则条件
	for _, rule := range rules {
		if !rule.IsActive {
			continue
		}
		// 检查条件是否匹配任务名称
		if matchRuleConditions(rule.Conditions, taskName) {
			// 从 actions 中提取 assignee
			if assigneeVal, ok := rule.Actions["assignee_id"]; ok {
				switch v := assigneeVal.(type) {
				case float64:
					if v > 0 {
						return strconv.FormatFloat(v, 'f', 0, 64)
					}
				case int:
					if v > 0 {
						return strconv.Itoa(v)
					}
				case string:
					if v != "" && v != "0" {
						return v
					}
				}
			}
		}
	}

	return ""
}

// matchRuleConditions 检查规则条件是否与任务名称匹配
func matchRuleConditions(conditions []map[string]interface{}, taskName string) bool {
	if len(conditions) == 0 {
		return false
	}
	for _, cond := range conditions {
		field, _ := cond["field"].(string)
		operator, _ := cond["operator"].(string)
		value, _ := cond["value"].(string)

		if field != "task_name" {
			continue
		}

		switch operator {
		case "equals":
			if taskName == value {
				return true
			}
		case "contains":
			if strings.Contains(taskName, value) {
				return true
			}
		case "prefix":
			if strings.HasPrefix(taskName, value) {
				return true
			}
		case "suffix":
			if strings.HasSuffix(taskName, value) {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 流程完成与图导航
// ---------------------------------------------------------------------------

func (e *CustomProcessEngine) completeProcess(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance) error {
	// P1-05：只允许 running→completed。后继 endEvent 与并发终止/暂停
	// 竞态下，无条件写会把 terminated/suspended 翻成 completed（终态复活）。
	// 条件更新在提交时重验数据库当前状态：状态已变化即 NotFound，
	// 整个推进事务回滚，由入口守卫按终态/暂停语义收敛。
	_, err := txc.ProcessInstance.UpdateOneID(instance.ID).
		Where(processinstance.StatusEQ("running")).
		SetStatus("completed").
		SetEndTime(time.Now()).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.ConflictCode,
				"流程实例状态已变化，不能标记完成",
				fmt.Sprintf("instanceId=%d", instance.ID))
		}
		return err
	}
	return nil
}

// recordGatewayHistory 将网关路由决策写入流程执行历史，使并行/包容/排他网关的
// 分叉（fork）与汇聚等待（join-wait）可审计。
// 写历史属于辅助审计，失败仅告警不阻断主流程。
func (e *CustomProcessEngine) recordGatewayHistory(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, gatewayID, gatewayType, eventType string, nextActivities []string, variables map[string]interface{}) {
	detail := map[string]interface{}{
		"gateway_id":      gatewayID,
		"gateway_type":    gatewayType,
		"event":           eventType,
		"next_activities": nextActivities,
		"tenant_id":       instance.TenantID,
	}
	detailBytes, err := json.Marshal(detail)
	if err != nil {
		e.logger.Warnw("recordGatewayHistory 序列化事件详情失败", "error", err)
		detailBytes = []byte("{}")
	}
	_, err = txc.ProcessExecutionHistory.Create().
		SetHistoryID(fmt.Sprintf("HIST-%s-%d", gatewayID, time.Now().UnixNano())).
		SetProcessInstanceID(instance.ID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).
		SetActivityID(gatewayID).
		SetActivityType("gateway").
		SetEventType(fmt.Sprintf("%s.%s", gatewayType, eventType)).
		SetEventDetail(string(detailBytes)).
		SetVariables(variables).
		SetTenantID(instance.TenantID).
		SetTimestamp(time.Now()).
		Save(ctx)
	if err != nil {
		e.logger.Warnw("recordGatewayHistory 保存失败", "error", err)
	}
}

func (e *CustomProcessEngine) findOutgoingFlows(process *BPMNProcess, sourceRef string) []*BPMNSequenceFlow {
	var flows []*BPMNSequenceFlow
	for _, flow := range process.SequenceFlows {
		if flow.SourceRef == sourceRef {
			flows = append(flows, flow)
		}
	}
	return flows
}

// findSequenceFlow 按 flow id 精确查找顺序流。
func (e *CustomProcessEngine) findSequenceFlow(process *BPMNProcess, flowID string) *BPMNSequenceFlow {
	for _, flow := range process.SequenceFlows {
		if flow.ID == flowID {
			return flow
		}
	}
	return nil
}

// firstOutgoingDeclaration 读取元素声明的第一条 <bpmn:outgoing>（parser 后处理填充的索引）。
func firstOutgoingDeclaration(process *BPMNProcess, elementID string) (string, bool) {
	if process == nil || process.OutgoingDecls == nil {
		return "", false
	}
	flows, ok := process.OutgoingDecls[elementID]
	if !ok {
		return "", false
	}
	for _, fid := range flows {
		if fid != "" {
			return fid, true
		}
	}
	return "", false
}

// suspendOnBrokenGraph 图断裂的显式处置：实例挂起 + 错误返回，
// 替代旧版 return nil 静默卡死（HTTP 200 但实例永不推进）。
func (e *CustomProcessEngine) suspendOnBrokenGraph(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, elementID, reason string) error {
	e.logger.Errorw("executeStep: 流程图断裂，实例挂起",
		"instance", instance.ID, "element", elementID, "reason", reason)
	_, err := txc.ProcessInstance.UpdateOneID(instance.ID).
		SetStatus("suspended").
		SetSuspendedTime(time.Now()).
		SetSuspendedReason(reason).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("标记实例挂起失败（原图断裂）: %w", err)
	}
	return fmt.Errorf("流程图断裂：节点 %s 无可用出边，实例 %d 已挂起", elementID, instance.ID)
}

// evaluateCondition 评估流转条件 (Domain Logic)
// 使用表达式引擎评估条件
func (e *CustomProcessEngine) evaluateCondition(flow *BPMNSequenceFlow, variables map[string]interface{}) bool {
	if flow.ConditionExpression == nil || flow.ConditionExpression.Expression == "" {
		return true // 无条件则默认通过
	}

	// 兼容模板中常见的 ${...} 包裹语法（expr-lang 无法编译 ${} 前缀）
	expr := strings.TrimSpace(flow.ConditionExpression.Expression)
	if strings.HasPrefix(expr, "${") && strings.HasSuffix(expr, "}") {
		expr = strings.TrimSpace(expr[2 : len(expr)-1])
	}
	if expr == "" {
		return true // 剥离包裹后为空视为无条件
	}

	// 合并变量
	evalVars := make(map[string]interface{})
	for k, v := range e.expressionVars {
		evalVars[k] = v
	}
	for k, v := range variables {
		evalVars[k] = v
	}
	// 兼容模板中 variables['xxx'] 的字典访问语法
	evalVars["variables"] = variables

	// 使用表达式引擎评估条件
	result, err := e.exprEngine.EvaluateCondition(expr, evalVars)
	if err != nil {
		// 评估失败时默认拒绝（return false），而非放行
		e.logger.Errorw(
			"条件评估失败，默认拒绝流转",
			"expression", expr,
			"error", err,
		)
		return false
	}

	return result
}

func (e *CustomProcessEngine) isEndEvent(process *BPMNProcess, id string) bool {
	for _, event := range process.EndEvents {
		if event.ID == id {
			return true
		}
	}
	return false
}

func (e *CustomProcessEngine) findUserTask(process *BPMNProcess, id string) *BPMNUserTask {
	for _, task := range process.UserTasks {
		if task.ID == id {
			return task
		}
	}
	return nil
}

func (e *CustomProcessEngine) findEndEvent(process *BPMNProcess, id string) *BPMNEndEvent {
	for _, event := range process.EndEvents {
		if event.ID == id {
			return event
		}
	}
	return nil
}

func (e *CustomProcessEngine) findExclusiveGateway(process *BPMNProcess, id string) *BPMNExclusiveGateway {
	for _, gateway := range process.ExclusiveGateways {
		if gateway.ID == id {
			return gateway
		}
	}
	return nil
}

// exclusiveGatewayDefaultFlowID 读取排他网关声明的 default 序列流 ID（P2-02）。
// 非网关元素返回空串；声明为空或非排他网关同样返回空串。
func (e *CustomProcessEngine) exclusiveGatewayDefaultFlowID(process *BPMNProcess, id string) string {
	gateway := e.findExclusiveGateway(process, id)
	if gateway == nil {
		return ""
	}
	return strings.TrimSpace(gateway.DefaultFlow)
}

func (e *CustomProcessEngine) findParallelGateway(process *BPMNProcess, id string) *BPMNParallelGateway {
	for _, gateway := range process.ParallelGateways {
		if gateway.ID == id {
			return gateway
		}
	}
	return nil
}

func (e *CustomProcessEngine) findInclusiveGateway(process *BPMNProcess, id string) *BPMNInclusiveGateway {
	for _, gateway := range process.InclusiveGateways {
		if gateway.ID == id {
			return gateway
		}
	}
	return nil
}

// findIncomingFlows 返回以 targetRef 为目标的顺序流（即 targetRef 的入边）
func (e *CustomProcessEngine) findIncomingFlows(process *BPMNProcess, targetRef string) []*BPMNSequenceFlow {
	var flows []*BPMNSequenceFlow
	for _, flow := range process.SequenceFlows {
		if flow.TargetRef == targetRef {
			flows = append(flows, flow)
		}
	}
	return flows
}

func (e *CustomProcessEngine) findServiceTask(process *BPMNProcess, id string) *BPMNServiceTask {
	for _, task := range process.ServiceTasks {
		if task.ID == id {
			return task
		}
	}
	return nil
}

func (e *CustomProcessEngine) findIntermediateEvent(process *BPMNProcess, id string) *BPMNIntermediateEvent {
	for _, event := range process.IntermediateEvents {
		if event.ID == id {
			return event
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 定时器事件运行时注册
// ---------------------------------------------------------------------------

// handleIntermediateCatchEvent 处理中间捕获事件。
// 如果包含定时器定义，注册定时器并阻塞流程（不调用 executeStep）；
// 否则直接推进（非定时器类型的中间事件暂按透传处理）。
func (e *CustomProcessEngine) handleIntermediateCatchEvent(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, event *BPMNIntermediateEvent) error {
	if event.TimerEventDefinition == nil || !e.hasTimerExpression(event.TimerEventDefinition) {
		e.markElementDone(ctx, txc, instance, event.ID)
		return e.executeStep(ctx, txc, instance, process, event.ID, instance.Variables)
	}

	if e.timerStore == nil {
		return fmt.Errorf("定时器服务未配置，无法处理中间定时器事件 %s", event.ID)
	}

	expression, expressionType := e.extractTimerExpression(event.TimerEventDefinition)
	fireAt, err := CalculateFireAt(expression, expressionType, time.Now())
	if err != nil {
		return fmt.Errorf("计算中间定时器触发时间失败: %w", err)
	}

	instanceID := instance.ID
	_, err = e.timerStore.Create(ctx, &CreateTimerRequest{
		TimerType:            TimerTypeIntermediate,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessInstanceID:    &instanceID,
		ActivityID:           event.ID,
		TimerExpression:      expression,
		ExpressionType:       ExpressionType(expressionType),
		FireAt:               fireAt,
		TenantID:             instance.TenantID,
	})
	if err != nil {
		return fmt.Errorf("创建中间定时器记录失败: %w", err)
	}

	e.logger.Infow("Intermediate timer registered at runtime",
		"instance_id", instance.ID,
		"activity_id", event.ID,
		"expression", expression,
		"fire_at", fireAt,
	)

	return nil
}

// registerBoundaryTimers 在 UserTask 创建后，扫描并注册绑定到该任务的 boundary timer。
//
// 审计 P1-07：timerStore 未配置时旧实现直接 return，边界超时永远不会触发且不留
// 任何痕迹——与中间定时事件「显式报错」的口径不一致（一处响亮失败、一处静默丢）。
// 现在只要该活动确实有待注册的边界定时器就返回明确错误，调用方所在事务随之回滚，
// 实例不会带着一个永远不会触发的超时继续跑；活动本身没有 boundary timer 时不受影响。
func (e *CustomProcessEngine) registerBoundaryTimers(ctx context.Context, instance *ent.ProcessInstance, process *BPMNProcess, taskDefKey string) error {
	if e.timerStore == nil {
		for _, boundary := range process.BoundaryEvents {
			if boundary.AttachedToRef != taskDefKey {
				continue
			}
			if boundary.TimerEventDefinition == nil || !e.hasTimerExpression(boundary.TimerEventDefinition) {
				continue
			}
			return fmt.Errorf("定时器服务未配置，无法为活动 %s 注册边界定时器 %s（该超时将永远不会触发）",
				taskDefKey, display(boundary.Name, boundary.ID))
		}
		return nil
	}

	for _, boundary := range process.BoundaryEvents {
		if boundary.AttachedToRef != taskDefKey {
			continue
		}
		if boundary.TimerEventDefinition == nil || !e.hasTimerExpression(boundary.TimerEventDefinition) {
			continue
		}

		expression, expressionType := e.extractTimerExpression(boundary.TimerEventDefinition)
		fireAt, err := CalculateFireAt(expression, expressionType, time.Now())
		if err != nil {
			e.logger.Warnw("Failed to calculate boundary timer fire time",
				"boundary_event_id", boundary.ID,
				"attached_to", taskDefKey,
				"error", err,
			)
			continue
		}

		instanceID := instance.ID
		_, err = e.timerStore.Create(ctx, &CreateTimerRequest{
			TimerType:            TimerTypeBoundary,
			ProcessDefinitionKey: instance.ProcessDefinitionKey,
			ProcessInstanceID:    &instanceID,
			ActivityID:           boundary.ID,
			TimerExpression:      expression,
			ExpressionType:       ExpressionType(expressionType),
			FireAt:               fireAt,
			TenantID:             instance.TenantID,
		})
		if err != nil {
			e.logger.Warnw("Failed to register boundary timer",
				"boundary_event_id", boundary.ID,
				"attached_to", taskDefKey,
				"error", err,
			)
			continue
		}

		e.logger.Infow("Boundary timer registered at runtime",
			"instance_id", instance.ID,
			"boundary_event_id", boundary.ID,
			"attached_to", taskDefKey,
			"expression", expression,
			"fire_at", fireAt,
		)
	}
	return nil
}

// cancelTaskDueTimers 在任务完成/终止时取消该任务的 task_due 定时器。
// 与 cancelBoundaryTimers 同语义：不留到期后才静默跳过的死 timer。
func (e *CustomProcessEngine) cancelTaskDueTimers(ctx context.Context, tenantID int, taskID string) {
	if e.timerStore == nil {
		return
	}
	timers, _, err := e.timerStore.List(ctx, TimerListFilter{
		TenantID:  tenantID,
		TimerType: string(TimerTypeTaskDue),
		Status:    string(TimerStatusPending),
		PageSize:  100,
		Page:      1,
	})
	if err != nil {
		e.logger.Warnw("failed to list task_due timers for cancellation",
			"error", err, "task_id", taskID)
		return
	}
	for _, timer := range timers {
		if timer.ActivityID != taskID {
			continue
		}
		if err := e.timerStore.CancelByTimerID(ctx, timer.TimerID); err != nil {
			e.logger.Warnw("failed to cancel task_due timer",
				"error", err, "timer_id", timer.TimerID, "task_id", taskID)
			continue
		}
		if e.timerScheduler != nil {
			e.timerScheduler.Cancel(timer.TimerID)
		}
		e.logger.Infow("task_due timer cancelled on task completion",
			"timer_id", timer.TimerID, "task_id", taskID)
	}
}

// cancelBoundaryTimers 在 UserTask 正常完成时取消绑定到该任务的所有 pending boundary timer。
func (e *CustomProcessEngine) cancelBoundaryTimers(ctx context.Context, instance *ent.ProcessInstance, process *BPMNProcess, taskDefKey string) {
	if e.timerStore == nil {
		return
	}

	for _, boundary := range process.BoundaryEvents {
		if boundary.AttachedToRef != taskDefKey {
			continue
		}
		if boundary.TimerEventDefinition == nil {
			continue
		}

		timers, _, err := e.timerStore.List(ctx, TimerListFilter{
			TenantID:          instance.TenantID,
			TimerType:         string(TimerTypeBoundary),
			ProcessInstanceID: &instance.ID,
			Status:            string(TimerStatusPending),
			PageSize:          100,
			Page:              1,
		})
		if err != nil {
			e.logger.Warnw("Failed to list boundary timers for cancellation",
				"instance_id", instance.ID,
				"task_def_key", taskDefKey,
				"error", err,
			)
			continue
		}

		for _, timer := range timers {
			if timer.ActivityID == boundary.ID {
				if err := e.timerStore.CancelByTimerID(ctx, timer.TimerID); err != nil {
					e.logger.Warnw("Failed to cancel boundary timer",
						"timer_id", timer.TimerID,
						"error", err,
					)
				} else if e.timerScheduler != nil {
					e.timerScheduler.Cancel(timer.TimerID)
				}
				e.logger.Infow("Boundary timer cancelled on task completion",
					"timer_id", timer.TimerID,
					"boundary_event_id", boundary.ID,
					"task_def_key", taskDefKey,
				)
			}
		}
	}
}

// hasTimerExpression 检查定时器定义是否包含有效的表达式。
func (e *CustomProcessEngine) hasTimerExpression(def *BPMNTimerEventDefinition) bool {
	return strings.TrimSpace(def.TimeDuration) != "" ||
		strings.TrimSpace(def.TimeDate) != "" ||
		strings.TrimSpace(def.TimeCycle) != ""
}

// extractTimerExpression 从定时器定义中提取表达式和类型。
func (e *CustomProcessEngine) extractTimerExpression(def *BPMNTimerEventDefinition) (expression, expressionType string) {
	if strings.TrimSpace(def.TimeDuration) != "" {
		return strings.TrimSpace(def.TimeDuration), "duration"
	}
	if strings.TrimSpace(def.TimeDate) != "" {
		return strings.TrimSpace(def.TimeDate), "date"
	}
	return strings.TrimSpace(def.TimeCycle), "cycle"
}

// ---------------------------------------------------------------------------
// 网关路由
// ---------------------------------------------------------------------------

const maxGatewayForkDepth = 64

// handleParallelGateway 处理并行网关：多入边时作为汇聚节点等待所有分支完成；否则作为分叉节点激活所有出边。
func (e *CustomProcessEngine) handleParallelGateway(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, gateway *BPMNParallelGateway, depth int) error {
	if depth > maxGatewayForkDepth {
		return fmt.Errorf("并行网关分叉层级超过上限，可能存在环路: %s", gateway.ID)
	}
	incoming := e.findIncomingFlows(process, gateway.ID)
	if len(incoming) > 1 && !e.allIncomingBranchesCompleted(ctx, txc, instance, process, gateway.ID) {
		e.logger.Infow("并行网关汇聚等待其余分支完成", "gateway", gateway.ID, "instance", instance.ID)
		e.recordGatewayHistory(ctx, txc, instance, gateway.ID, "parallel", "join-wait", nil, instance.Variables)
		return nil // 仍有分支未结束，等待，不推进
	}
	var next []string
	for _, flow := range e.findOutgoingFlows(process, gateway.ID) {
		next = append(next, flow.TargetRef)
		if err := e.dispatchGatewayOrElement(ctx, txc, instance, process, flow.TargetRef, depth); err != nil {
			return err
		}
	}
	e.markElementDone(ctx, txc, instance, gateway.ID)
	e.recordGatewayHistory(ctx, txc, instance, gateway.ID, "parallel", "fork", next, instance.Variables)
	return nil
}

// handleInclusiveGateway 处理包容网关：汇聚等待所有入边分支完成；分叉时激活所有命中条件的出边。
func (e *CustomProcessEngine) handleInclusiveGateway(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, gateway *BPMNInclusiveGateway, depth int) error {
	if depth > maxGatewayForkDepth {
		return fmt.Errorf("包容网关分叉层级超过上限，可能存在环路: %s", gateway.ID)
	}
	incoming := e.findIncomingFlows(process, gateway.ID)
	if len(incoming) > 1 && !e.allIncomingBranchesCompleted(ctx, txc, instance, process, gateway.ID) {
		e.logger.Infow("包容网关汇聚等待其余分支完成", "gateway", gateway.ID, "instance", instance.ID)
		e.recordGatewayHistory(ctx, txc, instance, gateway.ID, "inclusive", "join-wait", nil, instance.Variables)
		return nil
	}
	var next []string
	matched := false
	// default 流不参与条件求值（BPMN 语义：default 是其他流都不成立时的兜底）。
	defaultFlowID := strings.TrimSpace(gateway.DefaultFlow)
	for _, flow := range e.findOutgoingFlows(process, gateway.ID) {
		if defaultFlowID != "" && flow.ID == defaultFlowID {
			continue
		}
		if e.evaluateCondition(flow, instance.Variables) {
			matched = true
			next = append(next, flow.TargetRef)
			if err := e.dispatchGatewayOrElement(ctx, txc, instance, process, flow.TargetRef, depth); err != nil {
				return err
			}
		}
	}
	// 零命中：包容网关同样支持 default 流（P2-02）。旧实现只 Warn 后
	// markElementDone，实例静默停在此处，既无原因也无恢复入口。
	if !matched {
		if defaultFlowID != "" {
			flow := e.findSequenceFlow(process, defaultFlowID)
			if flow == nil || flow.TargetRef == "" {
				return e.suspendOnBrokenGraph(ctx, txc, instance, gateway.ID,
					fmt.Sprintf("包容网关 %s 声明的 default 流 %s 无效（找不到该序列流或目标为空），实例已挂起",
						gateway.ID, defaultFlowID))
			}
			e.logger.Infow("包容网关条件流零命中，按 default 流继续",
				"instance", instance.ID, "gateway", gateway.ID,
				"defaultFlow", defaultFlowID, "target", flow.TargetRef)
			next = append(next, flow.TargetRef)
			if err := e.dispatchGatewayOrElement(ctx, txc, instance, process, flow.TargetRef, depth); err != nil {
				return err
			}
		} else {
			// 无 default：显式挂起而非静默停在网关。
			return e.suspendOnBrokenGraph(ctx, txc, instance, gateway.ID,
				fmt.Sprintf("包容网关 %s 的所有条件流均不满足且未声明 default 流，实例已挂起待人工修正变量或流程图",
					gateway.ID))
		}
	}
	e.markElementDone(ctx, txc, instance, gateway.ID)
	e.recordGatewayHistory(ctx, txc, instance, gateway.ID, "inclusive", "fork", next, instance.Variables)
	return nil
}

// dispatchGatewayOrElement 优先分发到嵌套的并行/包容网关（depth+1 用于环路防护），其余交给 handleElement。
func (e *CustomProcessEngine) dispatchGatewayOrElement(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, elementID string, depth int) error {
	if pg := e.findParallelGateway(process, elementID); pg != nil {
		return e.handleParallelGateway(ctx, txc, instance, process, pg, depth+1)
	}
	if ig := e.findInclusiveGateway(process, elementID); ig != nil {
		return e.handleInclusiveGateway(ctx, txc, instance, process, ig, depth+1)
	}
	return e.handleElement(ctx, txc, instance, process, elementID)
}

// ---------------------------------------------------------------------------
// 分支完成标记与汇聚判断
// ---------------------------------------------------------------------------

// markElementDone 标记某流程元素已执行完成（写入实例变量 _done_ 并持久化）。
// 用于并行/包容网关汇聚时判断「非用户任务源」分支（服务任务、子网关、排他网关、结束事件）
// 是否已真正结束——只按 user-task 源判断会提前汇聚或死锁。
// 直接就地修改 instance.Variables（同一 map 引用会在同一次执行内对汇聚判断可见），
// 并通过 txc 持久化，使后续 CompleteTask 的汇聚判断也能读到。
func (e *CustomProcessEngine) markElementDone(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, elementID string) {
	if err := e.markElementDoneStrict(ctx, txc, instance, elementID); err != nil {
		e.logger.Warnw("markElementDone 持久化失败", "elementID", elementID, "error", err)
	}
}

func (e *CustomProcessEngine) markElementDoneStrict(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, elementID string) error {
	updated, err := updateProcessInstanceVariablesCAS(ctx, txc, instance.ID, instance.TenantID, func(vars map[string]interface{}) error {
		done, ok := vars["_done_"].(map[string]interface{})
		if !ok {
			done = map[string]interface{}{}
			vars["_done_"] = done
		}
		done[elementID] = true
		return nil
	})
	if err != nil {
		return err
	}
	instance.Variables = updated.Variables
	return nil
}

// allIncomingBranchesCompleted 判断汇聚网关的所有入边分支是否均已结束。
//   - 以用户任务为源的分支：按 DB 中该任务是否已 completed/cancelled 判断（与历史行为一致）。
//   - 以服务任务/子网关/排他网关/结束事件为源的分支：必须已在 _done_ 中标记为完成。
//     若对这些非用户任务源直接视为完成，会提前汇聚或死锁。
//   - 查询失败时保守返回 false（视为未完成），避免提前汇聚。
//   - 任务状态查询必须使用事务客户端：CompleteTask 事务内刚标记完成的任务对外不可见，
//     用事务外客户端会误判分支未完成导致网关死锁。
func (e *CustomProcessEngine) allIncomingBranchesCompleted(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance, process *BPMNProcess, gatewayID string) bool {
	done := map[string]interface{}{}
	if instance.Variables != nil {
		if d, ok := instance.Variables["_done_"].(map[string]interface{}); ok {
			done = d
		}
	}
	for _, flow := range e.findIncomingFlows(process, gatewayID) {
		src := flow.SourceRef
		if e.findUserTask(process, src) != nil {
			// 用户任务源：以 DB 实际完成状态为准
			open, err := txc.ProcessTask.Query().
				Where(
					processtask.ProcessInstanceID(instance.ID),
					processtask.TaskDefinitionKey(src),
					processtask.StatusNotIn("completed", "cancelled"),
				).
				Exist(ctx)
			if err != nil {
				e.logger.Warnw("allIncomingBranchesCompleted 查询失败，保守视为未完成", "error", err)
				return false
			}
			if open {
				return false
			}
			continue
		}
		// 服务任务/子网关/排他网关/结束事件源：必须已记录完成
		if v, ok := done[src]; !ok || v != true {
			e.logger.Infow("并行/包容网关汇聚等待分支完成", "gateway", gatewayID, "waitingSrc", src)
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// 可观测性
// ---------------------------------------------------------------------------

// DetectStuckInstances 返回运行时间超过 olderThan 仍未结束（running）的流程实例，
// 用于可观测性与卡死检测（P3）。结合日志中的 "并行/包容网关汇聚等待分支完成" 可定位汇聚死锁。
func (e *CustomProcessEngine) DetectStuckInstances(ctx context.Context, tenantID int, olderThan time.Time) ([]*ent.ProcessInstance, error) {
	if tenantID <= 0 {
		return nil, fmt.Errorf("DetectStuckInstances 需要有效的租户上下文")
	}
	return e.client.ProcessInstance.Query().
		Where(
			processinstance.TenantID(tenantID),
			processinstance.Status("running"),
			processinstance.StartTimeLT(olderThan),
		).
		All(ctx)
}

const (
	// serviceRequestFulfillmentNodeKey 是 service_request_flow.bpmn 的履约执行节点。
	serviceRequestFulfillmentNodeKey = "Activity_Execute"
	// serviceRequestBusinessKeyPrefix 是服务请求流程实例的业务键前缀。
	serviceRequestBusinessKeyPrefix = "service_request:"
)

// serviceRequestFulfillmentOwner 判定任务节点是否为「服务请求履约执行节点」，
// 并返回该请求的权威履约责任人（service_requests.processor_id）。
//
// 返回值约定：
//   - isFulfillmentNode=false：不是服务请求履约执行节点，调用方沿用原有分派规则；
//   - isFulfillmentNode=true, owner!=""：已受理/已分派，任务必须落到 owner；
//   - isFulfillmentNode=true, owner==""：尚未受理，任务保持待指派（不得回退发起人）。
//
// 查询失败时按「尚无履约责任人」处理（fail-closed：绝不回退发起人），
// 由服务台受理/分派路径在事务内同步补齐。
func (e *CustomProcessEngine) serviceRequestFulfillmentOwner(
	ctx context.Context,
	txc *ent.Client,
	instance *ent.ProcessInstance,
	taskDefinitionKey string,
) (bool, string) {
	if instance == nil || txc == nil || taskDefinitionKey != serviceRequestFulfillmentNodeKey {
		return false, ""
	}
	if !strings.HasPrefix(instance.BusinessKey, serviceRequestBusinessKeyPrefix) {
		return false, ""
	}
	requestID, err := strconv.Atoi(strings.TrimPrefix(instance.BusinessKey, serviceRequestBusinessKeyPrefix))
	if err != nil || requestID <= 0 {
		return false, ""
	}
	req, err := txc.ServiceRequest.Query().
		Where(
			servicerequest.IDEQ(requestID),
			servicerequest.TenantIDEQ(instance.TenantID),
			servicerequest.DeletedAtIsNil(),
		).
		Select(servicerequest.FieldProcessorID).
		Only(ctx)
	if err != nil {
		if e.logger != nil {
			e.logger.Warnw("解析服务请求履约责任人失败，履约任务保持待指派",
				"businessKey", instance.BusinessKey, "tenantID", instance.TenantID, "error", err)
		}
		return true, ""
	}
	if req.ProcessorID <= 0 {
		return true, ""
	}
	return true, strconv.Itoa(req.ProcessorID)
}

// reconcileServiceRequestFulfillmentTask 把复用的活动履约任务责任人收敛到权威
// 履约责任人（Worker 重启、重复消息重放等幂等路径）。带 status/assignee/updated_at
// CAS，命中 0 行视为并发冲突并返回错误；已完成/已取消任务不在查询范围内，不会被改写。
func (e *CustomProcessEngine) reconcileServiceRequestFulfillmentTask(
	ctx context.Context,
	txc *ent.Client,
	task *ent.ProcessTask,
	owner string,
) error {
	if txc == nil || task == nil || owner == "" {
		return nil
	}
	current := task.Assignee
	vars := make(map[string]interface{}, len(task.TaskVariables)+3)
	for k, v := range task.TaskVariables {
		vars[k] = v
	}
	vars["assignmentState"] = "assigned"
	vars["assignmentSource"] = "service_request_processor"
	vars["assignmentReason"] = "service_request_fulfillment_owner"
	update := txc.ProcessTask.Update().
		Where(
			processtask.ID(task.ID),
			processtask.TenantIDEQ(task.TenantID),
			processtask.StatusEQ(task.Status),
			processtask.UpdatedAtEQ(task.UpdatedAt),
		)
	if current == "" {
		update = update.Where(processtask.AssigneeIsNil())
	} else {
		update = update.Where(processtask.AssigneeEQ(current))
	}
	if current != owner {
		update = update.SetAssignee(owner).SetAssignedTime(time.Now())
	}
	affected, err := update.SetTaskVariables(vars).Save(ctx)
	if err != nil {
		return fmt.Errorf("收敛服务请求履约任务责任人失败: %w", err)
	}
	if affected != 1 {
		return common.NewStateConflictError("履约任务责任人已被并发修改，请刷新后重试",
			fmt.Sprintf("task_id=%d", task.ID))
	}
	return nil
}
