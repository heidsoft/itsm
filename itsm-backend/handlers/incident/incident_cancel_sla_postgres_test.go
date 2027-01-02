package incident

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/incidentevent"
	"itsm-backend/ent/slastate"
	"itsm-backend/ent/slaviolation"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/service/sla"
)

// 事件取消终态与 SLA 生命周期同事务收口守卫（真实 PostgreSQL，QA-0506）。
//
// 缺陷形态：事件状态机允许 new/acknowledged/assigned/in_progress/triaged/
// escalated/on_hold/resolved → cancelled（common/constants.go），但
// rejectLifecycleStatusViaUpdate 只拦截 resolved/closed，cancelled 经
// PUT /incidents/:id 与 /:id/status 裸写业务状态后返回，既不同事务回写
// sla_states（aggregate_type=incident），也没有专用审计事件；规则引擎
// StatusChangeAction 走 internal UpdateIncident 第二入口同样可置 cancelled。
// resolved / reopen 已在专用动作里同事务收口（RecordResolutionInTx /
// ReopenInTx），唯独 cancelled 完全失联：事件已终态而 sla_states 永久
// active/paused，SLA 读模型、看板分母与到期判定都拿到半截事实。
//
// 正确行为（INV-01/02/03/05/06/08）：
//  1. 取消成功必须与 sla_states 收口（resolved_at + met/breached）原子提交；
//  2. SLA 回写失败整个事务回滚，事件状态不得改变；
//  3. 重复取消幂等，首次收口时间戳不得改写；
//  4. 终态事件不再产生新违约（扫描已排除终态，守卫复核），历史违约保留；
//  5. 跨租户、跨业务域（同 ID 工单）不受影响；
//  6. 通用更新入口禁止把取消与其他字段编辑混合提交。
//
// DSN 未设置时跳过，避免无真实 PG 的环境假绿（与既有 PG 守卫同模式）。
func incidentCancelPGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_INCIDENT_CANCEL_SLA_DSN")
	if dsn == "" {
		t.Skip("ITSM_INCIDENT_CANCEL_SLA_DSN not set, skipping real-PostgreSQL incident cancel SLA test")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err, "DSN 必须是合法 URL")
	dbName := strings.TrimPrefix(u.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"事件取消 SLA 守卫要求隔离测试库名以 itsm_init_test_ 开头，实际 %q", dbName)
	return dsn
}

func newIncidentCancelPGHarness(t *testing.T) (*ent.Client, *sql.DB, *service.SLAMonitorService, context.Context) {
	t.Helper()
	dsn := incidentCancelPGDSN(t)
	ctx := context.Background()

	enttest.Open(t, "postgres", dsn) // 按 ent schema 建表

	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	raw, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	// 与 bootstrap.InitializeStorage 末尾一致：落运营性索引
	//（含 sla_violation_unique_open_idx，扫描幂等的最后一道防线）。
	require.NoError(t, database.EnsureOperationalIndexes(ctx, raw))

	// 每次运行从干净 ID 起点开始：工单与事件的首个 ID 都是 1，
	// 让「跨业务域同 ID」成为确定性输入。
	_, err = raw.ExecContext(ctx, `TRUNCATE TABLE
		sla_violations, sla_states, sla_definitions,
		tickets, incidents, problems, users, tenants
		RESTART IDENTITY CASCADE`)
	require.NoError(t, err, "清空隔离测试库夹具表")

	monitor := service.NewSLAMonitorService(client, zaptest.NewLogger(t).Sugar())
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	return client, raw, monitor, ctx
}

func seedIncidentCancelFixtures(t *testing.T, ctx context.Context, client *ent.Client, suffix, tnName string) (*ent.Tenant, *ent.User, *ent.SLADefinition) {
	t.Helper()
	code := "inc-cancel-pg-" + suffix + "-" + strings.ToLower(tnName)
	tn, err := client.Tenant.Create().
		SetName(tnName + " " + suffix).
		SetCode(code).
		SetDomain(code + ".test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	user, err := client.User.Create().
		SetUsername(code).
		SetEmail(code + "@example.com").
		SetName("Incident Cancel PG User " + tnName).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	def, err := client.SLADefinition.Create().
		SetName("Incident Cancel PG Def " + tnName + " " + suffix).
		SetDescription("incident cancel SLA settle guard").
		SetPriority("medium").
		SetResponseTime(60).
		SetResolutionTime(240).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	return tn, user, def
}

// seedCancelIncident 建一个 in_progress 事件并绑定 sla_states（active）。
// deadlineFuture=true 时解决截止时间在未来（取消应判定 met），否则在过去（应判定 breached）。
func seedCancelIncident(t *testing.T, ctx context.Context, client *ent.Client, tenantID, reporterID, defID int, title string, deadlineFuture bool) *ent.Incident {
	t.Helper()
	inc, err := client.Incident.Create().
		SetTitle(title).
		SetIncidentNumber("INC-CANCEL-PG-" + title).
		SetStatus("in_progress").
		SetPriority("medium").
		SetReporterID(reporterID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	deadlineOffset := -2 * time.Hour
	if deadlineFuture {
		deadlineOffset = 2 * time.Hour
	}
	_, err = client.SLAState.Create().
		SetTenantID(tenantID).
		SetAggregateType("incident").
		SetAggregateID(inc.ID).
		SetSLADefinitionID(defID).
		SetStatus("active").
		SetResponseDeadline(time.Now().Add(deadlineOffset)).
		SetResolutionDeadline(time.Now().Add(deadlineOffset)).
		Save(ctx)
	require.NoError(t, err)
	return inc
}

// incidentSLAStateID 返回事件（或同 ID 对照工单所在位置）的 sla_states 行 ID。
func incidentSLAStateID(t *testing.T, ctx context.Context, client *ent.Client, tenantID, aggregateID int) int {
	t.Helper()
	st, err := client.SLAState.Query().
		Where(
			slastate.TenantID(tenantID),
			slastate.AggregateType("incident"),
			slastate.AggregateID(aggregateID),
		).
		Only(ctx)
	require.NoError(t, err, "事件 sla_states 行必须存在")
	return st.ID
}

// cancelViaHTTP 通过真实 gin 路由 PUT /api/v1/incidents/:id/status 提交取消。
func cancelViaHTTP(t *testing.T, h *IncidentHandler, tenantID, userID int, incidentID int, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := gin.New()
	// 与生产中间件契约一致：handlerctx.ResolveTenantID 读 TenantContextKey，
	// handler 其余读取用 "user_id"/"role"（两条键路都必须就位）。
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		c.Set("user_id", userID)
		c.Set("role", "agent")
	})
	r.PUT("/api/v1/incidents/:id/status", h.Update)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
		fmt.Sprintf("/api/v1/incidents/%d/status", incidentID), strings.NewReader(body)))
	return w
}

// TestIncidentCancel_Postgres_SLAStateSettledInSameTx 主守卫：
// 经真实 HTTP 入口取消事件后，sla_states 必须同事务收口（met/breached + resolved_at），
// 历史违约保留、扫描不再新增、跨租户与跨业务域（同 ID 工单）不受影响、重复取消幂等。
func TestIncidentCancel_Postgres_SLAStateSettledInSameTx(t *testing.T) {
	client, raw, monitor, ctx := newIncidentCancelPGHarness(t)
	suffix := fmt.Sprintf("main-%d", time.Now().UnixNano())
	tnA, userA, defA := seedIncidentCancelFixtures(t, ctx, client, suffix, "TenantA")
	tnB, userB, defB := seedIncidentCancelFixtures(t, ctx, client, suffix, "TenantB")

	// 跨业务域同 ID 对照：先建工单（id=1）再建事件（id=1）。
	ticketA, err := client.Ticket.Create().
		SetTitle("同 ID 对照工单").
		SetTicketNumber("TKY-CANCEL-PG-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetRequesterID(userA.ID).
		SetTenantID(tnA.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.SLAState.Create().
		SetTenantID(tnA.ID).
		SetAggregateType("ticket").
		SetAggregateID(ticketA.ID).
		SetSLADefinitionID(defA.ID).
		SetStatus("active").
		SetResolutionDeadline(time.Now().Add(2 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	incMet := seedCancelIncident(t, ctx, client, tnA.ID, userA.ID, defA.ID, "取消应判定met", true)            // id=1
	incBreached := seedCancelIncident(t, ctx, client, tnA.ID, userA.ID, defA.ID, "取消应判定breached", false) // id=2
	require.Equal(t, ticketA.ID, incMet.ID, "夹具要求工单与事件首个 ID 相同（跨域同 ID 输入）")
	incB := seedCancelIncident(t, ctx, client, tnB.ID, userB.ID, defB.ID, "他租对照事件", true)

	// 历史违约：取消前事件已有一条真实违约记录（INV-05 不得被静默删除）。
	historyViolation, err := client.SLAViolation.Create().
		SetTicketType("incident").
		SetTicketID(incBreached.ID).
		SetTenantID(tnA.ID).
		SetSLADefinitionID(defA.ID).
		SetViolationType("resolution_time").
		SetViolationTime(time.Now().Add(-time.Hour)).
		SetSeverity("high").
		Save(ctx)
	require.NoError(t, err)

	logger := zaptest.NewLogger(t).Sugar()
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	production := service.NewIncidentService(client, logger, slaSvc)
	h := NewHandler(NewService(NewEntRepository(client), client, production, nil, nil, nil, nil, logger))

	// T01/T02：真实 HTTP 入口取消事件。
	w := cancelViaHTTP(t, h, tnA.ID, userA.ID, incMet.ID, `{"status":"cancelled"}`)
	require.Equal(t, http.StatusOK, w.Code, "取消事件应成功：%s", w.Body.String())

	// T03：业务状态与 SLA 权威状态必须一致收口。
	cancelledInc := client.Incident.GetX(ctx, incMet.ID)
	require.Equal(t, "cancelled", cancelledInc.Status)
	metState := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tnA.ID, incMet.ID))
	require.False(t, metState.ResolvedAt.IsZero(), "事件已取消而 sla_states 仍无 resolved_at：SLA 生命周期未同事务收口（QA-0506 本体）")
	require.Equal(t, "met", metState.Status, "截止时间在未来，取消应判定 met，实际 %q", metState.Status)

	// breached 分支：截止时间已过的取消按实际逾期判定 breached。
	w = cancelViaHTTP(t, h, tnA.ID, userA.ID, incBreached.ID, `{"status":"cancelled"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	breachedState := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tnA.ID, incBreached.ID))
	require.Equal(t, "breached", breachedState.Status, "截止时间已过的取消应保留 breached 事实")
	require.False(t, breachedState.ResolvedAt.IsZero())

	// T04/T05：终态事件不再产生新违约（扫描排除终态），且不产生伪记录。
	stats, err := monitor.CheckSLAViolations(ctx, tnA.ID)
	require.NoError(t, err)
	require.Zero(t, stats.NewViolations, "取消事件不得继续产生新 SLA 违约（INV-04）")

	// T06：历史违约保留。
	violations, err := client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tnA.ID),
			slaviolation.TicketTypeEQ("incident"),
			slaviolation.TicketIDEQ(incBreached.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, violations, 1, "历史违约不得被静默删除（INV-05）")
	require.Equal(t, historyViolation.ID, violations[0].ID)

	// T07：跨业务域同 ID —— 工单的 sla_states 不受事件取消影响。
	ticketState := client.SLAState.Query().
		Where(slastate.TenantID(tnA.ID), slastate.AggregateTypeEQ("ticket"), slastate.AggregateIDEQ(ticketA.ID)).
		OnlyX(ctx)
	require.Equal(t, "active", ticketState.Status)
	require.True(t, ticketState.ResolvedAt.IsZero(), "事件取消不得波及同 ID 工单的 SLA 状态")

	// T08：跨租户 —— 他租事件 SLA 状态不受影响。
	tenantBState := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tnB.ID, incB.ID))
	require.Equal(t, "active", tenantBState.Status)
	require.True(t, tenantBState.ResolvedAt.IsZero())

	// 重复取消（from==to 的幂等提交）：首次收口时间戳不得改写。
	firstResolvedAt := metState.ResolvedAt
	w = cancelViaHTTP(t, h, tnA.ID, userA.ID, incMet.ID, `{"status":"cancelled"}`)
	require.Equal(t, http.StatusOK, w.Code, "重复取消应幂等成功：%s", w.Body.String())
	afterRepeat := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tnA.ID, incMet.ID))
	require.True(t, firstResolvedAt.Equal(afterRepeat.ResolvedAt), "重复取消不得改写首次 SLA 收口时间戳")

	// 取消后审计事件：专用取消活动必须落库（PUT 入口此前只有笼统 update 事件）。
	cancellationEvents, err := client.IncidentEvent.Query().
		Where(
			incidentevent.IncidentIDEQ(incMet.ID),
			incidentevent.EventTypeEQ("cancellation"),
		).
		All(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, cancellationEvents, "取消事件必须产生专用审计活动")

	// 数据库直查双确认（页面显示、API 响应、数据库结果一致）。
	var dbStatus string
	require.NoError(t, raw.QueryRowContext(ctx,
		`SELECT status FROM incidents WHERE id=$1 AND tenant_id=$2`, incMet.ID, tnA.ID).Scan(&dbStatus))
	require.Equal(t, "cancelled", dbStatus)
	var dbResolved int
	require.NoError(t, raw.QueryRowContext(ctx,
		`SELECT count(*) FROM sla_states WHERE aggregate_type='incident' AND aggregate_id=$1 AND tenant_id=$2 AND resolved_at IS NOT NULL`,
		incMet.ID, tnA.ID).Scan(&dbResolved))
	require.Equal(t, 1, dbResolved)
}

// TestIncidentCancel_Postgres_RuleEnginePathSettlesSLA 第二入口守卫：
// 规则引擎 StatusChangeAction 走 internal UpdateIncident 置 cancelled，
// 同样必须同事务收口 SLA；混合编辑必须被拒绝且不产生半截事实。
func TestIncidentCancel_Postgres_RuleEnginePathSettlesSLA(t *testing.T) {
	client, _, _, ctx := newIncidentCancelPGHarness(t)
	suffix := fmt.Sprintf("rule-%d", time.Now().UnixNano())
	tn, user, def := seedIncidentCancelFixtures(t, ctx, client, suffix, "RuleTenant")

	inc := seedCancelIncident(t, ctx, client, tn.ID, user.ID, def.ID, "规则引擎取消", false)

	logger := zaptest.NewLogger(t).Sugar()
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	production := service.NewIncidentService(client, logger, slaSvc)

	// 混合编辑拒绝：取消 + 其他字段修改必须整单拒绝（不得部分生效）。
	mixedTitle := "混合编辑标题"
	mixedStatus := "cancelled"
	_, err := production.UpdateIncident(ctx, inc.ID, &dto.UpdateIncidentRequest{
		Status: &mixedStatus,
		Title:  &mixedTitle,
	}, tn.ID)
	require.Error(t, err, "取消事件不得与其他字段编辑混合提交")
	mixedInc := client.Incident.GetX(ctx, inc.ID)
	require.Equal(t, "in_progress", mixedInc.Status, "混合编辑被拒后事件状态不得改变")
	require.Equal(t, "规则引擎取消", mixedInc.Title)

	// 纯取消（规则引擎 StatusChangeAction 形态）。
	_, err = production.UpdateIncident(ctx, inc.ID, &dto.UpdateIncidentRequest{
		Status: &mixedStatus,
	}, tn.ID)
	require.NoError(t, err, "规则引擎取消应成功：%v", err)

	ruleInc := client.Incident.GetX(ctx, inc.ID)
	require.Equal(t, "cancelled", ruleInc.Status)
	ruleState := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tn.ID, inc.ID))
	require.False(t, ruleState.ResolvedAt.IsZero(), "规则引擎入口取消后 sla_states 仍未收口（QA-0506 第二入口）")
	require.Equal(t, "breached", ruleState.Status)
}

// TestIncidentCancel_Postgres_ConcurrentCancelAndScanner 并发一致性守卫：
// 并发取消 ×3 与 SLA 扫描同时起（确定性屏障），终局必须满足 INV-06：
// 事件终态唯一、SLA 收口恰好一次、违约不重复不丢失。
func TestIncidentCancel_Postgres_ConcurrentCancelAndScanner(t *testing.T) {
	client, _, monitor, ctx := newIncidentCancelPGHarness(t)
	suffix := fmt.Sprintf("conc-%d", time.Now().UnixNano())
	tn, user, def := seedIncidentCancelFixtures(t, ctx, client, suffix, "ConcTenant")

	inc := seedCancelIncident(t, ctx, client, tn.ID, user.ID, def.ID, "并发取消", false)

	logger := zaptest.NewLogger(t).Sugar()
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	production := service.NewIncidentService(client, logger, slaSvc)
	svc := NewService(NewEntRepository(client), client, production, nil, nil, nil, nil, logger)

	const cancellers = 3
	var barrier, start sync.WaitGroup
	start.Add(1)
	barrier.Add(cancellers + 1)
	errs := make([]error, cancellers)
	for i := 0; i < cancellers; i++ {
		go func(idx int) {
			defer barrier.Done()
			start.Wait()
			_, errs[idx] = svc.Update(ctx, tn.ID, inc.ID, &Incident{Status: "cancelled"}, user.ID, "agent")
		}(i)
	}
	go func() {
		defer barrier.Done()
		start.Wait()
		_, _ = monitor.CheckSLAViolations(ctx, tn.ID) // 与取消竞态的扫描
	}()
	start.Done()
	barrier.Wait()

	// 并发取消：至少一个成功，其余得到版本冲突或幂等成功，不得产生错误状态。
	successes := 0
	for i := range errs {
		if errs[i] == nil {
			successes++
		}
	}
	require.GreaterOrEqual(t, successes, 1, "并发取消至少一个成功")
	finalInc := client.Incident.GetX(ctx, inc.ID)
	require.Equal(t, "cancelled", finalInc.Status)

	// SLA 收口恰好一次（resolved_at 非空且唯一行）。
	states, err := client.SLAState.Query().
		Where(
			slastate.TenantID(tn.ID),
			slastate.AggregateTypeEQ("incident"),
			slastate.AggregateIDEQ(inc.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, states, 1)
	require.False(t, states[0].ResolvedAt.IsZero(), "并发取消终局 sla_states 必须收口（INV-06）")
	require.NotEqual(t, "active", states[0].Status)

	// 违约不重复：扫描竞态下该事件违约至多响应/解决各 1 条。
	violations, err := client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tn.ID),
			slaviolation.TicketTypeEQ("incident"),
			slaviolation.TicketIDEQ(inc.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.LessOrEqual(t, len(violations), 2, "扫描与取消竞态不得产生重复违约记录")
}

// TestIncidentCancel_Postgres_SLASettleFailureRollsBack 回滚守卫（INV-03）：
// SLA 收口被并发事务行锁阻塞时，取消必须整体回滚——事件状态不得改变；
// 锁释放后重试成功。
func TestIncidentCancel_Postgres_SLASettleFailureRollsBack(t *testing.T) {
	client, raw, _, ctx := newIncidentCancelPGHarness(t)
	suffix := fmt.Sprintf("rb-%d", time.Now().UnixNano())
	tn, user, def := seedIncidentCancelFixtures(t, ctx, client, suffix, "RBTenant")

	inc := seedCancelIncident(t, ctx, client, tn.ID, user.ID, def.ID, "回滚守卫", true)
	versionBefore := client.Incident.GetX(ctx, inc.ID).Version

	logger := zaptest.NewLogger(t).Sugar()
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	production := service.NewIncidentService(client, logger, slaSvc)
	svc := NewService(NewEntRepository(client), client, production, nil, nil, nil, nil, logger)

	// 外部事务持有 sla_states 行锁，取消事务内的 SLA 回写将阻塞。
	lockTx, err := raw.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback() }()
	var lockedIDs []int
	rows, err := lockTx.QueryContext(ctx,
		`SELECT id FROM sla_states WHERE aggregate_type='incident' AND aggregate_id=$1 AND tenant_id=$2 FOR UPDATE`,
		inc.ID, tn.ID)
	require.NoError(t, err)
	for rows.Next() {
		var id int
		require.NoError(t, rows.Scan(&id))
		lockedIDs = append(lockedIDs, id)
	}
	require.NoError(t, rows.Err())
	require.Len(t, lockedIDs, 1, "行锁必须钉住唯一 sla_states 行")

	// 行锁持有下取消：SLA 回写阻塞 → 超时 → 整个事务回滚。
	rbCtx, rbCancel := context.WithTimeout(ctx, 3*time.Second)
	defer rbCancel()
	_, updErr := svc.Update(rbCtx, tn.ID, inc.ID, &Incident{Status: "cancelled"}, user.ID, "agent")
	require.Error(t, updErr, "SLA 收口被阻塞时取消必须失败（不得异步半截提交）")

	rolledBack := client.Incident.GetX(ctx, inc.ID)
	require.Equal(t, "in_progress", rolledBack.Status, "回滚后事件状态不得改变（INV-03）")
	require.Equal(t, versionBefore, rolledBack.Version, "回滚后版本号不得推进")
	stillActive := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tn.ID, inc.ID))
	require.True(t, stillActive.ResolvedAt.IsZero(), "回滚后 sla_states 不得被半截收口")

	// 锁释放后重试：取消成功并收口。
	require.NoError(t, lockTx.Rollback())
	_, err = svc.Update(ctx, tn.ID, inc.ID, &Incident{Status: "cancelled"}, user.ID, "agent")
	require.NoError(t, err)
	settled := client.SLAState.GetX(ctx, incidentSLAStateID(t, ctx, client, tn.ID, inc.ID))
	require.False(t, settled.ResolvedAt.IsZero())
}
