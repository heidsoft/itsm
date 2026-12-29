package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/release"
	"itsm-backend/internal/commandbus"
	"itsm-backend/repository/ticket"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// workflow.start 消费侧的工单选路契约：payload 里的流程 Key 来自
// 「请求 > 工单类型 > 工单分类」，分类绑定现在会真的出现在 payload 中；
// 一旦它指向本租户不存在或已停用的流程定义，命令必须回落到绑定表/内置兜底并继续，
// 而不是反复重试把工单流程卡死。

func newTicketRouteFixture(t *testing.T) (*ent.Client, context.Context, int, int) {
	t.Helper()
	client, ctx := setupChangeWorkflowTest(t)
	tenant, err := createRouteTestTenant(ctx, client, fmt.Sprintf("ticket-%d", nextRouteTestSeq()))
	require.NoError(t, err)
	// 生产基线：内置模板由 BPMNTemplateService 在每个 active 租户部署，
	// ticket_general_flow 必然存在。fixture 若不造它，测的就不是真实环境。
	deployTicketDefinition(t, client, ctx, tenant.ID, "ticket_general_flow")
	return client, ctx, tenant.ID, createRouteUser(t, client, ctx, tenant.ID)
}

// createRouteUser tickets.requester_id 有外键约束，测试必须落一个真实用户。
func createRouteUser(t *testing.T, client *ent.Client, ctx context.Context, tenantID int) int {
	t.Helper()
	seq := nextRouteTestSeq()
	u, err := client.User.Create().
		SetUsername(fmt.Sprintf("route_req_%d", seq)).
		SetEmail(fmt.Sprintf("route-%d@example.com", seq)).
		SetName("Route Requester").SetPasswordHash("hash").
		SetRole("end_user").SetActive(true).SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	return u.ID
}

func createTicketForRouteTest(t *testing.T, client *ent.Client, ctx context.Context, tenantID, requesterID int, priority string) *ent.Ticket {
	t.Helper()
	seq := nextRouteTestSeq()
	tkt, err := client.Ticket.Create().
		SetTicketNumber(fmt.Sprintf("TKT-ROUTE-%d", seq)).
		SetTitle(fmt.Sprintf("路由契约测试工单 %d", seq)).
		SetDescription("ticket routing contract").
		SetType("incident").
		SetPriority(priority).
		SetStatus("new").
		SetRequesterID(requesterID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return tkt
}

func createTicketRouteCommand(t *testing.T, client *ent.Client, ctx context.Context, ticketID, tenantID int, payload map[string]interface{}) *ent.OperationalCommand {
	t.Helper()
	cmd, err := client.OperationalCommand.Create().
		SetTenantID(tenantID).
		SetCommandType(commandbus.CommandStartBPMN).
		SetAggregateType("ticket").
		SetAggregateID(ticketID).
		SetIdempotencyKey(fmt.Sprintf("ticket:%d:workflow:start:test", ticketID)).
		SetPayload(payload).
		SetStatus(commandbus.StatusPending).
		Save(ctx)
	require.NoError(t, err)
	return cmd
}

// deployTicketDefinition 部署流程定义并返回它，便于用例再把 is_active 关掉。
func deployTicketDefinition(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, key string) *ent.ProcessDefinition {
	t.Helper()
	return deployTicketDefinitionWithCategory(t, client, ctx, tenantID, key, "")
}

// deployTicketDefinitionWithCategory 部署带 domain category 的定义，用于验证跨域绑定拦截。
func deployTicketDefinitionWithCategory(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, key, category string) *ent.ProcessDefinition {
	t.Helper()
	dep, err := client.ProcessDeployment.Create().
		SetDeploymentID(fmt.Sprintf("dep-ticket-%s-%d", key, tenantID)).
		SetDeploymentName("deploy " + key).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	create := client.ProcessDefinition.Create().
		SetKey(key).SetName("流程 " + key).SetBpmnXML([]byte("<definitions/>")).
		SetDeploymentID(dep.ID).SetTenantID(tenantID)
	if category != "" {
		create = create.SetCategory(category)
	}
	def, err := create.Save(ctx)
	require.NoError(t, err)
	return def
}

func addTicketBinding(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, key string) {
	t.Helper()
	_, err := client.ProcessBinding.Create().
		SetBusinessType("ticket").
		SetBusinessSubType("incident").
		SetProcessDefinitionKey(key).
		SetPriority(10).
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
}

func TestWorkflowStart_TicketRouting(t *testing.T) {
	tests := []struct {
		name        string
		priority    string
		payloadKey  string
		deployKey   bool
		disableKey  bool
		routeKey    string
		deployRoute bool
		extraDeploy []string
		wantKey     string
	}{
		{
			name: "分类绑定的流程已部署_按绑定启动", priority: "medium",
			payloadKey: "cat_bound_flow", deployKey: true,
			wantKey: "cat_bound_flow",
		},
		{
			name: "绑定的流程未部署_回退内置并继续", priority: "medium",
			payloadKey: "ghost_ticket_flow",
			wantKey:    "ticket_general_flow",
		},
		{
			name: "绑定的流程已停用_回退内置", priority: "medium",
			payloadKey: "inactive_ticket_flow", deployKey: true, disableKey: true,
			wantKey: "ticket_general_flow",
		},
		{
			name: "绑定失效但路由表命中已部署流程_用路由表", priority: "medium",
			payloadKey: "ghost_ticket_flow", routeKey: "routed_ticket_flow", deployRoute: true,
			wantKey: "routed_ticket_flow",
		},
		{
			name: "无绑定_高优先级走内置加急流程", priority: "high",
			extraDeploy: []string{"ticket_urgent_flow"},
			wantKey:     "ticket_urgent_flow",
		},
		{
			// 2026-10-24 生产实测：ProcessResolver.ResolveWithPriority 对 high/urgent
			// 兜底返回 ticket_urgent_flow，而内置模板里从来没有这个 key。若不回退，
			// workflow.start 重试 8 次进 dead_letter，工单永远没有流程实例。
			name: "无绑定_高优先级但加急流程未部署_回退通用流程", priority: "high",
			wantKey: "ticket_general_flow",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, ctx, tenantID, requesterID := newTicketRouteFixture(t)

			for _, key := range tc.extraDeploy {
				deployTicketDefinition(t, client, ctx, tenantID, key)
			}
			if tc.deployKey {
				def := deployTicketDefinition(t, client, ctx, tenantID, tc.payloadKey)
				if tc.disableKey {
					_, err := client.ProcessDefinition.UpdateOneID(def.ID).SetIsActive(false).Save(ctx)
					require.NoError(t, err)
				}
			}
			if tc.deployRoute {
				deployTicketDefinition(t, client, ctx, tenantID, tc.routeKey)
			}
			if tc.routeKey != "" {
				addTicketBinding(t, client, ctx, tenantID, tc.routeKey)
			}

			tkt := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, tc.priority)
			payload := map[string]interface{}{"businessType": "ticket", "businessId": tkt.ID}
			if tc.payloadKey != "" {
				payload["workflowDefinitionKey"] = tc.payloadKey
			}
			cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantID, payload)

			trigger := &fakeWorkflowTrigger{}
			handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())

			require.NoError(t, handler.Handle(ctx, cmd))
			require.Len(t, trigger.reqs, 1)
			assert.Equal(t, tc.wantKey, trigger.reqs[0].ProcessDefinitionKey)
			assert.Equal(t, dto.BusinessTypeTicket, trigger.reqs[0].BusinessType)
			assert.Equal(t, tenantID, trigger.reqs[0].TenantID)
		})
	}
}

// TestWorkflowStart_TicketRouting_RejectsOtherDomainFlow 指向别的域流程的绑定必须回退：
// incident_emergency_flow 的 incident_task 按 incident_id 写库，工单聚合拿不到该变量，
// 8 次重试后进死信（2026-10-31 本地 prod 栈实测：ticket→incident_emergency_flow）。
func TestWorkflowStart_TicketRouting_RejectsOtherDomainFlow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		viaBinding bool
	}{
		{"类型绑定指向事件流程", true},
		{"payload 显式指定事件流程", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
			deployTicketDefinitionWithCategory(t, client, ctx, tenantID, "incident_emergency_flow", "incident")

			tkt := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
			payload := map[string]interface{}{"businessType": "ticket", "businessId": tkt.ID}
			if tc.viaBinding {
				addTicketBinding(t, client, ctx, tenantID, "incident_emergency_flow")
			} else {
				payload["workflowDefinitionKey"] = "incident_emergency_flow"
			}
			cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantID, payload)

			trigger := &fakeWorkflowTrigger{}
			handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())
			require.NoError(t, handler.Handle(ctx, cmd))

			require.Len(t, trigger.reqs, 1)
			assert.Equal(t, "ticket_general_flow", trigger.reqs[0].ProcessDefinitionKey)
			assert.Equal(t, tkt.ID, trigger.reqs[0].Variables["ticket_id"])
			_, leaked := trigger.reqs[0].Variables["incident_id"]
			assert.False(t, leaked, "工单流程变量不得带事件域 ID")
		})
	}
}

// TestWorkflowStart_TicketRouting_TenantIsolation 他租户部署了同名流程时，
// 本租户必须视为不存在并回落，避免跨租户流程定义被间接引用。
func TestWorkflowStart_TicketRouting_TenantIsolation(t *testing.T) {
	client, ctx := setupChangeWorkflowTest(t)
	tenantA, err := createRouteTestTenant(ctx, client, fmt.Sprintf("iso-a-%d", nextRouteTestSeq()))
	require.NoError(t, err)
	tenantB, err := createRouteTestTenant(ctx, client, fmt.Sprintf("iso-b-%d", nextRouteTestSeq()))
	require.NoError(t, err)

	deployTicketDefinition(t, client, ctx, tenantB.ID, "shared_name_flow")
	// 租户 A 的内置流程是生产基线；隔离语义是「不命中 B 的同名流程」。
	deployTicketDefinition(t, client, ctx, tenantA.ID, "ticket_general_flow")

	tkt := createTicketForRouteTest(t, client, ctx, tenantA.ID, createRouteUser(t, client, ctx, tenantA.ID), "medium")
	cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantA.ID, map[string]interface{}{
		"businessType": "ticket", "businessId": tkt.ID, "workflowDefinitionKey": "shared_name_flow",
	})

	trigger := &fakeWorkflowTrigger{}
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())
	require.NoError(t, handler.Handle(ctx, cmd))

	require.Len(t, trigger.reqs, 1)
	assert.Equal(t, "ticket_general_flow", trigger.reqs[0].ProcessDefinitionKey)
}

// TestWorkflowStart_NoDefinitionAnywhere_FailsActionably 锁死「一个可用定义都没有」
// 时的失败语义：必须报错（而不是把不存在的 key 交给触发器后反复重试），
// 且错误里要能直接看出租户与候选 key——死信是运维唯一能看到的东西。
func TestWorkflowStart_NoDefinitionAnywhere_FailsActionably(t *testing.T) {
	client, ctx := setupChangeWorkflowTest(t)
	tenant, err := createRouteTestTenant(ctx, client, fmt.Sprintf("empty-%d", nextRouteTestSeq()))
	require.NoError(t, err)

	tkt := createTicketForRouteTest(t, client, ctx, tenant.ID, createRouteUser(t, client, ctx, tenant.ID), "high")
	cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenant.ID, map[string]interface{}{
		"businessType": "ticket", "businessId": tkt.ID,
	})

	trigger := &fakeWorkflowTrigger{}
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())

	err = handler.Handle(ctx, cmd)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("tenant %d", tenant.ID))
	assert.Contains(t, err.Error(), "ticket_general_flow")
	assert.Contains(t, err.Error(), "process_bindings")
	assert.Empty(t, trigger.reqs, "定义缺失时不得把不存在的 key 交给触发器")
}

// TestWorkflowStart_TicketTerminalStatusSkipsLateCommand 锁死 QA-0417：
// 工单创建同事务入队的 workflow.start 可能晚于关闭/取消落库；消费侧重新按租户
// 读取工单后，终态工单必须忽略过期命令，不得补建 running 实例与 Activity_Assign 待办。
func TestWorkflowStart_TicketTerminalStatusSkipsLateCommand(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	foreign, err := createRouteTestTenant(ctx, client, fmt.Sprintf("late-ticket-%d", nextRouteTestSeq()))
	require.NoError(t, err)

	tkt := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
	cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantID, map[string]interface{}{
		"businessType": "ticket", "businessId": tkt.ID,
	})
	trigger := &fakeWorkflowTrigger{}
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())

	// 跨租户命令仍必须由租户谓词拒绝，且不能产生副作用。
	wrongTenant := *cmd
	wrongTenant.TenantID = foreign.ID
	require.Error(t, handler.Handle(ctx, &wrongTenant))
	require.Empty(t, trigger.reqs)

	for _, status := range []string{common.TicketStatusClosed, common.TicketStatusCancelled} {
		require.NoError(t, client.Ticket.UpdateOneID(tkt.ID).SetStatus(status).Exec(ctx))
		require.NoError(t, handler.Handle(ctx, cmd), "终态 %s 的迟到命令应被忽略而非报错重试", status)
		require.NoError(t, handler.Handle(ctx, cmd), "终态 %s 的命令重放必须幂等", status)
		require.Empty(t, trigger.reqs, "终态 %s 不得补建流程实例", status)
	}
	require.Zero(t, client.ProcessTask.Query().CountX(ctx), "终态工单不得产生遗留待办")

	// 正向对照：非终态工单的起流命令照常执行。
	require.NoError(t, client.Ticket.UpdateOneID(tkt.ID).SetStatus(common.TicketStatusOpen).Exec(ctx))
	require.NoError(t, handler.Handle(ctx, cmd))
	require.Len(t, trigger.reqs, 1)
	assert.Equal(t, "ticket_general_flow", trigger.reqs[0].ProcessDefinitionKey)
}

// TestWorkflowStart_TerminalCommitDuringConsumption_BlockedAtInstanceCreation 锁死 QA-0419：
// 消费侧快速路径刚读到非终态工单快照，业务终结在同一事务边界外提交，
// 随后 TriggerProcess 在自身事务内创建 ProcessInstance。事务级守卫必须重验业务终态，
// 禁止补建 running 实例与遗留待办；正向对照证明引擎内部回写不被误拦。
func TestWorkflowStart_TerminalCommitDuringConsumption_BlockedAtInstanceCreation(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	def, err := client.ProcessDefinition.Query().Where(
		processdefinition.TenantIDEQ(tenantID), processdefinition.Key("ticket_general_flow"),
	).Only(ctx)
	require.NoError(t, err)
	_, err = client.ProcessDefinition.UpdateOneID(def.ID).
		SetBpmnXML([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" id="Def_1" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="Proc_1" isExecutable="true">
    <bpmn:startEvent id="Start_1" name="开始"/>
    <bpmn:endEvent id="End_1" name="结束"/>
    <bpmn:sequenceFlow id="F_0" sourceRef="Start_1" targetRef="End_1"/>
  </bpmn:process>
</bpmn:definitions>`)).
		Save(ctx)
	require.NoError(t, err)

	tkt := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
	cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantID, map[string]interface{}{
		"businessType": "ticket", "businessId": tkt.ID,
	})

	// 确定性同步屏障：消费侧快速路径读到 new 快照后立即提交 closed，
	// 精确构造「Worker 与业务终态同时提交」的 TOCTOU 窗口。
	injected := false
	client.Ticket.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			v, qerr := next.Query(ctx, q)
			if qerr == nil && !injected {
				injected = true
				if uerr := client.Ticket.UpdateOneID(tkt.ID).SetStatus(common.TicketStatusClosed).Exec(ctx); uerr != nil {
					return nil, uerr
				}
			}
			return v, qerr
		})
	}))

	logger := zaptest.NewLogger(t).Sugar()
	engine := NewCustomProcessEngine(client, logger)
	trigger := NewProcessTriggerService(client, engine)
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), logger)

	require.NoError(t, handler.Handle(ctx, cmd), "并发终结的过期命令应被丢弃而非报错重试")
	require.True(t, injected, "同步屏障必须在消费侧快速路径读后触发")
	require.Zero(t, client.ProcessInstance.Query().Where(
		processinstance.BusinessKeyEQ(fmt.Sprintf("ticket:%d", tkt.ID)),
	).CountX(ctx), "业务并发终结后不得补建 running 流程实例")
	require.Zero(t, client.ProcessTask.Query().CountX(ctx), "不得产生遗留待办")

	// 正向对照：非终态工单照常起流，且引擎内部回写（StartEvent→EndEvent→completed）不被守卫误拦。
	other := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
	otherCmd := createTicketRouteCommand(t, client, ctx, other.ID, tenantID, map[string]interface{}{
		"businessType": "ticket", "businessId": other.ID,
	})
	require.NoError(t, handler.Handle(ctx, otherCmd))
	inst, err := client.ProcessInstance.Query().Where(
		processinstance.BusinessKeyEQ(fmt.Sprintf("ticket:%d", other.ID)),
	).Only(ctx)
	require.NoError(t, err, "非终态工单必须正常创建流程实例")
	assert.Equal(t, "completed", inst.Status, "引擎内部推进回写不得被事务级守卫误拦")
}

// deployExecutableDefinitionForTerminalTest 部署可真实执行的极简 BPMN（Start→End），
// 使红前置能在 ProcessInstance.Create 真实落库后取证，而非被「流程定义缺失」掩盖。
func deployExecutableDefinitionForTerminalTest(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, key string) {
	t.Helper()
	def := deployTicketDefinitionWithCategory(t, client, ctx, tenantID, key, "")
	_, err := client.ProcessDefinition.UpdateOneID(def.ID).SetBpmnXML([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" id="Def_1" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="Proc_1" isExecutable="true">
    <bpmn:startEvent id="Start_1" name="开始"/>
    <bpmn:endEvent id="End_1" name="结束"/>
    <bpmn:sequenceFlow id="F_0" sourceRef="Start_1" targetRef="End_1"/>
  </bpmn:process>
</bpmn:definitions>`)).Save(ctx)
	require.NoError(t, err)
}

func createTerminalAggregateCommand(t *testing.T, client *ent.Client, ctx context.Context, aggregate, label string, id, tenantID int) *ent.OperationalCommand {
	t.Helper()
	cmd, err := client.OperationalCommand.Create().
		SetTenantID(tenantID).
		SetCommandType(commandbus.CommandStartBPMN).
		SetAggregateType(aggregate).
		SetAggregateID(id).
		SetIdempotencyKey(fmt.Sprintf("%s:%d:workflow:start:%s", aggregate, id, label)).
		SetPayload(map[string]interface{}{"businessType": aggregate, "businessId": id}).
		SetStatus(commandbus.StatusPending).
		Save(ctx)
	require.NoError(t, err)
	return cmd
}

// TestWorkflowStart_RemainingAggregatesTerminalStatusSkipsLateCommand 锁死 QA-0420：
// #417/#418/#419/#420 的终态收敛只覆盖 ticket/service_request/problem，
// 而 incident/change/release 同样在创建同事务投 workflow.start，终态后迟到命令
// 仍会补建 running 实例与遗留待办。本用例按三域状态机终态逐一取证。
func TestWorkflowStart_RemainingAggregatesTerminalStatusSkipsLateCommand(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	foreign, err := createRouteTestTenant(ctx, client, fmt.Sprintf("late-agg-%d", nextRouteTestSeq()))
	require.NoError(t, err)
	for _, key := range []string{"incident_emergency_flow", "change_normal_flow", "release_approval_flow"} {
		deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, key)
	}

	seq := nextRouteTestSeq()
	inc, err := client.Incident.Create().
		SetIncidentNumber(fmt.Sprintf("INC-LATE-%d", seq)).
		SetTitle("终态迟到起流事件").SetReporterID(requesterID).SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	ch, err := createRouteTestChange(ctx, client, tenantID, "normal", "medium")
	require.NoError(t, err)
	rel, err := createReleaseWorkflowRelease(ctx, client, tenantID, requesterID, "terminal")
	require.NoError(t, err)

	cases := []struct {
		aggregate        string
		id               int
		terminalStatuses []string
		initialStatus    string
		updateStatus     func(id int, status string) error
	}{
		{
			aggregate:        "incident",
			id:               inc.ID,
			terminalStatuses: []string{common.IncidentStatusClosed, common.IncidentStatusCancelled},
			initialStatus:    common.IncidentStatusNew,
			updateStatus: func(id int, status string) error {
				return client.Incident.UpdateOneID(id).SetStatus(status).Exec(ctx)
			},
		},
		{
			aggregate: "change",
			id:        ch.ID,
			// rejected/cancelled/closed 无出边；completed/rolled_back 仅剩归档 closed，
			// 对起流语义同样已终结（不可能再次合法进入审批/评估流程）。
			terminalStatuses: []string{
				common.ChangeStatusRejected, common.ChangeStatusCancelled, common.ChangeStatusClosed,
				common.ChangeStatusCompleted, string(dto.ChangeStatusRolledBack),
			},
			initialStatus: common.ChangeStatusDraft,
			updateStatus: func(id int, status string) error {
				return client.Change.UpdateOneID(id).SetStatus(change.Status(status)).Exec(ctx)
			},
		},
		{
			aggregate:        "release",
			id:               rel.ID,
			terminalStatuses: []string{string(dto.ReleaseStatusCompleted), string(dto.ReleaseStatusCancelled), string(dto.ReleaseStatusRolledBack)},
			initialStatus:    string(dto.ReleaseStatusDraft),
			updateStatus: func(id int, status string) error {
				return client.Release.UpdateOneID(id).SetStatus(release.Status(status)).Exec(ctx)
			},
		},
	}

	logger := zaptest.NewLogger(t).Sugar()
	engine := NewCustomProcessEngine(client, logger)
	trigger := NewProcessTriggerService(client, engine)
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), logger)

	for _, tc := range cases {
		key := fmt.Sprintf("%s:%d", tc.aggregate, tc.id)
		cmd := createTerminalAggregateCommand(t, client, ctx, tc.aggregate, "terminal", tc.id, tenantID)
		wrongTenant := *cmd
		wrongTenant.TenantID = foreign.ID
		require.Error(t, handler.Handle(ctx, &wrongTenant), "%s 跨租户命令必须被拒绝", tc.aggregate)

		for _, status := range tc.terminalStatuses {
			require.NoError(t, tc.updateStatus(tc.id, status))
			require.NoError(t, handler.Handle(ctx, cmd), "%s 终态 %s 的迟到命令应被丢弃而非报错重试", tc.aggregate, status)
			require.NoError(t, handler.Handle(ctx, cmd), "%s 终态 %s 命令重放必须幂等", tc.aggregate, status)
			require.Zero(t, client.ProcessInstance.Query().Where(
				processinstance.BusinessKeyEQ(key),
			).CountX(ctx), "%s 终态 %s 不得补建流程实例", tc.aggregate, status)
			require.Zero(t, client.ProcessTask.Query().CountX(ctx), "%s 终态 %s 不得产生遗留待办", tc.aggregate, status)
		}
	}

	// 正向对照：非终态三域照常起流，且引擎内部回写（Start→End→completed）不被守卫误拦。
	for _, tc := range cases {
		require.NoError(t, tc.updateStatus(tc.id, tc.initialStatus))
		cmd := createTerminalAggregateCommand(t, client, ctx, tc.aggregate, "positive", tc.id, tenantID)
		require.NoError(t, handler.Handle(ctx, cmd), "%s 非终态必须正常起流", tc.aggregate)
		inst, err := client.ProcessInstance.Query().Where(
			processinstance.BusinessKeyEQ(fmt.Sprintf("%s:%d", tc.aggregate, tc.id)),
		).Only(ctx)
		require.NoError(t, err, "%s 非终态必须创建流程实例", tc.aggregate)
		assert.Equal(t, "completed", inst.Status, "%s 引擎内部回写不得被误拦", tc.aggregate)
	}
}

// TestWorkflowStart_RemainingAggregateTerminalCommitDuringConsumption 锁死 QA-0420 并发面：
// 确定性同步屏障在消费侧读到非终态 release 后立即提交 completed，
// 随后 ProcessInstance.Create 事务级守卫必须重验并阻止补建实例。
func TestWorkflowStart_RemainingAggregateTerminalCommitDuringConsumption(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, "release_approval_flow")
	rel, err := createReleaseWorkflowRelease(ctx, client, tenantID, requesterID, "barrier")
	require.NoError(t, err)
	cmd := createTerminalAggregateCommand(t, client, ctx, "release", "barrier", rel.ID, tenantID)

	injected := false
	client.Release.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			v, qerr := next.Query(ctx, q)
			if qerr == nil && !injected {
				injected = true
				if uerr := client.Release.UpdateOneID(rel.ID).SetStatus(release.StatusCompleted).Exec(ctx); uerr != nil {
					return nil, uerr
				}
			}
			return v, qerr
		})
	}))

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewWorkflowStartCommandHandler(client, NewProcessTriggerService(client, NewCustomProcessEngine(client, logger)), NewProcessResolver(client, nil), logger)
	require.NoError(t, handler.Handle(ctx, cmd))
	require.True(t, injected, "同步屏障必须在消费侧快速路径读后触发")
	require.Zero(t, client.ProcessInstance.Query().Where(
		processinstance.BusinessKeyEQ(fmt.Sprintf("release:%d", rel.ID)),
	).CountX(ctx), "并发终结后不得补建 release 流程实例")
	require.Zero(t, client.ProcessTask.Query().CountX(ctx), "不得产生遗留待办")
}

// TestWorkflowStart_TicketTypeBinding_ServiceRequestFlow (QA-0438)
// ticket_types.workflow_definition_key 绑定 service_request_flow 的工单必须真实启动该流程:
// 服务请求在本产品即工单域(tickets.type=service_request, 类型挂 ticket_types), 且
// service_request_flow v2.1.0 无任何跨域变量写入(仅 ##WebService 占位 + 审批/执行用户任务)。
// 现状: ticketProcessCategories 白名单缺 service_request → 域守卫把它当跨域流程回退
// ticket_general_flow, 配置面与运行时双面误导(G2 现场 2026-12-26 在 RC 栈 HTTP 复现)。
func TestWorkflowStart_TicketTypeBinding_ServiceRequestFlow(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	deployTicketDefinitionWithCategory(t, client, ctx, tenantID, "service_request_flow", "service_request")

	// 生产等价: PUT /ticket-types/:id {workflowDefinitionKey:"service_request_flow"}
	seq := nextRouteTestSeq()
	tt, err := client.TicketType.Create().
		SetCode(fmt.Sprintf("svc_type_%d", seq)).
		SetName("服务请求绑定类型").
		SetDescription("QA-0438 类型绑定复现夹具").
		SetIcon("User").
		SetColor("#52c41a").
		SetCustomFields(map[string]interface{}{}).
		SetApprovalChain([]interface{}{}).
		SetAssignmentRules([]interface{}{}).
		SetNotificationConfig(map[string]interface{}{}).
		SetPermissionConfig(map[string]interface{}{}).
		SetCreatedBy(int64(requesterID)).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		SetWorkflowDefinitionKey("service_request_flow").
		SetStatus("active").
		SetTenantID(int64(tenantID)).
		Save(ctx)
	require.NoError(t, err)

	tkt := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
	tkt, err = client.Ticket.UpdateOneID(tkt.ID).SetTicketTypeID(tt.ID).Save(ctx)
	require.NoError(t, err)

	// 生产等价: 创建链已把类型绑定解析进 workflow.start payload(实测命令 69)。
	payload := map[string]interface{}{
		"businessType":          "ticket",
		"businessId":            tkt.ID,
		"workflowDefinitionKey": "service_request_flow",
	}
	cmd := createTicketRouteCommand(t, client, ctx, tkt.ID, tenantID, payload)

	trigger := &fakeWorkflowTrigger{}
	handler := NewWorkflowStartCommandHandler(client, trigger, NewProcessResolver(client, nil), zaptest.NewLogger(t).Sugar())
	require.NoError(t, handler.Handle(ctx, cmd))

	require.Len(t, trigger.reqs, 1)
	assert.Equal(t, "service_request_flow", trigger.reqs[0].ProcessDefinitionKey,
		"类型绑定的服务请求流程必须真实启动,不得被域守卫静默回退")
	assert.Equal(t, tkt.ID, trigger.reqs[0].Variables["ticket_id"])
}

// 工单部门只能取自当前租户的有效归属。模拟仍有过期绑定和旧命令的场景。
func TestWorkflowStart_TicketRouting_Department(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	other, err := createRouteTestTenant(ctx, client, fmt.Sprintf("other-%d", nextRouteTestSeq()))
	require.NoError(t, err)
	logger := zaptest.NewLogger(t).Sugar()
	resolver := NewProcessResolver(client, nil)
	handler := NewWorkflowStartCommandHandler(client, NewProcessTriggerService(client, NewCustomProcessEngine(client, logger)), resolver, logger)
	const general = "ticket_default_bound"
	const specific = "ticket_dept_bound"
	deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, general)
	deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, specific)
	addTicketBinding(t, client, ctx, tenantID, general)
	departmentIDs := map[string]int{}
	for _, fixture := range []struct {
		name    string
		tenant  int
		deleted bool
	}{
		{"ops", tenantID, false}, {"deleted", tenantID, true}, {"foreign", other.ID, false},
	} {
		create := client.Department.Create().SetName(fixture.name).SetCode(fixture.name).SetTenantID(fixture.tenant)
		if fixture.deleted {
			create.SetDeletedAt(time.Now())
		}
		dept, err := create.Save(ctx)
		require.NoError(t, err)
		departmentIDs[fixture.name] = dept.ID
		_, err = client.ProcessBinding.Create().SetBusinessType("ticket").SetBusinessSubType("incident").
			SetTenantID(tenantID).SetDepartmentID(dept.ID).SetProcessDefinitionKey(specific).SetIsActive(true).Save(ctx)
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name           string
		departmentID   int
		explicit, want string
	}{
		{"matching", departmentIDs["ops"], "", specific},
		{"explicit", departmentIDs["ops"], general, general},
		{"deleted", departmentIDs["deleted"], "", general},
		{"foreign", departmentIDs["foreign"], "", general},
		{"no_department", 0, "", general},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := createTicketForRouteTest(t, client, ctx, tenantID, requesterID, "medium")
			if tc.departmentID > 0 {
				require.NoError(t, client.Ticket.UpdateOne(item).SetDepartmentID(tc.departmentID).Exec(ctx))
			}
			cmd := createTicketRouteCommand(t, client, ctx, item.ID, tenantID, map[string]interface{}{
				"businessType": "ticket", "businessId": item.ID, "workflowDefinitionKey": tc.explicit,
				"departmentId": departmentIDs["ops"], "department_id": departmentIDs["ops"],
			})
			require.NoError(t, handler.Handle(ctx, cmd))
			require.NoError(t, handler.Handle(ctx, cmd))
			instance, err := client.ProcessInstance.Query().Where(processinstance.TenantIDEQ(tenantID),
				processinstance.BusinessKeyEQ(fmt.Sprintf("ticket:%d", item.ID))).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.want, instance.ProcessDefinitionKey)
			require.Equal(t, "completed", instance.Status)
		})
	}
	t.Run("without_outbox", func(t *testing.T) {
		trigger := &fakeWorkflowTrigger{}
		svc := &TicketService{processResolver: resolver, processTriggerSvc: trigger, logger: logger}
		deptID := departmentIDs["ops"]
		item := &ticket.Ticket{ID: 1, Type: "incident", Priority: "medium", TenantID: tenantID, DepartmentID: &deptID, RequesterID: requesterID}
		require.NoError(t, svc.triggerWorkflowForTicket(ctx, item, tenantID, ""))
		require.Len(t, trigger.reqs, 1)
		require.Equal(t, specific, trigger.reqs[0].ProcessDefinitionKey)
	})
}

func TestWorkflowStart_TicketRouting_RequesterDepartment(t *testing.T) {
	client, ctx, tenantID, requesterID := newTicketRouteFixture(t)
	logger := zaptest.NewLogger(t).Sugar()
	resolver := NewProcessResolver(client, nil)
	handler := NewWorkflowStartCommandHandler(client, NewProcessTriggerService(client, NewCustomProcessEngine(client, logger)), resolver, logger)
	svc := NewTicketService(&TicketServiceConfig{Repository: ticket.NewEntRepository(client, logger), Client: client, Logger: logger})
	svc.EnableWorkflowOutbox()
	dept, err := client.Department.Create().SetName("ops").SetCode("ops").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOneID(requesterID).SetDepartmentID(dept.ID).Exec(ctx))
	const specific = "ticket_requester_dept"
	const general = "ticket_other_dept"
	deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, specific)
	deployExecutableDefinitionForTerminalTest(t, client, ctx, tenantID, general)
	addTicketBinding(t, client, ctx, tenantID, general)
	_, err = client.ProcessBinding.Create().SetBusinessType("ticket").SetBusinessSubType("incident").
		SetTenantID(tenantID).SetDepartmentID(dept.ID).SetProcessDefinitionKey(specific).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	item, err := svc.CreateTicket(ctx, &dto.CreateTicketRequest{Title: "部门流程测试", Description: "工单未设置部门", Priority: "medium", Type: "incident", RequesterID: requesterID}, tenantID)
	require.NoError(t, err)
	cmd, err := client.OperationalCommand.Query().Where(operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.AggregateTypeEQ("ticket"), operationalcommand.AggregateIDEQ(item.ID), operationalcommand.CommandTypeEQ(commandbus.CommandStartBPMN)).Only(ctx)
	require.NoError(t, err)
	key := fmt.Sprintf("ticket:%d", item.ID)
	instances := func() *ent.ProcessInstanceQuery {
		return client.ProcessInstance.Query().Where(processinstance.TenantIDEQ(tenantID), processinstance.BusinessKeyEQ(key))
	}
	// 读取申请人失败时保持命令可重试，不得误启动通用流程。
	failed := false
	client.User.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if !failed {
				failed = true
				return nil, fmt.Errorf("injected requester read failure")
			}
			return next.Query(ctx, q)
		})
	}))
	require.ErrorContains(t, handler.Handle(ctx, cmd), "injected requester read failure")
	require.Zero(t, instances().CountX(ctx))
	require.NoError(t, handler.Handle(ctx, cmd))
	instance, err := instances().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, specific, instance.ProcessDefinitionKey)
	require.Equal(t, "completed", instance.Status)

	// 显式工单部门没有专属绑定也不能套用申请人部门的流程。
	other, err := client.Department.Create().SetName("finance").SetCode("finance").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	record := client.Ticket.GetX(ctx, item.ID)
	record.DepartmentID = other.ID
	got, err := resolver.Resolve(ctx, record, "")
	require.NoError(t, err)
	require.Equal(t, general, got)

	// 即使遗留数据把外租申请人关联到本租部门，也不得据此选路。
	foreign, err := createRouteTestTenant(ctx, client, fmt.Sprintf("foreign-%d", nextRouteTestSeq()))
	require.NoError(t, err)
	foreignID := createRouteUser(t, client, ctx, foreign.ID)
	require.NoError(t, client.User.UpdateOneID(foreignID).SetDepartmentID(dept.ID).Exec(ctx))
	record.DepartmentID = 0
	record.RequesterID = foreignID
	got, err = resolver.Resolve(ctx, record, "")
	require.NoError(t, err)
	require.Equal(t, general, got)
}
