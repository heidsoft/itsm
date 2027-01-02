package service

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/database"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/notification"
	"itsm-backend/ent/notificationdelivery"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/slaviolation"
	"itsm-backend/internal/commandbus"
	"itsm-backend/service/sla"
)

// 三域 SLA 违约通知入箱守卫（真实 PostgreSQL，QA-0507）。
//
// 缺陷形态：QA-0504（#542）修复后，incident/problem 的 SLA 违约记录可以真实
// 落库，但 createIncidentViolation / createProblemViolation 在违约插入成功的
// 事务里只提交违约行——通知入箱只在工单域（createViolation → NotifySLABreachedTx
// → operational_commands TxOutbox）存在。事件/问题违约落库后无人收到任何通知；
// 而孤儿实现 ProcessSLAViolationAlerts 全仓无生产调用方且收件人硬编码。
// 同时 Worker（NotificationDeliveryCommandHandler）只支持 ticket/change/
// service_request 三种资源类型，事件/问题命令即使入箱也无法消费。
//
// 正确行为（INV-01/02/03/04/06/08/09 + 既有工单口径）：
//  1. 三域违约首次插入的事务内同生同死入箱（in_app，TxOutbox）；违约行回滚则
//     命令一并回滚（T06）；
//  2. 通知只在违约行首次插入时产生，由 (tenant, ticket_type, ticket_id,
//     violation_type) 开放唯一行 1:1 对应——重复扫描、并发扫描不产生重复命令
//     （T04/T05）；
//  3. occurrenceKey 不含随扫描时刻漂移的超时分钟数；
//  4. 收件人按域内真实业务上下文解析（事件=reporter+assignee，问题=creator+
//     assignee，工单=requester+assignee），租户/资源类型/资源 ID 共同参与隔离
//     （T07/T08）；
//  5. Worker 能消费 incident/problem 命令并落通知与投递审计；收件人无效时
//     显式失败可诊断（T11）；
//  6. 历史违约行不受重扫/通知影响（T12）。
//
// DSN 未设置时跳过（与既有 PG 守卫同模式）。
func slaViolationNotifyPGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_SLA_VIOLATION_NOTIFY_DSN")
	if dsn == "" {
		t.Skip("ITSM_SLA_VIOLATION_NOTIFY_DSN not set, skipping real-PostgreSQL SLA violation notify test")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err, "DSN 必须是合法 URL")
	dbName := strings.TrimPrefix(u.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"SLA 违约通知守卫要求隔离测试库名以 itsm_init_test_ 开头，实际 %q", dbName)
	return dsn
}

func newSLAViolationNotifyHarness(t *testing.T) (*ent.Client, *sql.DB, *SLAMonitorService, context.Context) {
	t.Helper()
	dsn := slaViolationNotifyPGDSN(t)
	ctx := context.Background()

	enttest.Open(t, "postgres", dsn) // 按 ent schema 建表

	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	raw, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(t, database.EnsureOperationalIndexes(ctx, raw))

	// 干净 ID 起点：工单/事件/问题的首个 ID 都是 1，让「跨域同 ID」成为确定性输入。
	_, err = raw.ExecContext(ctx, `TRUNCATE TABLE
		operational_commands, notification_deliveries, ticket_notifications, notifications,
		sla_violations, sla_states, sla_definitions,
		tickets, incidents, problems, users, tenants
		RESTART IDENTITY CASCADE`)
	require.NoError(t, err, "清空隔离测试库夹具表")

	logger := zaptest.NewLogger(t).Sugar()
	monitor := NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	notifSvc := NewTicketNotificationService(client, logger)
	notifSvc.EnableTxOutbox()
	monitor.SetNotificationService(notifSvc)
	return client, raw, monitor, ctx
}

// seedNotifyTenant 建租户 + 两名用户（reporter/assignee 各一）+ SLA 定义。
func seedNotifyTenant(t *testing.T, ctx context.Context, client *ent.Client, suffix, tnName string) (*ent.Tenant, *ent.User, *ent.User, *ent.SLADefinition) {
	t.Helper()
	code := "sla-notify-" + suffix + "-" + strings.ToLower(tnName)
	tn, err := client.Tenant.Create().
		SetName(tnName + " " + suffix).
		SetCode(code).
		SetDomain(code + ".test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	mkUser := func(name string) *ent.User {
		u, err := client.User.Create().
			SetUsername(code + "-" + name).
			SetEmail(code + "-" + name + "@example.com").
			SetName(name).
			SetPasswordHash("hash").
			SetRole("agent").
			SetActive(true).
			SetTenantID(tn.ID).
			Save(ctx)
		require.NoError(t, err)
		return u
	}
	u1, u2 := mkUser("primary"), mkUser("second")
	def, err := client.SLADefinition.Create().
		SetName("SLA Notify Def " + tnName + " " + suffix).
		SetDescription("3-domain SLA violation notify guard").
		SetPriority("medium").
		SetResponseTime(60).
		SetResolutionTime(240).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	return tn, u1, u2, def
}

// seedOverdueAggregate 建 overdue 聚合根：先建工单再建事件再建问题，
// RESTART IDENTITY 下三者首个 ID 相同（跨域同 ID 输入）。
func seedOverdueAggregate(t *testing.T, ctx context.Context, client *ent.Client,
	tenantID int, u1, u2 *ent.User, defID int, kind, title string,
) {
	t.Helper()
	past := time.Now().Add(-2 * time.Hour)
	switch kind {
	case "ticket":
		tk, err := client.Ticket.Create().
			SetTitle(title).
			SetTicketNumber("TKY-NOTIFY-" + title).
			SetStatus("in_progress").
			SetPriority("medium").
			SetRequesterID(u1.ID).
			SetAssigneeID(u2.ID).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)
		_, err = client.SLAState.Create().
			SetTenantID(tenantID).SetAggregateType("ticket").SetAggregateID(tk.ID).
			SetSLADefinitionID(defID).SetStatus("active").
			SetResponseDeadline(past).SetResolutionDeadline(past).
			Save(ctx)
		require.NoError(t, err)
	case "incident":
		inc, err := client.Incident.Create().
			SetTitle(title).
			SetIncidentNumber("INC-NOTIFY-" + title).
			SetStatus("in_progress").
			SetPriority("medium").
			SetReporterID(u1.ID).
			SetAssigneeID(u2.ID).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)
		_, err = client.SLAState.Create().
			SetTenantID(tenantID).SetAggregateType("incident").SetAggregateID(inc.ID).
			SetSLADefinitionID(defID).SetStatus("active").
			SetResponseDeadline(past).SetResolutionDeadline(past).
			Save(ctx)
		require.NoError(t, err)
	case "problem":
		pr, err := client.Problem.Create().
			SetTitle(title).
			SetProblemNumber("PRB-NOTIFY-" + title).
			SetStatus("in_progress").
			SetPriority("medium").
			SetCreatedBy(u1.ID).
			SetAssigneeID(u2.ID).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)
		_, err = client.SLAState.Create().
			SetTenantID(tenantID).SetAggregateType("problem").SetAggregateID(pr.ID).
			SetSLADefinitionID(defID).SetStatus("active").
			SetResponseDeadline(past).SetResolutionDeadline(past).
			Save(ctx)
		require.NoError(t, err)
	default:
		t.Fatalf("unknown aggregate kind %q", kind)
	}
}

// deliverCommandCount 统计某租户内 notification.deliver 命令，
// 可按聚合类型过滤。
func deliverCommandCount(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, aggregateType string) int {
	t.Helper()
	q := client.OperationalCommand.Query().
		Where(
			operationalcommand.TenantIDEQ(tenantID),
			operationalcommand.CommandTypeEQ(commandbus.CommandDeliverNotification),
		)
	if aggregateType != "" {
		q = q.Where(operationalcommand.AggregateTypeEQ(aggregateType))
	}
	n, err := q.Count(ctx)
	require.NoError(t, err)
	return n
}

// TestSLAViolationNotify_Postgres_ThreeDomains 主守卫：
// T01–T03 三域违约同事务入箱；T04 重扫不重复；T07 跨域同 ID 隔离；
// T08 跨租户隔离；T12 历史违约行不受重扫影响。
func TestSLAViolationNotify_Postgres_ThreeDomains(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationNotifyHarness(t)
	suffix := fmt.Sprintf("main-%d", time.Now().UnixNano())
	tnA, ua1, ua2, defA := seedNotifyTenant(t, ctx, client, suffix, "A")
	tnB, ub1, ub2, defB := seedNotifyTenant(t, ctx, client, suffix, "B")

	// 先工单、再事件、再问题 → 三表首个 ID 相同（跨域同 ID 输入，T07）。
	seedOverdueAggregate(t, ctx, client, tnA.ID, ua1, ua2, defA.ID, "ticket", "A工单")
	seedOverdueAggregate(t, ctx, client, tnA.ID, ua1, ua2, defA.ID, "incident", "A事件")
	seedOverdueAggregate(t, ctx, client, tnA.ID, ua1, ua2, defA.ID, "problem", "A问题")
	seedOverdueAggregate(t, ctx, client, tnB.ID, ub1, ub2, defB.ID, "incident", "B事件")

	// 首轮扫描租户 A：三域各产生 response_time + resolution_time 两条违约，
	// 每条违约 × 2 名收件人 = 每域 4 条通知命令。
	stats, err := monitor.CheckSLAViolations(ctx, tnA.ID)
	require.NoError(t, err)
	require.Equal(t, 6, stats.NewViolations, "三域各 2 条违约应全部落库（T01–T03 前置）")

	for _, domain := range []string{"ticket", "incident", "problem"} {
		require.Equal(t, 4, deliverCommandCount(t, ctx, client, tnA.ID, domain),
			"%s 域违约必须入箱 4 条通知命令（2 违约 × 2 收件人）（T01–T03）", domain)
	}

	// T07：跨域同 ID —— incident 命令的聚合类型与 payload 必须自洽，不得串到 ticket。
	incidentCmds, err := client.OperationalCommand.Query().
		Where(
			operationalcommand.TenantIDEQ(tnA.ID),
			operationalcommand.CommandTypeEQ(commandbus.CommandDeliverNotification),
			operationalcommand.AggregateTypeEQ("incident"),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, incidentCmds, 4)
	for _, cmd := range incidentCmds {
		require.Equal(t, "incident", cmd.Payload["resourceType"], "事件违约通知不得串报为其他资源类型（T07）")
		require.Equal(t, float64(1), cmd.Payload["resourceId"], "资源 ID 必须与聚合 ID 一致（T07）")
	}

	// T08：扫描租户 A 不得给租户 B 产生任何命令。
	require.Zero(t, deliverCommandCount(t, ctx, client, tnB.ID, ""), "扫描租户 A 不得产生他租通知命令（T08）")

	// T04：重复扫描不产生重复违约与重复命令。
	stats2, err := monitor.CheckSLAViolations(ctx, tnA.ID)
	require.NoError(t, err)
	require.Zero(t, stats2.NewViolations, "重复扫描不得产生新违约（T04）")
	for _, domain := range []string{"ticket", "incident", "problem"} {
		require.Equal(t, 4, deliverCommandCount(t, ctx, client, tnA.ID, domain),
			"重复扫描不得产生重复通知命令（T04/INV-04）")
	}

	// T12：历史违约行（is_resolved=true）不受重扫/通知影响。
	history, err := client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tnA.ID),
			slaviolation.TicketTypeEQ("incident"),
			slaviolation.ViolationTypeEQ("response_time"),
		).
		Only(ctx)
	require.NoError(t, err)
	require.NoError(t, client.SLAViolation.UpdateOneID(history.ID).SetIsResolved(true).Exec(ctx))
	_, err = monitor.CheckSLAViolations(ctx, tnA.ID)
	require.NoError(t, err)
	after := client.SLAViolation.GetX(ctx, history.ID)
	require.True(t, after.IsResolved, "历史违约行不得被重扫删除/覆盖（T12/INV-08）")
	require.Equal(t, history.ViolationTime, after.ViolationTime, "历史违约口径时间不得被改写（T12/INV-08）")
}

// TestSLAViolationNotify_Postgres_ConcurrentScannersUnique 并发扫描守卫（T05）：
// 确定性屏障下多个扫描器同时执行，逻辑通知任务必须唯一。
func TestSLAViolationNotify_Postgres_ConcurrentScannersUnique(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationNotifyHarness(t)
	suffix := fmt.Sprintf("conc-%d", time.Now().UnixNano())
	tn, u1, u2, def := seedNotifyTenant(t, ctx, client, suffix, "Conc")
	seedOverdueAggregate(t, ctx, client, tn.ID, u1, u2, def.ID, "incident", "并发扫描")

	const scanners = 3
	var start, barrier sync.WaitGroup
	start.Add(1)
	barrier.Add(scanners)
	for i := 0; i < scanners; i++ {
		go func() {
			defer barrier.Done()
			start.Wait()
			_, _ = monitor.CheckSLAViolations(ctx, tn.ID)
		}()
	}
	start.Done()
	barrier.Wait()

	// 并发下违约行唯一（部分唯一索引），命令唯一（幂等键 + 首插才入箱）。
	violations, err := client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tn.ID),
			slaviolation.TicketTypeEQ("incident"),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, violations, 2, "并发扫描后事件违约仍只能有响应/解决各一条（T05）")
	require.Equal(t, 4, deliverCommandCount(t, ctx, client, tn.ID, "incident"),
		"并发扫描不得产生重复通知命令（T05/INV-03/04）")
}

// TestSLAViolationNotify_Postgres_OutboxFailureRollsBack 入箱失败回滚守卫（T06）：
// operational_commands 不可用时，违约记录必须随事务回滚——不得出现
// 「违约记录成功、通知入箱失败」的半截事实（INV-02）。
func TestSLAViolationNotify_Postgres_OutboxFailureRollsBack(t *testing.T) {
	client, raw, monitor, ctx := newSLAViolationNotifyHarness(t)
	suffix := fmt.Sprintf("rb-%d", time.Now().UnixNano())
	tn, u1, u2, def := seedNotifyTenant(t, ctx, client, suffix, "RB")
	seedOverdueAggregate(t, ctx, client, tn.ID, u1, u2, def.ID, "incident", "入箱失败")

	// 移除 outbox 表：违约插入成功后入箱必然失败 → 整个事务必须回滚。
	_, err := raw.ExecContext(ctx, `DROP TABLE operational_commands CASCADE`)
	require.NoError(t, err)

	_, err = monitor.CheckSLAViolations(ctx, tn.ID)
	require.NoError(t, err, "扫描吞掉单聚合错误继续运行（错误已记录日志）")

	violations, err := client.SLAViolation.Query().
		Where(slaviolation.TenantIDEQ(tn.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Zero(t, violations, "入箱失败时违约记录必须随事务回滚（T06/INV-02）")

	// 恢复 schema，避免污染同库后续测试轮次。
	require.NoError(t, client.Schema.Create(ctx))
}

// TestSLAViolationNotify_Postgres_WorkerDeliversIncident Worker 消费守卫（T02 消费端 + T11）：
// incident 命令可被 Worker 正常投递（通知 + 审计 + 事件详情跳转）；收件人无效时
// 显式失败可诊断，不得静默丢弃（INV-07/INV-09）。
func TestSLAViolationNotify_Postgres_WorkerDeliversIncident(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationNotifyHarness(t)
	suffix := fmt.Sprintf("worker-%d", time.Now().UnixNano())
	tn, u1, u2, def := seedNotifyTenant(t, ctx, client, suffix, "Worker")
	seedOverdueAggregate(t, ctx, client, tn.ID, u1, u2, def.ID, "incident", "Worker消费")

	_, err := monitor.CheckSLAViolations(ctx, tn.ID)
	require.NoError(t, err)

	cmds, err := client.OperationalCommand.Query().
		Where(
			operationalcommand.TenantIDEQ(tn.ID),
			operationalcommand.CommandTypeEQ(commandbus.CommandDeliverNotification),
			operationalcommand.AggregateTypeEQ("incident"),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 4)

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewNotificationDeliveryCommandHandler(client, nil, logger)

	// 正常投递第一条（in_app）：通知行 + 投递审计 + 事件详情跳转链接。
	require.NoError(t, handler.Handle(ctx, cmds[0]), "incident 通知命令必须可被 Worker 消费（T02 消费端）")
	notifications, err := client.Notification.Query().
		Where(notification.TenantIDEQ(tn.ID)).
		All(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, notifications, "in_app 通知必须真实落库")
	for _, n := range notifications {
		require.Equal(t, "/incidents/1", n.ActionURL, "事件通知跳转目标必须指向事件详情（INV-06）")
		require.NotNil(t, n.ActionText)
	}
	deliveries, err := client.NotificationDelivery.Query().
		Where(notificationdelivery.TenantIDEQ(tn.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, deliveries, "投递审计必须落库（INV-09）")

	// 已投递命令重放幂等（T13 前半：Handle 顶部 existing.Status=="sent" 早退）。
	require.NoError(t, handler.Handle(ctx, cmds[0]), "已投递命令重放必须幂等（T13）")
	deliveriesAgain, err := client.NotificationDelivery.Query().
		Where(notificationdelivery.TenantIDEQ(tn.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, deliveriesAgain, "重放不得产生第二条投递记录（T13）")

	// T11：收件人无效（停用用户）→ 显式错误，进入可诊断的重试/死信路径。
	inactive, err := client.User.Create().
		SetUsername("sla-notify-" + suffix + "-inactive").
		SetEmail("sla-notify-" + suffix + "-inactive@example.com").
		SetName("Inactive Recipient").
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(false).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	invalidCmd, err := client.OperationalCommand.Create().
		SetTenantID(tn.ID).
		SetCommandType(commandbus.CommandDeliverNotification).
		SetAggregateType("incident").
		SetAggregateID(1).
		SetIdempotencyKey("notification:test-invalid-recipient-" + suffix).
		SetPayload(map[string]interface{}{
			"resourceType": "incident", "resourceId": 1,
			"recipientId": inactive.ID, "type": "sla_breached",
			"channel": "in_app", "content": "【SLA违规】事件 #INC-NOTIFY-Worker消费 的响应时间已违反SLA",
		}).
		SetStatus("pending").
		Save(ctx)
	require.NoError(t, err)
	handleErr := handler.Handle(ctx, invalidCmd)
	require.Error(t, handleErr, "收件人无效必须显式失败进入重试/死信（T11/INV-07）")
	require.Contains(t, handleErr.Error(), "load notification recipient", "失败必须可诊断（T11）")
}
