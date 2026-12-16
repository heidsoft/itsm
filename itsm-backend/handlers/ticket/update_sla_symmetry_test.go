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

// 本文件锁一条「同一业务动作的多条路径必须对称」的不变式（V4.0 r95 / QA-0336）。
//
// 背景：工单的生命周期写入口有三条，其中两条已经与权威 SLA 表同生共死：
//
//	POST /tickets/:id/resolve        → ResolveTicketWithTxHook → RecordResolutionTx
//	PUT  /tickets/:id/status (closed) → CloseTicketWithTxHook
//	PUT  /tickets/:id/status (open)  → ReopenTicketWithTxHook → ReopenTx
//	POST /tickets/workflow/reopen     → 同上（r45 已修）
//
// 但第四条入口 PUT /tickets/:id（状态字段随表单一起提交）只改工单行，
// 既不收口 SLA 解决状态，也不在重开时重新激活 SLA：
//
//   - resolved → open/in_progress（重开）：sla_states 仍停留 met/breached 且
//     resolved_at 非空 → FindOverdueAggregateIDs 只扫 status=active，该工单永久
//     退出逾期列表与看板分母；且下一次解决会被 RecordResolutionInTx 的
//     「已 resolved 幂等早退」吞掉，SLA 计时彻底失联。
//   - open/in_progress → resolved（解决）：sla_states 仍停留 active，
//     解决后工单继续被逾期扫描当作「未解决」计入分母。
//
// 这不是「漏了一个入口」的枚举问题，而是**路径不对称**：同一个业务动作
// （重开 / 解决），走不同 API 得到不同的 SLA 事实。前端看板
// （TicketKanban.handleStatusChange → PUT /tickets/:id {status}）与详情页编辑
// 表单（TicketDetail → TicketApi.updateTicket）都在用这条路径，
// 因此这是**现网可达**的缺陷，不是理论上的死路径。
//
// 判别方式：断言权威表 sla_states 的状态与时间戳，而不是只断言工单行。

// newSymmetryFixture 造一条带 SLA 绑定、已过解决截止时间的工单，
// 返回 client / tenant / user / ticket / slaState。
func newSymmetryFixture(t *testing.T, suffix, ticketStatus string, slaStatus string, resolvedAt time.Time) (
	*ent.Client, *ent.Tenant, *ent.User, *ent.Ticket, *ent.SLAState,
) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:ticket_sym_%s_%d?mode=memory&cache=shared&_fk=1", suffix, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenant := client.Tenant.Create().SetName("sym-" + suffix).SetCode("sym-" + suffix).
		SetDomain("sym-" + suffix + ".test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("sym-" + suffix).SetName("SymUser").
		SetEmail("sym-" + suffix + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	deadline := time.Now().Add(-time.Hour)
	tk := client.Ticket.Create().
		SetTitle("symmetry ticket " + suffix).SetTicketNumber("T-SYM-" + suffix).
		SetDescription("desc").SetPriority("medium").SetType("incident").
		SetStatus(ticketStatus).
		SetRequesterID(user.ID).SetAssigneeID(user.ID).SetTenantID(tenant.ID).
		SetSLAResolutionDeadline(deadline).SaveX(ctx)

	stateBuilder := client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus(slaStatus)
	if !resolvedAt.IsZero() {
		stateBuilder.SetResolvedAt(resolvedAt)
	}
	state := stateBuilder.SaveX(ctx)
	return client, tenant, user, tk, state
}

// newSymmetryHandler 装配与生产同构的 handler（真实 SLA monitor + 真实仓储）。
// monitor 非 nil 时直接使用它（用于注入失败的 SLA hook）。
func newSymmetryHandler(client *ent.Client, logger *zap.SugaredLogger, monitor TicketSLAMonitor) *Handler {
	var slaMonitor TicketSLAMonitor = monitor
	if slaMonitor == nil {
		concrete := service.NewSLAMonitorService(client, logger)
		concrete.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
		slaMonitor = concrete
	}
	return NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, slaMonitor, logger,
	))
}

// newSymmetryRouter 挂上 PUT /api/v1/tickets/:id（第四个入口）。
func newSymmetryRouter(h *Handler, tenantID, userID int) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenantID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("user_id", userID)
		c.Set("role", "admin")
	})
	r.PUT("/api/v1/tickets/:id", h.UpdateTicket)
	return r
}

// TestUpdateEndpointReopenReactivatesSLA 证明 PUT /tickets/:id 的重开路径
// （resolved → open）与 /status、/workflow/reopen 共享同一 SLA 复原语义：
// 重开后 sla_states 必须清 resolved_at、回到 active，并重新进入逾期扫描分母。
//
// 红前置：当前实现只改工单行，权威 SLA 表保持 met + resolved_at。
func TestUpdateEndpointReopenReactivatesSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	resolvedAt := time.Now().Add(-30 * time.Minute)
	client, tenant, user, tk, state := newSymmetryFixture(t, "reopen", "resolved", "met", resolvedAt)

	h := newSymmetryHandler(client, logger, nil)
	r := newSymmetryRouter(h, tenant.ID, user.ID)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
		strings.NewReader(`{"status":"open","version":1}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// 工单业务状态已回到 open。
	require.Equal(t, "open", client.Ticket.GetX(ctx, tk.ID).Status)

	// 判别断言：权威 SLA 表必须同步重开——清 resolved_at、回 active。
	reopened := client.SLAState.GetX(ctx, state.ID)
	require.True(t, reopened.ResolvedAt.IsZero(),
		"重开后必须清除 SLA 权威解决时间戳，否则下次解决被幂等早退吞掉")
	require.Equal(t, "active", reopened.Status, "重开后 SLA 权威状态必须回到 active")

	// 闭环断言：重开且已越截止时间的工单必须重新进入逾期扫描分母。
	store := sla.NewStore(client, sla.NewEngine(nil))
	overdue, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	require.Contains(t, overdue, tk.ID, "重开后的超期工单必须重新出现在逾期列表")
}

// TestUpdateEndpointResolveClosesSLA 证明 PUT /tickets/:id 的解决路径
// （open → resolved）与 /resolve、/status 共享同一 SLA 收口语义：
// 解决后 sla_states 必须写入 resolved_at 并退出 active。
//
// 红前置：当前实现只改工单行，权威 SLA 表保持 active，
// 解决后的工单仍被逾期扫描当作未解决计入分母。
func TestUpdateEndpointResolveClosesSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client, tenant, user, tk, state := newSymmetryFixture(t, "resolve", "open", "active", time.Time{})

	h := newSymmetryHandler(client, logger, nil)
	r := newSymmetryRouter(h, tenant.ID, user.ID)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
		strings.NewReader(`{"status":"resolved","version":1}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Equal(t, "resolved", client.Ticket.GetX(ctx, tk.ID).Status)

	// 判别断言：权威 SLA 表必须同步收口。
	closed := client.SLAState.GetX(ctx, state.ID)
	require.False(t, closed.ResolvedAt.IsZero(), "解决后必须写入 SLA 权威解决时间戳")
	require.NotEqual(t, "active", closed.Status, "解决后 SLA 权威状态不得停留在 active")

	// 闭环断言：已解决的工单不得再出现在逾期列表。
	store := sla.NewStore(client, sla.NewEngine(nil))
	overdue, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	require.NotContains(t, overdue, tk.ID, "已解决的工单不得继续出现在逾期列表")
}

// failingUpdateMonitor 让 SLA hook 在事务内失败，用来证明失败不留下半截状态。
// 嵌入真实 monitor 以满足 TicketSLAMonitor 的其余方法，只覆盖 SLA 收口/复原。
type failingUpdateMonitor struct {
	*service.SLAMonitorService
	failResolution bool
}

func (m *failingUpdateMonitor) RecordResolutionTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, at time.Time) error {
	if m.failResolution {
		return fmt.Errorf("injected SLA resolution failure")
	}
	return m.SLAMonitorService.RecordResolutionTx(ctx, tx, tenantID, ticketID, at)
}

func (m *failingUpdateMonitor) ReopenTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int) error {
	if m.failResolution {
		return fmt.Errorf("injected SLA reopen failure")
	}
	return m.SLAMonitorService.ReopenTx(ctx, tx, tenantID, ticketID)
}

// TestUpdateEndpointSLAHookFailureRollsBack 证明 SLA hook 失败时整笔状态写入回滚：
// 不能出现「工单已 resolved 但 SLA 仍 active」的半截事实。
func TestUpdateEndpointSLAHookFailureRollsBack(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client, tenant, user, tk, state := newSymmetryFixture(t, "rollback", "open", "active", time.Time{})

	base := service.NewSLAMonitorService(client, logger)
	base.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	monitor := &failingUpdateMonitor{SLAMonitorService: base, failResolution: true}

	h := newSymmetryHandler(client, logger, monitor)
	r := newSymmetryRouter(h, tenant.ID, user.ID)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
		strings.NewReader(`{"status":"resolved","version":1}`)))
	require.NotEqual(t, http.StatusOK, w.Code, "hook 失败不得返回成功")

	// 判别断言：工单与 SLA 都必须保持原样（事务整体回滚）。
	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "open", fresh.Status, "hook 失败后工单状态必须回滚")
	slaRow := client.SLAState.GetX(ctx, state.ID)
	require.Equal(t, "active", slaRow.Status)
	require.True(t, slaRow.ResolvedAt.IsZero())
}

// TestUpdateEndpointClosedTerminatesWorkflow 证明 PUT /tickets/:id 写 closed
// 必须与 /close、PUT /status 走同一条流程终止收敛路径。
//
// 这是 F1（ebc01a701 修复）的同构形态：当时收敛点落在 service 层的
// CloseTicket 与 UpdateStatus(closed) 两个入口，但 PUT /tickets/:id 会把
// status 字段随表单一起提交（前端详情页编辑表单与看板拖拽都在用），
// 于是「关闭」仍有第三个可达入口绕过流程终止——工单显示已关闭、BPMN 实例
// 仍在 running、遗留待办仍可被完成并沿回环 createUserTask，表现为
// 「工单已关闭却不断冒出新待办」。
//
// 不变式：**同一业务动作的多条路径必须对称**。
func TestUpdateEndpointClosedTerminatesWorkflow(t *testing.T) {
	base := newMockRepository()
	stub := &txCloserStub{mockRepository: base}
	seedClosableTicket(t, base)

	svc := NewService(stub, nil, nil, zap.NewNop().Sugar()).
		SetWorkflowTerminator(recordingTerminator{stub: stub})

	closed := "closed"
	_, err := svc.Update(context.Background(), 1, 1,
		&UpdateParams{Status: &closed, Version: 0}, 100, "admin")
	require.NoError(t, err)

	require.Equal(t, 1, stub.hookCalls, "写 closed 必须经过事务钩子路径")
	require.Equal(t, 1, stub.terminatorCalls, "写 closed 必须终止关联 BPMN 实例")
	require.NotNil(t, stub.lastTerminateTx,
		"终止器必须收到事务 client；传 nil 意味着与状态写入不在同一事务")
	require.Equal(t, 1, stub.lastTerminateArg.ticketID)
	require.Equal(t, 100, stub.lastTerminateArg.actorID, "终止需记录实际操作人")
	require.NotEmpty(t, stub.lastTerminateArg.reason, "终止原因必须留给审计")
}

// ---------------------------------------------------------------------------
// r95b：Codex 评审两发现的判别测试（字段保全 + 客户端 version 语义）
// ---------------------------------------------------------------------------

// TestUpdateEndpointLifecyclePreservesSubmittedFields 证明状态流转与其余字段
// 同请求提交时全部落库：详情页编辑表单（TicketDetail.tsx）会同时提交
// title/description/priority/status——「改标题的同时解决工单」是现网常态载荷。
// 红前置：旧 applyUpdate 分派到 status-only 钩子，标题静默丢弃。
func TestUpdateEndpointLifecyclePreservesSubmittedFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client, tenant, user, tk, state := newSymmetryFixture(t, "fields", "open", "active", time.Time{})
	// 同时改标题 + 优先级 + 解决。
	w := httptest.NewRecorder()
	newSymmetryRouter(newSymmetryHandler(client, logger, nil), tenant.ID, user.ID).ServeHTTP(w,
		httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
			strings.NewReader(`{"title":"改标题同时解决","priority":"high","status":"resolved","resolution":"已处理","version":1}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "resolved", fresh.Status, "状态必须写入")
	require.Equal(t, "改标题同时解决", fresh.Title, "同请求提交的标题不得静默丢弃")
	require.Equal(t, "high", fresh.Priority, "同请求提交的优先级不得静默丢弃")
	require.Equal(t, "已处理", fresh.Resolution, "同请求提交的解决方案必须写入")

	// SLA 收口语义保持不变。
	require.False(t, client.SLAState.GetX(ctx, state.ID).ResolvedAt.IsZero(),
		"状态流转仍必须与 SLA 收口同事务")
}

// TestUpdateEndpointLifecycleStaleVersionConflicts 证明生命周期分派分支必须
// 尊重客户端提交的 version：stale 客户端（version 落后于服务器）不得覆盖
// 别人的写入——旧 repo.Update 在此会返回 409，分派后不得退化成「静默成功」。
// 红前置：旧 applyUpdate 的 resolve/reopen 分支传 current.Version 而非
// params.Version，CAS 永远命中。
func TestUpdateEndpointLifecycleStaleVersionConflicts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client, tenant, user, tk, _ := newSymmetryFixture(t, "stalev", "open", "active", time.Time{})
	// 推进服务器版本到 3，客户端仍持 version=1。
	client.Ticket.UpdateOneID(tk.ID).SetVersion(3).SaveX(ctx)

	w := httptest.NewRecorder()
	newSymmetryRouter(newSymmetryHandler(client, logger, nil), tenant.ID, user.ID).ServeHTTP(w,
		httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
			strings.NewReader(`{"status":"resolved","resolution":"stale","version":1}`)))
	require.Equal(t, http.StatusConflict, w.Code, "stale version 的生命周期写入必须返回 409，不得静默覆盖")
	require.Equal(t, "open", client.Ticket.GetX(ctx, tk.ID).Status, "状态不得被 stale 写入推进")
}

// TestUpdateEndpointClosedPreservesSubmittedFields 证明关闭分支同样保全
// 同请求提交的其它字段（标题 / 优先级）。
//
// 与 Codex 评审发现同源：关闭走 status-only 钩子会把 title/priority 丢弃，
// 而详情页编辑表单正是「改标题 + 同时关闭」的现网载荷。
func TestUpdateEndpointClosedPreservesSubmittedFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client, tenant, user, tk, _ := newSymmetryFixture(t, "closefields", "resolved", "met", time.Now().Add(-30*time.Minute))

	w := httptest.NewRecorder()
	newSymmetryRouter(newSymmetryHandler(client, logger, nil), tenant.ID, user.ID).ServeHTTP(w,
		httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
			strings.NewReader(`{"title":"改标题同时关闭","priority":"urgent","status":"closed","version":1}`)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	fresh := client.Ticket.GetX(ctx, tk.ID)
	require.Equal(t, "closed", fresh.Status, "状态必须写入")
	require.Equal(t, "改标题同时关闭", fresh.Title, "同请求提交的标题不得静默丢弃")
	require.Equal(t, "urgent", fresh.Priority, "同请求提交的优先级不得静默丢弃")
}
