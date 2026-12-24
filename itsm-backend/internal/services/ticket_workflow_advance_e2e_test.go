package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"bytes"
	"github.com/gin-gonic/gin"
	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	ticketHandler "itsm-backend/handlers/ticket"
	"itsm-backend/middleware"
	repoTicket "itsm-backend/repository/ticket"
	"itsm-backend/service/bpmn"
	"net/http"
	"net/http/httptest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// 两个节点的最小流程：起流停在「任务分配」，完成一次作业待办后到「工单处理」。
// 与内置 ticket_general_flow 的前两段同构，避免把模板细节编进测试断言。
const ticketWorkflowAdvanceXML = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/bpmn/20100524/MODEL" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="ticket_advance_e2e" name="Ticket Advance E2E" isExecutable="true">
    <bpmn:startEvent id="start" name="工单创建"/>
    <bpmn:userTask id="assign" name="任务分配"/>
    <bpmn:userTask id="handle" name="工单处理"/>
    <bpmn:endEvent id="end" name="工单关闭"/>
    <bpmn:sequenceFlow id="flow_start" sourceRef="start" targetRef="assign"/>
    <bpmn:sequenceFlow id="flow_handle" sourceRef="assign" targetRef="handle"/>
    <bpmn:sequenceFlow id="flow_end" sourceRef="handle" targetRef="end"/>
  </bpmn:process>
</bpmn:definitions>`

// 审批节点版本：用于证明生命周期动作绝不代签审批。
const ticketWorkflowApprovalNodeXML = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/bpmn/20100524/MODEL" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="ticket_approval_node_e2e" name="Ticket Approval Node E2E" isExecutable="true">
    <bpmn:startEvent id="start" name="工单创建"/>
    <bpmn:userTask id="approve" name="工单审批"/>
    <bpmn:endEvent id="end" name="工单关闭"/>
    <bpmn:sequenceFlow id="flow_start" sourceRef="start" targetRef="approve"/>
    <bpmn:sequenceFlow id="flow_end" sourceRef="approve" targetRef="end"/>
  </bpmn:process>
</bpmn:definitions>`

type ticketWorkflowAdvanceFixture struct {
	client      *ent.Client
	ctx         context.Context
	actorCtx    context.Context
	logger      *zap.SugaredLogger
	tenantID    int
	actorID     int
	engine      *CustomProcessEngine
	workflowSvc *TicketWorkflowService
}

func newTicketWorkflowAdvanceFixture(t *testing.T) *ticketWorkflowAdvanceFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3", testDSN())
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant, err := client.Tenant.Create().SetName("工单流程推进 E2E").SetCode("ticket-advance-e2e").
		SetDomain("advance.e2e").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	actor, err := client.User.Create().SetUsername("ticket_advance_actor").
		SetEmail("advance@example.com").SetName("处理人").SetPasswordHash("hash").
		SetRole("technician").SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	deployment, err := client.ProcessDeployment.Create().SetDeploymentID("dep-ticket-advance-e2e").
		SetDeploymentName("Ticket Advance E2E").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	for key, xml := range map[string][]byte{
		"ticket_advance_e2e":       []byte(ticketWorkflowAdvanceXML),
		"ticket_approval_node_e2e": []byte(ticketWorkflowApprovalNodeXML),
	} {
		_, err := client.ProcessDefinition.Create().SetKey(key).SetName(key).
			SetBpmnXML(xml).SetDeploymentID(deployment.ID).SetTenantID(tenant.ID).
			SetIsActive(true).SetIsLatest(true).Save(ctx)
		require.NoError(t, err)
	}

	engine := NewCustomProcessEngine(client, logger).(*CustomProcessEngine)
	workflowCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant.ID)
	workflowCtx = context.WithValue(workflowCtx, bpmn.BPMNUserIDContextKey, actor.ID)

	return &ticketWorkflowAdvanceFixture{
		client: client, ctx: ctx, logger: logger, tenantID: tenant.ID, actorID: actor.ID,
		engine: engine, workflowSvc: NewTicketWorkflowService(client, logger),
		actorCtx: workflowCtx,
	}
}

// actorCtx 是带 BPMN 租户/操作人身份的上下文，起流时用它，保证任务归属与
// 后续业务动作的操作人一致（否则引擎会按 assignee 拒绝，测试变成假绿）。
func (f *ticketWorkflowAdvanceFixture) actorCtxValue() context.Context { return f.actorCtx }

func (f *ticketWorkflowAdvanceFixture) createTicket(t *testing.T, number string) *ent.Ticket {
	t.Helper()
	tk, err := f.client.Ticket.Create().SetTitle("流程推进回归锁").SetDescription("工单状态与流程节点必须原子一致").
		SetStatus("new").SetType("incident").SetPriority("medium").SetTicketNumber(number).
		SetRequesterID(f.actorID).SetTenantID(f.tenantID).SetVersion(1).Save(f.ctx)
	require.NoError(t, err)
	return tk
}

func (f *ticketWorkflowAdvanceFixture) startProcess(t *testing.T, key string, ticketID int) *ent.ProcessInstance {
	t.Helper()
	instance, err := f.engine.StartProcess(f.actorCtxValue(), key, fmt.Sprintf("ticket:%d", ticketID),
		map[string]interface{}{"business_id": ticketID, "ticket_id": ticketID})
	require.NoError(t, err)
	return instance
}

func (f *ticketWorkflowAdvanceFixture) instanceFor(t *testing.T, ticketID int) *ent.ProcessInstance {
	t.Helper()
	instance, err := f.client.ProcessInstance.Query().
		Where(processinstance.TenantIDEQ(f.tenantID), processinstance.BusinessKeyEQ(fmt.Sprintf("ticket:%d", ticketID))).
		Only(f.ctx)
	require.NoError(t, err)
	return instance
}

// TestAcceptTicketAdvancesBPMNInSameTransaction 是 P0 的回归锁：
// 旧实现只改 tickets 表，流程实例永远停在「任务分配」（QA 实测 #8 悬挂）。
// 断言必须同时命中「工单状态」与「流程节点」，缺一半都会让老代码通过。
func TestAcceptTicketAdvancesBPMNInSameTransaction(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-1")
	instance := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	// StartProcess 返回的实例对象仍是创建时的 startEvent 节点，流程推进只落库；
	// 前置基线必须从数据库读，否则断言的是引擎实现细节而非流程状态。
	persisted := f.instanceFor(t, tk.ID)
	require.Equal(t, "assign", persisted.CurrentActivityID, "起流后必须停在任务分配节点")

	err := f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID)
	require.NoError(t, err)

	updatedTicket, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", updatedTicket.Status, "业务状态必须推进")

	updatedInstance, err := f.client.ProcessInstance.Get(f.ctx, instance.ID)
	require.NoError(t, err)
	assert.Equal(t, "handle", updatedInstance.CurrentActivityID, "流程节点必须同时推进")

	finished, err := f.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(instance.ID), processtask.TaskDefinitionKeyEQ("assign")).Only(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, "completed", finished.Status, "当前作业待办必须被真实完成")
}

// TestAcceptTicketRefusesToSignApprovalNode 证明桥接绝不代签审批：
// 停在「工单审批」时接单必须 409，且工单与流程都原样回滚。
func TestAcceptTicketRefusesToSignApprovalNode(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-2")
	instance := f.startProcess(t, "ticket_approval_node_e2e", tk.ID)
	// StartProcess 返回的是创建时的内存对象（CurrentActivityID 仍是 startEvent.ID），
	// 流程推进只落库、不回写该对象；回归锁以数据库里的审批待办为事实源，
	// 不把「引擎是否刷新返回对象」这种实现细节编进断言。
	approvalTask, err := f.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(instance.ID), processtask.TaskDefinitionKeyEQ("approve")).Only(f.ctx)
	require.NoError(t, err, "起流必须停在审批节点并生成审批待办")
	require.NotEqual(t, "completed", approvalTask.Status)

	err = f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID)
	require.Error(t, err)
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr), "必须是可行动的 409，不能被兜底成 500")
	assert.Equal(t, common.ConflictCode, bizErr.Code)

	unchangedTicket, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "new", unchangedTicket.Status, "业务写入必须随事务回滚")
	pending, err := f.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(instance.ID), processtask.TaskDefinitionKeyEQ("approve")).Only(f.ctx)
	require.NoError(t, err)
	assert.NotEqual(t, "completed", pending.Status, "审批待办不允许被生命周期动作消费")
}

// TestAcceptTicketWithoutBoundWorkflowKeepsLegacyBehaviour 保护存量工单：
// 从未绑定流程（旧数据 / 未配置租户）时仍可照常接单，不能因为桥接而 4xx。
func TestAcceptTicketWithoutBoundWorkflowKeepsLegacyBehaviour(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-3")

	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))
	updated, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", updated.Status)
}

// assignTaskTo 把起流后待办改成指定的归属形态，用于验证桥接的安全边界。
func (f *ticketWorkflowAdvanceFixture) assignTaskTo(t *testing.T, instanceID int, assignee string, source string) {
	t.Helper()
	task, err := f.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceIDEQ(instanceID), processtask.TaskDefinitionKeyEQ("assign")).Only(f.ctx)
	require.NoError(t, err)
	vars := map[string]interface{}{}
	for k, v := range task.TaskVariables {
		vars[k] = v
	}
	vars["assignmentSource"] = source
	_, err = task.Update().SetAssignee(assignee).SetTaskVariables(vars).Save(f.ctx)
	require.NoError(t, err)
}

// TestAcceptTicketHonoursTriggeredByFallback 模拟生产起流形态：引擎把 triggered_by
// （创建人）回落成 assignee，接单人是另一名技术员。业务域已完成资格校验，
// 受控信任标记应放行，工单与流程一同推进（否则生产里接单恒 403）。
func TestAcceptTicketHonoursTriggeredByFallback(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-4")
	instance := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	creator, err := f.client.User.Create().SetUsername("ticket_advance_creator").
		SetEmail("creator@example.com").SetName("创建人").SetPasswordHash("hash").
		SetRole("end_user").SetActive(true).SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)
	f.assignTaskTo(t, instance.ID, strconv.Itoa(creator.ID), "triggered_by")

	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))
	updated, err := f.client.ProcessInstance.Get(f.ctx, instance.ID)
	require.NoError(t, err)
	assert.Equal(t, "handle", updated.CurrentActivityID)
}

func TestAcceptTicketHonoursRequesterFallback(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-REQUESTER")
	requester, err := f.client.User.Create().SetUsername("ticket_advance_requester").
		SetEmail("requester@example.com").SetName("申请人").SetPasswordHash("hash").
		SetRole("end_user").SetActive(true).SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)
	_, err = tk.Update().SetRequesterID(requester.ID).Save(f.ctx)
	require.NoError(t, err)
	instance := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	f.assignTaskTo(t, instance.ID, strconv.Itoa(requester.ID), "requester_id")

	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))
	updated, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", updated.Status)
	assert.Equal(t, f.actorID, updated.AssigneeID)
	active, err := f.client.ProcessInstance.Get(f.ctx, instance.ID)
	require.NoError(t, err)
	assert.Equal(t, "handle", active.CurrentActivityID)
}

// TestAcceptTicketDoesNotOverrideClaimedTask 被他人主动认领的任务仍严格校验归属：
// 新增的「未指派」兜底不得扩大成「任何任务都能推进」。
func TestAcceptTicketDoesNotOverrideClaimedTask(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-ADVANCE-5")
	instance := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	other, err := f.client.User.Create().SetUsername("ticket_advance_other").
		SetEmail("other@example.com").SetName("其他处理人").SetPasswordHash("hash").
		SetRole("technician").SetActive(true).SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)
	f.assignTaskTo(t, instance.ID, strconv.Itoa(other.ID), "claimed")

	err = f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID)
	require.Error(t, err)
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr), "必须是可行动的 403")
	assert.Equal(t, common.ForbiddenErrorCode, bizErr.Code)

	unchanged, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "new", unchanged.Status, "桥接失败时业务写入必须整体回滚")
}

func TestTicketSuspensionStopsWorkUntilResume(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-SUSPEND")
	i := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	accept := func() error {
		return f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID)
	}
	resolve := func() error {
		return f.workflowSvc.ResolveTicket(f.ctx, &dto.ResolveTicketRequest{TicketID: tk.ID, Resolution: "设备已恢复"}, f.actorID, f.tenantID)
	}
	for _, act := range []func() error{accept, resolve} {
		require.NoError(t, f.engine.SuspendProcess(f.actorCtx, i.ProcessInstanceID, "等待维护窗口"))
		before := f.client.Ticket.GetX(f.ctx, tk.ID)
		tasks := f.client.ProcessTask.Query().CountX(f.ctx)
		records := f.client.TicketWorkflowRecord.Query().CountX(f.ctx)
		require.ErrorContains(t, act(), "挂起")
		after := f.client.Ticket.GetX(f.ctx, tk.ID)
		require.Equal(t, before.String(), after.String())
		require.Equal(t, tasks, f.client.ProcessTask.Query().CountX(f.ctx))
		require.Equal(t, records, f.client.TicketWorkflowRecord.Query().CountX(f.ctx))
		state, err := f.workflowSvc.GetTicketWorkflowStateV2(f.ctx, tk.ID, f.actorID, f.tenantID)
		require.NoError(t, err)
		require.False(t, state.CanAccept || state.CanResolve || state.CanApprove)
		require.NotContains(t, state.AvailableActions, dto.WorkflowActionAccept)
		require.NotContains(t, state.AvailableActions, dto.WorkflowActionResolve)
		require.NoError(t, f.engine.ResumeProcess(f.actorCtx, i.ProcessInstanceID))
		require.NoError(t, act())
	}
}

func TestTicketSuspensionTerminalAndInvalidReferences(t *testing.T) {
	for _, status := range []string{"completed", "terminated", "invalid"} {
		t.Run(status, func(t *testing.T) {
			client := newApprovalBridgeTestClient(t, "terminal_"+status)
			tenantID, actorID := setupBridgeTenantAndActor(t, client, status)
			tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, status)
			id, taskID := createBridgeProcessFixture(t, client, tenantID, status, fmt.Sprintf("ticket:%d", tk.ID), actorID)
			ctx := context.Background()
			require.NoError(t, client.ProcessInstance.UpdateOneID(id).SetStatus(status).Exec(ctx))
			svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
			req := &dto.ApproveTicketRequest{TicketID: tk.ID, ApprovalID: approval.ID, Action: "approve"}
			require.Error(t, svc.ApproveTicket(ctx, req, actorID, tenantID+1))
			before := client.ProcessTask.GetX(ctx, taskID).String()
			require.Error(t, svc.ApproveTicket(ctx, req, actorID, tenantID))
			require.Equal(t, before, client.ProcessTask.GetX(ctx, taskID).String())
			require.Equal(t, "pending", client.TicketApproval.GetX(ctx, approval.ID).Status)
			require.Zero(t, client.ProcessApprovalDecision.Query().CountX(ctx))
		})
	}
}

// Hold a real suspension uncommitted. The ticket writer must queue on the
// instance row, then observe the committed suspension before any business write.
func TestTicketSuspensionPostgres(t *testing.T) {
	for _, action := range []string{"accept", "approve"} {
		t.Run(action, func(t *testing.T) {
			ctx, client := newCILinkPostgresSchema(t)
			tenantID, actorID := setupBridgeTenantAndActor(t, client, "race")
			log := zaptest.NewLogger(t).Sugar()
			svc := NewTicketWorkflowService(client, log)
			var tk *ent.Ticket
			var run func() error
			var instanceID int
			if action == "approve" {
				var approval *ent.TicketApproval
				tk, approval = createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "race")
				instanceID, _ = createBridgeProcessFixture(t, client, tenantID, "race", fmt.Sprintf("ticket:%d", tk.ID), actorID)
				run = func() error {
					return svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{TicketID: tk.ID, ApprovalID: approval.ID, Action: "approve"}, actorID, tenantID)
				}
			} else {
				f := ticketWorkflowAdvanceFixture{ctx: ctx, client: client, tenantID: tenantID, actorID: actorID}
				tk = f.createTicket(t, "TKT-RACE")
				instanceID, _ = createBridgeProcessFixture(t, client, tenantID, "race", fmt.Sprintf("ticket:%d", tk.ID), actorID)
				run = func() error {
					return svc.AcceptTicket(ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, actorID, tenantID)
				}
			}
			require.NoError(t, client.ProcessInstance.UpdateOneID(instanceID).SetCurrentActivityID("Approval_1").Exec(ctx))
			before := client.Ticket.GetX(ctx, tk.ID)
			task := client.ProcessTask.Query().OnlyX(ctx)
			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			defer tx.Rollback()
			actorCtx := context.WithValue(context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID), bpmn.BPMNUserIDContextKey, actorID)
			engine := NewCustomProcessEngine(tx.Client(), log).(*CustomProcessEngine)
			require.NoError(t, engine.SuspendProcess(actorCtx, fmt.Sprint(instanceID), "等待维护"))
			db, err := sql.Open("postgres", os.Getenv("ITSM_CI_LINK_TEST_DSN"))
			require.NoError(t, err)
			defer db.Close()
			done := make(chan error, 1)
			go func() { done <- run() }()
			require.Eventually(t, func() bool {
				var blocked bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query ILIKE '%process_instances%FOR UPDATE%')`).Scan(&blocked)
				return err == nil && blocked
			}, 10*time.Second, 25*time.Millisecond)
			require.NoError(t, tx.Commit())
			require.ErrorContains(t, <-done, "挂起")
			require.Equal(t, before.String(), client.Ticket.GetX(ctx, tk.ID).String())
			require.Equal(t, task.String(), client.ProcessTask.Query().OnlyX(ctx).String())
			require.Zero(t, client.TicketWorkflowRecord.Query().CountX(ctx))
			require.Zero(t, client.ProcessApprovalDecision.Query().CountX(ctx))
			if action == "approve" {
				require.Equal(t, "pending", client.TicketApproval.Query().OnlyX(ctx).Status)
			}
		})
	}
}

// TestTicketSuspensionRestPostgres 用真实 HTTP + 真实 PostgreSQL 复现「流程已挂起但
// REST 写路径仍可推进工单」。修复前这些请求返回 200 并把工单状态改掉；修复后必须
// 409 且七不变（状态/版本/责任人/SLA/流转记录/成功审计/流程任务）。
//
// 走完整链路：httptest HTTP → gin 路由 → handlers/ticket.Handler → Service →
// handlers/ticket.EntRepository → repository/ticket.EntRepository → PostgreSQL。
func TestTicketSuspensionRestPostgres(t *testing.T) {
	ctx, client := newCILinkPostgresSchema(t)
	logger := zaptest.NewLogger(t).Sugar()
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "susp-rest")
	otherTenantID, otherActorID := setupBridgeTenantAndActor(t, client, "susp-rest-b")

	newCase := func(t *testing.T, tag string, status string) (*ent.Ticket, int) {
		t.Helper()
		tk, err := client.Ticket.Create().SetTitle("挂起 REST 回归 " + tag).
			SetDescription("流程挂起期间不得推进工单").SetStatus(status).
			SetType("incident").SetPriority("medium").SetTicketNumber("TKT-SUSP-REST-" + tag).
			SetRequesterID(actorID).SetTenantID(tenantID).SetVersion(1).Save(ctx)
		require.NoError(t, err)
		instanceID, _ := createBridgeProcessFixture(t, client, tenantID, "susp-rest-"+tag,
			fmt.Sprintf("ticket:%d", tk.ID), actorID)
		require.NoError(t, client.ProcessInstance.UpdateOneID(instanceID).
			SetStatus("suspended").SetSuspendedReason("等待维护窗口").Exec(ctx))
		return tk, instanceID
	}

	// 七不变快照：工单整行 + 流程待办整行 + SLA/流转记录/审计计数。
	type snapshot struct {
		ticket, task, sla, records, audits string
	}
	snap := func(t *testing.T, tk *ent.Ticket) snapshot {
		t.Helper()
		cur := client.Ticket.GetX(ctx, tk.ID)
		tasks := client.ProcessTask.Query().AllX(ctx)
		taskStr := ""
		for _, task := range tasks {
			taskStr += task.String() + "\n"
		}
		slas := client.SLAState.Query().AllX(ctx)
		slaStr := ""
		for _, s := range slas {
			slaStr += s.String() + "\n"
		}
		return snapshot{
			ticket:  cur.String(),
			task:    taskStr,
			sla:     slaStr,
			records: fmt.Sprint(client.TicketWorkflowRecord.Query().CountX(ctx)),
			audits:  fmt.Sprint(client.AuditLog.Query().CountX(ctx)),
		}
	}

	newRouter := func(tenant, actor int) *gin.Engine {
		gin.SetMode(gin.TestMode)
		repoImpl := repoTicket.NewEntRepository(client, logger)
		ticketRepo := ticketHandler.NewEntRepository(repoImpl, client)
		svc := ticketHandler.NewService(ticketRepo, nil, nil, logger)
		h := ticketHandler.NewHandler(svc)
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant})
			c.Set("tenant_id", tenant)
			c.Set("user_id", actor)
			c.Set("role", "admin")
			c.Next()
		})
		r.POST("/api/v1/tickets/:id/resolve", h.ResolveTicket)
		r.POST("/api/v1/tickets/:id/close", h.CloseTicket)
		r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)
		return r
	}

	do := func(t *testing.T, r *gin.Engine, method, path string, body map[string]interface{}) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	assertRejected := func(t *testing.T, w *httptest.ResponseRecorder, tag string) {
		t.Helper()
		var resp common.Response
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.NotEqual(t, common.SuccessCode, resp.Code,
			"%s 挂起期间必须拒绝，实际 code=%d body=%s", tag, resp.Code, w.Body.String())
		require.Equal(t, http.StatusConflict, w.Code, "%s 应返回 409，实际 %d body=%s", tag, w.Code, w.Body.String())
	}

	for _, tc := range []struct {
		tag, status, method, path string
		body                      map[string]interface{}
	}{
		{"resolve", "in_progress", http.MethodPost, "/api/v1/tickets/%d/resolve", map[string]interface{}{"resolution": "挂起期间不得解决"}},
		{"close", "resolved", http.MethodPost, "/api/v1/tickets/%d/close", map[string]interface{}{"closeReason": "挂起期间不得关闭"}},
		{"put_status", "in_progress", http.MethodPut, "/api/v1/tickets/%d/status", map[string]interface{}{"status": "resolved"}},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			tk, instanceID := newCase(t, tc.tag, tc.status)
			before := snap(t, tk)
			r := newRouter(tenantID, actorID)
			w := do(t, r, tc.method, fmt.Sprintf(tc.path, tk.ID), tc.body)
			assertRejected(t, w, tc.tag)
			require.Equal(t, before, snap(t, tk), "%s 挂起期间七不变被破坏", tc.tag)

			// 跨租户：别的租户的操作者即便带上合法上下文，也不得改动本租户工单。
			wCross := do(t, newRouter(otherTenantID, otherActorID), tc.method,
				fmt.Sprintf(tc.path, tk.ID), tc.body)
			require.Equal(t, before, snap(t, tk), "%s 跨租户请求产生副作用", tc.tag)
			require.NotEqual(t, common.SuccessCode, mustResponseCode(t, wCross))

			// 恢复后同样的业务动作必须成功（证明拒绝来自挂起而非其他守卫）。
			require.NoError(t, client.ProcessInstance.UpdateOneID(instanceID).SetStatus("running").Exec(ctx))
			wAfter := do(t, r, tc.method, fmt.Sprintf(tc.path, tk.ID), tc.body)
			require.Equal(t, common.SuccessCode, mustResponseCode(t, wAfter),
				"%s 恢复后应成功，body=%s", tc.tag, wAfter.Body.String())
			require.NotEqual(t, before.ticket, client.Ticket.GetX(ctx, tk.ID).String(),
				"%s 恢复后工单状态应真的改变", tc.tag)
		})
	}
}

func mustResponseCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var resp common.Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp.Code
}

// TestTicketSuspensionRestPostgresConcurrent 真实 PG 并发挂起：挂起更新先持有未提交的
// 实例行锁，REST 写路径必须排在同一行锁之后，再观察到已提交的挂起态并拒绝。
// 与 TestTicketSuspensionPostgres 同一判据（pg_stat_activity 观测到 Lock 等待）。
func TestTicketSuspensionRestPostgresConcurrent(t *testing.T) {
	ctx, client := newCILinkPostgresSchema(t)
	logger := zaptest.NewLogger(t).Sugar()
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "susp-rest-conc")

	tk, err := client.Ticket.Create().SetTitle("挂起 REST 并发回归").
		SetDescription("挂起与业务写必须串行").SetStatus("in_progress").
		SetType("incident").SetPriority("medium").SetTicketNumber("TKT-SUSP-REST-CONC").
		SetRequesterID(actorID).SetTenantID(tenantID).SetVersion(1).Save(ctx)
	require.NoError(t, err)
	instanceID, taskID := createBridgeProcessFixture(t, client, tenantID, "susp-rest-conc",
		fmt.Sprintf("ticket:%d", tk.ID), actorID)

	repoImpl := repoTicket.NewEntRepository(client, logger)
	ticketRepo := ticketHandler.NewEntRepository(repoImpl, client)
	svc := ticketHandler.NewService(ticketRepo, nil, nil, logger)
	h := ticketHandler.NewHandler(svc)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		c.Set("user_id", actorID)
		c.Set("role", "admin")
		c.Next()
	})
	r.POST("/api/v1/tickets/:id/resolve", h.ResolveTicket)

	before := client.Ticket.GetX(ctx, tk.ID)
	taskBefore := client.ProcessTask.GetX(ctx, taskID).String()

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer tx.Rollback()
	actorCtx := context.WithValue(context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID), bpmn.BPMNUserIDContextKey, actorID)
	engine := NewCustomProcessEngine(tx.Client(), logger).(*CustomProcessEngine)
	require.NoError(t, engine.SuspendProcess(actorCtx, fmt.Sprint(instanceID), "并发挂起"))

	db, err := sql.Open("postgres", os.Getenv("ITSM_CI_LINK_TEST_DSN"))
	require.NoError(t, err)
	defer db.Close()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(map[string]interface{}{"resolution": "并发写"})
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/resolve", tk.ID), &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		done <- w
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query ILIKE '%process_instances%FOR UPDATE%')`).Scan(&blocked)
		return err == nil && blocked
	}, 10*time.Second, 25*time.Millisecond, "REST 写路径必须在实例行锁上排队")
	require.NoError(t, tx.Commit())
	w := <-done
	require.Equal(t, http.StatusConflict, w.Code, "提交挂起后 REST 写必须被拒绝，body=%s", w.Body.String())
	require.Equal(t, before.String(), client.Ticket.GetX(ctx, tk.ID).String())
	require.Equal(t, taskBefore, client.ProcessTask.GetX(ctx, taskID).String())
	require.Zero(t, client.TicketWorkflowRecord.Query().CountX(ctx))
}
