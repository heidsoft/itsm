package service

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ticketworkflowrecord"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	_ "github.com/mattn/go-sqlite3"
)

// ==================== ApproveTicket ↔ BPMN 桥接集成测试 ====================

func createBridgeTestTicketWithApproval(t *testing.T, client *ent.Client, tenantID, approverID int, suffix string) (*ent.Ticket, *ent.TicketApproval) {
	t.Helper()
	ctx := context.Background()
	requester, err := createTicketWorkflowTestUser(ctx, client, tenantID, "requester-"+suffix)
	require.NoError(t, err)
	tk, err := client.Ticket.Create().
		SetTitle("Bridge Approval Ticket " + suffix).
		SetStatus("pending").
		SetPriority("medium").
		SetTicketNumber("BRG-TKT-" + suffix).
		SetRequesterID(requester.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	approval, err := client.TicketApproval.Create().
		SetTicketID(tk.ID).
		SetLevel(1).
		SetLevelName("一级审批").
		SetApproverID(approverID).
		SetStatus(string(dto.ApprovalStatusPending)).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return tk, approval
}

// TestApproveTicket_BridgesBPMNTask 工单审批端到端：
// 业务审批通过时应同时完成绑定的 BPMN 待办任务，并在流转记录中标记 bpmn_handled。
func TestApproveTicket_BridgesBPMNTask(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "ticket_bridge_e2e")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-e2e")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "e2e")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "tk-e2e1",
		fmt.Sprintf("ticket:%d", tk.ID), actorID)

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "approve",
		Comment:    "同意",
	}, actorID, tenantID)
	require.NoError(t, err)

	// BPMN 任务已完成
	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)

	// 业务审批与工单状态已更新
	updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusApproved), updatedApproval.Status)
	updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "approved", updatedTicket.Status)

	// 流程审批决策带正确的业务上下文
	decisions, err := client.ProcessApprovalDecision.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	assert.Equal(t, actorID, decisions[0].ActorID)
	assert.Equal(t, "ticket", decisions[0].BusinessType)
	assert.Equal(t, strconv.Itoa(tk.ID), decisions[0].BusinessID)

	// 流转记录标记 bpmn_handled=true
	record, err := client.TicketWorkflowRecord.Query().
		Where(ticketworkflowrecord.TicketID(tk.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, true, record.Metadata["bpmn_handled"])
}

// TestApproveTicket_BridgeFailClosed 要求失败关闭：
// 存在待办流程任务但操作人不是流程审批人时，业务审批必须整体中止，双轨状态均不变。
func TestApproveTicket_BridgeFailClosed(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "ticket_bridge_failclosed")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-fc")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "fc")
	// 流程任务指派给其他人，业务审批人无权完成流程任务
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "tk-fc1",
		fmt.Sprintf("ticket:%d", tk.ID), actorID+1000)

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "approve",
		Comment:    "同意",
	}, actorID, tenantID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "同步流程审批任务失败")

	// 双轨状态均未被修改
	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "assigned", task.Status)
	unchangedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusPending), unchangedApproval.Status)
	unchangedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", unchangedTicket.Status)

	// 未产生任何流程审批决策与流转记录
	decisionCount, err := client.ProcessApprovalDecision.Query().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, decisionCount)
	recordCount, err := client.TicketWorkflowRecord.Query().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, recordCount)
}

// TestApproveTicket_BoundWithoutActionableTaskDoesNotWrite 三态之冲突档（防绕过）：
// 工单已绑定流程实例但当前无可操作待办时，业务审批必须整体中止，双轨状态均不变。
func TestApproveTicket_BoundWithoutActionableTaskDoesNotWrite(t *testing.T) {
	for _, action := range []string{"approve", "reject", "delegate"} {
		t.Run(action, func(t *testing.T) {
			client := newApprovalBridgeTestClient(t, "ticket_bound_no_task_"+action)
			tenantID, actorID := setupBridgeTenantAndActor(t, client, "bound-none-"+action)
			svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
			ctx := context.Background()
			tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, action)
			_, taskID := createBridgeProcessFixture(t, client, tenantID, "bound-"+action,
				fmt.Sprintf("ticket:%d", tk.ID), actorID)
			// 待办已被消费：流程仍算绑定，此时回退业务直批就是绕过流程裁决。
			require.NoError(t, client.ProcessTask.UpdateOneID(taskID).SetStatus("completed").Exec(ctx))

			for attempt := 0; attempt < 2; attempt++ {
				err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
					TicketID: tk.ID, ApprovalID: approval.ID, Action: action, DelegateToUserID: &actorID,
				}, actorID, tenantID)
				require.ErrorContains(t, err, "流程已绑定但当前没有可处理的审批待办")
			}

			unchangedTask, err := client.ProcessTask.Get(ctx, taskID)
			require.NoError(t, err)
			assert.Equal(t, "completed", unchangedTask.Status)
			updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
			require.NoError(t, err)
			assert.Equal(t, string(dto.ApprovalStatusPending), updatedApproval.Status)
			updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, "pending", updatedTicket.Status)
			count, err := client.TicketApproval.Query().Count(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, count)
			count, err = client.TicketWorkflowRecord.Query().Count(ctx)
			require.NoError(t, err)
			assert.Zero(t, count)
			count, err = client.ProcessApprovalDecision.Query().Count(ctx)
			require.NoError(t, err)
			assert.Zero(t, count)
		})
	}
}

// TestApproveTicket_UnboundTicketFallsBackToApprovalChain 三态之回退档：
// 工单从未绑定流程（未配置 BPMN 的租户）时，legacy 路径必须继续用审批链裁决，
// 否则整条工单审批在该租户不可用。
func TestApproveTicket_UnboundTicketFallsBackToApprovalChain(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "ticket_unbound_fallback")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "unbound")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "unbound")

	require.NoError(t, svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID: tk.ID, ApprovalID: approval.ID, Action: "approve", Comment: "同意",
	}, actorID, tenantID))

	updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusApproved), updatedApproval.Status)

	// 唯一一级审批已完成，工单由审批链计数推进到 approved
	updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "approved", updatedTicket.Status)

	// 回退路径不产生流程侧写入
	count, err := client.ProcessApprovalDecision.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count, "未绑定流程不得凭空生成流程审批决策")

	record, err := client.TicketWorkflowRecord.Query().
		Where(ticketworkflowrecord.TicketID(tk.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, false, record.Metadata["bpmn_handled"], "流转记录必须标明本次未走 BPMN")
}

// TestApproveTicket_BPMNFirstUnboundIsNotFallback 同一「未绑定流程」在三态下的两种处置：
// legacy 路径回退审批链，BPMN 优先模式必须报流程绑定缺口而不是静默直批。
// 文案要能区分成因（未接线 / 未绑定 / 已绑定无待办），否则运维无法定位配置缺在哪一层。
func TestApproveTicket_BPMNFirstUnboundIsNotFallback(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "true")
	client := newApprovalBridgeTestClient(t, "ticket_bpmnfirst_unbound")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "bf-unbound")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "bf")

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID: tk.ID, ApprovalID: approval.ID, Action: "approve", Comment: "同意",
	}, actorID, tenantID)
	require.ErrorContains(t, err, "工单未绑定 BPMN 流程实例")

	var bizErr *common.BusinessError
	require.ErrorAs(t, err, &bizErr)
	assert.Equal(t, common.ConflictCode, bizErr.Code)

	updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusPending), updatedApproval.Status, "BPMN 优先模式不得回退业务直批")
	recordCount, err := client.TicketWorkflowRecord.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, recordCount)
}

func TestApproveTicket_RejectBridgesBPMNTask(t *testing.T) {
	client := newApprovalBridgeTestClient(t, "ticket_bridge_reject")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-rej")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "rej")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "tk-rej1",
		fmt.Sprintf("ticket:%d", tk.ID), actorID)

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "reject",
		Comment:    "不符合变更窗口",
	}, actorID, tenantID)
	require.NoError(t, err)

	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)

	updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "rejected", updatedTicket.Status)

	decisions, err := client.ProcessApprovalDecision.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	assert.Equal(t, "rejected", decisions[0].Decision)
	assert.Equal(t, "不符合变更窗口", decisions[0].Comment)
}

// ==================== legacy 路径原子收敛（BPMN 原子收口批次） ====================

// TestApproveTicket_LegacyBridgesBPMNTaskInTransaction legacy 路径（ITSM_APPROVAL_BPMN_FIRST
// 关闭）下，已绑定流程的工单审批同样把 BPMN 任务完成收进业务事务：终态一致
// （任务 completed、决策留痕、审批/工单更新），只是工单状态由审批链计数驱动。
func TestApproveTicket_LegacyBridgesBPMNTaskInTransaction(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "false")
	client := newApprovalBridgeTestClient(t, "ticket_bridge_legacy")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-legacy")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "legacy")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "tk-legacy1",
		fmt.Sprintf("ticket:%d", tk.ID), actorID)

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "approve",
		Comment:    "legacy 同意",
	}, actorID, tenantID)
	require.NoError(t, err)

	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)

	updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusApproved), updatedApproval.Status)

	decisions, err := client.ProcessApprovalDecision.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	assert.Equal(t, "ticket", decisions[0].BusinessType)
}

// TestApproveTicket_LegacyBridgeFailureRollsBackBusinessWrite 原子性反证：
// legacy 路径下桥接成功、事务内后续业务写入失败时，业务行与流程任务必须一起回滚——
// 不允许出现「流程任务已完成、审批行仍是 pending」的永久分叉
// （旧实现 bridge 在事务外先完成流程任务，此场景必然分叉）。
func TestApproveTicket_LegacyBridgeFailureRollsBackBusinessWrite(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "false")
	client := newApprovalBridgeTestClient(t, "ticket_bridge_legacy_rb")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-lrb")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "lrb")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "tk-lrb1",
		fmt.Sprintf("ticket:%d", tk.ID), actorID)

	// 在 TicketApproval 的下一次 mutation 上注入失败（发生在业务事务内）。
	var failApprovalMutation int32
	client.TicketApproval.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if atomic.LoadInt32(&failApprovalMutation) == 1 {
				return nil, fmt.Errorf("injected approval write failure")
			}
			return next.Mutate(ctx, m)
		})
	})

	atomic.StoreInt32(&failApprovalMutation, 1)
	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "approve",
		Comment:    "应当整体回滚",
	}, actorID, tenantID)
	require.Error(t, err)

	// 流程任务必须仍是待办（桥接完成随业务事务一起回滚）。
	// 夹具按生产路径把任务直接指派给审批人，初始状态是 assigned 而非 created；
	// 断言「仍在待办状态集合」比写死字面量更贴近桥接的取单条件。
	task, err := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, err)
	assert.Contains(t, []string{
		common.ProcessTaskStatusCreated,
		common.ProcessTaskStatusAssigned,
		common.ProcessTaskStatusStarted,
		common.ProcessTaskStatusDelegated,
	}, task.Status, "桥接完成必须随业务事务回滚，不得留下已完成的孤儿任务")

	// 审批行保持 pending、工单状态不变。
	updatedApproval, err := client.TicketApproval.Get(ctx, approval.ID)
	require.NoError(t, err)
	assert.Equal(t, string(dto.ApprovalStatusPending), updatedApproval.Status)
	updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.NotEqual(t, "approved", updatedTicket.Status)

	// 决策留痕不得落库（与流程任务同事务）。
	decisionCount, err := client.ProcessApprovalDecision.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, decisionCount)
}

// TestApproveTicket_LegacyUnboundFallsBackToCounting 未绑定流程时 legacy 路径
// 保持原语义：回退审批链计数裁决（handled=false，不报错）。
func TestApproveTicket_LegacyUnboundFallsBackToCounting(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "false")
	client := newApprovalBridgeTestClient(t, "ticket_bridge_unbound")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "tk-unb")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tk, approval := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "unb")

	err := svc.ApproveTicket(ctx, &dto.ApproveTicketRequest{
		TicketID:   tk.ID,
		ApprovalID: approval.ID,
		Action:     "approve",
		Comment:    "无流程，走计数",
	}, actorID, tenantID)
	require.NoError(t, err)

	updatedTicket, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "approved", updatedTicket.Status, "未绑定流程时回退审批链计数裁决")

	decisionCount, err := client.ProcessApprovalDecision.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, decisionCount)
}

func TestApproveTicketRequiresCurrentLevelAndPendingRecord(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "false")
	client := newApprovalBridgeTestClient(t, "ticket_approval_level_guard")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "approval-level")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	tk, first := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "level")
	second, err := client.TicketApproval.Create().SetTenantID(tenantID).SetTicketID(tk.ID).
		SetLevel(2).SetLevelName("二级审批").SetApproverID(actorID).SetStatus("pending").Save(ctx)
	require.NoError(t, err)
	req := &dto.ApproveTicketRequest{TicketID: tk.ID, ApprovalID: second.ID, Action: "approve"}
	var conflict *common.BusinessError
	require.ErrorAs(t, svc.ApproveTicket(ctx, req, actorID, tenantID), &conflict)
	require.Equal(t, common.ConflictCode, conflict.Code)
	require.Zero(t, client.TicketWorkflowRecord.Query().CountX(ctx))
	require.Equal(t, "pending", client.TicketApproval.GetX(ctx, second.ID).Status)
	req.ApprovalID = first.ID
	require.NoError(t, svc.ApproveTicket(ctx, req, actorID, tenantID))
	// 模拟旧请求已经读到 pending，写入前另一请求已提交。
	req.Action = "reject"
	err = svc.syncTicketApprovalTx(ctx, client, req, actorID, tenantID, first, "rejected")
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, common.ConflictCode, conflict.Code)
	require.Equal(t, "approved", client.TicketApproval.GetX(ctx, first.ID).Status)
	require.Equal(t, "pending", client.TicketApproval.GetX(ctx, second.ID).Status)
	require.Equal(t, 1, client.TicketWorkflowRecord.Query().CountX(ctx))
}

func TestApproveTicketRejectStopsLaterLevels(t *testing.T) {
	t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "false")
	client := newApprovalBridgeTestClient(t, "ticket_rejected_guard")
	tenantID, actorID := setupBridgeTenantAndActor(t, client, "approval-reject")
	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	tk, first := createBridgeTestTicketWithApproval(t, client, tenantID, actorID, "reject")
	second := client.TicketApproval.Create().SetTenantID(tenantID).SetTicketID(tk.ID).
		SetLevel(2).SetLevelName("二级审批").SetApproverID(actorID).SetStatus("pending").SaveX(ctx)
	req := &dto.ApproveTicketRequest{TicketID: tk.ID, ApprovalID: first.ID, Action: "reject", Comment: "信息不全"}
	require.NoError(t, svc.ApproveTicket(ctx, req, actorID, tenantID))
	state, err := svc.GetTicketWorkflowStateV2(ctx, tk.ID, actorID, tenantID)
	require.NoError(t, err)
	assert.False(t, state.CanApprove)
	assert.Nil(t, state.PendingApprovalID)
	assert.Equal(t, dto.ApprovalStatusRejected, *state.ApprovalStatus)
	req.ApprovalID, req.Action = second.ID, "approve"
	var conflict *common.BusinessError
	require.ErrorAs(t, svc.ApproveTicket(ctx, req, actorID, tenantID), &conflict)
	require.Equal(t, common.ConflictCode, conflict.Code)
	require.Equal(t, "rejected", client.Ticket.GetX(ctx, tk.ID).Status)
	require.Equal(t, 1, client.TicketWorkflowRecord.Query().CountX(ctx))
}
