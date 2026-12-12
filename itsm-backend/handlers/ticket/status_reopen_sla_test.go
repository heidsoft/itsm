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

// TestStatusEndpointReopenReactsSLA 证明 PUT /tickets/:id/status 的重开路径
// （resolved -> open）与 /resolve、/workflow/reopen 共享同一 SLA 收口语义：
// 重开后 sla_states 必须清 resolved_at、回到 active，并重新进入逾期扫描分母。
//
// 这是与 /resolve 对称的反向缺陷：/resolve 已由 ResolveTicketWithTxHook 在同一
// 事务写 resolved_at，而列表页重开只改工单行、不回写权威 SLA 表，导致重开后
// FindOverdueAggregateIDs 永远看不到该工单（r45 已修 /workflow/reopen，本例补列表页入口）。
func TestStatusEndpointReopenReactsSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:ticket_status_reopen_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	logger := zap.NewNop().Sugar()

	tenant := client.Tenant.Create().SetName("status-reopen").SetCode("status-reopen").SetDomain("status-reopen.test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("reopener").SetName("Reopener").SetEmail("reopener@example.com").SetPasswordHash("hash").SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	// 截止时间已在过去：重开后立刻应当进入逾期扫描（active + deadline < now）。
	deadline := time.Now().Add(-time.Hour)
	resolvedAt := time.Now().Add(-30 * time.Minute)
	tk := client.Ticket.Create().
		SetTitle("status reopen ticket").SetTicketNumber("T-STATUS-REOPEN-1").
		SetDescription("desc").SetPriority("medium").SetType("incident").SetStatus("resolved").
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetResolvedAt(resolvedAt).
		SetSLAResolutionDeadline(deadline).SaveX(ctx)
	state := client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("met").SetResolvedAt(resolvedAt).SaveX(ctx)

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

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d/status", tk.ID),
		strings.NewReader(`{"status":"open"}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// 工单业务状态已回到 open（既有行为，本例不新增此断言的失败语义）。
	require.Equal(t, "open", client.Ticket.GetX(ctx, tk.ID).Status)

	// 判别断言：权威 SLA 表必须同步重开——清 resolved_at、回 active。
	reopened := client.SLAState.GetX(ctx, state.ID)
	require.True(t, reopened.ResolvedAt.IsZero(), "重开后必须清除 SLA 权威解决时间戳，否则下次解决被幂等早退吞掉")
	require.Equal(t, "active", reopened.Status, "重开后 SLA 权威状态必须回到 active")

	// 闭环断言：重开且已越截止时间的工单必须重新进入逾期扫描分母。
	overdue, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	require.Contains(t, overdue, tk.ID, "重开后的超期工单必须重新出现在逾期列表")
}

// failingReopenMonitor 让 SLA 重开 hook 在事务内失败，用来证明失败不留下半截状态。
// 嵌入真实 monitor 以满足 TicketSLAMonitor 的其余方法，只覆盖 ReopenTx。
type failingReopenMonitor struct {
	*service.SLAMonitorService
}

func (m *failingReopenMonitor) ReopenTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int) error {
	return fmt.Errorf("injected SLA reopen failure")
}

// TestStatusEndpointReopenHookFailureRollsBack 证明 SLA 重开 hook 失败时整笔状态写入回滚：
// 不能出现「工单已 open 但 SLA 仍 met+resolved_at」的半截事实，否则同一缺陷换个入口复发。
func TestStatusEndpointReopenHookFailureRollsBack(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:ticket_status_reopen_rb_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	logger := zap.NewNop().Sugar()

	tenant := client.Tenant.Create().SetName("status-reopen-rb").SetCode("status-reopen-rb").SetDomain("sr-rb.test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("reopener-rb").SetName("ReopenerRB").SetEmail("reopener-rb@example.com").SetPasswordHash("hash").SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	deadline := time.Now().Add(-time.Hour)
	resolvedAt := time.Now().Add(-30 * time.Minute)
	tk := client.Ticket.Create().
		SetTitle("status reopen rollback").SetTicketNumber("T-STATUS-REOPEN-RB-1").
		SetDescription("desc").SetPriority("medium").SetType("incident").SetStatus("resolved").
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetResolvedAt(resolvedAt).SetSLAResolutionDeadline(deadline).SaveX(ctx)
	state := client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("met").SetResolvedAt(resolvedAt).SaveX(ctx)

	baseMonitor := service.NewSLAMonitorService(client, logger)
	monitor := &failingReopenMonitor{SLAMonitorService: baseMonitor}
	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, monitor, logger,
	))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
	})
	r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d/status", tk.ID),
		strings.NewReader(`{"status":"open"}`)))
	require.NotEqual(t, http.StatusOK, w.Code, "hook 失败不得返回成功")

	// 判别断言：工单与 SLA 都必须保持原样（事务整体回滚）。
	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "resolved", fresh.Status, "hook 失败后工单状态必须回滚")
	sla := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "met", sla.Status)
	require.False(t, sla.ResolvedAt.IsZero())
}
