package service

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/internal/commandbus"
	"itsm-backend/metrics"
	"itsm-backend/service/bpmn"
)

// lifecycleStateChangedError 在生命周期条件更新未命中时报告状态已被并发
// 改变。loaded 是 load 阶段通过校验的快照状态——冲突意味着它已过期，
// 必须以 conflict 拒绝，而不是覆盖新状态。
func lifecycleStateChangedError(loaded, action, required string) error {
	return common.NewAppError(
		common.ErrCodeConflict,
		fmt.Sprintf("流程实例状态已并发变化（读取时为 %s），不能%s（要求：%s）", loaded, action, required),
		http.StatusConflict,
		nil,
	)
}

// 实例状态词表见 ent/schema/process_instance.go：running / suspended / completed / terminated。
type instanceTransition struct {
	label   string
	allowed []string
}

var instanceLifecycleTable = map[string]instanceTransition{
	"suspend":   {label: "暂停", allowed: []string{"running"}},
	"resume":    {label: "恢复", allowed: []string{"suspended"}},
	"terminate": {label: "终止", allowed: []string{"running", "suspended"}},
}

// loadLifecycleInstance 是三个实例流转动作的共同入口：数字主键与 PI-* 业务键同口径
// 寻址（列表 DTO 的 id 就是数字主键，CLI/MCP 直接回传它必须能落到同一行），再校验
// source 状态。非法迁移返回 conflict，避免把已完成/已终止的实例改回可执行状态
// 并留下一条假的审计记录；不存在与跨租户一律 404，文案带上调用方传的标识。
func (e *CustomProcessEngine) loadLifecycleInstance(ctx context.Context, processInstanceID, action string) (*ent.ProcessInstance, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}

	query := e.client.ProcessInstance.Query().Where(processinstance.TenantID(tenantID))
	if numericID, convErr := strconv.Atoi(processInstanceID); convErr == nil && numericID > 0 {
		query = query.Where(processinstance.IDEQ(numericID))
	} else {
		query = query.Where(processinstance.ProcessInstanceID(processInstanceID))
	}
	instance, err := query.First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError(processInstanceID)
		}
		return nil, fmt.Errorf("获取流程实例失败: %w", err)
	}

	transition := instanceLifecycleTable[action]
	for _, status := range transition.allowed {
		if instance.Status == status {
			return instance, nil
		}
	}
	return nil, common.NewAppError(
		common.ErrCodeConflict,
		fmt.Sprintf("流程实例当前状态为 %s，不能%s（仅支持：%s）",
			instance.Status, transition.label, strings.Join(transition.allowed, "/")),
		http.StatusConflict,
		nil,
	)
}

func (e *CustomProcessEngine) SuspendProcess(ctx context.Context, processInstanceID string, reason string) error {
	instance, err := e.loadLifecycleInstance(ctx, processInstanceID, "suspend")
	if err != nil {
		return err
	}

	// P1-05：条件更新——load 到写入之间状态可能被并发终止/完成改掉，
	// 无条件写会把终态实例改回 suspended（复活可执行态）。提交时重验
	// status=running，不成立即 conflict。
	_, err = e.client.ProcessInstance.UpdateOneID(instance.ID).
		Where(processinstance.StatusEQ("running")).
		SetStatus("suspended").
		SetSuspendedTime(time.Now()).
		SetSuspendedReason(reason).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lifecycleStateChangedError(instance.Status, "暂停", "running")
		}
		return fmt.Errorf("暂停流程实例失败: %w", err)
	}

	// 挂起后取消该实例的活跃定时器：timer 回调只认 running 实例
	//（loadRunningInstance 过滤 status=running），不取消会触发→失败→重试风暴。
	cancelled := e.cancelInstanceTimers(ctx, instance)
	if cancelled > 0 {
		metrics.TimerPausedTotal.WithLabelValues(strconv.Itoa(instance.TenantID)).Add(float64(cancelled))
		e.logger.Infow("cancelled active timers on process suspension",
			"instance_id", instance.ID, "cancelled", cancelled)
	}

	userID, userName := e.lifecycleActor(ctx)
	if err := e.auditService.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           instance.CurrentActivityID,
		ActivityName:         instance.CurrentActivityName,
		ActivityType:         ActivityTypeUserTask,
		Action:               AuditActionProcessSuspended,
		UserID:               userID,
		UserName:             userName,
		Comment:              reason,
		TenantID:             instance.TenantID,
	}); err != nil {
		e.logger.Warnw("audit record failed", "error", err)
	}

	return nil
}

func (e *CustomProcessEngine) ResumeProcess(ctx context.Context, processInstanceID string) error {
	instance, err := e.loadLifecycleInstance(ctx, processInstanceID, "resume")
	if err != nil {
		return err
	}

	// P1-05：条件更新，load 与写入之间被并发改态即 conflict（同 suspend）。
	_, err = e.client.ProcessInstance.UpdateOneID(instance.ID).
		Where(processinstance.StatusEQ("suspended")).
		SetStatus("running").
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lifecycleStateChangedError(instance.Status, "恢复", "suspended")
		}
		return fmt.Errorf("恢复流程实例失败: %w", err)
	}

	// 恢复后重建当前活动的定时器（挂起时已被取消）：
	// 中间定时捕获事件→重建 intermediate timer；用户任务→重建其 boundary timers。
	// best-effort：重建失败仅告警，不阻断恢复（recovery 扫描会在重启后兕底）。
	if err := e.reregisterInstanceTimers(ctx, instance); err != nil {
		e.logger.Warnw("failed to re-register timers on process resume",
			"error", err, "instance_id", instance.ID,
			"current_activity", instance.CurrentActivityID)
	}

	userID, userName := e.lifecycleActor(ctx)
	if err := e.auditService.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           instance.CurrentActivityID,
		ActivityName:         instance.CurrentActivityName,
		ActivityType:         ActivityTypeUserTask,
		Action:               AuditActionProcessResumed,
		UserID:               userID,
		UserName:             userName,
		TenantID:             instance.TenantID,
	}); err != nil {
		e.logger.Warnw("audit record failed", "error", err)
	}

	return nil
}

func (e *CustomProcessEngine) TerminateProcess(ctx context.Context, processInstanceID string, reason string) error {
	instance, err := e.loadLifecycleInstance(ctx, processInstanceID, "terminate")
	if err != nil {
		return err
	}

	// P1-05：终止的实例状态改写、任务取消与未执行命令取消收进同一个事务——
	// 任一步失败整体回滚，不留下「实例已终止但 ServiceTask 命令仍在排队」
	// 的分叉（consumer 的状态守卫只兜执行时竞态，源头登记停止事实才不会
	// 让命令滞留 pending 反复重试/告警）。
	tx, err := e.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启终止事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txc := tx.Client()

	if err := terminateInstanceTx(ctx, txc, instance); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交终止事务失败: %w", err)
	}

	// 终止后取消该实例的活跃定时器（同挂起：终止实例不应再有 timer 触发）。
	// timer store 不参与本事务（独立客户端），失败仅告警——timer 回调侧
	// 只认 running 实例，漏取消最多产生一次无效触发。
	e.cancelInstanceTimers(ctx, instance)

	userID, userName := e.lifecycleActor(ctx)
	if err := e.auditService.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           instance.CurrentActivityID,
		ActivityName:         instance.CurrentActivityName,
		ActivityType:         ActivityTypeEndEvent,
		Action:               AuditActionProcessTerminated,
		UserID:               userID,
		UserName:             userName,
		Comment:              reason,
		TenantID:             instance.TenantID,
	}); err != nil {
		e.logger.Warnw("audit record failed", "error", err)
	}

	return nil
}

// cancelInstanceTimers 取消实例的全部 pending 定时器（DB + 内存调度器），
// 返回成功取消的数量。store/scheduler 未配置时静默返回 0（timer 功能未启用的部署）。
func (e *CustomProcessEngine) cancelInstanceTimers(ctx context.Context, instance *ent.ProcessInstance) int {
	if e.timerStore == nil {
		return 0
	}

	timers, _, err := e.timerStore.List(ctx, TimerListFilter{
		TenantID:          instance.TenantID,
		ProcessInstanceID: &instance.ID,
		Status:            string(TimerStatusPending),
		PageSize:          100,
		Page:              1,
	})
	if err != nil {
		e.logger.Warnw("failed to list pending timers for cancellation",
			"error", err, "instance_id", instance.ID)
		return 0
	}

	cancelled := 0
	for _, timer := range timers {
		if err := e.timerStore.CancelByTimerID(ctx, timer.TimerID); err != nil {
			e.logger.Warnw("failed to cancel timer",
				"error", err, "timer_id", timer.TimerID, "instance_id", instance.ID)
			continue
		}
		if e.timerScheduler != nil {
			e.timerScheduler.Cancel(timer.TimerID)
		}
		cancelled++
	}
	return cancelled
}

// reregisterInstanceTimers 在流程恢复后重建当前活动相关的定时器
// （挂起时已被 cancelInstanceTimers 取消）。Cancel+Recreate 语义：
// 重建按完整时长重新计算 fire_at，而非剩余时长（PRD Q4 决策，P0 可接受）。
func (e *CustomProcessEngine) reregisterInstanceTimers(ctx context.Context, instance *ent.ProcessInstance) error {
	if e.timerStore == nil {
		return nil
	}

	processDef, err := e.client.ProcessDefinition.Query().
		Where(processdefinition.ID(instance.ProcessDefinitionID)).
		First(ctx)
	if err != nil {
		return fmt.Errorf("加载流程定义 %d 失败: %w", instance.ProcessDefinitionID, err)
	}

	parser := NewBPMNParser()
	definitions, err := parser.ParseXML(processDef.BpmnXML)
	if err != nil {
		return fmt.Errorf("解析 BPMN XML 失败: %w", err)
	}
	if len(definitions.Processes) == 0 {
		return fmt.Errorf("BPMN definitions contain no processes")
	}
	process := definitions.Processes[0]

	// 当前活动是中间定时捕获事件 → 重建 intermediate timer
	for _, event := range process.IntermediateEvents {
		if event.ID != instance.CurrentActivityID {
			continue
		}
		if event.TimerEventDefinition == nil || !e.hasTimerExpression(event.TimerEventDefinition) {
			return nil
		}
		expression, expressionType := e.extractTimerExpression(event.TimerEventDefinition)
		fireAt, err := CalculateFireAt(expression, expressionType, time.Now())
		if err != nil {
			return fmt.Errorf("计算定时器触发时间失败: %w", err)
		}
		instanceID := instance.ID
		if _, err := e.timerStore.Create(ctx, &CreateTimerRequest{
			TimerType:            TimerTypeIntermediate,
			ProcessDefinitionKey: instance.ProcessDefinitionKey,
			ProcessInstanceID:    &instanceID,
			ActivityID:           event.ID,
			TimerExpression:      expression,
			ExpressionType:       ExpressionType(expressionType),
			FireAt:               fireAt,
			TenantID:             instance.TenantID,
		}); err != nil {
			return fmt.Errorf("重建中间定时器失败: %w", err)
		}
		e.logger.Infow("intermediate timer re-registered on process resume",
			"instance_id", instance.ID, "activity_id", event.ID,
			"expression", expression, "fire_at", fireAt)
		return nil
	}

	// 当前活动是用户任务 → 重建绑定到它的 boundary timers
	for _, task := range process.UserTasks {
		if task.ID == instance.CurrentActivityID {
			if err := e.registerBoundaryTimers(ctx, instance, process, task.ID); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// lifecycleActor 从认证上下文取操作人：请求链路经 getBPMNTenantContext 注入
// BPMNUserIDContextKey，与 StartProcess/recordApprovalDecision 同一口径。
// 旧实现只认 ctx.Value("user")，正常鉴权链路根本不带该键，审计操作人恒为 0。
func (e *CustomProcessEngine) lifecycleActor(ctx context.Context) (int, string) {
	userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if userID <= 0 {
		return 0, ""
	}
	userName := ""
	if actor, err := e.client.User.Get(ctx, userID); err == nil {
		userName = actor.Name
	}
	return userID, userName
}

// terminateInstanceTx 不提交事务，不调用外部调度器。调用方拥有事务与审计边界。
func terminateInstanceTx(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance) error {
	// 条件更新：load 到提交之间可能被并发完成/再次终止改态（同 suspend）。
	key := processinstance.BusinessKey(instance.BusinessKey)
	if instance.BusinessKey == "" {
		// Manually started processes may have no business binding.
		key = processinstance.Or(key, processinstance.BusinessKeyIsNil())
	}
	_, err := txc.ProcessInstance.UpdateOneID(instance.ID).
		Where(processinstance.TenantID(instance.TenantID), key,
			processinstance.VersionEQ(instance.Version), processinstance.StatusIn("running", "suspended")).
		AddVersion(1).
		SetStatus("terminated").
		SetEndTime(time.Now()).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lifecycleStateChangedError(instance.Status, "终止", "running/suspended")
		}
		return fmt.Errorf("终止流程实例失败: %w", err)
	}

	return cancelInstanceWorkTx(ctx, txc, instance)
}

// 发布审批拒绝可能已经正常结束流程，仍需收回并行待办和命令。
func cancelInstanceWorkTx(ctx context.Context, txc *ent.Client, instance *ent.ProcessInstance) error {
	_, err := txc.ProcessTask.Update().
		Where(processtask.TenantID(instance.TenantID)).
		Where(processtask.ProcessInstanceID(instance.ID)).
		Where(processtask.StatusNEQ("completed")).
		Where(processtask.StatusNEQ("cancelled")).
		SetStatus("cancelled").
		SetCompletedTime(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("取消流程任务失败: %w", err)
	}

	// 同事务取消该实例未执行的命令（pending/processing）：
	//   - pending：不再被 worker 认领执行；
	//   - processing：在飞命令的 lease心跳/成功/失败更新都带
	//     StatusEQ(processing) 谓词，状态被改成 cancelled 后这些更新全部
	//     落空（ErrLeaseLost），旧 worker 不得再推进已终止的流程。
	if _, err := txc.OperationalCommand.Update().
		Where(
			operationalcommand.TenantID(instance.TenantID),
			operationalcommand.AggregateTypeEQ("process_instance"),
			operationalcommand.AggregateIDEQ(instance.ID),
			operationalcommand.StatusIn(commandbus.StatusPending, commandbus.StatusProcessing),
		).
		SetStatus(commandbus.StatusCancelled).ClearLeaseOwner().ClearLeaseExpiresAt().
		SetCompletedAt(time.Now()).
		Save(ctx); err != nil {
		return fmt.Errorf("取消流程服务命令失败: %w", err)
	}

	return nil
}
