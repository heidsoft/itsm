package bpmn

import (
	"context"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/internal/commandbus"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ============================================================================
// ticket_task 通知（codex 审计 P2-08）：
// 旧实现调用的是恒返回 nil 的空通知服务，通知没发生也返回 ServiceTask 成功，
// worker 以成功写完成凭据、永不重试。本组用例守住三条：
//   1. 通知必须真的进入可靠投递队列（operational_commands）；
//   2. 通知发不出去必须显式失败，不得返回成功；
//   3. 分配动作不得复活终态工单。
// ============================================================================

type ticketNotifyEnv struct {
	client    *ent.Client
	handler   *TicketServiceTaskHandler
	ctx       context.Context
	tenantID  int
	requester *ent.User
	assignee  *ent.User
}

func setupTicketNotifyTest(t *testing.T, name string) *ticketNotifyEnv {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_notify_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	logger := zaptest.NewLogger(t).Sugar()
	handler := NewTicketServiceTaskHandler(client, logger)

	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("Notify Tenant " + name).SetCode("notify" + name).
		SetDomain("notify" + name + ".test").SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	requester, err := client.User.Create().
		SetUsername("requester_" + name).SetEmail("requester_" + name + "@test.com").
		SetName("请求人").SetPasswordHash("hash").SetRole("end_user").
		SetActive(true).SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	assignee, err := client.User.Create().
		SetUsername("assignee_" + name).SetEmail("assignee_" + name + "@test.com").
		SetName("处理人").SetPasswordHash("hash").SetRole("agent").
		SetActive(true).SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	workflowCtx := context.WithValue(ctx, BPMNTenantIDContextKey, tenant.ID)
	return &ticketNotifyEnv{
		client: client, handler: handler, ctx: workflowCtx,
		tenantID: tenant.ID, requester: requester, assignee: assignee,
	}
}

func (env *ticketNotifyEnv) createTicket(t *testing.T, suffix string, requesterID, assigneeID int) *ent.Ticket {
	t.Helper()
	if requesterID <= 0 {
		// requester_id 是 Positive + Required 边，0 连建都建不出来——
		// 「无收件人」这条失败路径在生产只能由未分配的 assignee 触发。
		t.Fatalf("夹具不合法：requester_id 必须为正，实际 %d", requesterID)
	}
	create := env.client.Ticket.Create().
		SetTitle("通知用例工单 " + suffix).
		SetTicketNumber(fmt.Sprintf("TKT-NOTIFY-%s-%d", suffix, time.Now().UnixNano())).
		SetStatus("open").
		SetPriority("medium").
		SetType("incident").
		SetRequesterID(requesterID).
		SetTenantID(env.tenantID)
	if assigneeID > 0 {
		// 显式传 0 会被外键拒绝（不是 NULL），未分配必须不写这个字段。
		create = create.SetAssigneeID(assigneeID)
	}
	tk, err := create.Save(env.ctx)
	require.NoError(t, err)
	return tk
}

// deliverCommands 查询已入箱的通知投递命令。
func (env *ticketNotifyEnv) deliverCommands(t *testing.T) []*ent.OperationalCommand {
	t.Helper()
	cmds, err := env.client.OperationalCommand.Query().
		Where(operationalcommand.CommandTypeEQ(commandbus.CommandDeliverNotification)).
		All(env.ctx)
	require.NoError(t, err)
	return cmds
}

// TestTicketNotifyRequester_EnqueuesDelivery 通知请求人必须进入可靠投递队列，
// 而不是打一行「已通知」的成功日志。
func TestTicketNotifyRequester_EnqueuesDelivery(t *testing.T) {
	env := setupTicketNotifyTest(t, "requester")
	tk := env.createTicket(t, "req", env.requester.ID, 0)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "notify_requester",
		"content":     "您的工单已受理",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)

	cmds := env.deliverCommands(t)
	require.Len(t, cmds, 1, "通知必须入箱，否则 worker 无从投递")
	assert.Equal(t, commandbus.CommandDeliverNotification, cmds[0].CommandType)
	assert.Equal(t, "ticket", cmds[0].AggregateType)
	assert.Equal(t, tk.ID, cmds[0].AggregateID)
}

// TestTicketNotifyHandler_FailsWhenUnassigned 未分配处理人时必须显式失败：
// 返回成功等于让完成凭据为一件没发生的事背书。
// （requester_id 是 Positive+Required，生产建不出无请求人的工单；
// assignee_id 才是可空的那条，「无收件人」在真实数据里只能长这样。）
func TestTicketNotifyHandler_FailsWhenUnassigned(t *testing.T) {
	env := setupTicketNotifyTest(t, "no_assignee")
	tk := env.createTicket(t, "noasg", env.requester.ID, 0)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "notify_handler",
		"content":     "无处理人的通知",
	})
	require.Error(t, err, "没有收件人时必须失败，不得返回成功")
	if result != nil {
		assert.False(t, result.Success, "失败回执不得标记为成功")
	}
	assert.Empty(t, env.deliverCommands(t))
}

// TestTicketNotifyRequester_FailsWhenRecipientInactive 收件人被停用：
// 入队校验必须失败并上抛，不能 Warn 之后照常返回成功。
func TestTicketNotifyRequester_FailsWhenRecipientInactive(t *testing.T) {
	env := setupTicketNotifyTest(t, "inactive_requester")
	tk := env.createTicket(t, "inactive", env.requester.ID, 0)

	_, err := env.client.User.UpdateOneID(env.requester.ID).SetActive(false).Save(env.ctx)
	require.NoError(t, err)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "notify_requester",
		"content":     "停用收件人的通知",
	})
	require.Error(t, err, "收件人不可投递必须失败，不得假成功")
	if result != nil {
		assert.False(t, result.Success)
	}
	assert.Empty(t, env.deliverCommands(t))
}

// TestTicketNotifyHandler_EnqueuesDelivery 通知处理人同样入箱。
func TestTicketNotifyHandler_EnqueuesDelivery(t *testing.T) {
	env := setupTicketNotifyTest(t, "handler")
	tk := env.createTicket(t, "hnd", env.requester.ID, env.assignee.ID)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "notify_handler",
		"content":     "有新工单指派给你",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)
	require.Len(t, env.deliverCommands(t), 1)
}

// TestTicketNotify_DefaultContentWhenOmitted 内置模板不显式传 content 时，
// notify_handler/notify_requester 也必须生成可投递内容，而不是因空内容死信。
func TestTicketNotify_DefaultContentWhenOmitted(t *testing.T) {
	env := setupTicketNotifyTest(t, "default_content")
	tk := env.createTicket(t, "fallback", env.requester.ID, env.assignee.ID)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "notify_handler",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)
	require.Len(t, env.deliverCommands(t), 1, "缺省内容也必须入箱投递")
}

// TestTicketAssign_EnqueuesAssignmentNotification 分配动作必须同时入箱指派提醒。
// 用 new 状态覆盖「合法迁移」分支：new→assigned 在权威状态机里允许。
func TestTicketAssign_EnqueuesAssignmentNotification(t *testing.T) {
	env := setupTicketNotifyTest(t, "assign")
	tk := env.createTicket(t, "asg", env.requester.ID, 0)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetStatus(common.TicketStatusNew).Save(env.ctx)
	require.NoError(t, err)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "assign",
		"assignee_id": float64(env.assignee.ID),
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, env.assignee.ID, after.AssigneeID)
	assert.Equal(t, common.TicketStatusAssigned, after.Status, "new→assigned 是合法迁移")

	require.Len(t, env.deliverCommands(t), 1, "分配必须入箱指派提醒")
}

// TestTicketAssign_KeepsStatusWhenTransitionIllegal 分配不改状态机不允许的
// 状态：open→assigned 非法，分配只换处理人，不得强行写 assigned。
func TestTicketAssign_KeepsStatusWhenTransitionIllegal(t *testing.T) {
	env := setupTicketNotifyTest(t, "assign_illegal")
	tk := env.createTicket(t, "asgill", env.requester.ID, 0) // 初始 open

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "assign",
		"assignee_id": float64(env.assignee.ID),
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success, "分配本身仍然成功")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, env.assignee.ID, after.AssigneeID, "处理人必须写入")
	assert.Equal(t, common.TicketStatusOpen, after.Status, "非法迁移不得强写 assigned")
}

// TestTicketAssign_DoesNotResurrectClosedTicket 分配动作不得改写已关闭工单——
// 不仅状态迁移必须过权威状态机，终态工单的 assignee_id 也不得被服务任务改写
// （QA-0425：旧实现「保留 closed 状态但照写 assignee 并返回成功」是终态业务事实
// 被改写，且会入箱一条对已关闭工单的指派通知）。
func TestTicketAssign_DoesNotResurrectClosedTicket(t *testing.T) {
	env := setupTicketNotifyTest(t, "closed_assign")
	tk := env.createTicket(t, "closed", env.requester.ID, 0)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetStatus("closed").Save(env.ctx)
	require.NoError(t, err)

	_, err = env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "assign",
		"assignee_id": float64(env.assignee.ID),
	})
	require.Error(t, err, "终态工单不得被分配动作改写")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "closed", after.Status, "终态工单不得被分配动作复活")
	assert.Equal(t, 0, after.AssigneeID, "终态工单的处理人不得被改写")
	assert.Empty(t, env.deliverCommands(t), "终态工单不得入箱指派通知")
}

// TestTicketEscalate_KeepsLegalTicketStatus 升级只提优先级：
// tickets.status 词表没有 escalated（那是 incident 的状态），
// 写它会被数据库 CHECK 约束拒绝，导致 escalate 动作在生产必然失败。
func TestTicketEscalate_KeepsLegalTicketStatus(t *testing.T) {
	env := setupTicketNotifyTest(t, "escalate")
	tk := env.createTicket(t, "esc", env.requester.ID, env.assignee.ID)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id":       tk.ID,
		"action":            "escalate",
		"escalate_to":       "critical",
		"escalation_reason": "影响面扩大",
		"notify_admin_ids":  []int{env.assignee.ID},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "critical", after.Priority, "升级必须提高优先级")
	assert.True(t, common.StatusValueAllowed("tickets", "status", after.Status),
		"升级后的状态必须在 tickets.status 词表内，实际 %q", after.Status)

	require.Len(t, env.deliverCommands(t), 1, "升级必须入箱通知管理员")
}

// TestTicketNotify_SameIdempotencyKeyEnqueuesOnce 生产链路里 ServiceTask 恒以
// task=nil 调用，幂等只能来自命令级 _idempotencyKey。旧 occurrenceKey 在这种
// 输入下落到 unixNano，同一命令重试会重复入箱（codex 审计 P2-08 幂等缺口）。
func TestTicketNotify_SameIdempotencyKeyEnqueuesOnce(t *testing.T) {
	env := setupTicketNotifyTest(t, "idem")
	tk := env.createTicket(t, "idem", env.requester.ID, 0)

	vars := map[string]interface{}{
		"business_id":     tk.ID,
		"action":          "notify_requester",
		"content":         "重试也不该重复入箱",
		"_idempotencyKey": "cmd-abc-123",
		"_commandId":      float64(4242),
	}

	for i := 0; i < 3; i++ {
		result, err := env.handler.Execute(env.ctx, nil, vars)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.Success, "第 %d 次执行", i+1)
	}

	cmds := env.deliverCommands(t)
	require.Len(t, cmds, 1, "同一命令幂等键重复触发只能入箱一次，实际 %d", len(cmds))
}

// ============================================================================
// QA-0425：ticket_task 的 assign / escalate 补齐与 update_status 同族守卫
//   1. 处理人必须同租户、启用、未软删——否则跨租/停用 ID 先被写进
//      ticket.assignee_id，直到通知入箱才失败（部分写入 + 跨租引用）；
//   2. 终态（closed/cancelled）工单禁止被服务任务改派或改优先级；
//   3. escalate 目标优先级必须在工单词表内且不得降级，同值重放幂等 no-op；
//   4. 软删工单不可被任何 ticket_task 动作改写；
//   5. 写入带 version CAS，读后并发改写必须失败而不是静默覆盖。
// ============================================================================

// createOtherTenantUser 在他租建一个用户，用于跨租处理人负例。
func (env *ticketNotifyEnv) createOtherTenantUser(t *testing.T, code string) *ent.User {
	t.Helper()
	ctx := context.Background()
	tenant, err := env.client.Tenant.Create().
		SetName("Other Tenant " + code).SetCode(code).SetDomain(code + ".test").SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	u, err := env.client.User.Create().
		SetUsername("other_" + code).SetEmail("other_" + code + "@test.com").SetName("他租用户").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

// createInactiveSameTenantUser 在本租建一个停用用户（停用 ≠ 删除，仍带 deleted_at 为空）。
func (env *ticketNotifyEnv) createInactiveSameTenantUser(t *testing.T, name string) *ent.User {
	t.Helper()
	u, err := env.client.User.Create().
		SetUsername("inactive_" + name).SetEmail("inactive_" + name + "@test.com").SetName("停用处理人").
		SetPasswordHash("hash").SetRole("agent").SetActive(false).SetTenantID(env.tenantID).
		Save(env.ctx)
	require.NoError(t, err)
	return u
}

// ticketVersionBumpAfterRead 在 getTicket 的 TicketQuery 返回后把同一行 version +1，
// 精确模拟「读校验」与「条件写入」之间的并发改写窗口。只触发一次，不触碰产品代码。
type ticketVersionBumpAfterRead struct {
	client   *ent.Client
	ticketID int
	fired    bool
}

func (i *ticketVersionBumpAfterRead) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.TicketQuery); !ok {
				return value, err
			}
			// Only(ctx) 经驱动返回 []*ent.Ticket（ent 的 Only 走 All 路径），
			// 同时兼容直接返回单实体的形态。
			var tk *ent.Ticket
			switch v := value.(type) {
			case []*ent.Ticket:
				for _, row := range v {
					if row != nil && row.ID == i.ticketID {
						tk = row
					}
				}
			case *ent.Ticket:
				if v != nil && v.ID == i.ticketID {
					tk = v
				}
			}
			if tk == nil {
				return value, err
			}
			i.fired = true
			if _, bumpErr := i.client.Ticket.UpdateOneID(i.ticketID).
				SetVersion(tk.Version + 1).Save(ctx); bumpErr != nil {
				return value, bumpErr
			}
			return value, nil
		})
	})
}

func TestTicketAssign_RejectsIneligibleAssignee(t *testing.T) {
	env := setupTicketNotifyTest(t, "assign_ineligible")
	foreign := env.createOtherTenantUser(t, "assignforeign")
	inactive := env.createInactiveSameTenantUser(t, "assign")

	cases := []struct {
		name       string
		suffix     string
		assigneeID int
	}{
		{"跨租户处理人", "foreign", foreign.ID},
		{"同租户停用处理人", "inactive", inactive.ID},
		{"不存在的处理人", "missing", 999999},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := env.createTicket(t, tc.suffix, env.requester.ID, 0)

			_, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
				"business_id": tk.ID,
				"action":      "assign",
				"assignee_id": float64(tc.assigneeID),
			})
			require.Error(t, err, "不合格处理人必须被拒绝，而不是先写入 assignee_id 再在通知阶段失败")

			after, err := env.client.Ticket.Get(env.ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, 0, after.AssigneeID, "拒绝后不得留下跨租/停用/悬空处理人引用")
			assert.Equal(t, "open", after.Status, "拒绝后状态不变")
			assert.Equal(t, tk.Version, after.Version, "拒绝后版本不变")
			assert.Empty(t, env.deliverCommands(t), "拒绝后不得入箱指派通知")
		})
	}
}

func TestTicketAssign_RejectsTerminalTicket(t *testing.T) {
	for _, status := range []string{common.TicketStatusClosed, common.TicketStatusCancelled} {
		t.Run(status, func(t *testing.T) {
			env := setupTicketNotifyTest(t, "assign_terminal_"+status)
			tk := env.createTicket(t, "term", env.requester.ID, 0)
			_, err := env.client.Ticket.UpdateOneID(tk.ID).SetStatus(status).Save(env.ctx)
			require.NoError(t, err)

			_, err = env.handler.Execute(env.ctx, nil, map[string]interface{}{
				"business_id": tk.ID,
				"action":      "assign",
				"assignee_id": float64(env.assignee.ID),
			})
			require.Error(t, err, "终态工单不得被服务任务改派")

			after, err := env.client.Ticket.Get(env.ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, status, after.Status)
			assert.Equal(t, 0, after.AssigneeID, "终态工单的 assignee_id 不得被改写")
			assert.Empty(t, env.deliverCommands(t), "终态工单不得入箱指派通知")
		})
	}
}

func TestTicketAssign_IncrementsVersionOnSuccess(t *testing.T) {
	env := setupTicketNotifyTest(t, "assign_version")
	tk := env.createTicket(t, "ver", env.requester.ID, 0)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "assign",
		"assignee_id": float64(env.assignee.ID),
	})
	require.NoError(t, err)
	require.True(t, result.Success)

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, env.assignee.ID, after.AssigneeID)
	assert.Equal(t, tk.Version+1, after.Version, "服务任务写工单必须推进乐观锁版本")
}

func TestTicketAssign_CASRejectsConcurrentModification(t *testing.T) {
	env := setupTicketNotifyTest(t, "assign_cas")
	tk := env.createTicket(t, "cas", env.requester.ID, 0)
	race := &ticketVersionBumpAfterRead{client: env.client, ticketID: tk.ID}
	env.client.Intercept(race.Intercept())

	_, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "assign",
		"assignee_id": float64(env.assignee.ID),
	})
	require.True(t, race.fired, "拦截器必须在 getTicket 读路径触发，否则本例是假绿")
	require.Error(t, err, "读后并发改写必须让条件写入失败，而不是覆盖")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, after.AssigneeID, "并发失败方不得覆盖处理人")
	assert.Equal(t, tk.Version+1, after.Version, "版本只推进并发写者那一次")
	assert.Empty(t, env.deliverCommands(t), "写入失败不得入箱通知")
}

func TestTicketEscalate_RejectsInvalidPriorityAndDowngrade(t *testing.T) {
	cases := []struct {
		name          string
		currentPrio   string
		escalateTo    string
		wantErrSubstr string
	}{
		{"词表外优先级", "medium", "super-urgent", "词表"},
		{"降级 critical→high", "critical", "high", "降级"},
		{"降级 urgent→medium", "urgent", "medium", "降级"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupTicketNotifyTest(t, "esc_bad")
			tk := env.createTicket(t, "escbad", env.requester.ID, env.assignee.ID)
			_, err := env.client.Ticket.UpdateOneID(tk.ID).SetPriority(tc.currentPrio).Save(env.ctx)
			require.NoError(t, err)

			_, err = env.handler.Execute(env.ctx, nil, map[string]interface{}{
				"business_id":      tk.ID,
				"action":           "escalate",
				"escalate_to":      tc.escalateTo,
				"notify_admin_ids": []int{env.assignee.ID},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrSubstr)

			after, err := env.client.Ticket.Get(env.ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.currentPrio, after.Priority, "被拒绝的升级不得改写优先级")
			assert.Equal(t, tk.Version, after.Version, "被拒绝的升级不得推进版本")
			assert.Empty(t, env.deliverCommands(t), "被拒绝的升级不得入箱通知")
		})
	}
}

func TestTicketEscalate_RejectsTerminalTicket(t *testing.T) {
	env := setupTicketNotifyTest(t, "esc_terminal")
	tk := env.createTicket(t, "escterm", env.requester.ID, env.assignee.ID)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetStatus(common.TicketStatusClosed).Save(env.ctx)
	require.NoError(t, err)

	_, err = env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id":      tk.ID,
		"action":           "escalate",
		"escalate_to":      "critical",
		"notify_admin_ids": []int{env.assignee.ID},
	})
	require.Error(t, err, "终态工单不得被服务任务改优先级")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, common.TicketStatusClosed, after.Status)
	assert.Equal(t, "medium", after.Priority)
	assert.Empty(t, env.deliverCommands(t))
}

func TestTicketEscalate_IdempotentWhenAlreadyAtTarget(t *testing.T) {
	env := setupTicketNotifyTest(t, "esc_noop")
	tk := env.createTicket(t, "escnoop", env.requester.ID, env.assignee.ID)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetPriority("high").Save(env.ctx)
	require.NoError(t, err)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "escalate",
		"escalate_to": "high",
	})
	require.NoError(t, err, "同值重放应幂等成功而不是报错")
	require.NotNil(t, result)
	assert.True(t, result.Success)

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "high", after.Priority)
	assert.Equal(t, tk.Version, after.Version, "无变化的幂等重放不得推进版本")
	assert.Empty(t, env.deliverCommands(t), "未配置通知对象时 no-op 不产生投递")
}

// TestTicketEscalate_NoOpStillDeliversConfiguredNotice 已是目标优先级时若配置了
// notify_admin_ids，升级通知仍须入箱；入箱失败（如收件人停用/他租）必须显式失败，
// 不能因「工单已是目标优先级」就返回成功而把通知失败吞掉。
func TestTicketEscalate_NoOpStillDeliversConfiguredNotice(t *testing.T) {
	env := setupTicketNotifyTest(t, "esc_noop_notify")
	tk := env.createTicket(t, "escnoopn", env.requester.ID, env.assignee.ID)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetPriority("high").Save(env.ctx)
	require.NoError(t, err)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id":      tk.ID,
		"action":           "escalate",
		"escalate_to":      "high",
		"notify_admin_ids": []int{env.assignee.ID},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)
	require.Len(t, env.deliverCommands(t), 1, "已配置升级通知时 no-op 也必须入箱")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, tk.Version, after.Version, "no-op 仍不得推进版本")

	// 收件人不合格（他租用户）时 no-op 分支也不得返回成功。
	foreign := env.createOtherTenantUser(t, "escnoopforeign")
	_, err = env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id":      tk.ID,
		"action":           "escalate",
		"escalate_to":      "high",
		"notify_admin_ids": []int{foreign.ID},
	})
	require.Error(t, err, "通知入箱失败不得被 no-op 分支伪装成成功")
	assert.Len(t, env.deliverCommands(t), 1, "失败的通知不得入箱")
}

// TestTicketEscalate_OmittedTargetNeverDowngrades 内置模板省略 escalate_to 时默认目标
// 是 high：工单已是 urgent/critical 时升级动作必须幂等成功且不得被改回 high。
func TestTicketEscalate_OmittedTargetNeverDowngrades(t *testing.T) {
	for _, current := range []string{"urgent", common.PriorityCritical} {
		t.Run(current, func(t *testing.T) {
			env := setupTicketNotifyTest(t, "esc_default_"+current)
			tk := env.createTicket(t, "escdef", env.requester.ID, env.assignee.ID)
			_, err := env.client.Ticket.UpdateOneID(tk.ID).SetPriority(current).Save(env.ctx)
			require.NoError(t, err)

			result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
				"business_id": tk.ID,
				"action":      "escalate",
			})
			require.NoError(t, err, "模板省略 escalate_to 时，高优先级工单不得因升级动作失败")
			require.NotNil(t, result)
			assert.True(t, result.Success)

			after, err := env.client.Ticket.Get(env.ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, current, after.Priority, "升级动作不得反向降级")
			assert.Equal(t, tk.Version, after.Version, "no-op 不得推进版本")
			assert.Empty(t, env.deliverCommands(t), "no-op 不得入箱升级通知")
		})
	}
}

func TestTicketEscalate_IncrementsVersionOnSuccess(t *testing.T) {
	env := setupTicketNotifyTest(t, "esc_version")
	tk := env.createTicket(t, "escver", env.requester.ID, env.assignee.ID)

	result, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "escalate",
		"escalate_to": "high",
	})
	require.NoError(t, err)
	require.True(t, result.Success)

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "high", after.Priority)
	assert.Equal(t, tk.Version+1, after.Version, "服务任务写工单必须推进乐观锁版本")
}

func TestTicketEscalate_CASRejectsConcurrentModification(t *testing.T) {
	env := setupTicketNotifyTest(t, "esc_cas")
	tk := env.createTicket(t, "esccas", env.requester.ID, env.assignee.ID)
	race := &ticketVersionBumpAfterRead{client: env.client, ticketID: tk.ID}
	env.client.Intercept(race.Intercept())

	_, err := env.handler.Execute(env.ctx, nil, map[string]interface{}{
		"business_id": tk.ID,
		"action":      "escalate",
		"escalate_to": "critical",
	})
	require.True(t, race.fired, "拦截器必须在 getTicket 读路径触发，否则本例是假绿")
	require.Error(t, err, "读后并发改写必须让条件写入失败，而不是覆盖")

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "medium", after.Priority, "并发失败方不得覆盖优先级")
	assert.Equal(t, tk.Version+1, after.Version, "版本只推进并发写者那一次")
}

func TestTicketTask_RejectsSoftDeletedTicket(t *testing.T) {
	env := setupTicketNotifyTest(t, "soft_deleted")
	tk := env.createTicket(t, "deleted", env.requester.ID, 0)
	_, err := env.client.Ticket.UpdateOneID(tk.ID).SetDeletedAt(time.Now()).Save(env.ctx)
	require.NoError(t, err)

	actions := []map[string]interface{}{
		{"action": "assign", "assignee_id": float64(env.assignee.ID)},
		{"action": "escalate", "escalate_to": "high"},
		{"action": "update_status", "new_status": "in_progress"},
		{"action": "notify_requester", "content": "软删工单通知"},
	}
	for _, vars := range actions {
		vars["business_id"] = tk.ID
		_, err := env.handler.Execute(env.ctx, nil, vars)
		require.Error(t, err, "软删工单不得被 ticket_task 动作 %v 改写", vars["action"])
	}

	after, err := env.client.Ticket.Get(env.ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, after.AssigneeID)
	assert.Equal(t, "medium", after.Priority)
	assert.Equal(t, "open", after.Status)
	assert.Equal(t, tk.Version, after.Version)
	assert.Empty(t, env.deliverCommands(t), "软删工单不得入箱任何通知")
}
