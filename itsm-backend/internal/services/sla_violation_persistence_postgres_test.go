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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/database"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/slaviolation"
	"itsm-backend/service/sla"
)

// SLA 违约记录多态身份持久化守卫（真实 PostgreSQL）。
//
// 缺陷形态：sla_violations 用 ticket_type + ticket_id 多态定位聚合根
// （ticket / incident / problem 共用同一张表），但 ticket_id 上挂着指向
// tickets(id) 的必填外键（ent/schema/slaviolation.go 的 ticket edge），
// 且未解决唯一索引 sla_violation_unique_open_idx 只覆盖
// (ticket_id, violation_type)、不含 ticket_type：
//
//  1. 事件/问题违约以 ticket_id=<incident/problem id> 写入时，PostgreSQL
//     外键校验失败（没有同 ID 工单）→ 违约记录永不落库；
//  2. 即便恰好存在同 ID 工单，跨表 ID 撞车会撞上旧唯一索引 → 同样落不了库；
//  3. createIncidentViolation / createProblemViolation 把 ent.IsConstraintError
//     一律当作「重复跳过」返回 (false, nil)，错误被静默吞掉，扫描统计还把
//     它计成 ExistingViolations（伪装成「已存在」），通知/升级/报表全部拿不到
//     事件与问题的真实违约事实。
//
// 正确行为：三个业务域的违约记录都必须真实持久化，且同一 ticket_id 在
// 不同类型下互不冲突；重复扫描必须幂等（第二次 0 新增、条数不变）。
//
// DSN 未设置时跳过，避免无真实 PG 的环境假绿（与 incident/workflow 守卫同模式）。
func slaViolationPGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_SLA_VIOLATION_DSN")
	if dsn == "" {
		t.Skip("ITSM_SLA_VIOLATION_DSN not set, skipping real-PostgreSQL SLA violation persistence test")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err, "DSN 必须是合法 URL")
	dbName := strings.TrimPrefix(u.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"SLA 违约持久化守卫要求隔离测试库名以 itsm_init_test_ 开头，实际 %q", dbName)
	return dsn
}

func newSLAViolationPGHarness(t *testing.T) (*ent.Client, *sql.DB, *SLAMonitorService, context.Context) {
	t.Helper()
	dsn := slaViolationPGDSN(t)
	ctx := context.Background()

	enttest.Open(t, "postgres", dsn) // 建表（按当前 ent schema）

	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	raw, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	// 与 bootstrap.InitializeStorage 末尾一致：落运营性索引（含 sla_violation_unique_open_idx）。
	require.NoError(t, database.EnsureOperationalIndexes(ctx, raw))

	// 每次运行从干净 ID 起点开始：保证三张聚合根表的首个 ID 都是 1，
	// 让「跨表同 ID」成为确定性输入而不是偶然。
	_, err = raw.ExecContext(ctx, `TRUNCATE TABLE
		sla_violations, sla_states, sla_definitions,
		tickets, incidents, problems, users, tenants
		RESTART IDENTITY CASCADE`)
	require.NoError(t, err, "清空隔离测试库夹具表")

	monitor := NewSLAMonitorService(client, zaptest.NewLogger(t).Sugar())
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	return client, raw, monitor, ctx
}

func seedSLAPGViolationFixtures(t *testing.T, ctx context.Context, client *ent.Client, suffix string) (*ent.Tenant, *ent.User, *ent.SLADefinition) {
	t.Helper()
	tn, err := client.Tenant.Create().
		SetName("SLA Violation PG " + suffix).
		SetCode("sla-violation-pg-" + suffix).
		SetDomain("sla-violation-pg-" + suffix + ".test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	user, err := client.User.Create().
		SetUsername("sla-violation-pg-" + suffix).
		SetEmail("sla-violation-pg-" + suffix + "@example.com").
		SetName("SLA Violation PG User").
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	def, err := client.SLADefinition.Create().
		SetName("SLA Violation PG Def " + suffix).
		SetDescription("SLA violation persistence guard").
		SetPriority("medium").
		SetResponseTime(60).
		SetResolutionTime(240).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	return tn, user, def
}

func seedOverdueSLAState(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, aggregateType string, aggregateID, slaDefinitionID int) {
	t.Helper()
	past := time.Now().Add(-2 * time.Hour)
	_, err := client.SLAState.Create().
		SetTenantID(tenantID).
		SetAggregateType(aggregateType).
		SetAggregateID(aggregateID).
		SetSLADefinitionID(slaDefinitionID).
		SetStatus("active").
		SetResponseDeadline(past).
		SetResolutionDeadline(past).
		Save(ctx)
	require.NoError(t, err)
}

// TestSLAViolationPersistence_Postgres_IncidentWithoutTicket 隔离「外键」失效面：
// 库里只有事件、没有任何工单行。事件违约必须真实落库（2 条：响应 + 解决），
// 统计必须记为 NewViolations 而不是被吞掉后伪装成 ExistingViolations。
func TestSLAViolationPersistence_Postgres_IncidentWithoutTicket(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationPGHarness(t)
	suffix := fmt.Sprintf("inc-%d", time.Now().UnixNano())
	tn, user, def := seedSLAPGViolationFixtures(t, ctx, client, suffix)

	inc, err := client.Incident.Create().
		SetTitle("事件 SLA 违约持久化").
		SetIncidentNumber("INC-SLA-PG-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetReporterID(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	seedOverdueSLAState(t, ctx, client, tn.ID, "incident", inc.ID, def.ID)

	stats, err := monitor.CheckSLAViolations(ctx, tn.ID)
	require.NoError(t, err)

	rows, err := client.SLAViolation.Query().
		Where(
			slaviolation.TenantIDEQ(tn.ID),
			slaviolation.TicketTypeEQ("incident"),
			slaviolation.TicketIDEQ(inc.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2, "事件逾期必须持久化响应/解决两条违约记录（当前实现外键失败被静默吞掉）")
	assert.Equal(t, 2, stats.NewViolations, "事件违约必须计入 NewViolations")
	assert.Equal(t, 0, stats.ExistingViolations, "不得把被吞掉的写入伪报为已存在违约")
}

// TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID 覆盖
// 「跨表同 ID」唯一索引失效面：tickets / incidents / problems 各自从 1 起编，
// 首个工单、首个事件、首个问题 ID 都是 1。三域同类型违约必须并存、互不挤占，
// 且重复扫描严格幂等。
func TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationPGHarness(t)
	suffix := fmt.Sprintf("all-%d", time.Now().UnixNano())
	tn, user, def := seedSLAPGViolationFixtures(t, ctx, client, suffix)

	tk, err := client.Ticket.Create().
		SetTitle("工单 SLA 违约持久化").
		SetTicketNumber("TKT-SLA-PG-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetType("incident").
		SetRequesterID(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	inc, err := client.Incident.Create().
		SetTitle("事件 SLA 违约持久化").
		SetIncidentNumber("INC-SLA-PG-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetReporterID(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	pr, err := client.Problem.Create().
		SetTitle("问题 SLA 违约持久化").
		SetProblemNumber("PRB-SLA-PG-" + suffix).
		SetStatus("open").
		SetPriority("medium").
		SetCreatedBy(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, tk.ID)
	require.Equal(t, tk.ID, inc.ID, "夹具必须覆盖跨表同 ID 场景")
	require.Equal(t, tk.ID, pr.ID, "夹具必须覆盖跨表同 ID 场景")

	seedOverdueSLAState(t, ctx, client, tn.ID, "ticket", tk.ID, def.ID)
	seedOverdueSLAState(t, ctx, client, tn.ID, "incident", inc.ID, def.ID)
	seedOverdueSLAState(t, ctx, client, tn.ID, "problem", pr.ID, def.ID)

	stats, err := monitor.CheckSLAViolations(ctx, tn.ID)
	require.NoError(t, err)

	for _, tc := range []struct {
		ticketType string
		id         int
	}{
		{"ticket", tk.ID},
		{"incident", inc.ID},
		{"problem", pr.ID},
	} {
		n, qErr := client.SLAViolation.Query().
			Where(
				slaviolation.TenantIDEQ(tn.ID),
				slaviolation.TicketTypeEQ(tc.ticketType),
				slaviolation.TicketIDEQ(tc.id),
			).
			Count(ctx)
		require.NoError(t, qErr)
		require.Equal(t, 2, n, "%s 违约记录必须真实持久化且不被跨表同 ID 挤占", tc.ticketType)
	}
	assert.Equal(t, 6, stats.NewViolations)
	assert.Equal(t, 0, stats.ExistingViolations)

	// 重复扫描：幂等，不得新增，也不得再产生被吞掉的假「已存在」。
	stats2, err := monitor.CheckSLAViolations(ctx, tn.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, stats2.NewViolations, "重复扫描不得重复入账")
	total, err := client.SLAViolation.Query().Where(slaviolation.TenantIDEQ(tn.ID)).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 6, total, "重复扫描后总条数必须保持 6")
	assert.Equal(t, 6, stats2.ExistingViolations, "重复扫描必须如实计入 ExistingViolations")
}

// TestSLAViolationPersistence_Postgres_NonUniqueConstraintErrorNotSwallowed
// 守卫「错误不被吞掉」：旧实现把 ent.IsConstraintError 一律当重复跳过返回
// (false, nil)，任何约束失败（如 SLA 定义外键缺失）都被伪报成「已存在违约」。
// 只有未解决唯一索引的并发重复才可幂等跳过，其它约束错误必须向上返回。
func TestSLAViolationPersistence_Postgres_NonUniqueConstraintErrorNotSwallowed(t *testing.T) {
	client, _, monitor, ctx := newSLAViolationPGHarness(t)
	suffix := fmt.Sprintf("err-%d", time.Now().UnixNano())
	tn, user, _ := seedSLAPGViolationFixtures(t, ctx, client, suffix)

	inc, err := client.Incident.Create().
		SetTitle("事件 SLA 非唯一约束错误").
		SetIncidentNumber("INC-SLA-PG-ERR-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetReporterID(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	tk, err := client.Ticket.Create().
		SetTitle("工单 SLA 非唯一约束错误").
		SetTicketNumber("TKT-SLA-PG-ERR-" + suffix).
		SetStatus("in_progress").
		SetPriority("medium").
		SetType("incident").
		SetRequesterID(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	pr, err := client.Problem.Create().
		SetTitle("问题 SLA 非唯一约束错误").
		SetProblemNumber("PRB-SLA-PG-ERR-" + suffix).
		SetStatus("open").
		SetPriority("medium").
		SetCreatedBy(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)

	past := time.Now().Add(-time.Hour)
	const missingDefID = 999999 // 不存在的 SLA 定义 → sla_definition_id 外键约束错误

	created, err := monitor.createIncidentViolation(ctx, inc, "response_time", past, missingDefID, map[int]string{})
	require.Error(t, err, "事件违约的非唯一约束错误不得被静默吞掉")
	assert.False(t, created)

	created, err = monitor.createProblemViolation(ctx, pr, "response_time", past, missingDefID, map[int]string{})
	require.Error(t, err, "问题违约的非唯一约束错误不得被静默吞掉")
	assert.False(t, created)

	created, err = monitor.createViolation(ctx, tk, "response_time", past, missingDefID, map[int]string{})
	require.Error(t, err, "工单违约的非唯一约束错误不得被静默吞掉")
	assert.False(t, created)
}

// TestSLAViolationPersistence_Postgres_UniqueIndexScopedByType 直接断言数据库
// 约束形态：未解决唯一索引必须按 ticket_type 区分（并覆盖 tenant_id），
// ticket_id 上不得再存在指向 tickets(id) 的外键（多态列不能绑定单表引用）。
func TestSLAViolationPersistence_Postgres_UniqueIndexScopedByType(t *testing.T) {
	_, raw, _, ctx := newSLAViolationPGHarness(t)

	var indexDef string
	err := raw.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
		WHERE tablename = 'sla_violations' AND indexname = 'sla_violation_unique_open_idx'`).Scan(&indexDef)
	require.NoError(t, err, "未解决唯一索引必须存在")
	assert.Contains(t, indexDef, "UNIQUE", "必须是唯一索引")
	assert.Contains(t, indexDef, "ticket_type", "唯一索引必须按 ticket_type 区分多态聚合根")
	assert.Contains(t, indexDef, "tenant_id", "唯一索引必须按 tenant_id 隔离租户")

	var fkCount int
	err = raw.QueryRowContext(ctx, `SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'sla_violations'::regclass
		  AND contype = 'f'
		  AND conkey = ARRAY[
			(SELECT attnum FROM pg_attribute WHERE attrelid = 'sla_violations'::regclass AND attname = 'ticket_id')
		  ]`).Scan(&fkCount)
	require.NoError(t, err)
	assert.Equal(t, 0, fkCount, "sla_violations.ticket_id 是多态聚合根 ID，不得保留指向 tickets(id) 的外键")
}
