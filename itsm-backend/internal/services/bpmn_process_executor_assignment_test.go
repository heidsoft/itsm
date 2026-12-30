package service

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processtask"
	"itsm-backend/service/bpmn"
)

func newAssignmentTestEnv(t *testing.T, name string) (*CustomProcessEngine, context.Context, *ent.Client, int, *ent.ProcessInstance) {
	t.Helper()
	client := enttest.Open(t, dialect.SQLite, "file:assignment_"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })

	tenantID := createTimerTenant(t, client, "assign-"+name)
	defID := createTestProcessDefinition(t, client, tenantID, "assign-"+name, bizBPMNSimpleApproval)
	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-ASSIGN-" + name).
		SetProcessDefinitionKey("assign-" + name).
		SetProcessDefinitionID(defID).
		SetStatus("running").
		SetTenantID(tenantID).
		SetVariables(map[string]interface{}{}).
		Save(context.Background())
	require.NoError(t, err)

	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)
	return engine, context.Background(), client, tenantID, instance
}

func newAssignmentUser(t *testing.T, client *ent.Client, tenantID int, username string) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername(username).
		SetEmail(username + "@example.com").
		SetName(username).
		SetPasswordHash("test-hash").
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return u
}

func setAssignmentRequester(instance *ent.ProcessInstance, user *ent.User) {
	instance.Variables["requester_id"] = user.ID
}

func TestResolveTaskAssignmentDeclaredPoolBeatsRequesterFallback(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "pool-beats-requester")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	agent := newAssignmentUser(t, client, tenantID, "agent")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Accept", Name: "受理", TaskPurpose: "work", CandidateUsers: agent.Username,
	})

	assert.Equal(t, taskAssignmentPool, assignment.state)
	assert.Empty(t, assignment.assignee, "声明候选池的任务不得被发起人兜底抢占")
	assert.Equal(t, agent.Username, assignment.candidateUsers)
	assert.Equal(t, "bpmn_candidates", assignment.source)
}

func TestResolveTaskAssignmentStaticAssigneeWins(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "static-wins")
	newAssignmentUser(t, client, tenantID, "requester")
	assigned := newAssignmentUser(t, client, tenantID, "assigned")
	other := newAssignmentUser(t, client, tenantID, "other")

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Review", Name: "复核", TaskPurpose: "work",
		Assignee: assigned.Username, CandidateUsers: other.Username,
	})

	assert.Equal(t, taskAssignmentAssigned, assignment.state)
	assert.Equal(t, assigned.Username, assignment.assignee)
	assert.Equal(t, "bpmn_assignee", assignment.source)
}

func TestResolveTaskAssignmentApprovalNeverFallsBackToRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-no-fallback")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval",
	})

	assert.Equal(t, taskAssignmentUnassigned, assignment.state, "审批任务没有审批人时必须待指派")
	assert.Empty(t, assignment.assignee)
	assert.Equal(t, "no_approver_available", assignment.reason)
}

func TestResolveTaskAssignmentApprovalFiltersRequesterFromPool(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-filter-pool")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	manager := newAssignmentUser(t, client, tenantID, "manager")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval",
		CandidateUsers: requester.Username + "," + manager.Username,
	})

	assert.Equal(t, taskAssignmentPool, assignment.state)
	assert.Empty(t, assignment.assignee)
	assert.Equal(t, manager.Username, assignment.candidateUsers)
	assert.Equal(t, "requester_filtered_from_pool", assignment.reason)
}

func TestResolveTaskAssignmentApprovalFiltersRequesterStaticAssignee(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-filter-static")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval",
		Assignee: requester.Username,
	})

	assert.Equal(t, taskAssignmentUnassigned, assignment.state)
	assert.Empty(t, assignment.assignee)
	assert.Equal(t, "self_approval_filtered", assignment.reason)
}

func TestResolveTaskAssignmentApprovalFiltersRequesterFromGroup(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-filter-group")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	manager := newAssignmentUser(t, client, tenantID, "manager")
	setAssignmentRequester(instance, requester)

	_, err := client.Group.Create().
		SetName("manager").
		SetTenantID(tenantID).
		AddMemberIDs(requester.ID, manager.ID).
		Save(ctx)
	require.NoError(t, err)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval",
		CandidateGroups: "manager",
	})

	assert.Equal(t, taskAssignmentPool, assignment.state)
	assert.Empty(t, assignment.assignee)
	assert.Equal(t, manager.Username, assignment.candidateUsers)
	assert.Equal(t, "requester_filtered_from_pool", assignment.reason)
}

func TestResolveTaskAssignmentWorkFallsBackToRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "work-requester")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Confirm", Name: "申请人确认", TaskPurpose: "work",
	})

	assert.Equal(t, taskAssignmentAssigned, assignment.state)
	assert.Equal(t, strconv.Itoa(requester.ID), assignment.assignee)
	assert.Equal(t, "requester_id", assignment.source)
}

func TestResolveTaskAssignmentReworkFallsBackToRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "rework-requester")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Rework", Name: "返工", TaskPurpose: "rework",
	})

	assert.Equal(t, taskAssignmentAssigned, assignment.state)
	assert.Equal(t, strconv.Itoa(requester.ID), assignment.assignee)
}

func TestCreateUserTaskPersistsUnassignedMarker(t *testing.T) {
	engine, ctx, _, _, instance := newAssignmentTestEnv(t, "persist-unassigned")
	requesterUser := newAssignmentUser(t, engine.client, instance.TenantID, "requester")
	setAssignmentRequester(instance, requesterUser)

	require.NoError(t, engine.createUserTask(ctx, engine.client, instance, &BPMNProcess{}, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval",
	}))

	stored, err := engine.client.ProcessTask.Query().
		Where(processtask.TaskDefinitionKey("Approval_L1")).
		Only(ctx)
	require.NoError(t, err)
	assert.Empty(t, stored.Assignee)
	assert.Equal(t, taskAssignmentUnassigned, stored.TaskVariables["assignmentState"])
	assert.Equal(t, "none", stored.TaskVariables["assignmentSource"])
	assert.Equal(t, "no_approver_available", stored.TaskVariables["assignmentReason"])

	nilAssignee, err := engine.client.ProcessTask.Query().
		Where(processtask.AssigneeIsNil()).
		Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, nilAssignee, "未指派任务的 assignee 必须是 NULL，认领路径依赖 AssigneeIsNil")
}

func TestResolveTaskAssignmentApprovalPlanSuppliesLevelApprovers(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-plan-level")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	manager := newAssignmentUser(t, client, tenantID, "manager")
	itApprover := newAssignmentUser(t, client, tenantID, "it-approver")
	setAssignmentRequester(instance, requester)
	instance.Variables["approval_plan"] = []interface{}{
		map[string]interface{}{"level": 1, "approver_ids": []interface{}{float64(manager.ID)}, "threshold": 1},
		map[string]interface{}{"level": 2, "approver_ids": []interface{}{float64(itApprover.ID)}, "threshold": 1},
	}

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L2", Name: "IT 审批", TaskPurpose: "approval", ApprovalLevel: 2,
	})

	assert.Equal(t, taskAssignmentPool, assignment.state)
	assert.Equal(t, "approval_plan", assignment.source)
	assert.Equal(t, strconv.Itoa(itApprover.ID), assignment.candidateUsers, "只取本级审批人，不得混入其他层级")
}

func TestResolveTaskAssignmentApprovalPlanFiltersRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-plan-filter")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	manager := newAssignmentUser(t, client, tenantID, "manager")
	setAssignmentRequester(instance, requester)
	instance.Variables["approval_plan"] = []interface{}{
		map[string]interface{}{"level": 1, "approver_ids": []interface{}{requester.Username, manager.Username}, "threshold": 2},
	}

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L1", Name: "经理审批", TaskPurpose: "approval", ApprovalLevel: 1,
	})

	assert.Equal(t, taskAssignmentPool, assignment.state)
	assert.Equal(t, "approval_plan", assignment.source)
	assert.Equal(t, manager.Username, assignment.candidateUsers)
	assert.Equal(t, "requester_filtered_from_pool", assignment.reason)
}

func TestResolveTaskAssignmentApprovalPlanMissingLevelStaysUnassigned(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "approval-plan-missing-level")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	manager := newAssignmentUser(t, client, tenantID, "manager")
	setAssignmentRequester(instance, requester)
	instance.Variables["approval_plan"] = []interface{}{
		map[string]interface{}{"level": 1, "approver_ids": []interface{}{float64(manager.ID)}, "threshold": 1},
	}

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Approval_L2", Name: "IT 审批", TaskPurpose: "approval", ApprovalLevel: 2,
	})

	assert.Equal(t, taskAssignmentUnassigned, assignment.state)
	assert.Empty(t, assignment.assignee, "审批计划缺层级时不得回退到发起人")
	assert.Equal(t, "no_approver_available", assignment.reason)
}

// QA-0405（P0）：未声明 itsm:taskPurpose 的节点（如 ticket_general_flow 的
// Activity_Assign/Activity_Handle）不得把发起人写进自己的待办，否则违反职责分离，
// 且管理员配置的 ticket_assignment_rules 会被 requester_id 抢先绕过。
func TestResolveTaskAssignmentUndeclaredPurposeNeverFallsBackToRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "undeclared-no-self")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Activity_Assign", Name: "任务分配",
	})

	assert.Equal(t, taskAssignmentUnassigned, assignment.state)
	assert.Empty(t, assignment.assignee, "未声明用途的节点不得回落给发起人")
	assert.Equal(t, "none", assignment.source)
	assert.Equal(t, "requester_self_assignment_filtered", assignment.reason)
}

// QA-0405：业务层显式派单（assignee_id）必须优先于 requester_id，即使两者同时存在。
func TestResolveTaskAssignmentExplicitAssigneeBeatsRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "assignee-beats-requester")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	agent := newAssignmentUser(t, client, tenantID, "agent")
	setAssignmentRequester(instance, requester)
	instance.Variables["assignee_id"] = agent.ID

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Activity_Handle", Name: "工单处理",
	})

	assert.Equal(t, taskAssignmentAssigned, assignment.state)
	assert.Equal(t, strconv.Itoa(agent.ID), assignment.assignee)
	assert.Equal(t, "assignee_id", assignment.source)
}

// QA-0405：租户配置的分派规则必须优先于 requester_id 兜底，否则规则静默失效。
func TestResolveTaskAssignmentAssignmentRuleBeatsRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "rule-beats-requester")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	agent := newAssignmentUser(t, client, tenantID, "rule-agent")
	setAssignmentRequester(instance, requester)

	_, err := client.TicketAssignmentRule.Create().
		SetName("任务分配规则").
		SetPriority(10).
		SetConditions([]map[string]interface{}{
			{"field": "task_name", "operator": "equals", "value": "任务分配"},
		}).
		SetActions(map[string]interface{}{"assignee_id": float64(agent.ID)}).
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Activity_Assign", Name: "任务分配",
	})

	assert.Equal(t, taskAssignmentAssigned, assignment.state)
	assert.Equal(t, strconv.Itoa(agent.ID), assignment.assignee)
	assert.Equal(t, "assignment_rule", assignment.source)
}

// QA-0405：老模板未声明 taskPurpose 的审批节点须按节点语义推断为 approval，
// 从而复用审批分支的发起人剔除，不得落回发起人；同时不误伤 change/release 业务桥接。
func TestResolveTaskAssignmentInferredApprovalNodeNeverFallsBackToRequester(t *testing.T) {
	engine, ctx, client, tenantID, instance := newAssignmentTestEnv(t, "inferred-approval")
	requester := newAssignmentUser(t, client, tenantID, "requester")
	setAssignmentRequester(instance, requester)

	assignment := engine.resolveTaskAssignment(ctx, client, instance, &BPMNUserTask{
		ID: "Activity_Approval", Name: "工单审批",
	})

	assert.Equal(t, taskAssignmentUnassigned, assignment.state)
	assert.Empty(t, assignment.assignee)
	assert.Equal(t, "no_approver_available", assignment.reason)
}

func newSRFulfillmentEnv(t *testing.T, name string) (*CustomProcessEngine, context.Context, *ent.Client, int) {
	t.Helper()
	client := enttest.Open(t, dialect.SQLite, "file:sr_owner_"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	tenantID := createTimerTenant(t, client, "sr-owner-"+name)
	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)
	return engine, context.Background(), client, tenantID
}

func seedSRWithInstance(t *testing.T, client *ent.Client, tenantID int, businessKey, status string, processor int) (*ent.ServiceRequest, *ent.ProcessInstance) {
	t.Helper()
	ctx := context.Background()
	c := client.ServiceRequest.Create().
		SetTenantID(tenantID).SetCatalogID(1).SetRequesterID(11).
		SetStatus(status).SetComplianceAck(true).
		SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
		SetTitle("流程责任人一致性")
	if processor > 0 {
		c.SetProcessorID(processor)
	}
	sr := c.SaveX(ctx)
	defID := createTestProcessDefinition(t, client, tenantID, fmt.Sprintf("service_request_flow_%d", sr.ID), "<definitions/>")
	inst := client.ProcessInstance.Create().
		SetProcessInstanceID(fmt.Sprintf("PI-SR-OWNER-%d-%d", sr.ID, time.Now().UnixNano())).
		SetProcessDefinitionKey("service_request_flow").
		SetProcessDefinitionID(defID).
		SetBusinessKey(businessKey).
		SetStatus("running").
		SetTenantID(tenantID).
		SetVariables(map[string]interface{}{"requester_id": 11}).
		SaveX(ctx)
	return sr, inst
}

func TestResolveTaskAssignmentServiceRequestExecuteUsesProcessor(t *testing.T) {
	engine, ctx, client, tenantID := newSRFulfillmentEnv(t, "resolve")
	sr, inst := seedSRWithInstance(t, client, tenantID, "", "security_approved", 0)
	// business key 指向该服务请求。
	inst = client.ProcessInstance.UpdateOneID(inst.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr.ID)).SaveX(ctx)

	// 未受理：履约任务待指派，绝不回退发起人。
	unaccepted := engine.resolveTaskAssignment(ctx, client, inst, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	})
	assert.Equal(t, taskAssignmentUnassigned, unaccepted.state)
	assert.Empty(t, unaccepted.assignee, "未受理时不得把履约任务派给申请人")
	assert.Equal(t, "service_request_not_accepted", unaccepted.reason)

	// 申请人确认任务（Activity_Confirm）保留独立语义：仍回退发起人。
	confirm := engine.resolveTaskAssignment(ctx, client, inst, &BPMNUserTask{
		ID: "Activity_Confirm", Name: "用户确认", TaskPurpose: "work",
	})
	assert.Equal(t, taskAssignmentAssigned, confirm.state)
	assert.Equal(t, "11", confirm.assignee, "用户确认任务仍归申请人")
	assert.Equal(t, "requester_id", confirm.source)

	// 已受理：任务归属业务权威履约责任人 processor_id。
	_, err := client.ServiceRequest.UpdateOneID(sr.ID).SetProcessorID(13).Save(ctx)
	require.NoError(t, err)
	accepted := engine.resolveTaskAssignment(ctx, client, inst, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	})
	assert.Equal(t, taskAssignmentAssigned, accepted.state)
	assert.Equal(t, "13", accepted.assignee)
	assert.Equal(t, "service_request_processor", accepted.source)
}

func TestClaimServiceRequestFulfillmentTaskGuards(t *testing.T) {
	engine, baseCtx, client, tenantID := newSRFulfillmentEnv(t, "claim")
	ctx := context.WithValue(baseCtx, bpmn.BPMNTenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, bpmn.BPMNUserIDContextKey, 13)
	svc := engine.TaskService()

	mkTask := func(inst *ent.ProcessInstance, key string) *ent.ProcessTask {
		return client.ProcessTask.Create().
			SetTaskID(fmt.Sprintf("TASK-%s-%d", key, time.Now().UnixNano())).
			SetProcessInstanceID(inst.ID).
			SetProcessDefinitionKey(inst.ProcessDefinitionKey).
			SetTaskDefinitionKey(key).
			SetTaskName(key).
			SetTaskType("user_task").
			SetStatus(common.ProcessTaskStatusCreated).
			SetTenantID(tenantID).
			SaveX(context.Background())
	}

	// 1. 未受理：直接认领履约任务被拒绝（不得绕过受理授权）。
	sr, inst := seedSRWithInstance(t, client, tenantID, "", "security_approved", 0)
	inst = client.ProcessInstance.UpdateOneID(inst.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr.ID)).SaveX(context.Background())
	task := mkTask(inst, "Activity_Execute")
	err := svc.ClaimTaskByID(ctx, task.ID, 13)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "尚未受理")

	// 2. 已归属他人：抢单被拒绝。
	_, err = client.ServiceRequest.UpdateOneID(sr.ID).SetProcessorID(14).Save(context.Background())
	require.NoError(t, err)
	err = svc.ClaimTaskByID(ctx, task.ID, 13)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "归属当前履约责任人")

	// 3. 当前履约责任人本人：认领成功（幂等放行）。
	_, err = client.ServiceRequest.UpdateOneID(sr.ID).SetProcessorID(13).Save(context.Background())
	require.NoError(t, err)
	require.NoError(t, svc.ClaimTaskByID(ctx, task.ID, 13))
	assert.Equal(t, "13", client.ProcessTask.GetX(context.Background(), task.ID).Assignee)

	// 4. 请求已终结：另一活动任务认领被拒绝。
	srDone, instDone := seedSRWithInstance(t, client, tenantID, "", "delivered", 13)
	instDone = client.ProcessInstance.UpdateOneID(instDone.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", srDone.ID)).SaveX(context.Background())
	doneTask := mkTask(instDone, "Activity_Execute")
	err = svc.ClaimTaskByID(ctx, doneTask.ID, 13)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "已结束")

	// 5. 非服务请求流程（同名 Activity_Execute）不受守卫影响。
	relDefID := createTestProcessDefinition(t, client, tenantID, fmt.Sprintf("release_approval_flow_%d", time.Now().UnixNano()), "<definitions/>")
	otherInst := client.ProcessInstance.Create().
		SetProcessInstanceID(fmt.Sprintf("PI-REL-%d", time.Now().UnixNano())).
		SetProcessDefinitionKey("release_approval_flow").
		SetProcessDefinitionID(relDefID).
		SetBusinessKey("release:1").
		SetStatus("running").
		SetTenantID(tenantID).
		SetVariables(map[string]interface{}{}).
		SaveX(context.Background())
	releaseTask := mkTask(otherInst, "Activity_Execute")
	require.NoError(t, svc.ClaimTaskByID(ctx, releaseTask.ID, 13), "发布流程同名节点不得被服务请求守卫拦截")
	assert.Equal(t, "13", client.ProcessTask.GetX(context.Background(), releaseTask.ID).Assignee)
}

func TestCreateUserTaskReconcilesServiceRequestFulfillmentTask(t *testing.T) {
	engine, ctx, client, tenantID := newSRFulfillmentEnv(t, "reconcile")
	sr, inst := seedSRWithInstance(t, client, tenantID, "", "security_approved", 0)
	inst = client.ProcessInstance.UpdateOneID(inst.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr.ID)).SaveX(ctx)

	// 模拟修复前遗留的活动任务：assignee 仍是申请人 11。
	legacy := client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("TASK-LEGACY-%d", time.Now().UnixNano())).
		SetProcessInstanceID(inst.ID).
		SetProcessDefinitionKey(inst.ProcessDefinitionKey).
		SetTaskDefinitionKey("Activity_Execute").
		SetTaskName("执行服务").
		SetTaskType("user_task").
		SetStatus(common.ProcessTaskStatusCreated).
		SetAssignee("11").
		SetTaskVariables(map[string]interface{}{"assignmentSource": "requester_id"}).
		SetTenantID(tenantID).
		SaveX(ctx)

	// 尚未受理：复用路径不改写（没有权威责任人）。
	require.NoError(t, engine.createUserTask(ctx, client, inst, &BPMNProcess{}, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	}))
	assert.Equal(t, "11", client.ProcessTask.GetX(ctx, legacy.ID).Assignee)

	// 已受理（processor=13）：重复消息重放时复用路径把活动任务收敛到权威责任人。
	_, err := client.ServiceRequest.UpdateOneID(sr.ID).SetProcessorID(13).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, engine.createUserTask(ctx, client, inst, &BPMNProcess{}, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	}))
	reconciled := client.ProcessTask.GetX(ctx, legacy.ID)
	assert.Equal(t, "13", reconciled.Assignee, "复用路径必须把活动任务收敛到 processor_id")
	assert.Equal(t, "service_request_processor", reconciled.TaskVariables["assignmentSource"])

	// 全新创建（无既有任务）：直接落到 processor_id，且来源标记正确。
	sr2, inst2 := seedSRWithInstance(t, client, tenantID, "", "security_approved", 14)
	inst2 = client.ProcessInstance.UpdateOneID(inst2.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr2.ID)).SaveX(ctx)
	require.NoError(t, engine.createUserTask(ctx, client, inst2, &BPMNProcess{}, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	}))
	created, err := client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(inst2.ID), processtask.TaskDefinitionKeyEQ("Activity_Execute")).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, "14", created.Assignee)
	assert.Equal(t, "service_request_processor", created.TaskVariables["assignmentSource"])

	// 复核未受理新建：不得落成申请人兜底。
	sr3, inst3 := seedSRWithInstance(t, client, tenantID, "", "security_approved", 0)
	inst3 = client.ProcessInstance.UpdateOneID(inst3.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr3.ID)).SaveX(ctx)
	require.NoError(t, engine.createUserTask(ctx, client, inst3, &BPMNProcess{}, &BPMNUserTask{
		ID: "Activity_Execute", Name: "执行服务", TaskPurpose: "work",
	}))
	pending, err := client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(inst3.ID), processtask.TaskDefinitionKeyEQ("Activity_Execute")).
		Only(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending.Assignee, "未受理的新建履约任务必须待指派，不得回退申请人")
	assert.Equal(t, "service_request_not_accepted", pending.TaskVariables["assignmentReason"])
}

// TestServiceRequestFlowExecuteAssigneeFromProcessor 用真实内置 BPMN 模板
// （service_request_flow.bpmn）验证端到端责任人语义：
//   - 未受理时「执行服务」任务不落申请人兜底，而是待指派；
//   - 受理先于节点创建时（processor_id 已写）任务直接落到履约责任人；
//   - 「用户确认」任务仍归申请人，且履约完成后流程可正常终结。
func TestServiceRequestFlowExecuteAssigneeFromProcessor(t *testing.T) {
	xmlData, err := bpmnTemplates.ReadFile("bpmn/service_request_flow.bpmn")
	require.NoError(t, err)
	client := bizTestClient(t, "sr_flow_owner")
	defer client.Close()
	ctx, tenantID := bizTenantCtx(t, client, "srflow")
	bizDeploy(t, ctx, client, tenantID, "service_request_flow", string(xmlData))

	requester := client.User.Create().
		SetUsername("srflow-requester-" + fmt.Sprint(time.Now().UnixNano())).
		SetEmail("srflow-requester@test.com").SetName("申请人").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).SetTenantID(tenantID).
		SaveX(context.Background())
	processor := client.User.Create().
		SetUsername("srflow-processor-" + fmt.Sprint(time.Now().UnixNano())).
		SetEmail("srflow-processor@test.com").SetName("执行人").
		SetPasswordHash("hash").SetRole("technician").SetActive(true).SetTenantID(tenantID).
		SaveX(context.Background())

	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)
	mkSR := func(processorID int) *ent.ServiceRequest {
		c := client.ServiceRequest.Create().
			SetTenantID(tenantID).SetCatalogID(1).SetRequesterID(requester.ID).
			SetStatus("security_approved").SetComplianceAck(true).
			SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
			SetTitle("真实模板履约责任人")
		if processorID > 0 {
			c.SetProcessorID(processorID)
		}
		return c.SaveX(context.Background())
	}
	startVars := func() map[string]interface{} {
		return map[string]interface{}{
			"need_approval": false, "requester_id": requester.ID, "total_levels": 0,
		}
	}
	findTask := func(instanceID int, key string) *ent.ProcessTask {
		task, err := client.ProcessTask.Query().
			Where(
				processtask.ProcessInstanceID(instanceID),
				processtask.TaskDefinitionKey(key),
				processtask.StatusNEQ(common.ProcessTaskStatusCompleted),
				processtask.StatusNEQ(common.ProcessTaskStatusCancelled),
			).
			Only(context.Background())
		require.NoError(t, err)
		return task
	}

	// 1. 未受理：执行服务任务待指派，不得回退申请人。
	unaccepted := mkSR(0)
	inst1, err := engine.StartProcess(ctx, "service_request_flow",
		fmt.Sprintf("service_request:%d", unaccepted.ID), startVars())
	require.NoError(t, err)
	execTask1 := findTask(inst1.ID, "Activity_Execute")
	assert.Empty(t, execTask1.Assignee, "未受理时履约任务不得派给申请人")
	assert.Equal(t, "service_request_not_accepted", execTask1.TaskVariables["assignmentReason"])

	// 2. 受理先于节点创建：processor_id 已写入，任务直接落到履约责任人。
	accepted := mkSR(processor.ID)
	inst2, err := engine.StartProcess(ctx, "service_request_flow",
		fmt.Sprintf("service_request:%d", accepted.ID), startVars())
	require.NoError(t, err)
	execTask2 := findTask(inst2.ID, "Activity_Execute")
	assert.Equal(t, fmt.Sprint(processor.ID), execTask2.Assignee, "履约任务必须归属 processor_id")
	assert.Equal(t, "service_request_processor", execTask2.TaskVariables["assignmentSource"])

	// 3. 执行完成 → 用户确认任务归申请人（独立语义），流程可终结。
	advCtx := bpmn.WithBPMNSystemAdvance(ctx)
	require.NoError(t, engine.CompleteTask(advCtx, execTask2.TaskID, map[string]interface{}{"satisfied": true}))
	confirmTask := findTask(inst2.ID, "Activity_Confirm")
	assert.Equal(t, fmt.Sprint(requester.ID), confirmTask.Assignee, "用户确认任务归申请人")
	assert.Equal(t, "requester_id", confirmTask.TaskVariables["assignmentSource"])
	require.NoError(t, engine.CompleteTask(advCtx, confirmTask.TaskID, map[string]interface{}{"satisfied": true}))
	// 用户确认完成后流程进入「服务完成」服务任务（由 Worker 消费持久化命令），
	// 此时不得再有履约/确认待办残留。
	open, err := client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(inst2.ID),
			processtask.StatusNotIn(common.ProcessTaskStatusCompleted, common.ProcessTaskStatusCancelled),
			processtask.TaskTypeEQ("user_task"),
		).Count(context.Background())
	require.NoError(t, err)
	assert.Zero(t, open, "履约与确认完成后不得残留用户待办")
	instAfter := bizRefreshInstance(t, ctx, client, inst2.ID)
	assert.NotEqual(t, "terminated", instAfter.Status)
}
