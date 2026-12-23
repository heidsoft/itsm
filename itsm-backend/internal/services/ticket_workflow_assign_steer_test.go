package service

import (
	"strconv"
	"testing"

	"itsm-backend/ent/processtask"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 2026-12-05 多租户实测回归锁（缺陷 #8/#11 链）+ QA-0405（P0 职责分离）：
// 旧行为下「任务分配」节点由发起人回落持有（requester_id → 独占 assignee），
// 管理员分配时按认领校验直接 403「该任务已被他人认领」，且提交人看到自己工单的
// 待办。QA-0405 修复后首个待办为 unassigned（服务台队列），assign 动作对
// 无人认领任务走系统推进；后续活跃待办必须落在新处理人名下（assignee_id /
// requester_id 变量被引导到处理人）。
func TestAssignTicketReclaimsRequesterFallbackTask(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)

	// 发起人、目标处理人、操作管理员三方刻意分开，才能区分归属与引导。
	requester, err := f.client.User.Create().
		SetUsername("assign_steer_requester").
		SetEmail("assign_steer_req@example.com").SetName("发起人").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	agent, err := f.client.User.Create().
		SetUsername("assign_steer_agent").
		SetEmail("assign_steer_agent@example.com").SetName("坐席").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	admin, err := f.client.User.Create().
		SetUsername("assign_steer_admin").
		SetEmail("assign_steer_admin@example.com").SetName("租户管理员").
		SetPasswordHash("hash").SetRole("admin").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	tk, err := f.client.Ticket.Create().
		SetTitle("分配回收回落任务回归").SetDescription("管理员分配必须能回收发起人持有的任务分配节点").
		SetStatus("new").SetType("incident").SetPriority("medium").
		SetTicketNumber("TKT-ASSIGN-STEER-1").
		SetRequesterID(requester.ID).SetTenantID(f.tenantID).SetVersion(1).
		Save(f.ctx)
	require.NoError(t, err)

	// 与生产同一变量口径：起流写入 requester_id（ticket_service.go:939）。
	instance, err := f.engine.StartProcess(
		f.actorCtxValue(), "ticket_advance_e2e", "ticket:"+strconv.Itoa(tk.ID),
		map[string]interface{}{"business_id": tk.ID, "ticket_id": tk.ID, "requester_id": requester.ID})
	require.NoError(t, err)

	pending, err := f.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceIDEQ(instance.ID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		All(f.ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Empty(t, pending[0].Assignee,
		"QA-0405：未声明 taskPurpose 的任务分配节点不得回落给发起人，须留待服务台认领")
	require.Equal(t, "none", pending[0].TaskVariables["assignmentSource"])
	require.Equal(t, "requester_self_assignment_filtered", pending[0].TaskVariables["assignmentReason"])

	// 管理员执行分配（actor=admin，目标=agent）。旧实现此处返回 403。
	err = advanceTicketWorkflowSteer(f.ctx, f.client, f.logger, f.tenantID, admin.ID, tk.ID,
		"assign", "", "new", 0, agent.ID)
	require.NoError(t, err)

	next, err := f.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceIDEQ(instance.ID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		All(f.ctx)
	require.NoError(t, err)
	require.Len(t, next, 1, "分配推进后必须恰好有「工单处理」一个活跃待办")
	assert.Equal(t, strconv.Itoa(agent.ID), next[0].Assignee,
		"分配后活跃待办必须归属新处理人，而不是管理员或发起人")

	vars, err := f.client.ProcessInstance.Get(f.ctx, instance.ID)
	require.NoError(t, err)
	assert.Equal(t, float64(agent.ID), vars.Variables["requester_id"],
		"requester_id 变量必须引导到新处理人（待办认领维度，非 ticket.requester_id）")
	assert.Equal(t, float64(agent.ID), vars.Variables["assignee_id"],
		"assignee_id 变量必须同步引导到新处理人，供显式派单优先判据使用")
}

// 反向锁：被用户显式认领（assigned_by 非空）的任务不受分配动作回收，
// 归属校验保持严格（业务动作不得偷走别人主动认领的任务）。
func TestAssignTicketDoesNotStealExplicitlyClaimedTask(t *testing.T) {
	f := newTicketWorkflowAdvanceFixture(t)

	holder, err := f.client.User.Create().
		SetUsername("assign_steer_holder").
		SetEmail("assign_steer_holder@example.com").SetName("原认领坐席").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	admin, err := f.client.User.Create().
		SetUsername("assign_steer_admin2").
		SetEmail("assign_steer_admin2@example.com").SetName("租户管理员").
		SetPasswordHash("hash").SetRole("admin").SetActive(true).
		SetTenantID(f.tenantID).Save(f.ctx)
	require.NoError(t, err)

	tk, err := f.client.Ticket.Create().
		SetTitle("显式认领不可回收回归").SetDescription("分配动作不得回收用户主动认领的任务").
		SetStatus("new").SetType("incident").SetPriority("medium").
		SetTicketNumber("TKT-ASSIGN-STEER-2").
		SetRequesterID(holder.ID).SetTenantID(f.tenantID).SetVersion(1).
		Save(f.ctx)
	require.NoError(t, err)

	instance, err := f.engine.StartProcess(
		f.actorCtxValue(), "ticket_advance_e2e", "ticket:"+strconv.Itoa(tk.ID),
		map[string]interface{}{"business_id": tk.ID, "ticket_id": tk.ID, "requester_id": holder.ID})
	require.NoError(t, err)

	pending, err := f.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceIDEQ(instance.ID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		First(f.ctx)
	require.NoError(t, err)

	// 模拟「用户主动认领」：显式写入任务受理人 + assigned_by，来源不再是回落/待指派。
	tv := pending.TaskVariables
	tv["assigned_by"] = admin.ID
	saved, err := f.client.ProcessTask.UpdateOneID(pending.ID).
		SetAssignee(strconv.Itoa(holder.ID)).
		SetTaskVariables(tv).
		Save(f.ctx)
	require.NoError(t, err)
	require.Equal(t, strconv.Itoa(holder.ID), saved.Assignee)
	require.Equal(t, float64(admin.ID), saved.TaskVariables["assigned_by"])

	err = advanceTicketWorkflowSteer(f.ctx, f.client, f.logger, f.tenantID, admin.ID, tk.ID,
		"assign", "", "new", 0, holder.ID)
	require.Error(t, err, "显式认领的任务必须保持归属校验，不得被分配动作静默回收")
}
