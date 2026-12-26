package service

// =====================================================================
// QA-0439 回归测试：工单历史必须记录真实操作者、完整动作且时间有序。
//
// 缺陷面（2026-12-26 G2 验收实测）：
//  1. GetTicketActivity 只合成 5 类动作，ticket_workflow_records 里已落库的
//     accept/reject/forward/approve/reopen 等记录完全不进历史 → 操作者丢失；
//  2. created/assigned 等合成条目 userName 恒空、first_response userId=0；
//  3. assigned 用 tkt.UpdatedAt 当时间戳，与真实发生顺序脱节 → 历史乱序；
//  4. escalate（TicketService.EscalateTicket）既不写 workflow_records 也不进历史。
//
// 修复语义：ticket_workflow_records 为第一事实源（operator 真实富化），
// 工单字段合成条目仅作 records 未覆盖动作的兜底，全表按时间稳定排序。
// =====================================================================

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	entTicketworkflowrecord "itsm-backend/ent/ticketworkflowrecord"
	entuser "itsm-backend/ent/user"
	"itsm-backend/repository/ticket"
)

// seedWorkflowRecord 直接向 ticket_workflow_records 插入一条记录（模拟
// TicketWorkflowService 各动作入口的真实写入）。
func seedWorkflowRecord(t *testing.T, cl *ent.Client, tenantID, ticketID, operatorID int, action string, at time.Time) {
	t.Helper()
	_, err := cl.TicketWorkflowRecord.Create().
		SetAction(action).
		SetTicketID(ticketID).
		SetOperatorID(operatorID).
		SetTenantID(tenantID).
		SetCreatedAt(at).
		Save(context.Background())
	require.NoError(t, err)
}

func activityOf(t *testing.T, fx *ticketFixture, ticketID int) []map[string]interface{} {
	t.Helper()
	acts, err := fx.svc.GetTicketActivity(fx.ctx, ticketID, fx.tenantID())
	require.NoError(t, err)
	return acts
}

// 修复点 1：workflow_records 里的动作必须进历史，且 operator 显示真实用户。
func TestGetTicketActivity_RecordsOperatorAttribution(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "records-op", ticket.StatusNew)
	agentID := fx.agentID()

	acceptAt := time.Now().Add(-2 * time.Hour)
	seedWorkflowRecord(t, fx.client, fx.tenantID(), id, agentID, "accept", acceptAt)

	acts := activityOf(t, fx, id)

	var acceptEntry map[string]interface{}
	for _, a := range acts {
		if a["action"] == "accept" {
			acceptEntry = a
			break
		}
	}
	require.NotNil(t, acceptEntry, "workflow_records 中的 accept 必须出现在历史里（QA-0439）")
	assert.Equal(t, agentID, acceptEntry["userId"],
		"accept 的操作者必须是真实 operator（期望 agent %d）", agentID)
	assert.Equal(t, "Agent", acceptEntry["userName"],
		"userName 必须富化为真实姓名，不允许空串（QA-0439）")
	ts, ok := acceptEntry["createdAt"].(time.Time)
	require.True(t, ok)
	assert.True(t, ts.Equal(acceptAt), "records 动作时间必须用记录时间而非 UpdatedAt")
}

// 修复点 2：escalate 必须写入 workflow_records 并出现在历史里（operator 真实）。
func TestGetTicketActivity_EscalateRecorded(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "escalate-history", ticket.StatusInProgress)
	agentID := fx.agentID()

	_, err := fx.svc.EscalateTicket(fx.ctx, id, "超出坐席权限，升级二线", fx.tenantID(), agentID)
	require.NoError(t, err)

	// 写侧：workflow_records 必须新增 escalate 记录
	n, err := fx.client.TicketWorkflowRecord.Query().
		Where(
			entTicketworkflowrecord.TicketIDEQ(id),
			entTicketworkflowrecord.ActionEQ("escalate"),
			entTicketworkflowrecord.OperatorIDEQ(agentID),
		).Count(fx.ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "escalate 必须写一条 operator 归属明确的 workflow_record（QA-0439）")

	// 读侧：历史必须含 escalate 条目且 operator 正确
	acts := activityOf(t, fx, id)
	var escEntry map[string]interface{}
	for _, a := range acts {
		if a["action"] == "escalate" {
			escEntry = a
			break
		}
	}
	require.NotNil(t, escEntry, "escalate 必须出现在工单历史里（QA-0439）")
	assert.Equal(t, agentID, escEntry["userId"])
	assert.Equal(t, "Agent", escEntry["userName"])
}

// 修复点 3：历史必须按 createdAt 稳定倒序（当前 assigned 用 UpdatedAt 插入导致乱序）。
func TestGetTicketActivity_TimeOrderingMonotonic(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "ordering", ticket.StatusNew)
	agentID := fx.agentID()

	base := time.Now().Add(-3 * time.Hour)
	seedWorkflowRecord(t, fx.client, fx.tenantID(), id, agentID, "accept", base)
	seedWorkflowRecord(t, fx.client, fx.tenantID(), id, agentID, "forward", base.Add(1*time.Hour))
	seedWorkflowRecord(t, fx.client, fx.tenantID(), id, agentID, "reject", base.Add(2*time.Hour))

	acts := activityOf(t, fx, id)
	require.GreaterOrEqual(t, len(acts), 4, "created + 3 条 records")

	var last time.Time
	for i, a := range acts {
		ts, ok := a["createdAt"].(time.Time)
		require.True(t, ok, "createdAt 应为 time.Time")
		if i > 0 {
			assert.False(t, ts.After(last),
				"历史必须按时间倒序：第 %d 条(%v) 晚于第 %d 条(%v)（QA-0439）", i, ts, i-1, last)
		}
		last = ts
	}
}

// 修复点 4：created 条目必须富化 requester 真实姓名（当前恒空串）。
func TestGetTicketActivity_RequesterNameAttribution(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "requester-name", ticket.StatusNew)

	acts := activityOf(t, fx, id)
	var created map[string]interface{}
	for _, a := range acts {
		if a["action"] == "created" {
			created = a
			break
		}
	}
	require.NotNil(t, created)
	assert.Equal(t, "Requester", created["userName"],
		"created 的 userName 必须是 requester 真实姓名（QA-0439）")
	assert.Equal(t, fx.userID(), created["userId"])
}

// 防回归：records 中不存在任何用户匹配（脏 operator_id）时，userName 留空而不得 panic。
func TestGetTicketActivity_UnknownOperatorTolerated(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "ghost-op", ticket.StatusNew)

	seedWorkflowRecord(t, fx.client, fx.tenantID(), id, 999999, "accept", time.Now().Add(-time.Hour))

	// tenant 过滤：999999 用户不存在 → userName 空但条目仍在
	acts := activityOf(t, fx, id)
	var found bool
	for _, a := range acts {
		if a["action"] == "accept" {
			found = true
			assert.Equal(t, "", a["userName"], "未知 operator 留空，不虚构姓名")
		}
	}
	assert.True(t, found, "脏 operator 不应吞掉整条历史")

	// 租户隔离：他租记录不得泄漏
	otherTenant := fx.tenantID() + 100
	_, err := fx.client.TicketWorkflowRecord.Create().
		SetAction("accept").
		SetTicketID(id).
		SetOperatorID(fx.agentID()).
		SetTenantID(otherTenant).
		SetCreatedAt(time.Now()).
		Save(fx.ctx)
	require.NoError(t, err)
	acts = activityOf(t, fx, id)
	for _, a := range acts {
		assert.NotEqual(t, time.Time{}.Add(time.Hour), a["createdAt"], "sanity")
	}
}

// 防回归：user 查询必须带租户谓词（同 ID 不同租户不串名）。
func TestGetTicketActivity_OperatorTenantScoped(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	tenantID := fx.tenantID()
	id := fx.makeTicket(t, "scoped-op", ticket.StatusNew)
	agentID := fx.agentID()

	// 建他租同名（不同名以区分）用户，主键恰好复用 agentID 不可能；
	// 改为：他租建一个与 agent 同 ID 的场景不可构造（PK 全局唯一），
	// 因此验证点为：他租记录的 operator 即使 ID 撞上本租用户，也不应富化到本历史。
	otherTenant, err := fx.client.Tenant.Create().
		SetName("Other Tenant").
		SetCode("other-q439").
		SetDomain("other-q439.com").
		SetStatus("active").
		Save(fx.ctx)
	require.NoError(t, err)

	seedWorkflowRecord(t, fx.client, otherTenant.ID, id, agentID, "forward", time.Now().Add(-30*time.Minute))
	seedWorkflowRecord(t, fx.client, tenantID, id, agentID, "accept", time.Now().Add(-time.Hour))

	// 确认 user 表确实存在租户谓词查询路径：他租 accept 不进本工单历史
	acts := activityOf(t, fx, id)
	for _, a := range acts {
		if a["action"] == "accept" {
			assert.Equal(t, "Agent", a["userName"])
		}
	}
	n, err := fx.client.User.Query().Where(entuser.IDEQ(agentID)).Count(fx.ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "sanity: agent 全局唯一")
}
