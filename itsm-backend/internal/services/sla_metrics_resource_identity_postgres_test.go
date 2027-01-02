package service

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
)

// SLA 统计资源身份守卫（真实 PostgreSQL，QA-0519；原占 QA-0517，撞号后改号）。
//
// 缺陷形态（CalculateSLAMetrics，internal/services/sla_monitor_service.go）：
// 违约查询只按 (tenant_id, ticket_id) 二元组过滤且丢弃错误返回值。
//
// 1. 资源身份只有 (tenant_id, ticket_id) 二元组，缺少 ticket_type。sla_violations
// 是多态表（ticket_type ∈ ticket/incident/problem），同一租户内工单 #N 与
// 事件 #N 的违约行只凭数字 ID 无法区分——事件 #N 的违约会把工单 #N 判成违约
// （T01/T02）；跨租户同 ID 依赖 TenantIDEQ 尚可隔离（T03 回归确认）。
// 2. 错误被静默吞掉：数据库故障/上下文取消时 Exist 返回 false，统计把
// 「查不到」当「没违约」——虚假的 100% 达标（T07/T08）。
//
// 正确行为（INV-01/05/07/08/12）：
// - 违约判定必须由 (tenant_id, ticket_type, ticket_id) 三元组共同确定；
// - 查询错误必须上抛，绝不能把失败解释为「无违约」；
// - 同一工单多条违约（响应+解决）资源级只计一次（T04）；
// - 真实工单违约仍被识别（T05），无违约时返回正确结果（T06）。
//
// DSN 未设置时跳过（与既有 PG 守卫同模式）。隔离库名须以 itsm_init_test_ 开头。
func slaMetricsIdentityPGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_SLA_METRICS_IDENTITY_DSN")
	if dsn == "" {
		t.Skip("ITSM_SLA_METRICS_IDENTITY_DSN not set, skipping real-PostgreSQL SLA metrics identity test")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err, "DSN 必须是合法 URL")
	dbName := strings.TrimPrefix(u.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"SLA 统计资源身份守卫要求隔离测试库名以 itsm_init_test_ 开头，实际 %q", dbName)
	return dsn
}

type slaMetricsIdentityHarness struct {
	client  *ent.Client
	raw     *sql.DB
	monitor *SLAMonitorService
	ctx     context.Context
}

func newSLAMetricsIdentityHarness(t *testing.T) *slaMetricsIdentityHarness {
	t.Helper()
	dsn := slaMetricsIdentityPGDSN(t)
	ctx := context.Background()

	enttest.Open(t, "postgres", dsn) // 按 ent schema 建表

	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	raw, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })

	_, err = raw.ExecContext(ctx, `TRUNCATE TABLE
		sla_violations, sla_states, sla_definitions,
		tickets, incidents, problems, users, tenants
		RESTART IDENTITY CASCADE`)
	require.NoError(t, err, "清空隔离测试库夹具表")

	logger := zaptest.NewLogger(t).Sugar()
	return &slaMetricsIdentityHarness{
		client:  client,
		raw:     raw,
		monitor: NewSLAMonitorService(client, logger),
		ctx:     ctx,
	}
}

func (h *slaMetricsIdentityHarness) seedTenant(t *testing.T, suffix string) (*ent.Tenant, *ent.User, *ent.SLADefinition) {
	t.Helper()
	code := "sla-metrics-" + suffix
	tn, err := h.client.Tenant.Create().
		SetName("Tenant " + suffix).
		SetCode(code).
		SetDomain(code + ".test").
		SetStatus("active").
		Save(h.ctx)
	require.NoError(t, err)
	u, err := h.client.User.Create().
		SetUsername(code + "-user").
		SetEmail(code + "-user@example.com").
		SetName("user " + suffix).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tn.ID).
		Save(h.ctx)
	require.NoError(t, err)
	def, err := h.client.SLADefinition.Create().
		SetName("SLA Def " + suffix).
		SetDescription("SLA metrics identity guard").
		SetPriority("medium").
		SetResponseTime(60).
		SetResolutionTime(240).
		SetTenantID(tn.ID).
		Save(h.ctx)
	require.NoError(t, err)
	return tn, u, def
}

// seedResolvedTicket 建一个已解决工单（计算窗口内创建）。
func (h *slaMetricsIdentityHarness) seedResolvedTicket(t *testing.T, tenantID, requesterID int, number string, created, resolved time.Time) *ent.Ticket {
	t.Helper()
	tk, err := h.client.Ticket.Create().
		SetTitle("ticket " + number).
		SetTicketNumber(number).
		SetStatus("resolved").
		SetPriority("medium").
		SetRequesterID(requesterID).
		SetTenantID(tenantID).
		SetCreatedAt(created).
		SetFirstResponseAt(created.Add(10 * time.Minute)).
		SetResolvedAt(resolved).
		Save(h.ctx)
	require.NoError(t, err)
	return tk
}

// seedViolation 建一条违约行：ticket_id 数字 + ticket_type 区分资源域。
func (h *slaMetricsIdentityHarness) seedViolation(t *testing.T, tenantID, defID, ticketID int, ticketType, violationType string) *ent.SLAViolation {
	t.Helper()
	v, err := h.client.SLAViolation.Create().
		SetTicketID(ticketID).
		SetTicketType(ticketType).
		SetSLADefinitionID(defID).
		SetSLAName("SLA Def").
		SetViolationType(violationType).
		SetViolationTime(time.Now().Add(-time.Hour)).
		SetViolationOccurredAt(time.Now().Add(-time.Hour)).
		SetTenantID(tenantID).
		Save(h.ctx)
	require.NoError(t, err)
	return v
}

func (h *slaMetricsIdentityHarness) window() (time.Time, time.Time) {
	return time.Now().Add(-24 * time.Hour), time.Now().Add(time.Hour)
}

// TestSLAMetricsIdentity_Postgres_CrossDomainSameID 复现主缺陷：
// T01 同租户 ticket#5 与 incident#5，仅 incident 有违约 → ticket 不得判违约；
// T02 同租户 ticket#5 与 problem#5，仅 problem 有违约 → ticket 不得判违约；
// T05 真实 ticket 违约仍被识别；T06 无违约返回正确结果；
// T04 同一工单响应+解决双违约资源级只计一次。
func TestSLAMetricsIdentity_Postgres_CrossDomainSameID(t *testing.T) {
	h := newSLAMetricsIdentityHarness(t)
	tn, u, def := h.seedTenant(t, "crossdomain")
	created := time.Now().Add(-2 * time.Hour)
	resolved := created.Add(30 * time.Minute)

	// RESTART IDENTITY 后三张表首个自然 ID 均为 1——构造跨域同 ID：
	// ticket#1 / incident#1 / problem#1 同租户同数字 ID（T01/T02）。
	tk1 := h.seedResolvedTicket(t, tn.ID, u.ID, "TKY-1", created, resolved)
	inc, err := h.client.Incident.Create().
		SetTitle("incident 1").SetIncidentNumber("INC-1").SetStatus("in_progress").
		SetPriority("medium").SetReporterID(u.ID).SetTenantID(tn.ID).
		Save(h.ctx)
	require.NoError(t, err)
	require.Equal(t, tk1.ID, inc.ID, "ticket 与 incident 必须同 ID（序列对齐）")
	// 仅 incident 违约（响应 SLA）
	h.seedViolation(t, tn.ID, def.ID, inc.ID, "incident", "response_time")

	// problem 同 ID，仅 problem 违约（解决 SLA）
	pr, err := h.client.Problem.Create().
		SetTitle("problem 1").SetProblemNumber("PRB-1").SetStatus("in_progress").
		SetPriority("medium").SetCreatedBy(u.ID).SetTenantID(tn.ID).
		Save(h.ctx)
	require.NoError(t, err)
	require.Equal(t, tk1.ID, pr.ID, "problem 必须与 ticket 同 ID（序列对齐）")
	h.seedViolation(t, tn.ID, def.ID, pr.ID, "problem", "resolution_time")

	start, end := h.window()
	metrics, err := h.monitor.CalculateSLAMetrics(h.ctx, tn.ID, start, end)
	require.NoError(t, err)

	// T01/T02：ticket 自身零违约——事件/问题的违约不得串号到工单
	require.Equal(t, 1, metrics.TotalTickets, "窗口内只有 1 张工单")
	require.Equal(t, 0, metrics.ViolatedTickets,
		"事件/问题违约行不得把同 ID 工单判为违约（资源身份必须含 ticket_type）")
	require.InDelta(t, 100.0, metrics.SLACompliance, 0.001)

	// T05：真实 ticket 违约仍被识别（新增 ticket#2 带 ticket 域违约）
	tk2 := h.seedResolvedTicket(t, tn.ID, u.ID, "TKY-2", created, resolved)
	h.seedViolation(t, tn.ID, def.ID, tk2.ID, "ticket", "response_time")
	metrics, err = h.monitor.CalculateSLAMetrics(h.ctx, tn.ID, start, end)
	require.NoError(t, err)
	require.Equal(t, 2, metrics.TotalTickets)
	require.Equal(t, 1, metrics.ViolatedTickets, "真实工单违约必须被识别")
	require.InDelta(t, 50.0, metrics.SLACompliance, 0.001)

	// T04：同一工单响应+解决双违约，资源级只计一次
	h.seedViolation(t, tn.ID, def.ID, tk2.ID, "ticket", "resolution_time")
	metrics, err = h.monitor.CalculateSLAMetrics(h.ctx, tn.ID, start, end)
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ViolatedTickets,
		"同一工单多条违约记录不得重复计资源数")

	// T06：无违约记录的租户返回正确结果（0 违约）
	tn2, u2, _ := h.seedTenant(t, "clean")
	h.seedResolvedTicket(t, tn2.ID, u2.ID, "TKY-CLEAN", created, resolved)
	metrics, err = h.monitor.CalculateSLAMetrics(h.ctx, tn2.ID, start, end)
	require.NoError(t, err)
	require.Equal(t, 1, metrics.TotalTickets)
	require.Equal(t, 0, metrics.ViolatedTickets)
	require.InDelta(t, 100.0, metrics.SLACompliance, 0.001)
}

// TestSLAMetricsIdentity_Postgres_TenantIsolation T03：
// 不同租户相同资源类型及相同资源 ID，不得串号。
func TestSLAMetricsIdentity_Postgres_TenantIsolation(t *testing.T) {
	h := newSLAMetricsIdentityHarness(t)
	tnA, uA, defA := h.seedTenant(t, "tenantA")
	tnB, uB, _ := h.seedTenant(t, "tenantB")
	created := time.Now().Add(-2 * time.Hour)
	resolved := created.Add(30 * time.Minute)

	// 说明：tickets 表自增主键全局唯一，跨租户「同 ticket_id」物理不存在
	// （ticket 是单表），跨租户串号只能来自违规行 tenant 过滤缺失。这里验证
	// 租户 B 的工单不会因租户 A 的违约行被计入（INV-08 租户隔离）。
	tkA := h.seedResolvedTicket(t, tnA.ID, uA.ID, "TKY-A1", created, resolved)
	h.seedResolvedTicket(t, tnB.ID, uB.ID, "TKY-B1", created, resolved)
	// 仅租户 A 的 ticket 违约
	h.seedViolation(t, tnA.ID, defA.ID, tkA.ID, "ticket", "response_time")

	start, end := h.window()
	metricsA, err := h.monitor.CalculateSLAMetrics(h.ctx, tnA.ID, start, end)
	require.NoError(t, err)
	require.Equal(t, 1, metricsA.ViolatedTickets, "租户 A 的违约应被识别")

	metricsB, err := h.monitor.CalculateSLAMetrics(h.ctx, tnB.ID, start, end)
	require.NoError(t, err)
	require.Equal(t, 1, metricsB.TotalTickets)
	require.Equal(t, 0, metricsB.ViolatedTickets,
		"租户 A 的违约不得串号到租户 B 的同 ID 工单")
	require.InDelta(t, 100.0, metricsB.SLACompliance, 0.001)
}

// TestSLAMetricsIdentity_Postgres_QueryErrorNotSwallowed T07/T08：
// 数据库查询失败不得被静默解释为「无违约 / 100% 达标」；
// 上下文取消/超时时不得返回虚假成功数据。
func TestSLAMetricsIdentity_Postgres_QueryErrorNotSwallowed(t *testing.T) {
	h := newSLAMetricsIdentityHarness(t)
	tn, u, def := h.seedTenant(t, "queryerr")
	created := time.Now().Add(-2 * time.Hour)
	resolved := created.Add(30 * time.Minute)

	tk := h.seedResolvedTicket(t, tn.ID, u.ID, "TKY-ERR", created, resolved)
	// 该工单真实违约——若查询失败被吞，会得出「0 违约 / 100% 达标」的虚假结论
	h.seedViolation(t, tn.ID, def.ID, tk.ID, "ticket", "response_time")

	start, end := h.window()

	// T07：让违约表不可查——重命名后查询报错
	_, err := h.raw.ExecContext(h.ctx, `ALTER TABLE sla_violations RENAME TO sla_violations_t07_hidden`)
	require.NoError(t, err)
	metrics, calcErr := h.monitor.CalculateSLAMetrics(h.ctx, tn.ID, start, end)
	// 恢复表名，供后续断言与清理
	_, restoreErr := h.raw.ExecContext(h.ctx, `ALTER TABLE sla_violations_t07_hidden RENAME TO sla_violations`)
	require.NoError(t, restoreErr)

	require.Error(t, calcErr,
		"违约查询失败必须上抛错误，不得静默按「无违约」计算（否则数据库故障=100%% 达标）")
	require.Nil(t, metrics,
		"查询失败时不得返回带 SLACompliance 的统计对象")

	// T08：上下文已取消 → 不得返回虚假成功数据
	ctxCanceled, cancel := context.WithCancel(h.ctx)
	cancel()
	metrics2, err2 := h.monitor.CalculateSLAMetrics(ctxCanceled, tn.ID, start, end)
	require.Error(t, err2, "上下文取消必须返回错误")
	require.Nil(t, metrics2)

	// 恢复后正常路径仍正确（确认前面的恢复没有破坏夹具）
	metrics3, err3 := h.monitor.CalculateSLAMetrics(h.ctx, tn.ID, start, end)
	require.NoError(t, err3)
	require.Equal(t, 1, metrics3.ViolatedTickets)
	require.InDelta(t, 0.0, metrics3.SLACompliance, 0.001)
}

// 编译期引用，避免 import 未使用（保留给调试用）。
var _ = fmt.Sprintf
