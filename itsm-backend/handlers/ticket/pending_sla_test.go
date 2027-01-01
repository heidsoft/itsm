package ticket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/ent"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"
)

func TestPendingSLAStatusEndpoint(t *testing.T) {
	checkPendingSLAStatusEndpoint(t, openPendingSLA)
}

// TestPostgresPendingSLAStatusEndpoint：规则 2「所有 pending 工单自动暂停 SLA」
// 的核心用例在真实 PostgreSQL 上的回归（V16 §5）。该用例含跨租户隔离断言
// （同 aggregate_id 的另一租户 SLA state 必须不受影响），跨租户谓词在
// SQLite 与 PG 上的执行计划不同，必须在真实 PG 上复核。
func TestPostgresPendingSLAStatusEndpoint(t *testing.T) {
	checkPendingSLAStatusEndpoint(t, openPendingSLAPostgres)
}

func checkPendingSLAStatusEndpoint(t *testing.T, dbOpen func(t *testing.T) *ent.Client) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	client := dbOpen(t)
	t.Cleanup(func() { client.Close() })
	logger := zap.NewNop().Sugar()

	// 租户 code / 域名带唯一后缀：真实 PostgreSQL 是**共享**测试库，
	// 固定 code 会撞 tenants_code_key 唯一约束（第二轮运行即撞）。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tenant := client.Tenant.Create().SetName("status-pending-" + suffix).SetCode("status-pending-" + suffix).SetDomain("status-pending-" + suffix + ".test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("agent442-" + suffix).SetName("Agent").SetEmail("agent442-" + suffix + "@example.com").SetPasswordHash("hash").SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	deadline := time.Now().Add(time.Hour)
	tk := client.Ticket.Create().SetTitle("pending").SetTicketNumber("T-PENDING-1").
		SetDescription("desc").SetPriority("medium").SetType("incident").SetStatus("in_progress").
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetSLAResolutionDeadline(deadline).SaveX(ctx)
	state := client.SLAState.Create().SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("other-" + suffix).SetCode("other-" + suffix).SetDomain("other-" + suffix + ".test").SetStatus("active").SaveX(ctx)
	other := client.SLAState.Create().SetTenantID(tenantB.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("active").SaveX(ctx)
	slaMonitor := service.NewSLAMonitorService(client, logger)
	store := sla.NewStore(client, sla.NewEngine(nil))
	slaMonitor.SetSLAStore(store)
	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, slaMonitor, logger,
	))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
	})
	r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)
	r.PUT("/api/v1/tickets/:id/sla/resume", h.ResumeSLA)
	assertConflict := func(w *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		var response struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Equal(t, 4090, response.Code)
	}
	resumeBlocked := func() {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/sla/resume", tk.ID), nil))
		assertConflict(w)
	}

	status := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/status", tk.ID), strings.NewReader(fmt.Sprintf(`{"status":"%s"}`, target))))
		return w
	}
	change := func(target string) {
		t.Helper()
		w := status(target)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, target, client.Ticket.GetX(ctx, tk.ID).Status)
	}
	change("pending")
	paused := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "paused", paused.Status)
	require.False(t, paused.PausedAt.IsZero())
	require.Equal(t, "paused", client.Ticket.GetX(ctx, tk.ID).SLAStatus)
	require.Equal(t, "active", client.SLAState.GetX(ctx, other.ID).Status)
	resumeBlocked()
	require.Equal(t, "paused", client.SLAState.GetX(ctx, state.ID).Status)
	// Invalid pause metadata must roll back the business transition.
	state.Update().ClearPausedAt().SaveX(ctx)
	require.NotEqual(t, http.StatusOK, status("in_progress").Code)
	require.Equal(t, "pending", client.Ticket.GetX(ctx, tk.ID).Status)
	state.Update().SetPausedAt(time.Now().Add(-time.Minute)).SaveX(ctx)
	change("in_progress")
	resumed := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "active", resumed.Status)
	require.GreaterOrEqual(t, resumed.PausedDurationSeconds, 60)
	require.False(t, resumed.ResolutionDeadline.Before(deadline.Add(time.Minute)))
	require.True(t, resumed.ResolutionDeadline.Equal(client.Ticket.GetX(ctx, tk.ID).SLAResolutionDeadline))
	require.NoError(t, slaMonitor.PauseSLA(ctx, tenant.ID, "ticket", tk.ID, "manual"))
	change("pending")
	change("open")
	manual := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "paused", manual.Status)
	require.Equal(t, "manual", manual.PauseReason)
	require.NoError(t, slaMonitor.ResumeSLA(ctx, tenant.ID, "ticket", tk.ID))
	change("pending")
	change("cancelled")
	// 取消是无计时终态：SLA 必须同事务收口（写 resolved_at 并按 deadline 判定），
	// 不得停留 active/paused；内联暂停标记同步清除，且已收口后人工 resume 被拒。
	settled := client.SLAState.GetX(ctx, state.ID)
	require.NotEqual(t, "active", settled.Status)
	require.NotEqual(t, "paused", settled.Status)
	require.False(t, settled.ResolvedAt.IsZero())
	require.Equal(t, "met", settled.Status)
	inline := client.Ticket.GetX(ctx, tk.ID)
	require.NotEqual(t, "paused", inline.SLAStatus)
	require.True(t, inline.SLAPausedAt.IsZero())
	resumeBlocked()
}

// TestTerminalSLAStatusEndpoint 终态（cancelled / rejected）与 rejected 重开必须与
// 状态写入同事务收口 / 复活 SLA：进入终态后 sla_states 不得停留 active/paused
// （否则终态工单仍被逾期扫描判违约），从 rejected 重新受理（→ open）必须复活计时。
func TestTerminalSLAStatusEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	client := openPendingSLA(t)
	t.Cleanup(func() { client.Close() })
	logger := zap.NewNop().Sugar()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tenant := client.Tenant.Create().SetName("terminal-" + suffix).SetCode("terminal-" + suffix).
		SetDomain("terminal-" + suffix + ".test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("agent-term-" + suffix).SetName("Agent").
		SetEmail("agent-term-" + suffix + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	deadline := time.Now().Add(time.Hour)
	newTicket := func(number string) (*ent.Ticket, *ent.SLAState) {
		tk := client.Ticket.Create().SetTitle("terminal").SetTicketNumber(number).
			SetDescription("desc").SetPriority("medium").SetType("incident").SetStatus("in_progress").
			SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
			SetSLAResolutionDeadline(deadline).SaveX(ctx)
		st := client.SLAState.Create().SetTenantID(tenant.ID).SetAggregateType("ticket").
			SetAggregateID(tk.ID).SetResolutionDeadline(deadline).SetStatus("active").SaveX(ctx)
		return tk, st
	}

	slaMonitor := service.NewSLAMonitorService(client, logger)
	slaMonitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, slaMonitor, logger,
	))
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
	})
	r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)
	status := func(ticketID int, target string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
			fmt.Sprintf("/api/v1/tickets/%d/status", ticketID),
			strings.NewReader(fmt.Sprintf(`{"status":"%s"}`, target))))
		return w
	}

	// ① 在办 → cancelled：SLA 必须同事务收口（resolved_at 非空，状态不再计时）。
	tk1, st1 := newTicket("T-TERM-CANCEL-1")
	require.Equal(t, http.StatusOK, status(tk1.ID, "cancelled").Code)
	settled := client.SLAState.GetX(ctx, st1.ID)
	require.NotEqual(t, "active", settled.Status, "cancelled 后 sla_states 不得停留 active")
	require.NotEqual(t, "paused", settled.Status, "cancelled 后 sla_states 不得停留 paused")
	require.False(t, settled.ResolvedAt.IsZero(), "cancelled 后必须写入 resolved_at")
	require.Equal(t, "met", settled.Status, "未超期取消应判定 met")

	// ② 在办 → pending（自动暂停）→ rejected：收口且清掉内联暂停标记。
	tk2, st2 := newTicket("T-TERM-REJECT-2")
	require.Equal(t, http.StatusOK, status(tk2.ID, "pending").Code)
	require.Equal(t, "paused", client.SLAState.GetX(ctx, st2.ID).Status)
	require.Equal(t, http.StatusOK, status(tk2.ID, "rejected").Code)
	rejected := client.SLAState.GetX(ctx, st2.ID)
	require.False(t, rejected.ResolvedAt.IsZero(), "rejected 后必须写入 resolved_at")
	require.NotEqual(t, "paused", rejected.Status, "rejected 后 sla_states 不得停留 paused")
	inlineAfterReject := client.Ticket.GetX(ctx, tk2.ID)
	require.NotEqual(t, "paused", inlineAfterReject.SLAStatus, "rejected 后工单内联暂停标记必须清除")
	require.True(t, inlineAfterReject.SLAPausedAt.IsZero(), "rejected 后工单内联 paused_at 必须清除")

	// ③ rejected → open（重新受理）：SLA 必须复活计时，resolved_at 清空。
	require.Equal(t, http.StatusOK, status(tk2.ID, "open").Code)
	reopened := client.SLAState.GetX(ctx, st2.ID)
	require.Equal(t, "active", reopened.Status, "rejected → open 后 SLA 必须复活为 active")
	require.True(t, reopened.ResolvedAt.IsZero(), "rejected → open 后必须清空 resolved_at")
}
