package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processtask"
	"itsm-backend/internal/bpmntemplates"
	"itsm-backend/migration"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	_ "github.com/mattn/go-sqlite3"
)

func newApprovalBridgeTestClient(t *testing.T, dbName string) *ent.Client {
	t.Helper()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", dbName))
	t.Cleanup(func() { client.Close() })
	return client
}

func setupBridgeTenantAndActor(t *testing.T, client *ent.Client, code string) (tenantID, actorID int) {
	t.Helper()
	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("Bridge Tenant " + code).
		SetCode("bridge-" + code).
		SetDomain("bridge-" + code + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	actor, err := client.User.Create().
		SetUsername("bridge-approver-" + code).
		SetEmail("bridge-approver-" + code + "@example.com").
		SetName("Bridge Approver " + code).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	return tenant.ID, actor.ID
}

// createBridgeProcessFixture 创建 运行中流程实例 + 待办用户任务，
// businessKey 采用与 ProcessTriggerService 相同的 "{type}:{id}" 约定。
// BPMN 为单审批节点直通结构：Start → Approval_1 → End。
func createBridgeProcessFixture(t *testing.T, client *ent.Client, tenantID int, keySuffix, businessKey string, assigneeID int) (instanceID, taskID int) {
	return createBridgeProcessFixtureWithDelegate(t, client, tenantID, keySuffix, businessKey, assigneeID, true)
}

// createBridgeProcessFixtureWithDelegate 创建与生产一致的流程/待办任务夹具。
// 生产路径 bpmn_process_engine.go 会把 BPMN userTask 的审批配置（含 allowDelegate）
// 写入 ProcessTask.TaskVariables，DelegateTask 依赖该字段做 fail-closed 校验，
// 因此夹具必须同样写入，否则测的是另一种数据形态。
func createBridgeProcessFixtureWithDelegate(t *testing.T, client *ent.Client, tenantID int, keySuffix, businessKey string, assigneeID int, allowDelegate bool) (instanceID, taskID int) {
	t.Helper()
	ctx := context.Background()

	defKey := "bridge_approval_" + keySuffix
	bpmnXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" xmlns:itsm="https://github.com/heidsoft/itsm/schema/bpmn" id="Definitions_%s" targetNamespace="https://github.com/heidsoft/itsm"><bpmn:process id="%s" name="Bridge Approval %s" isExecutable="true"><bpmn:startEvent id="StartEvent_1"/><bpmn:userTask id="Approval_1" name="审批" itsm:taskPurpose="approval" itsm:approvalMode="single" itsm:allowDelegate="%t" itsm:assignee="%d"/><bpmn:endEvent id="EndEvent_1"/><bpmn:sequenceFlow id="Flow_1" sourceRef="StartEvent_1" targetRef="Approval_1"/><bpmn:sequenceFlow id="Flow_2" sourceRef="Approval_1" targetRef="EndEvent_1"/></bpmn:process></bpmn:definitions>`, defKey, defKey, keySuffix, allowDelegate, assigneeID)

	deployment, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-" + keySuffix).
		SetDeploymentName("Deployment " + keySuffix).
		SetDeploymentTime(time.Now()).
		SetDeployedBy("test").
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	def, err := client.ProcessDefinition.Create().
		SetKey(defKey).
		SetName("Bridge Approval " + keySuffix).
		SetVersion("1").
		SetIsLatest(true).
		SetBpmnXML([]byte(bpmnXML)).
		SetDeploymentID(deployment.ID).
		SetDeployedAt(time.Now()).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	// 从 businessKey 推导业务上下文变量，与 ProcessTriggerService 启动流程时的写入格式一致
	bizType, bizID := businessKey, ""
	if parts := strings.SplitN(businessKey, ":", 2); len(parts) == 2 {
		bizType, bizID = parts[0], parts[1]
	}

	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-" + keySuffix).
		SetProcessDefinitionKey(def.Key).
		SetProcessDefinitionID(def.ID).
		SetBusinessKey(businessKey).
		SetStatus("running").
		SetVariables(map[string]interface{}{
			"business_type": bizType,
			"business_id":   bizID,
			"business_key":  businessKey,
		}).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	task, err := client.ProcessTask.Create().
		SetTaskID("TASK-" + keySuffix).
		SetTaskDefinitionKey("Approval_1").
		SetTaskName("审批").
		SetTaskType("user_task").
		SetProcessDefinitionKey(def.Key).
		SetProcessInstanceID(instance.ID).
		SetAssignee(strconv.Itoa(assigneeID)).
		SetStatus("assigned").
		SetTaskVariables(map[string]interface{}{
			"taskPurpose":   "approval",
			"approvalMode":  "single",
			"allowDelegate": allowDelegate,
		}).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return instance.ID, task.ID
}

// 三态之一：业务对象从未绑定流程不是错误，必须回 (false, nil) 让调用方走旧审批链。
func TestBPMNApprovalBridge_UnboundBusinessFallsBackToLegacyApproval(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_no_instance")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "none")
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.CompleteBusinessApprovalTask(context.Background(), tenantID, actorID, "ticket", 999, "approve", "")
	require.NoError(t, err, "未绑定流程不得返回错误，否则未配置 BPMN 的租户审批全线不可用")
	assert.False(t, handled)
}

func TestBPMNApprovalBridge_CompletesTaskAndRecordsDecision(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_complete")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "ok")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "ok1", "ticket:123", actorID)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.CompleteBusinessApprovalTask(context.Background(), tenantID, actorID, "ticket", 123, "approve", "同意")
	require.NoError(t, err)
	assert.True(t, handled, "存在待办流程任务时应桥接完成")

	// 任务应已完成
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)

	// 审批决策应已记录（含操作人与业务上下文）
	decisions, err := client.ProcessApprovalDecision.Query().All(context.Background())
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	assert.Equal(t, "approve", decisions[0].Action)
	assert.Equal(t, "approved", decisions[0].Decision)
	assert.Equal(t, "同意", decisions[0].Comment)
	assert.Equal(t, actorID, decisions[0].ActorID)
	assert.Equal(t, "ticket", decisions[0].BusinessType)
	assert.Equal(t, "123", decisions[0].BusinessID)
}

func TestBPMNApprovalBridge_UnauthorizedActorFailsClosed(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_unauthorized")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "unauth")
	// 任务指派给其他人（actorID+1000 不存在于 assignee/candidate）
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "unauth1", "ticket:123", actorID+1000)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.CompleteBusinessApprovalTask(context.Background(), tenantID, actorID, "ticket", 123, "reject", "不同意")
	require.Error(t, err, "操作人不是流程任务审批人时必须失败，防止双轨分叉")
	assert.False(t, handled)

	// 任务保持待办状态
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	assert.Equal(t, "assigned", task.Status)
}

func TestBPMNApprovalBridge_TenantIsolation(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_tenant")
	tenantA, actorA := setupBridgeTenantAndActor(t, client, "ta")
	tenantB, _ := setupBridgeTenantAndActor(t, client, "tb")
	// 流程实例属于租户 B
	createBridgeProcessFixture(t, client, tenantB, "tb1", "ticket:123", actorA)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.CompleteBusinessApprovalTask(context.Background(), tenantA, actorA, "ticket", 123, "approve", "")
	// 租户 A 视角下这个业务键从未绑定（查询带 tenant 谓词），因此是回退而不是冲突；
	// 隔离的真正判据在下面：租户 B 的待办没有被动过。
	require.NoError(t, err)
	assert.False(t, handled, "跨租户不得命中其他租户的流程实例")

	// 租户 B 的任务未被动过
	count, err := client.ProcessTask.Query().Where(processtask.Status("assigned")).Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestBPMNApprovalBridge_DelegateUnboundBusinessFallsBack(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_delegate_none")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "dnone")
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.DelegateBusinessApprovalTask(context.Background(), tenantID, actorID, "ticket", 999, actorID+1)
	require.NoError(t, err, "未绑定流程的委派不得报错，调用方按旧审批链改派")
	assert.False(t, handled)
}

func TestBPMNApprovalBridge_NoActionableTaskFailsClosed(t *testing.T) {
	for _, state := range []string{"suspended", "completed", "noPendingTask"} {
		for _, action := range []string{"approve", "reject", "delegate"} {
			t.Run(state+"/"+action, func(t *testing.T) {
				client := newApprovalBridgeTestClient(t, "bridge_"+state+action)
				tenantID, actorID := setupBridgeTenantAndActor(t, client, state+action)
				instanceID, taskID := createBridgeProcessFixture(t, client, tenantID, state+action, "ticket:123", actorID)
				ctx := context.Background()
				if state == "noPendingTask" {
					require.NoError(t, client.ProcessTask.UpdateOneID(taskID).SetStatus("completed").Exec(ctx))
				} else {
					require.NoError(t, client.ProcessInstance.UpdateOneID(instanceID).SetStatus(state).Exec(ctx))
				}
				before, err := client.ProcessTask.Get(ctx, taskID)
				require.NoError(t, err)
				bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())
				for attempt := 0; attempt < 2; attempt++ {
					var handled bool
					if action == "delegate" {
						handled, err = bridge.DelegateBusinessApprovalTask(ctx, tenantID, actorID, "ticket", 123, actorID)
					} else {
						handled, err = bridge.CompleteBusinessApprovalTask(ctx, tenantID, actorID, "ticket", 123, action, "")
					}
					require.ErrorContains(t, err, "流程已绑定但当前没有可处理的审批待办")
					assert.False(t, handled)
				}
				after, err := client.ProcessTask.Get(ctx, taskID)
				require.NoError(t, err)
				assert.Equal(t, before.Status, after.Status)
				assert.Equal(t, before.Assignee, after.Assignee)
				count, err := client.ProcessApprovalDecision.Query().Count(ctx)
				require.NoError(t, err)
				assert.Zero(t, count)
			})
		}
	}
}

func TestBPMNApprovalBridge_DelegateReassignsTaskAndAllowsNewAssigneeToComplete(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_delegate_ok")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "dok")
	ctx := context.Background()
	delegatee, err := client.User.Create().
		SetUsername("bridge-delegatee-dok").
		SetEmail("bridge-delegatee-dok@example.com").
		SetName("Bridge Delegatee").
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	_, taskID := createBridgeProcessFixture(t, client, tenantID, "dok1", "ticket:456", actorID)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.DelegateBusinessApprovalTask(ctx, tenantID, actorID, "ticket", 456, delegatee.ID)
	require.NoError(t, err)
	assert.True(t, handled, "存在待办流程任务时应同步委派")

	// 任务应已重新指派给受托人。状态保持 assigned：delegated 会让任务在待办列表
	// 对受托人不可见，所以委托只换 assignee、不改状态。
	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "assigned", task.Status)
	assert.Equal(t, strconv.Itoa(delegatee.ID), task.Assignee)

	// 原审批人不再有权完成任务
	_, err = bridge.CompleteBusinessApprovalTask(ctx, tenantID, actorID, "ticket", 456, "approve", "")
	require.Error(t, err, "委派后原审批人不应再能完成任务")

	// 受托人可通过桥接完成委派后的任务。
	// 委派审计决策（action=delegate）与完成决策（action=approve）共用同一
	// process_task_id，因此该列不能有 UNIQUE(tenant_id, process_task_id)。
	handled, err = bridge.CompleteBusinessApprovalTask(ctx, tenantID, delegatee.ID, "ticket", 456, "approve", "代批同意")
	require.NoError(t, err)
	assert.True(t, handled)

	task, err = client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)

	// 委托与完成两条审计事实都应存在（不可再被唯一索引吞掉）
	decisions, err := client.ProcessApprovalDecision.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 2)
	actions := map[string]string{}
	for _, d := range decisions {
		actions[d.Action] = d.Decision
	}
	assert.Equal(t, "delegated", actions["delegate"])
	assert.Equal(t, "approved", actions["approve"])
}

// BPMN 节点未声明 allowDelegate 时，桥接委派必须 fail closed，
// 并把 TaskVariables 原样保留，不得静默重新指派待办任务。
func TestBPMNApprovalBridge_DelegateRejectedWhenNodeDisallowsDelegation(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_delegate_denied")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "ddeny")
	ctx := context.Background()
	delegatee, err := client.User.Create().
		SetUsername("bridge-delegatee-ddeny").
		SetEmail("bridge-delegatee-ddeny@example.com").
		SetName("Bridge Delegatee Denied").
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	_, taskID := createBridgeProcessFixtureWithDelegate(t, client, tenantID, "ddeny1", "ticket:457", actorID, false)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	_, err = bridge.DelegateBusinessApprovalTask(ctx, tenantID, actorID, "ticket", 457, delegatee.ID)
	require.Error(t, err, "节点不允许委托时不得委派")

	// 任务归属与状态未被修改
	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "assigned", task.Status)
	assert.Equal(t, strconv.Itoa(actorID), task.Assignee)
}

func TestBPMNApprovalBridge_DelegateUnauthorizedActorFailsClosed(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "bridge_delegate_unauth")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "dunauth")
	// 任务指派给其他人，actor 不是审批人/候选人
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "dunauth1", "ticket:456", actorID+1000)
	bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())

	handled, err := bridge.DelegateBusinessApprovalTask(context.Background(), tenantID, actorID, "ticket", 456, actorID)
	require.Error(t, err, "非任务审批人发起委派必须失败，防止越权改派")
	assert.False(t, handled)

	// 任务保持原状态
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	assert.Equal(t, "assigned", task.Status)
	assert.Equal(t, strconv.Itoa(actorID+1000), task.Assignee)
}

func TestBPMNApprovalBridge_BuiltinLifecycleClaim(t *testing.T) {
	for _, tc := range []struct{ domain, key, node string }{
		{"problem", "problem_management_flow", "Activity_Record"},
		{"change", "change_normal_flow", "Activity_Assessment"},
	} {
		t.Run(tc.domain, func(t *testing.T) {
			ctx := context.Background()
			client := newApprovalBridgeTestClient(t, "builtin_"+tc.domain)
			tenant, actor := setupBridgeTenantAndActor(t, client, tc.domain)
			id, taskID := createBridgeProcessFixture(t, client, tenant, "work", tc.domain+":1", actor)
			xml, err := bpmntemplates.FS().ReadFile("bpmn/" + tc.key + ".bpmn")
			require.NoError(t, err)
			instance := client.ProcessInstance.GetX(ctx, id)
			require.NoError(t, client.ProcessDefinition.UpdateOneID(instance.ProcessDefinitionID).SetKey(tc.key).SetBpmnXML(xml).Exec(ctx))
			require.NoError(t, client.ProcessInstance.UpdateOneID(id).SetProcessDefinitionKey(tc.key).SetCurrentActivityID(tc.node).Exec(ctx))
			require.NoError(t, client.ProcessTask.UpdateOneID(taskID).SetTaskDefinitionKey(tc.node).SetProcessDefinitionKey(tc.key).SetTaskName("作业").SetStatus("created").ClearAssignee().SetTaskVariables(map[string]interface{}{"assignmentReason": "requester_self_assignment_filtered", "assignmentSource": "none", "taskPurpose": ""}).Exec(ctx))
			bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())
			advance := func() error {
				tx, err := client.Tx(ctx)
				require.NoError(t, err)
				defer tx.Rollback()
				handled, err := bridge.AdvanceBusinessWorkflowWithClient(ctx, tx.Client(), tenant, actor, tc.domain, 1, nil, 1)
				if err != nil {
					return err
				}
				require.True(t, handled)
				return tx.Commit()
			}
			require.NoError(t, client.ProcessTask.UpdateOneID(taskID).SetCandidateUsers("999").Exec(ctx))
			require.Error(t, advance())
			require.NoError(t, client.ProcessTask.UpdateOneID(taskID).SetCandidateUsers("").Exec(ctx))
			require.NoError(t, advance())
			done := client.ProcessTask.GetX(ctx, taskID)
			require.Equal(t, "completed", done.Status)
			require.Equal(t, strconv.Itoa(actor), done.Assignee)
			require.Zero(t, client.ProcessApprovalDecision.Query().CountX(ctx))
		})
	}
}

// P0-3 职责分离审查结论（2026-12-24 裁决，取代此前的申请人 403 守卫）：
// claimBuiltinWork 的入口门禁（taskPurpose==""、节点白名单、内置 XML 比对）保证它
// 只认领非审批前置作业。两条不变量：
//  1. 发起人可借业务操作推进自己单据的前置作业 —— #408 已合并的业务必需路径，
//     GA E2E（创建者推进问题/变更）依赖它；拦这里会把创建者锁死在自己单据外。
//  2. 声明了 taskPurpose 的审批类任务被入口门禁排除，绝不被业务操作认领 ——
//     审批自审由各域 handler 独立拦截（change excludeUserID / service_request 403 /
//     knowledge 作者回避 / release 409），不依赖本函数。
func TestBPMNApprovalBridge_BuiltinClaimScope(t *testing.T) {
	for _, tc := range []struct{ domain, key, node string }{
		{"problem", "problem_management_flow", "Activity_Record"},
		{"change", "change_normal_flow", "Activity_Assessment"},
	} {
		t.Run(tc.domain, func(t *testing.T) {
			ctx := context.Background()
			client := newApprovalBridgeTestClient(t, "scope_"+tc.domain)
			tenant, requester := setupBridgeTenantAndActor(t, client, tc.domain)

			id, taskID := createBridgeProcessFixture(t, client, tenant, "scope", tc.domain+":1", requester)
			xml, err := bpmntemplates.FS().ReadFile("bpmn/" + tc.key + ".bpmn")
			require.NoError(t, err)
			instance := client.ProcessInstance.GetX(ctx, id)
			require.NoError(t, client.ProcessDefinition.UpdateOneID(instance.ProcessDefinitionID).SetKey(tc.key).SetBpmnXML(xml).Exec(ctx))
			// 与生产起流一致：problem/change 的 triggered_by 即创建人（申请人）。
			require.NoError(t, client.ProcessInstance.UpdateOneID(id).
				SetProcessDefinitionKey(tc.key).
				SetCurrentActivityID(tc.node).
				SetVariables(map[string]interface{}{
					"business_type": tc.domain,
					"business_id":   "1",
					"business_key":  tc.domain + ":1",
					"triggered_by":  strconv.Itoa(requester),
				}).
				Exec(ctx))
			require.NoError(t, client.ProcessTask.UpdateOneID(taskID).
				SetTaskDefinitionKey(tc.node).
				SetProcessDefinitionKey(tc.key).
				SetTaskName("作业").
				SetStatus("created").
				ClearAssignee().
				SetTaskVariables(map[string]interface{}{"assignmentReason": "requester_self_assignment_filtered", "assignmentSource": "none", "taskPurpose": ""}).
				Exec(ctx))

			bridge := NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())
			advance := func(actor int) error {
				tx, txErr := client.Tx(ctx)
				require.NoError(t, txErr)
				defer tx.Rollback()
				handled, advErr := bridge.AdvanceBusinessWorkflowWithClient(ctx, tx.Client(), tenant, actor, tc.domain, 1, nil, 1)
				if advErr != nil {
					return advErr
				}
				require.True(t, handled)
				return tx.Commit()
			}

			if tc.domain == "change" {
				// SubmitChange 首先走专用评估入口。用独立事务回滚，保留下面对通用入口的覆盖。
				tx, err := client.Tx(ctx)
				require.NoError(t, err)
				n, err := bridge.AdvanceBusinessWorkTaskWithClient(ctx, tx.Client(), tenant, requester, tc.domain, 1, nil)
				require.NoError(t, tx.Rollback())
				require.NoError(t, err)
				require.Equal(t, 1, n)
			}
			// 不变量 1：发起人（创建者）借业务操作推进前置作业必须成功 —— GA E2E 依赖。
			// 认领痕迹（assignmentSource=business_action）在随后的 CompleteTaskWithClient
			// 中被引擎按完成态重写，故只断言推进结果本身。
			require.NoError(t, advance(requester))
			done := client.ProcessTask.GetX(ctx, taskID)
			require.Equal(t, "completed", done.Status)
			require.Equal(t, strconv.Itoa(requester), done.Assignee)

			// 不变量 2：声明 taskPurpose 的审批类任务被 claimBuiltinWork 入口门禁排除，
			// 业务操作不得把它认领到任何人名下（审批自审由各域 handler 拦）。
			approvalTask, err := client.ProcessTask.Create().
				SetTaskID("APPROVE-SCOPE-" + tc.domain).
				SetProcessInstanceID(id).
				SetTaskDefinitionKey("Activity_Approve").
				SetProcessDefinitionKey(tc.key).
				SetTaskName("审批").
				SetStatus("created").
				SetTenantID(tenant).
				SetTaskVariables(map[string]interface{}{"assignmentReason": "requester_self_assignment_filtered", "assignmentSource": "none", "taskPurpose": "approval"}).
				Save(ctx)
			require.NoError(t, err)
			require.NoError(t, claimBuiltinWork(ctx, client, approvalTask, tc.domain, tenant, requester))
			fresh := client.ProcessTask.GetX(ctx, approvalTask.ID)
			require.Equal(t, "none", fresh.TaskVariables["assignmentSource"], "审批类任务不得被业务操作认领")
			require.Empty(t, fresh.Assignee)
			require.Equal(t, "created", fresh.Status)
		})
	}
}

func TestOrdinaryProblemWorker(t *testing.T) {
	ctx := context.Background()
	c := newApprovalBridgeTestClient(t, "ordinary-problem")
	tid, actor := setupBridgeTenantAndActor(t, c, "ordinary")
	item := c.Problem.Create().SetProblemNumber("PR-001").SetTitle("普通问题").SetCreatedBy(actor).SetTenantID(tid).SaveX(ctx)
	cmd := &ent.OperationalCommand{TenantID: tid, AggregateType: "problem", AggregateID: item.ID}
	trigger := &fakeWorkflowTrigger{}
	logger := zaptest.NewLogger(t).Sugar()
	h := NewWorkflowStartCommandHandler(c, trigger, nil, logger)
	require.NoError(t, h.Handle(ctx, cmd))
	const key = "problem_management_flow"
	createDeployedDefinition(t, ctx, c, tid, key)
	xml, err := bpmntemplates.FS().ReadFile("bpmn/" + key + ".bpmn")
	require.NoError(t, err)
	def := c.ProcessDefinition.Query().OnlyX(ctx)
	c.ProcessDefinition.UpdateOne(def).SetBpmnXML(xml).SetVersion("1.0.0").SetIsActive(true).SetIsLatest(true).ExecX(ctx)
	// Ent 测试库不包含生产迁移的部分唯一索引，补齐后才能验证重复初始化。
	tx, err := c.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, migration.GetMigrationSQL("013_enforce_active_process_binding_route_key"))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	bindings := NewProcessBindingService(c)
	require.NoError(t, bindings.InitDefaultBindings(ctx, tid))
	binding := c.ProcessBinding.Query().OnlyX(ctx)
	require.True(t, binding.IsDefault)
	require.NoError(t, h.Handle(ctx, cmd))
	require.Empty(t, trigger.reqs, "首次启动的默认问题绑定不能触发审批模板")
	require.NoError(t, bindings.InitDefaultBindings(ctx, tid))
	require.False(t, c.ProcessBinding.Query().OnlyX(ctx).IsDefault)
	require.NoError(t, h.Handle(ctx, cmd))
	require.Empty(t, trigger.reqs)
	c.ProcessBinding.UpdateOne(binding).SetPriority(0).SetOverrides(map[string]interface{}{}).ExecX(ctx)
	require.NoError(t, h.Handle(ctx, cmd))
	require.Empty(t, trigger.reqs)
	c.ProcessBinding.UpdateOne(binding).SetApprovalChainID("explicit").ExecX(ctx)
	bridge := NewBPMNApprovalBridge(c, logger)
	_, err = bridge.AdvanceBusinessWorkflowWithClient(ctx, c, tid, actor, "problem", item.ID, map[string]interface{}{"problemAction": "closed"}, 1)
	require.ErrorContains(t, err, "尚未启动")
	require.NoError(t, h.Handle(ctx, cmd))
	require.Len(t, trigger.reqs, 1)
	c.ProcessBinding.UpdateOne(binding).SetApprovalChainID("").ExecX(ctx)
	c.ProcessDefinition.UpdateOne(def).SetBpmnXML([]byte("<definitions/>")).ExecX(ctx)
	require.NoError(t, h.Handle(ctx, cmd))
	require.Len(t, trigger.reqs, 2)
	c.Problem.UpdateOne(item).SetStatus("closed").ExecX(ctx)
	require.NoError(t, h.Handle(ctx, cmd))
	require.Len(t, trigger.reqs, 2)
}
