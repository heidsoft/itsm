package service

import (
	"strconv"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent/processtask"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// P0-2 回归锁（2026-11-21 第三轮）：
// 接受后新生成的活跃待办必须归属接受人（服务台），而不是发起人。
// 旧行为：resolveTaskAssignment 回退顺序 requester_id/triggered_by/assignee_id
// 不含流程变量 assignee_id，活跃待办挂到员工名下——与 ticket.assignee_id 不一致。
func TestAcceptTicketOwnsNextTodoByAcceptee(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)

	// 请求人（员工）与接受人（服务台）刻意不同，才能区分待办归属。
	requester, err := f.client.User.Create().
		SetUsername("ticket_accept_owner_requester").
		SetEmail("accept_owner_req@example.com").SetName("发起人").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	tk, err := f.client.Ticket.Create().
		SetTitle("接受人归属回归").SetDescription("接受后活跃待办必须归属服务台").
		SetStatus("new").SetType("incident").SetPriority("medium").
		SetTicketNumber("TKT-OWNER-ACCEPT-1").
		SetRequesterID(requester.ID).SetTenantID(f.tenantID).SetVersion(1).
		Save(f.ctx)
	require.NoError(t, err)

	instance := f.startProcess(t, "ticket_advance_e2e", tk.ID)
	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))

	tasks, err := f.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceIDEQ(instance.ID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		All(f.ctx)
	require.NoError(t, err)
	require.Len(t, tasks, 1, "接受后必须恰好有一个未完成的活跃待办")
	assert.Equal(t, strconv.Itoa(f.actorID), tasks[0].Assignee,
		"活跃待办必须归属接受人（服务台），而不是发起人")
}

// QA-0317 回归锁：first_response_at 是「首次响应」的权威时间戳，只在第一次接单时落。
// 重开工单回到 open 后再次接单，不得重置它——否则 SLA 首次响应耗时（FirstResponseAt-CreatedAt）、
// 仪表盘平均响应时长与报表全部被第二次接单时间污染（API 200 但 DB 状态错误）。
func TestAcceptTicketPreservesFirstResponseAtOnReopen(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)

	original := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	tk, err := f.client.Ticket.Create().
		SetTitle("重开再接单保留首次响应").SetDescription("首次响应时间戳只落一次").
		SetStatus("open").SetType("incident").SetPriority("medium").
		SetTicketNumber("TKT-REACCEPT-FIRST-RESPONSE-1").
		SetRequesterID(f.actorID).SetTenantID(f.tenantID).SetVersion(1).
		SetFirstResponseAt(original).
		Save(f.ctx)
	require.NoError(t, err)

	// 未绑定流程的存量工单也可接单，避免桥接副作用掩盖本用例判别力。
	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))

	fresh, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", fresh.Status, "接单仍应推进状态")
	assert.True(t, original.Equal(fresh.FirstResponseAt),
		"重开后再次接单必须保留首次响应时间：期望 %s，实际 %s", original.Format(time.RFC3339), fresh.FirstResponseAt.Format(time.RFC3339))
}

// 对照：首次接单（首次响应尚未落）时仍必须写入时间戳，防止「只保留不写」的假修复。
func TestAcceptTicketSetsFirstResponseAtOnFirstAccept(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)
	tk := f.createTicket(t, "TKT-FIRST-RESPONSE-1")

	require.NoError(t, f.workflowSvc.AcceptTicket(f.ctx, &dto.AcceptTicketRequest{TicketID: tk.ID}, f.actorID, f.tenantID))

	fresh, err := f.client.Ticket.Get(f.ctx, tk.ID)
	require.NoError(t, err)
	assert.False(t, fresh.FirstResponseAt.IsZero(), "首次接单必须落下 first_response_at")
	assert.Equal(t, "in_progress", fresh.Status)
}
