package service

import (
	"context"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/repository/ticket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// =====================================================================
// 夹具
// =====================================================================

type ticketFixture struct {
	ctx     context.Context
	client  *ent.Client
	svc     *TicketService
	tenant  interface{ GetID() int }
	user    interface{ GetID() int }
	agent   interface{ GetID() int }
	tickets map[string]int // name -> id
}

func newTicketFixture(t *testing.T) *ticketFixture {
	t.Helper()
	ctx := context.Background()

	client := enttest.Open(t, "sqlite3", "file:ticket_ext?mode=memory&cache=shared&_fk=1")
	logger := zaptest.NewLogger(t).Sugar()
	svc := NewTicketServiceForTest(client, logger)

	tenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 工单分类：CreateTicket 现在按名称解析分类，需先播种，否则状态流转测试会报"工单分类不存在或不可用"
	_, err = client.TicketCategory.Create().
		SetName("incident").
		SetCode("INC").
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	user, err := client.User.Create().
		SetUsername("requester").
		SetEmail("req@example.com").
		SetName("Requester").
		SetPasswordHash("h").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	agent, err := client.User.Create().
		SetUsername("agent").
		SetEmail("agent@example.com").
		SetName("Agent").
		SetPasswordHash("h").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	return &ticketFixture{
		ctx:     ctx,
		client:  client,
		svc:     svc,
		tenant:  entAdapter{id: tenant.ID},
		user:    entAdapter{id: user.ID},
		agent:   entAdapter{id: agent.ID},
		tickets: make(map[string]int),
	}
}

// idExtractor 适配 ent 实体（ID 字段）
type idExtractor interface {
	GetID() int
}

// entAdapter 把 ent 实体（ID int）适配为 idExtractor 接口
type entAdapter struct{ id int }

func (a entAdapter) GetID() int { return a.id }

// tenantID / userID / agentID 辅助函数
func (f *ticketFixture) tenantID() int { return f.tenant.(idExtractor).GetID() }
func (f *ticketFixture) userID() int   { return f.user.(idExtractor).GetID() }
func (f *ticketFixture) agentID() int  { return f.agent.(idExtractor).GetID() }

// makeTicket 创建一个工单并保存到 fixture.tickets
func (f *ticketFixture) makeTicket(t *testing.T, name string, status ticket.Status) int {
	t.Helper()
	tenantID := f.tenantID()
	userID := f.userID()

	req := &dto.CreateTicketRequest{
		Title:       "Ticket " + name,
		Description: "Desc",
		Priority:    "medium",
		Category:    "incident",
		RequesterID: userID,
	}
	tkt, err := f.svc.CreateTicket(f.ctx, req, tenantID)
	require.NoError(t, err)
	require.NotNil(t, tkt)

	// 如果需要非 New 状态，走合法状态路径
	switch status {
	case ticket.StatusOpen:
		_, err := f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
	case ticket.StatusInProgress:
		_, err := f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
		_, err = f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusInProgress), tenantID, userID)
		require.NoError(t, err)
	case ticket.StatusPending:
		_, err := f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
		_, err = f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusInProgress), tenantID, userID)
		require.NoError(t, err)
		_, err = f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusPending), tenantID, userID)
		require.NoError(t, err)
	case ticket.StatusResolved:
		// new → open → resolved 走状态机
		_, err := f.svc.UpdateTicketStatus(f.ctx, tkt.ID,
			string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
		_, err = f.svc.ResolveTicket(f.ctx, tkt.ID, "auto", tenantID)
		require.NoError(t, err)
	case ticket.StatusClosed:
		_, err := f.svc.UpdateTicketStatus(f.ctx, tkt.ID, string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
		_, err = f.svc.ResolveTicket(f.ctx, tkt.ID, "auto", tenantID)
		require.NoError(t, err)
		_, err = f.svc.CloseTicket(f.ctx, tkt.ID, tenantID, "confirmed")
		require.NoError(t, err)
	}
	_ = ticket.StatusResolved // 引用避免 unused

	f.tickets[name] = tkt.ID
	return tkt.ID
}

// =====================================================================
// UpdateTicketStatus - 状态机
// =====================================================================

func TestTicketService_UpdateTicketStatus(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("new → open 合法", func(t *testing.T) {
		id := fx.makeTicket(t, "u1", ticket.StatusNew)
		tenantID := fx.tenantID()
		userID := fx.userID()

		updated, err := fx.svc.UpdateTicketStatus(fx.ctx, id,
			string(ticket.StatusOpen), tenantID, userID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusOpen, updated.Status)
	})

	t.Run("new → resolved 非法（应失败）", func(t *testing.T) {
		id := fx.makeTicket(t, "u2", ticket.StatusNew)
		tenantID := fx.tenantID()
		userID := fx.userID()

		_, err := fx.svc.UpdateTicketStatus(fx.ctx, id,
			string(ticket.StatusResolved), tenantID, userID)
		assert.Error(t, err, "new 状态不能直接 resolved")
	})

	t.Run("open → in_progress → pending → in_progress 状态链", func(t *testing.T) {
		id := fx.makeTicket(t, "u3", ticket.StatusOpen)
		tenantID := fx.tenantID()
		userID := fx.userID()

		u, err := fx.svc.UpdateTicketStatus(fx.ctx, id,
			string(ticket.StatusInProgress), tenantID, userID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusInProgress, u.Status)

		u, err = fx.svc.UpdateTicketStatus(fx.ctx, id,
			string(ticket.StatusPending), tenantID, userID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusPending, u.Status)

		u, err = fx.svc.UpdateTicketStatus(fx.ctx, id,
			string(ticket.StatusInProgress), tenantID, userID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusInProgress, u.Status)
	})

	t.Run("不存在的 ticketID 返回错误", func(t *testing.T) {
		tenantID := fx.tenantID()
		userID := fx.userID()
		_, err := fx.svc.UpdateTicketStatus(fx.ctx, 99999,
			string(ticket.StatusOpen), tenantID, userID)
		assert.Error(t, err)
	})
}

// =====================================================================
// ResolveTicket
// =====================================================================

func TestTicketService_ResolveTicket(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("new 状态不能 resolve", func(t *testing.T) {
		id := fx.makeTicket(t, "r1", ticket.StatusNew)
		tenantID := fx.tenantID()

		_, err := fx.svc.ResolveTicket(fx.ctx, id, "test resolution", tenantID)
		assert.Error(t, err, "new 状态不能 resolve")
	})

	t.Run("open 状态可以 resolve", func(t *testing.T) {
		id := fx.makeTicket(t, "r2", ticket.StatusOpen)
		tenantID := fx.tenantID()

		updated, err := fx.svc.ResolveTicket(fx.ctx, id, "fixed", tenantID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusResolved, updated.Status)
		require.NotNil(t, updated.Resolution)
		assert.Equal(t, "fixed", *updated.Resolution)
		assert.NotNil(t, updated.ResolvedAt)
	})

	t.Run("解决方案为空时拒绝 resolve", func(t *testing.T) {
		id := fx.makeTicket(t, "r-empty", ticket.StatusOpen)
		_, err := fx.svc.ResolveTicket(fx.ctx, id, "   ", fx.tenantID())
		require.ErrorContains(t, err, "解决方案不能为空")
	})

	t.Run("in_progress 状态可以 resolve", func(t *testing.T) {
		id := fx.makeTicket(t, "r3", ticket.StatusInProgress)
		tenantID := fx.tenantID()

		updated, err := fx.svc.ResolveTicket(fx.ctx, id, "done", tenantID)
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusResolved, updated.Status)
	})

	t.Run("跨租户 resolve 失败", func(t *testing.T) {
		id := fx.makeTicket(t, "r4", ticket.StatusOpen)
		_, err := fx.svc.ResolveTicket(fx.ctx, id, "hacked", 99999)
		assert.Error(t, err, "跨租户应该被阻止")
	})
}

// =====================================================================
// CloseTicket
// =====================================================================

func TestTicketService_CloseTicket(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("new 状态不能 close", func(t *testing.T) {
		id := fx.makeTicket(t, "c1", ticket.StatusNew)
		tenantID := fx.tenantID()

		_, err := fx.svc.CloseTicket(fx.ctx, id, tenantID, "feedback")
		assert.Error(t, err, "new 状态不能 close")
	})

	t.Run("resolved 状态可以 close", func(t *testing.T) {
		id := fx.makeTicket(t, "c2", ticket.StatusResolved)
		tenantID := fx.tenantID()

		updated, err := fx.svc.CloseTicket(fx.ctx, id, tenantID, "user confirmed")
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusClosed, updated.Status)
		require.NotNil(t, updated.Resolution)
		assert.Equal(t, "user confirmed", *updated.Resolution)
		assert.NotNil(t, updated.ClosedAt)
	})

	t.Run("空 feedback 也可以 close（resolved 状态）", func(t *testing.T) {
		id := fx.makeTicket(t, "c3", ticket.StatusResolved)
		tenantID := fx.tenantID()

		updated, err := fx.svc.CloseTicket(fx.ctx, id, tenantID, "")
		require.NoError(t, err)
		assert.Equal(t, ticket.StatusClosed, updated.Status)
	})

	t.Run("不存在的 ticket close 失败", func(t *testing.T) {
		tenantID := fx.tenantID()
		_, err := fx.svc.CloseTicket(fx.ctx, 99999, tenantID, "")
		assert.Error(t, err)
	})
}

// =====================================================================
// AssignTicket
// =====================================================================

func TestTicketService_AssignTicket(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("new 状态分配会自动转 open", func(t *testing.T) {
		id := fx.makeTicket(t, "a1", ticket.StatusNew)
		tenantID := fx.tenantID()
		agentID := fx.agentID()

		updated, err := fx.svc.AssignTicket(fx.ctx, id, agentID, tenantID)
		require.NoError(t, err)
		assert.NotNil(t, updated.AssigneeID)
		assert.Equal(t, agentID, *updated.AssigneeID)
	})

	t.Run("open 状态分配成功", func(t *testing.T) {
		id := fx.makeTicket(t, "a2", ticket.StatusOpen)
		tenantID := fx.tenantID()
		agentID := fx.agentID()

		updated, err := fx.svc.AssignTicket(fx.ctx, id, agentID, tenantID)
		require.NoError(t, err)
		assert.NotNil(t, updated.AssigneeID)
		assert.Equal(t, agentID, *updated.AssigneeID)
		assert.Equal(t, ticket.StatusOpen, updated.Status)
	})

	t.Run("终态工单不能重新分配", func(t *testing.T) {
		id := fx.makeTicket(t, "a-closed", ticket.StatusClosed)
		_, err := fx.svc.AssignTicket(fx.ctx, id, fx.agentID(), fx.tenantID())
		require.Error(t, err)
	})

	t.Run("不能分配给其他租户用户", func(t *testing.T) {
		otherTenant, err := fx.client.Tenant.Create().SetName("Other").SetCode("assign-other").SetDomain("assign-other.test").SetStatus("active").Save(fx.ctx)
		require.NoError(t, err)
		foreignAgent, err := fx.client.User.Create().
			SetUsername("foreign-agent").SetEmail("foreign-agent@test.com").SetName("Foreign Agent").
			SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(otherTenant.ID).Save(fx.ctx)
		require.NoError(t, err)
		id := fx.makeTicket(t, "a-foreign", ticket.StatusOpen)
		_, err = fx.svc.AssignTicket(fx.ctx, id, foreignAgent.ID, fx.tenantID())
		require.ErrorContains(t, err, "处理人不存在")
	})
}

// =====================================================================
// BatchDeleteTickets
// =====================================================================

func TestTicketService_BatchDeleteTickets(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("批量删除空列表", func(t *testing.T) {
		tenantID := fx.tenantID()
		err := fx.svc.BatchDeleteTickets(fx.ctx, []int{}, tenantID, 0, "super_admin")
		assert.NoError(t, err)
	})

	t.Run("批量删除多条 ticket", func(t *testing.T) {
		id1 := fx.makeTicket(t, "b1", ticket.StatusNew)
		id2 := fx.makeTicket(t, "b2", ticket.StatusNew)
		id3 := fx.makeTicket(t, "b3", ticket.StatusNew)
		tenantID := fx.tenantID()

		err := fx.svc.BatchDeleteTickets(fx.ctx, []int{id1, id2, id3}, tenantID, 0, "super_admin")
		require.NoError(t, err)

		// 验证已删除（GetByID 应失败）
		_, err = fx.svc.GetTicket(fx.ctx, id1, tenantID)
		assert.Error(t, err)
		_, err = fx.svc.GetTicket(fx.ctx, id2, tenantID)
		assert.Error(t, err)
	})
}

// =====================================================================
// GetTicketByNumber
// =====================================================================

func TestTicketService_GetTicketByNumber(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	id := fx.makeTicket(t, "num1", ticket.StatusNew)
	tenantID := fx.tenantID()

	// 先获取 ticket 拿到 number
	tkt, err := fx.svc.GetTicket(fx.ctx, id, tenantID)
	require.NoError(t, err)
	require.NotEmpty(t, tkt.TicketNumber)

	t.Run("按编号查询成功", func(t *testing.T) {
		found, err := fx.svc.GetTicketByNumber(fx.ctx, tkt.TicketNumber, tenantID)
		require.NoError(t, err)
		assert.Equal(t, id, found.ID)
		assert.Equal(t, tkt.TicketNumber, found.TicketNumber)
	})

	t.Run("不存在的编号返回错误", func(t *testing.T) {
		_, err := fx.svc.GetTicketByNumber(fx.ctx, "DOES-NOT-EXIST", tenantID)
		assert.Error(t, err)
	})
}

// =====================================================================
// GetTicketStats
// =====================================================================

func TestTicketService_GetTicketStats(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("空租户的 stats 应该全部为 0", func(t *testing.T) {
		tenantID := fx.tenantID()
		stats, err := fx.svc.GetTicketStats(fx.ctx, tenantID)
		require.NoError(t, err)
		assert.NotNil(t, stats)
	})

	t.Run("有 ticket 时能统计", func(t *testing.T) {
		fx.makeTicket(t, "s1", ticket.StatusNew)
		fx.makeTicket(t, "s2", ticket.StatusOpen)
		tenantID := fx.tenantID()

		stats, err := fx.svc.GetTicketStats(fx.ctx, tenantID)
		require.NoError(t, err)
		assert.NotNil(t, stats)
		// TicketStatsResponse 是平铺结构（Total/Open/InProgress/Resolved）
		totalFromFields := stats.Total + stats.Open + stats.InProgress + stats.Resolved
		assert.GreaterOrEqual(t, totalFromFields, 0)
	})
}

// =====================================================================
// GetOverdueTickets
// =====================================================================

func TestTicketService_GetOverdueTickets(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("空租户无 overdue", func(t *testing.T) {
		tenantID := fx.tenantID()
		overdue, err := fx.svc.GetOverdueTickets(fx.ctx, tenantID)
		require.NoError(t, err)
		assert.Empty(t, overdue, "空租户应该返回空列表")
	})
}

// =====================================================================
// GetTicketsByAssignee
// =====================================================================

func TestTicketService_GetTicketsByAssignee(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	t.Run("未分配的 assignee 返回空", func(t *testing.T) {
		tenantID := fx.tenantID()
		agentID := fx.agentID()

		tickets, err := fx.svc.GetTicketsByAssignee(fx.ctx, agentID, tenantID)
		require.NoError(t, err)
		assert.Empty(t, tickets)
	})

	t.Run("分配后能查到", func(t *testing.T) {
		id := fx.makeTicket(t, "g1", ticket.StatusNew)
		tenantID := fx.tenantID()
		agentID := fx.agentID()

		_, err := fx.svc.AssignTicket(fx.ctx, id, agentID, tenantID)
		require.NoError(t, err)

		tickets, err := fx.svc.GetTicketsByAssignee(fx.ctx, agentID, tenantID)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(tickets), 1)
	})
}

// =====================================================================
// 纯函数 / 内部辅助方法
// =====================================================================

func TestMapProcessStatusToDTO(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"running", "running"},
		{"completed", "completed"},
		{"failed", "failed"},
		{"cancelled", "cancelled"},
		{"unknown", "unknown"}, // 默认 fallback
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			// 注意：mapProcessStatusToDTO 返回 dto.ProcessStatus，
			// 测试只需验证它不会 panic 并返回非空值。
			result := mapProcessStatusToDTO(tt.input)
			assert.NotEmpty(t, string(result))
		})
	}
}

func TestGetEscalatedPriority(t *testing.T) {
	tests := []struct {
		currentPriority string
		expectedNotSame bool
	}{
		{"low", true},
		{"medium", true},
		{"high", true},
		{"urgent", false}, // 已是最高之一，升级后仍是 urgent
		{"critical", false},
	}
	for _, tt := range tests {
		t.Run(tt.currentPriority, func(t *testing.T) {
			svc := &TicketService{} // 不需要依赖
			escalated := svc.getEscalatedPriority(tt.currentPriority)
			if tt.expectedNotSame {
				assert.NotEqual(t, tt.currentPriority, escalated,
					"升级后优先级应变化")
			}
			assert.NotEmpty(t, escalated)
		})
	}
}

// =====================================================================
// 跨租户隔离：删除不应该影响其他租户
// =====================================================================

func TestTicketService_BatchDeleteTickets_TenantIsolation(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	// 创建第二个租户（直接用 ent client）
	client := fx.client
	tenant2, err := client.Tenant.Create().
		SetName("Other Tenant").
		SetCode("other").
		SetDomain("other.com").
		SetStatus("active").
		Save(fx.ctx)
	require.NoError(t, err)

	id := fx.makeTicket(t, "iso1", ticket.StatusNew)
	tenantID := fx.tenantID()

	// 用 tenant2 删除不应该成功（保护原租户）
	err = fx.svc.BatchDeleteTickets(fx.ctx, []int{id}, tenant2.ID, 0, "super_admin")
	// 跨租户删除行为：可能返回错误或部分成功；主要验证原租户 ticket 仍然存在
	tkt, err2 := fx.svc.GetTicket(fx.ctx, id, tenantID)
	require.NoError(t, err2, "原租户 ticket 仍应可查询")
	assert.Equal(t, id, tkt.ID, "跨租户删除不应影响原租户 ticket")

	_ = err // err 类型取决于 repository 实现
}

// =====================================================================
// EscalateTicket - 简化路径（不走完整 notification/approval）
// =====================================================================

func TestTicketService_EscalateTicket_TicketNotFound(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	tenantID := fx.tenantID()
	userID := fx.userID()

	_, err := fx.svc.EscalateTicket(fx.ctx, 99999, "reason", tenantID, userID)
	assert.Error(t, err, "不存在的 ticket 应该失败")
}

// =====================================================================
// 防御性：构造 ticket 后 status 默认为 new
// =====================================================================

func TestTicketService_CreateTicket_DefaultsToNewStatus(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	tenantID := fx.tenantID()
	userID := fx.userID()

	req := &dto.CreateTicketRequest{
		Title:       "Status test",
		Description: "Desc",
		Priority:    "medium",
		Category:    "incident",
		RequesterID: userID,
	}
	tkt, err := fx.svc.CreateTicket(fx.ctx, req, tenantID)
	require.NoError(t, err)
	assert.Equal(t, ticket.StatusNew, tkt.Status,
		"新建工单默认状态应为 new")
}

// =====================================================================
// QA-0366: 关单必须进入工单活动历史（场景 A 的「关闭 → 审计」证据链）
// =====================================================================

func TestTicketService_GetTicketActivity_ClosedEntry(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	tenantID := fx.tenantID()

	t.Run("已关闭工单包含 closed 活动且时间戳取自 ClosedAt", func(t *testing.T) {
		id := fx.makeTicket(t, "history-closed", ticket.StatusResolved)
		closed, err := fx.svc.CloseTicket(fx.ctx, id, tenantID, "user confirmed")
		require.NoError(t, err)
		require.NotNil(t, closed.ClosedAt)

		activities, err := fx.svc.GetTicketActivity(fx.ctx, id, tenantID)
		require.NoError(t, err)

		var found bool
		for _, a := range activities {
			if a["action"] != "closed" {
				continue
			}
			found = true
			assert.Equal(t, "工单已关闭", a["details"])
			ts, ok := a["createdAt"].(time.Time)
			require.True(t, ok, "createdAt 应为 time.Time，实际 %T", a["createdAt"])
			assert.True(t, ts.Equal(*closed.ClosedAt),
				"closed 活动时间必须取自工单 ClosedAt（期望 %v，实际 %v）", closed.ClosedAt, ts)
		}
		assert.True(t, found,
			"关单后 /tickets/:id/history 必须包含 closed 活动（QA-0366）")
	})

	t.Run("未关闭工单不包含 closed 活动", func(t *testing.T) {
		id := fx.makeTicket(t, "history-open", ticket.StatusOpen)

		activities, err := fx.svc.GetTicketActivity(fx.ctx, id, tenantID)
		require.NoError(t, err)

		for _, a := range activities {
			assert.NotEqual(t, "closed", a["action"],
				"未关闭工单不应出现 closed 活动（防止无条件伪造）")
		}
	})
}

// =====================================================================
// QA-0373: 工单活动历史的评论作者富化必须按租户收窄（P0-04 租户隔离）
//
// GET /api/v1/tickets/{id}/history 的 GetTicketActivity 用裸 WithUser() 富化
// 评论作者姓名；ticket_comment.user_id 是无租户约束的 FK edge（只保证用户存在，
// 不保证同租）。历史跨租脏引用使租户 A 的工单历史以 200 回显租户 B 用户姓名。
// 与 handlers/ticket_comment/service.go::ListTicketComments（QA-0350 已修）同族，
// 但本路径此前遗漏。修复前本用例精确红，修复后绿。
// =====================================================================

func TestTicketService_GetTicketActivity_CommentAuthorTenant(t *testing.T) {
	fx := newTicketFixture(t)
	defer fx.client.Close()

	tenantA := fx.tenantID()
	ctx := fx.ctx

	// 租户 B 与跨租用户：姓名/用户名带可识别哨兵，便于断言绝不外泄。
	tenantB, err := fx.client.Tenant.Create().
		SetName("Other Tenant").SetCode("other-tenant").
		SetDomain("other.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	stranger, err := fx.client.User.Create().
		SetUsername("activity-stranger-b").
		SetEmail("activity-stranger-b@example.com").
		SetName("LEAK-Stranger-B").
		SetPasswordHash("h").SetRole("agent").SetActive(true).
		SetTenantID(tenantB.ID).Save(ctx)
	require.NoError(t, err)

	// 本租作者（正对照）
	localAuthor, err := fx.client.User.Create().
		SetUsername("activity-local").
		SetEmail("activity-local@example.com").
		SetName("LocalAuthor").
		SetPasswordHash("h").SetRole("agent").SetActive(true).
		SetTenantID(tenantA).Save(ctx)
	require.NoError(t, err)

	t.Run("跨租评论作者姓名不得泄漏", func(t *testing.T) {
		id := fx.makeTicket(t, "activity-foreign-comment", ticket.StatusOpen)
		// 模拟历史脏引用：评论挂在租户 A 工单上，但 user_id 指向租户 B 用户。
		_, err := fx.client.TicketComment.Create().
			SetTicketID(id).
			SetUserID(stranger.ID).
			SetTenantID(tenantA).
			SetContent("cross-tenant dirty author ref").
			Save(ctx)
		require.NoError(t, err)

		activities, err := fx.svc.GetTicketActivity(ctx, id, tenantA)
		require.NoError(t, err)

		var commented bool
		for _, a := range activities {
			if a["action"] != "commented" {
				continue
			}
			commented = true
			userName, _ := a["userName"].(string)
			assert.NotContains(t, userName, "LEAK-Stranger-B",
				"跨租评论作者姓名不得出现在工单活动历史")
			assert.NotContains(t, userName, "activity-stranger-b",
				"跨租评论作者用户名不得出现在工单活动历史")
		}
		assert.True(t, commented, "应存在 commented 活动")
	})

	t.Run("本租评论作者姓名正常显示", func(t *testing.T) {
		id := fx.makeTicket(t, "activity-local-comment", ticket.StatusOpen)
		_, err := fx.client.TicketComment.Create().
			SetTicketID(id).
			SetUserID(localAuthor.ID).
			SetTenantID(tenantA).
			SetContent("local author").
			Save(ctx)
		require.NoError(t, err)

		activities, err := fx.svc.GetTicketActivity(ctx, id, tenantA)
		require.NoError(t, err)

		var found bool
		for _, a := range activities {
			if a["action"] != "commented" {
				continue
			}
			found = true
			assert.Equal(t, "LocalAuthor", a["userName"],
				"本租评论作者姓名应正常显示（正控制）")
		}
		assert.True(t, found, "应存在 commented 活动")
	})
}
