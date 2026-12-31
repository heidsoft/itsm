package service_request

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
)

// 服务请求 BPMN 履约执行节点（service_request_flow.bpmn 的 Activity_Execute）。
// 该节点的实际执行责任人必须等于服务请求的履约责任人（processor_id）。
const serviceRequestFulfillmentTaskKey = "Activity_Execute"

// syncServiceRequestFulfillmentTask 把服务请求仍处于活动态的「执行服务」任务
// 责任人改写为业务权威履约责任人 processorID。
//
// 设计约束（V19 P0-B）：
//   - 权威数据来源是 service_requests.processor_id；BPMN 任务 assignee 只是其投影。
//   - 必须与受理/分派的状态 CAS 在**同一事务**内执行：传入的 client 必须是
//     tx.Client()，否则业务归属与待办归属可能分叉。调用方事务外使用会自锁/失原子性。
//   - 只改活动任务（created/assigned/started/delegated）；completed/cancelled 的
//     历史任务保持原操作者，绝不回写历史来掩盖分叉。
//   - 终态实例（completed/terminated）不再改写任务；迟到消息幂等跳过。
//   - 每次写入都带 status + assignee + updated_at 三重 CAS，命中 0 行视为并发冲突
//     并返回错误，让调用方事务回滚，保证「业务受理成功但待办归属不一致」不会落库。
//   - 没有流程实例（人工履约/自定义目录）直接返回 nil，不阻断受理与分派。
func syncServiceRequestFulfillmentTask(ctx context.Context, client *ent.Client, tenantID, requestID, processorID int) error {
	if client == nil || tenantID <= 0 || requestID <= 0 || processorID <= 0 {
		return nil
	}
	instances, err := client.ProcessInstance.Query().
		Where(
			processinstance.TenantIDEQ(tenantID),
			processinstance.BusinessKeyEQ(fmt.Sprintf("service_request:%d", requestID)),
			processinstance.StatusNotIn("completed", "terminated"),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("查询服务请求流程实例失败: %w", err)
	}
	if len(instances) == 0 {
		return nil
	}
	instanceIDs := make([]int, 0, len(instances))
	for _, inst := range instances {
		instanceIDs = append(instanceIDs, inst.ID)
	}
	tasks, err := client.ProcessTask.Query().
		Where(
			processtask.TenantIDEQ(tenantID),
			processtask.ProcessInstanceIDIn(instanceIDs...),
			processtask.TaskDefinitionKeyEQ(serviceRequestFulfillmentTaskKey),
			processtask.StatusIn(
				common.ProcessTaskStatusCreated,
				common.ProcessTaskStatusAssigned,
				common.ProcessTaskStatusStarted,
				common.ProcessTaskStatusDelegated,
			),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("查询服务请求履约任务失败: %w", err)
	}
	target := strconv.Itoa(processorID)
	for _, task := range tasks {
		vars := make(map[string]interface{}, len(task.TaskVariables)+3)
		for k, v := range task.TaskVariables {
			vars[k] = v
		}
		vars["assignmentState"] = "assigned"
		vars["assignmentSource"] = "service_request_processor"
		vars["assignmentReason"] = "service_request_fulfillment_owner"

		update := client.ProcessTask.Update().
			Where(
				processtask.ID(task.ID),
				processtask.TenantIDEQ(tenantID),
				processtask.StatusEQ(task.Status),
				processtask.UpdatedAtEQ(task.UpdatedAt),
			)
		assignee := task.Assignee
		if assignee == "" {
			update = update.Where(processtask.AssigneeIsNil())
		} else {
			update = update.Where(processtask.AssigneeEQ(assignee))
		}
		if assignee != target {
			update = update.SetAssignee(target).SetAssignedTime(time.Now())
		}
		affected, err := update.SetTaskVariables(vars).Save(ctx)
		if err != nil {
			return fmt.Errorf("同步服务请求履约任务责任人失败: %w", err)
		}
		if affected != 1 {
			return common.NewStateConflictError(
				"履约任务责任人已被并发修改，请刷新后重试",
				fmt.Sprintf("task_id=%d", task.ID))
		}
	}
	return nil
}
