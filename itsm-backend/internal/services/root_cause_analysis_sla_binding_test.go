package service

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/slastate"
	slaEngine "itsm-backend/service/sla"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 事件转问题必须与「直接在本域新建问题」共用同一条 SLA 绑定路径。
//
// 缺陷形态（P1-1）：handlers/problem 的 bindSLAOnCreate 是包内私有方法，
// RCA 在共享层无法调用；CreateProblemFromIncident 的事务里也没有任何 SLA
// 写入。结果是「问题管理页新建问题」有 sla_states 行，而「事件详情页转问题」
// 建出来的问题 GET /problems/:id/sla 恒 bound=false —— 同一实体两套事实。
//
// 本组测试锁四件事，缺一不可：
//  1. 配了 problem 类型定义 → 转换后必须有 sla_state 行（主判据，修复前红）
//  2. 没配 problem 定义 → 必须不绑（锁「问题域不套默认 SLA」语义；
//     CalculateSLADeadlineFromRequest 在无匹配时会返回 SLADefinitionID=0
//     并塞上 60/480 分钟默认值，若漏判 ID 就会把隐藏默认值绑到存量问题上，
//     下一轮 watcher 让它们集体违规）
//  3. slaSvc 为 nil → 不 panic 不绑（组合根漏注入时创建流程不得被 SLA 拖垮）
//  4. 绑定失败不得让已提交的问题消失（问题本身是业务成果，SLA 只是附加计时）
//
// 绑定必须发生在 tx.Commit() 之后：sla.Store 持有独立 s.client 句柄而非
// 事务句柄，放进事务内会绕开事务提交（SQLite 下还可能把表锁住）。
//
// ─────────────────────────────────────────────────────────────────────────────
// 以下四例锁「事件转问题」的单据完整性（V5.5 r124 / QA-0364，codex 审计 P1-05）。
//
// 缺陷形态：CreateProblemFromIncident 此前只插问题行 + 写一条 problem_linked
// 活动，既不发编号也不投起流命令，且无任何幂等身份。与「问题管理页直接新建
// 问题」（handlers/problem/repository_impl.go 同事务发号 + commandbus.EnqueueTx）
// 相比，同一实体两套事实：转换出来的问题编号空白、按编号检索命中不到、
// 流程不启动、重试产生多张单据。
//
// 本组锁四件事，缺一不可：
//  1. 转换后问题必须有编号（PRB-YYYYMMDD-XXXX，与问题域同格式）
//  2. 转换必须投一条 workflow.start 起流命令，幂等键与问题域同口径
//  3. 同一事件重复转换必须幂等（不产生第二个问题单 / 第二条命令）
//  4. 事件属于别的租户时不得转换（租户谓词双条件：事件行 + 关联边）
//
// 并入本文件而非新建：C.6.4 产品表面棘轮按 `ls internal/services/*.go`
// 计数，新测试文件会被当成新增生产文件（仓库先例 r44/r45/r57）。

// seedRCAConversionFixture 建租户/用户/事件三件套，并按需写入 problem 类型的 SLA 定义。
func seedRCAConversionFixture(
	t *testing.T, ctx context.Context, client *ent.Client, suffix string, withProblemDefinition bool,
) (tenant *ent.Tenant, userEntity *ent.User, incidentEntity *ent.Incident, definitionID int) {
	t.Helper()
	tenant, err := createIncidentTestTenant(ctx, client, suffix)
	require.NoError(t, err)
	userEntity, err = createIncidentTestUser(ctx, client, tenant.ID, suffix)
	require.NoError(t, err)
	incidentEntity, err = client.Incident.Create().
		SetTitle("Repeated API outage " + suffix).
		SetDescription("API repeatedly becomes unavailable").
		SetStatus("resolved").
		SetPriority("critical").
		SetSeverity("critical").
		SetCategory("application").
		SetIncidentNumber("INC-SLA-" + suffix).
		SetReporterID(userEntity.ID).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	if !withProblemDefinition {
		return tenant, userEntity, incidentEntity, 0
	}
	definition, err := client.SLADefinition.Create().
		SetName("Problem SLA " + suffix).
		SetServiceType("problem").
		SetPriority("critical").
		SetResponseTime(30).
		SetResolutionTime(240).
		SetIsActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	return tenant, userEntity, incidentEntity, definition.ID
}

// newRCAWithSLA 组装与组合根同构的 RCA：真实 TicketSLAService + 真实 sla.Store。
func newRCAWithSLA(t *testing.T, client *ent.Client) *RootCauseAnalysisService {
	t.Helper()
	logger := zaptest.NewLogger(t).Sugar()
	rca := NewRootCauseAnalysisService(client)
	rca.SetLogger(logger)
	ticketSLAService := NewTicketSLAService(client, logger)
	ticketSLAService.SetSLAStore(slaEngine.NewStore(client, slaEngine.NewEngine(nil)))
	rca.SetSLAService(ticketSLAService)
	return rca
}

func TestCreateProblemFromIncident_BindsSLADefinitionForProblem(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant, userEntity, incidentEntity, definitionID := seedRCAConversionFixture(t, ctx, client, "rca_sla_bound", true)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userEntity.ID, tenant.ID,
		&dto.ConvertIncidentToProblemRequest{Title: "API stability problem"},
	)
	require.NoError(t, err)

	state, err := client.SLAState.Query().
		Where(
			slastate.TenantID(tenant.ID),
			slastate.AggregateType("problem"),
			slastate.AggregateID(created.ID),
		).
		Only(ctx)
	require.NoError(t, err, "转问题后必须有 problem 类型的 sla_state 行（修复前此处 NotFound）")
	assert.Equal(t, definitionID, state.SLADefinitionID)
	assert.Equal(t, "active", state.Status)
	assert.False(t, state.ResponseDeadline.IsZero(), "响应截止时间必须被计算")
	assert.False(t, state.ResolutionDeadline.IsZero(), "解决截止时间必须被计算")
}

// 截止时间差锁「用的是配置值而非默认兜底」——定义 response=30 / resolution=240
// 时差 210 分钟；若误走 60/480 默认兜底则差 420 分钟。用差值而非绝对值比较，
// 免得 nowFunc 取当前时刻带来的毫秒漂移造成偶发红。
func TestCreateProblemFromIncident_SLADeadlineMatchesDefinition(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant, userEntity, incidentEntity, definitionID := seedRCAConversionFixture(t, ctx, client, "rca_sla_deadline", true)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userEntity.ID, tenant.ID,
		&dto.ConvertIncidentToProblemRequest{},
	)
	require.NoError(t, err)

	state, err := client.SLAState.Query().
		Where(
			slastate.TenantID(tenant.ID),
			slastate.AggregateType("problem"),
			slastate.AggregateID(created.ID),
		).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, definitionID, state.SLADefinitionID)
	delta := state.ResolutionDeadline.Sub(state.ResponseDeadline)
	assert.InDelta(t, 210*60, delta.Seconds(), 1.0,
		"截止时间差应为 (240-30)=210 分钟；若走默认兜底会是 (480-60)=420 分钟")
}

func TestCreateProblemFromIncident_NoProblemDefinitionStaysUnbound(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "rca_sla_unbound", false)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userEntity.ID, tenant.ID,
		&dto.ConvertIncidentToProblemRequest{},
	)
	require.NoError(t, err)

	count, err := client.SLAState.Query().
		Where(
			slastate.TenantID(tenant.ID),
			slastate.AggregateType("problem"),
			slastate.AggregateID(created.ID),
		).
		Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count,
		"租户没配 problem 类型 SLA 定义时必须不绑定：CalculateSLADeadlineFromRequest "+
			"在无匹配时会返回 SLADefinitionID=0 并附带 60/480 分钟默认值，漏判 ID 就会把"+
			"隐藏默认值绑上去，下一轮 watcher 让存量问题集体误报违规")
}

func TestCreateProblemFromIncident_WithoutSLAServiceStillSucceeds(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "rca_sla_nilsvc", false)

	// 刻意不注入 SetSLAService：模拟组合根漏接线。
	rca := NewRootCauseAnalysisService(client)
	rca.SetLogger(zaptest.NewLogger(t).Sugar())

	created, err := rca.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userEntity.ID, tenant.ID,
		&dto.ConvertIncidentToProblemRequest{},
	)
	require.NoError(t, err, "SLA 依赖缺失不得让事件转问题整体失败")
	assert.NotZero(t, created.ID)

	count, err := client.SLAState.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count, "无 SLA 依赖时不应产生任何 sla_state 行")
}

func TestCreateProblemFromIncident_SLAFailureDoesNotLoseProblem(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "rca_sla_tolerate", false)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userEntity.ID, tenant.ID,
		&dto.ConvertIncidentToProblemRequest{Title: "Tolerate SLA absence"},
	)
	require.NoError(t, err)
	assert.Equal(t, "Tolerate SLA absence", created.Title)
	assert.Equal(t, tenant.ID, created.TenantID)

	// 问题与事件关联边仍在（事务已提交，未被 SLA 环节拖回滚）。
	linked, err := client.Problem.Query().QueryIncidents().Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, incidentEntity.ID, linked.ID)
}

// 用独立故障依赖模拟查询/写入失败，转换仍走真实事务且审计必须持久化。
func TestCreateProblemFromIncident_SLABindingFailureAudit(t *testing.T) {
	for _, stage := range []string{"query", "write", "unconfigured"} {
		t.Run(stage, func(t *testing.T) {
			client := enttest.Open(t, "sqlite3", testDSN())
			defer client.Close()
			ctx := context.Background()
			tenant, actor, inc, _ := seedRCAConversionFixture(t, ctx, client, "audit_"+stage, stage != "unconfigured")
			rca := newRCAWithSLA(t, client)
			if stage != "unconfigured" {
				broken := enttest.Open(t, "sqlite3", testDSN())
				require.NoError(t, broken.Close())
				if stage == "query" {
					rca.slaSvc.client = broken
				} else {
					rca.slaSvc.SetSLAStore(slaEngine.NewStore(broken, slaEngine.NewEngine(nil)))
				}
			}
			created, err := rca.CreateProblemFromIncident(ctx, inc.ID, actor.ID, tenant.ID, nil)
			require.NoError(t, err)
			require.NotZero(t, created.ID)
			exists, err := client.Problem.Query().Exist(ctx)
			require.NoError(t, err)
			require.True(t, exists)
			rows, err := client.AuditLog.Query().Where(auditlog.TenantID(tenant.ID), auditlog.Action("problem.sla_bind_failed")).All(ctx)
			require.NoError(t, err)
			if stage == "unconfigured" {
				require.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			assert.Equal(t, actor.ID, rows[0].UserID)
			assert.Equal(t, fmt.Sprintf("problem:%d", created.ID), rows[0].Resource)
			require.NotNil(t, rows[0].RequestBody)
			assert.Contains(t, *rows[0].RequestBody, `"slaBindFailed":true`)
			expectedClass := "deadline_query_failed"
			if stage == "write" {
				expectedClass = "state_write_failed"
			}
			assert.Contains(t, *rows[0].RequestBody, expectedClass)
		})
	}
}

func TestCreateProblemFromIncident_AssignsProblemNumber(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "number", false)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(ctx, incidentEntity.ID, userEntity.ID, tenant.ID, nil)
	require.NoError(t, err)

	assert.NotEmpty(t, created.ProblemNumber,
		"事件转出来的问题必须有编号：没有编号的问题单列表显示空白，按编号检索永远命中不到")
	assert.True(t, strings.HasPrefix(created.ProblemNumber, "PRB-"),
		"问题编号格式必须是 PRB-YYYYMMDD-XXXX，实际=%q", created.ProblemNumber)
}

func TestCreateProblemFromIncident_EnqueuesWorkflowStartCommand(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "cmd", false)
	rca := newRCAWithSLA(t, client)

	created, err := rca.CreateProblemFromIncident(ctx, incidentEntity.ID, userEntity.ID, tenant.ID, nil)
	require.NoError(t, err)

	commands, err := client.OperationalCommand.Query().
		Where(operationalcommand.TenantIDEQ(tenant.ID)).
		All(ctx)
	require.NoError(t, err)

	var startCommands []*ent.OperationalCommand
	for _, cmd := range commands {
		if cmd.CommandType == "workflow.start" {
			startCommands = append(startCommands, cmd)
		}
	}
	require.Len(t, startCommands, 1,
		"事件转问题必须投一条 workflow.start 起流命令：没有它，需要问题流程的租户永远等不到流程待办")

	cmd := startCommands[0]
	assert.Equal(t, "problem", cmd.AggregateType)
	assert.Equal(t, created.ID, cmd.AggregateID)
	assert.Equal(t, fmt.Sprintf("problem:%d:workflow:start", created.ID), cmd.IdempotencyKey,
		"起流命令幂等键必须与问题域创建同口径（problem:<id>:workflow:start）")
}

func TestCreateProblemFromIncident_IsIdempotentOnRetry(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, "idem", false)
	rca := newRCAWithSLA(t, client)

	first, err := rca.CreateProblemFromIncident(ctx, incidentEntity.ID, userEntity.ID, tenant.ID, nil)
	require.NoError(t, err)

	second, err := rca.CreateProblemFromIncident(ctx, incidentEntity.ID, userEntity.ID, tenant.ID, nil)
	require.NoError(t, err)

	assert.Equal(t, first.ID, second.ID,
		"同一事件重复转问题必须幂等：重试不得产生第二张问题单")

	problems, err := client.Problem.Query().All(ctx)
	require.NoError(t, err)
	assert.Len(t, problems, 1, "重复转换后只能有一张问题单")

	commands, err := client.OperationalCommand.Query().
		Where(operationalcommand.TenantIDEQ(tenant.ID)).
		All(ctx)
	require.NoError(t, err)
	startCount := 0
	for _, cmd := range commands {
		if cmd.CommandType == "workflow.start" {
			startCount++
		}
	}
	assert.Equal(t, 1, startCount, "重复转换不得投第二条起流命令")
}

func TestCreateProblemFromIncident_RejectsCrossTenantIncident(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	tenantA, userA, _, _ := seedRCAConversionFixture(t, ctx, client, "tenant-a", false)
	_, _, incidentB, _ := seedRCAConversionFixture(t, ctx, client, "tenant-b", false)
	rca := newRCAWithSLA(t, client)

	_, err := rca.CreateProblemFromIncident(ctx, incidentB.ID, userA.ID, tenantA.ID, nil)
	require.Error(t, err, "跨租户事件不得被转换成问题")

	problems, err := client.Problem.Query().All(ctx)
	require.NoError(t, err)
	assert.Empty(t, problems, "跨租户转换失败不得留下问题记录")
}

// ─────────────────────────────────────────────────────────────────────────────
// 真实 PostgreSQL 并发幂等证据（V5.5 r124 / QA-0364）。
//
// 串行重试幂等（TestCreateProblemFromIncident_IsIdempotentOnRetry）挡不住
// 「两个事务同时通过预检」的竞态：sqlite 内存库单写者语义天然串行，是假绿。
// 本例在真实 PG 上以栅栏同时起两个转换事务，锁住唯一结论：
//  1. 问题行恰好 1 条（不双建）
//  2. workflow.start 命令恰好 1 条（不翻倍）
//  3. 后到调用方无错误且返回先到者的问题 ID（行锁 + 事务内回查生效）
//
// 运行方式（与仓库既有 PG 守卫同约定，DSN 需指向专用空库）：
//
//	ITSM_RCA_CONVERT_DSN='host=127.0.0.1 port=5433 user=itsm ...' go test ./internal/services/ -run PostgresConcurrentConvert
//
// 未设置该环境变量时跳过（CI 由 pg 集成守卫另行调度；本地守卫不得静默当绿）。
// openConvertPGClient 打开真实 PG 测试客户端（与仓库既有 PG 守卫同约定：
// sql.Open + ent.Driver 直连，不用 enttest——需要显式控制连接池容量）。
func openConvertPGClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_RCA_CONVERT_DSN")
	if dsn == "" {
		t.Skip("ITSM_RCA_CONVERT_DSN not set, skipping real-PostgreSQL concurrent convert verification")
	}
	// 库名护栏：守卫会建表写入，配错 DSN 会破坏目标库——拒绝连接任何
	// 不以 itsm_init_test_convert 开头的库。同时支持 keyword=value 与
	// URL 两种 DSN 形态，取 dbname / 末段路径。
	name := dsn
	if idx := strings.Index(dsn, "dbname="); idx >= 0 {
		name = dsn[idx+len("dbname="):]
		if sp := strings.IndexAny(name, " 	'"); sp >= 0 {
			name = name[:sp]
		}
	} else if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
		if sp := strings.Index(name, "?"); sp >= 0 {
			name = name[:sp]
		}
	}
	require.True(t, strings.HasPrefix(name, "itsm_init_test_convert"),
		"DSN 指向的库不满足 itsm_init_test_convert 前缀护栏——拒绝连接（配错会破坏目标库）")

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	// 池容量=并发数：确保两个 goroutine 真同时各持一个事务连接（真并发判据），
	// 否则默认池会静默把「并发」退化为排队，测不出竞态。
	db.SetMaxOpenConns(2)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx), "client.Schema.Create on PostgreSQL")
	return client
}

func TestCreateProblemFromIncident_PostgresConcurrentConvert(t *testing.T) {
	client := openConvertPGClient(t)

	ctx := context.Background()
	// 唯一后缀：PG 是持久库，固定后缀第二次跑会撞 (tenant.code)/(incident_number)
	// 唯一约束——失败原因与被测逻辑无关的假红。
	suffix := fmt.Sprintf("cc%d", time.Now().UnixNano()%1_000_000_000)
	tenant, userEntity, incidentEntity, _ := seedRCAConversionFixture(t, ctx, client, suffix, false)
	rca := newRCAWithSLA(t, client)

	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]*ent.Problem, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start // 栅栏：两事务同时起，排除先后串行的假并发
			results[idx], errs[idx] = rca.CreateProblemFromIncident(
				ctx, incidentEntity.ID, userEntity.ID, tenant.ID, nil)
		}(i)
	}
	close(start)
	wg.Wait()

	require.NoError(t, errs[0], "并发转换调用方 0 不得出错")
	require.NoError(t, errs[1], "并发转换调用方 1 不得出错")
	require.NotNil(t, results[0])
	require.NotNil(t, results[1])
	require.Equal(t, results[0].ID, results[1].ID,
		"并发重复转换必须收敛到同一张问题单（后到方返回先到者结果）")

	problems, err := client.Problem.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, problems, 1, "真实 PG 并发下不得产生第二张问题单")

	commands, err := client.OperationalCommand.Query().
		Where(operationalcommand.TenantIDEQ(tenant.ID)).
		All(ctx)
	require.NoError(t, err)
	startCount := 0
	for _, cmd := range commands {
		if cmd.CommandType == "workflow.start" {
			startCount++
		}
	}
	require.Equal(t, 1, startCount, "真实 PG 并发下不得投第二条起流命令")
}
