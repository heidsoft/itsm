package ticket

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"
)

// escalateReopenFixture 造一张「已解决且 SLA 已收口」的工单：
// tickets.resolved_at 与 sla_states(resolved_at, status=met) 同时存在，
// 并把截止时间放在过去，便于重开后直接用逾期扫描验证分母恢复。
func escalateReopenFixture(t *testing.T, name string) (*ent.Client, *ent.Tenant, *ent.User, *ent.Ticket, *ent.SLAState) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_esc_reopen_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenant := client.Tenant.Create().SetName("esc-reopen-" + name).SetCode("esc-reopen-" + name).
		SetDomain("esc-" + name + ".test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("esc-" + name).SetName("EscActor").
		SetEmail("esc-" + name + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	deadline := time.Now().Add(-time.Hour)
	resolvedAt := time.Now().Add(-30 * time.Minute)
	tk := client.Ticket.Create().
		SetTitle("escalate reopen ticket").SetTicketNumber("T-ESC-REOPEN-" + name).
		SetDescription("desc").SetPriority("high").SetType("incident").SetStatus("resolved").
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetResolvedAt(resolvedAt).SetSLAResolutionDeadline(deadline).SaveX(ctx)
	state := client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("met").SetResolvedAt(resolvedAt).SaveX(ctx)

	return client, tenant, user, tk, state
}

func escalateRouter(h *Handler, tenant *ent.Tenant, user *ent.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
	})
	r.POST("/api/v1/tickets/:id/escalate", h.EscalateTicket)
	return r
}

// TestEscalateReopenRevivesSLA 证明 POST /tickets/:id/escalate 把已解决工单
// 隐式重开（resolved -> in_progress 会清 tickets.resolved_at/closed_at）时，
// 权威 sla_states 必须在同一事务里一起复活。
//
// 依据是 trunk 自己在另两条重开入口上声明并实现的不变量：
// handlers/ticket/service.go:669（PUT /tickets/:id/status）与 :342（PUT /tickets/:id）
// 都挂 TicketSLAReopenRecorder.ReopenTx，注释写明「否则重开工单保留 met/breached +
// resolved_at，永远退出逾期扫描分母」。升级入口漏掉这道钩子，同一条工单换个入口
// 就留下失真事实：逾期看板、SLA 达成率与下一次解决的幂等判断全部基于 met 行。
func TestEscalateReopenRevivesSLA(t *testing.T) {
	ctx := context.Background()
	logger := zap.NewNop().Sugar()
	client, tenant, user, tk, state := escalateReopenFixture(t, "revive")
	monitor := service.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))

	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, monitor, logger,
	))
	r := escalateRouter(h, tenant, user)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID),
		strings.NewReader(`{"reason":"VIP 客户追加要求，需重新处理"}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assertEscalationRecord(t, client, tk, user.ID, "resolved", "VIP 客户追加要求，需重新处理")
	// 前置事实：升级确实把工单重开了（这是本缺陷可达的前提，不是断言目标）。
	reopened := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "in_progress", reopened.Status)
	require.True(t, reopened.ResolvedAt.IsZero(), "升级重开必须清掉工单解决时间戳")

	// 判别断言：权威 SLA 表必须同步复活。
	after := client.SLAState.GetX(ctx, state.ID)
	require.True(t, after.ResolvedAt.IsZero(),
		"升级把工单重开后 sla_states.resolved_at 必须清空，否则下一次解决被 RecordResolution 的已-resolved 幂等早退吞掉")
	require.Equal(t, "active", after.Status,
		"升级把工单重开后 sla_states.status 必须回到 active，逾期扫描只统计 active 行")

	// 闭环断言：重开且已越截止时间的工单必须重新出现在逾期列表。
	store := sla.NewStore(client, sla.NewEngine(nil))
	overdue, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	require.Contains(t, overdue, tk.ID, "升级重开后的超期工单必须重新进入逾期扫描分母")
}

// TestEscalateReopenHookFailureRollsBack 证明 SLA 复活与工单写入同生共死：
// hook 失败时不得出现「工单已 in_progress、resolved_at 已清，但 SLA 仍 met」的半截事实。
func TestEscalateReopenHookFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	logger := zap.NewNop().Sugar()
	client, tenant, user, tk, state := escalateReopenFixture(t, "rollback")

	base := service.NewSLAMonitorService(client, logger)
	base.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	monitor := &failingReopenMonitor{SLAMonitorService: base}

	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, monitor, logger,
	))
	r := escalateRouter(h, tenant, user)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID),
		strings.NewReader(`{"reason":"must roll back"}`)))
	require.NotEqual(t, http.StatusOK, w.Code, "SLA 复活失败时升级不得返回成功")

	require.Zero(t, client.TicketWorkflowRecord.Query().CountX(ctx))
	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "resolved", fresh.Status, "hook 失败后工单状态必须回滚")
	require.False(t, fresh.ResolvedAt.IsZero(), "hook 失败后工单解决时间戳不得被清掉")
	slaRow := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "met", slaRow.Status)
	require.False(t, slaRow.ResolvedAt.IsZero())
}

// TestEscalateOnInProgressTicketKeepsSLA 是非判别控制项：修复只允许覆盖
// 「已解决工单被升级隐式重开」这一条，普通在办工单升级不得顺手把 SLA 计时改写。
// 该用例在修复前后都应为绿——它守的是过度修复（把 escalate 变成无条件 SLA 复活）。
func TestEscalateOnInProgressTicketKeepsSLA(t *testing.T) {
	ctx := context.Background()
	logger := zap.NewNop().Sugar()
	client, tenant, user, tk, state := escalateReopenFixture(t, "keep")
	// 改回在办态：这条路径不涉及重开语义。
	tk = client.Ticket.UpdateOneID(tk.ID).SetStatus("in_progress").ClearResolvedAt().SaveX(ctx)

	monitor := service.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, monitor, logger,
	))
	r := escalateRouter(h, tenant, user)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID),
		strings.NewReader(`{"reason":"继续升级"}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assertEscalationRecord(t, client, tk, user.ID, "in_progress", "继续升级")
	after := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "urgent", after.Priority, "在办工单升级仍需沿阶梯抬档")
	// 夹具里这条 SLA 行已收口（met + resolved_at 有值）。工单未在重开，
	// 升级必须原样放过它——若把 escalate 改成无条件复活，本例会红。
	row := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "met", row.Status)
	require.False(t, row.ResolvedAt.IsZero())
}

func assertEscalationRecord(t *testing.T, client *ent.Client, tk *ent.Ticket, actor int, from, reason string) {
	t.Helper()
	row := client.TicketWorkflowRecord.Query().OnlyX(context.Background())
	require.Equal(t, tk.TenantID, row.TenantID)
	require.Equal(t, tk.ID, row.TicketID)
	require.Equal(t, actor, row.OperatorID)
	require.Equal(t, "escalate", row.Action)
	require.Equal(t, reason, row.Reason)
	require.Equal(t, from, row.FromStatus)
	require.Equal(t, "in_progress", row.ToStatus)
}

func TestEscalateHistoryFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	logger := zap.NewNop().Sugar()
	client, tenant, user, tk, _ := escalateReopenFixture(t, "history-failure")
	client.Ticket.UpdateOneID(tk.ID).SetStatus("in_progress").ClearResolvedAt().SaveX(ctx)
	client.TicketWorkflowRecord.Use(func(ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) {
			return nil, fmt.Errorf("workflow record write failed")
		})
	})
	h := NewHandler(NewService(NewEntRepository(ticketrepo.NewEntRepository(client, logger), client), nil, nil, logger))
	w := httptest.NewRecorder()
	escalateRouter(h, tenant, user).ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID), strings.NewReader(`{"reason":"record error"}`)))
	require.NotEqual(t, http.StatusOK, w.Code, w.Body.String())
	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "high", fresh.Priority)
	require.Equal(t, tk.Version, fresh.Version)
	require.Zero(t, client.TicketWorkflowRecord.Query().CountX(ctx))
}
