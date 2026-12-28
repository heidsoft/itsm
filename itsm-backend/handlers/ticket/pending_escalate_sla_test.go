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

// pendingEscalateFixture 造一张在办工单（含 active SLA 状态）并装配真实 gin 路由：
// PUT /tickets/:id/status（进入 pending 自动暂停）与 POST /tickets/:id/escalate
// 共用同一个 Handler + 真实 ent client + 真实 SLA store，避免 mock service 掩盖接线缺口。
func pendingEscalateFixture(t *testing.T, name string, start time.Time) (*ent.Client, *ent.Tenant, *ent.User, *ent.Ticket, *ent.SLAState, *gin.Engine) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_pending_esc_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	logger := zap.NewNop().Sugar()
	tenant := client.Tenant.Create().SetName("pe-" + name).SetCode("pe-" + name).
		SetDomain("pe-" + name + ".test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("pe-" + name).SetName("PendingEsc").
		SetEmail("pe-" + name + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)
	deadline := start.Add(8 * time.Hour)
	tk := client.Ticket.Create().SetTitle("pending escalate").SetTicketNumber("T-PE-" + name).
		SetDescription("desc").SetPriority("medium").SetType("incident").SetStatus("in_progress").
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetSLAResolutionDeadline(deadline).SaveX(ctx)
	client.Ticket.UpdateOneID(tk.ID).SetCreatedAt(start).SaveX(ctx)
	state := client.SLAState.Create().SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("active").SaveX(ctx)
	monitor := service.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	h := NewHandler(NewService(NewEntRepository(ticketrepo.NewEntRepository(client, logger), client), nil, monitor, logger))
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
	})
	r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)
	r.POST("/api/v1/tickets/:id/escalate", h.EscalateTicket)
	r.PUT("/api/v1/tickets/:id/sla/resume", h.ResumeSLA)
	return client, tenant, user, tk, state, r
}

func putTicketStatus(t *testing.T, r *gin.Engine, ticketID int, status string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d/status", ticketID), strings.NewReader(fmt.Sprintf(`{"status":"%s"}`, status))))
	return w
}

func escalateTicketRequest(t *testing.T, r *gin.Engine, ticketID int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/v1/tickets/%d/escalate", ticketID), strings.NewReader(`{"reason":"pending 中升级"}`)))
	return w
}

// TestEscalateFromPendingResumesAutoPausedSLA（QA-0461）：工单在 pending 中执行升级，
// 升级把业务状态强制写回 in_progress（离开等待态），但升级事务只做 SLA 重算、
// 不调用 pending 生命周期钩子，sla_states 停在 paused/auto:pending，计时冻结；
// 人工 resume 又被「工单处于等待态」拒绝。修复后：离开 pending 即同事务恢复
// 由 pending 触发的自动暂停（D2-A 口径），再按新优先级重算。
func TestEscalateFromPendingResumesAutoPausedSLA(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	client, tenant, _, tk, state, r := pendingEscalateFixture(t, "resume", start)
	high := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P1-高").
		SetServiceType("incident").SetPriority("high").SetIsActive(true).
		SetResponseTime(30).SetResolutionTime(480).SaveX(ctx)

	w := putTicketStatus(t, r, tk.ID, "pending")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	paused := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "paused", paused.Status)
	require.Equal(t, service.PendingAutoPauseReason, paused.PauseReason)

	// 把暂停起点拨到 90 秒前，使本次 pending 暂停时长可断言。
	client.SLAState.UpdateOneID(state.ID).SetPausedAt(time.Now().Add(-90 * time.Second)).SaveX(ctx)

	w = escalateTicketRequest(t, r, tk.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "in_progress", fresh.Status)
	require.Equal(t, "high", fresh.Priority)
	after := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "active", after.Status, "从 pending 升级离开等待态后 SLA 必须恢复计时")
	require.Empty(t, after.PauseReason)
	require.True(t, after.PausedAt.IsZero())
	require.Equal(t, "active", fresh.SLAStatus)
	require.Empty(t, fresh.SLAPauseReason)
	require.GreaterOrEqual(t, after.PausedDurationSeconds, 90)
	require.Equal(t, high.ID, after.SLADefinitionID)
	require.Equal(t, high.ID, fresh.SLADefinitionID)
	require.True(t, after.ResponseDeadline.Equal(fresh.SLAResponseDeadline))
	require.True(t, after.ResolutionDeadline.Equal(fresh.SLAResolutionDeadline))
	require.True(t, after.ResponseDeadline.After(start.Add(30*time.Minute)))
	require.True(t, after.ResolutionDeadline.After(start.Add(480*time.Minute)))
}

// TestEscalateFromPendingRepricesWithAccumulatedPause（QA-0461 + D1-A 组合语义）：
// 09:00 起算、此前已累计暂停 1800s、本次 pending 暂停约 3600s，升级到解决时限 120min
// 的新策略 → 恢复自动暂停后再重算：deadline = created_at + 新时限 + 全部已暂停时长。
func TestEscalateFromPendingRepricesWithAccumulatedPause(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	client, tenant, _, tk, state, r := pendingEscalateFixture(t, "reprice", start)
	initial := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P2-中").
		SetServiceType("incident").SetPriority("medium").SetIsActive(true).
		SetResponseTime(60).SetResolutionTime(480).SaveX(ctx)
	target := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P1-高").
		SetServiceType("incident").SetPriority("high").SetIsActive(true).
		SetResponseTime(30).SetResolutionTime(120).SaveX(ctx)
	client.Ticket.UpdateOneID(tk.ID).SetSLADefinitionID(initial.ID).SaveX(ctx)
	client.SLAState.UpdateOneID(state.ID).SetSLADefinitionID(initial.ID).SetPausedDurationSeconds(1800).SaveX(ctx)

	w := putTicketStatus(t, r, tk.ID, "pending")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	client.SLAState.UpdateOneID(state.ID).SetPausedAt(time.Now().Add(-time.Hour)).SaveX(ctx)

	w = escalateTicketRequest(t, r, tk.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	got := client.SLAState.GetX(ctx, state.ID)
	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "active", got.Status)
	require.Equal(t, target.ID, got.SLADefinitionID)
	require.Equal(t, target.ID, fresh.SLADefinitionID)
	require.Equal(t, "high", fresh.Priority)
	require.GreaterOrEqual(t, got.PausedDurationSeconds, 1800+3600)
	require.LessOrEqual(t, got.PausedDurationSeconds, 1800+3605)
	wantResp := start.Add(30*time.Minute + 5400*time.Second)
	wantRes := start.Add(120*time.Minute + 5400*time.Second)
	require.WithinDuration(t, wantResp, got.ResponseDeadline, 5*time.Second)
	require.WithinDuration(t, wantRes, got.ResolutionDeadline, 5*time.Second)
	require.True(t, got.ResponseDeadline.Equal(fresh.SLAResponseDeadline))
	require.True(t, got.ResolutionDeadline.Equal(fresh.SLAResolutionDeadline))
}

// TestManualResumeAllowsOrphanedPendingAutoPause（QA-0461 第二面）：人工恢复守卫
// 只读 pause_reason、不读工单当前状态——工单已不在 pending 却仍以「工单处于等待态」
// 拒绝恢复（文案与事实相反，且遗留行无法人工解除）。修复后仅当工单确实处于 pending
// 时才由状态机自动恢复；工单已离开等待态时允许人工恢复。
func TestManualResumeAllowsOrphanedPendingAutoPause(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	client, _, _, tk, state, r := pendingEscalateFixture(t, "orphan", start)
	pausedAt := time.Now().Add(-time.Minute)
	client.SLAState.UpdateOneID(state.ID).SetStatus("paused").
		SetPauseReason(service.PendingAutoPauseReason).SetPausedAt(pausedAt).SaveX(ctx)
	client.Ticket.UpdateOneID(tk.ID).SetSLAStatus("paused").
		SetSLAPauseReason(service.PendingAutoPauseReason).SetSLAPausedAt(pausedAt).SaveX(ctx)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/sla/resume", tk.ID), nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "active", got.Status)
	require.Empty(t, got.PauseReason)
	require.GreaterOrEqual(t, got.PausedDurationSeconds, 60)

	// 对照：工单确实处于 pending 时仍由状态机自动恢复，人工 resume 继续拒绝。
	client.Ticket.UpdateOneID(tk.ID).SetStatus("pending").SaveX(ctx)
	client.SLAState.UpdateOneID(state.ID).SetStatus("paused").
		SetPauseReason(service.PendingAutoPauseReason).SetPausedAt(time.Now().Add(-time.Minute)).SaveX(ctx)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/sla/resume", tk.ID), nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "等待态")

	// 对照：终态工单即便残留自动暂停标记也不得人工恢复（文案须如实说明终态）。
	client.Ticket.UpdateOneID(tk.ID).SetStatus("cancelled").SaveX(ctx)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/sla/resume", tk.ID), nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "终态")
	require.Equal(t, "paused", client.SLAState.GetX(ctx, state.ID).Status)
}
