// V10.4 腿W 探针：SLA 定义按优先级绑定的正确性与确定性（QA-0449 / QA-0450）。
//
// 判定链全部经生产路由表（SetupRoutes）+ 真实 JWT + 真实 PostgreSQL + 生产
// SLAMonitorService / TicketSLAService，不调用未接线 helper，也不用 mock service。
//
// 反假绿控制（缺任一条即记 BLOCKED，不得读成「未复现」）：
//  1. 升级必须真的走到 EscalateRepriceTx（tickets.sla_definition_id 必须变化）；
//  2. sla_states 行必须真实存在且未收口（否则 reprice 会早退，读起来像"没绑"）；
//  3. 跳过必须被计数（本文件所有用例都要求真实 PG，静默 skip 即假绿）。
package router

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/sladefinition"
	ticketdom "itsm-backend/handlers/ticket"
	services "itsm-backend/internal/services"
	"itsm-backend/middleware"
	repository_ticket "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// v104wFixtureKey 仅用于本探针内部签发一次性 JWT，不是任何环境的凭据。
const v104wFixtureKey = "v104w-router-probe-fixture"

type v104wStack struct {
	client  *ent.Client
	sqlDB   *sql.DB
	router  http.Handler
	label   string
	logger  *zap.SugaredLogger
	slaSvc  *services.TicketSLAService
	adminID int
	cleanup func()
}

func v104wDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_V104W_PG_DSN")
	if dsn == "" {
		t.Skip("ITSM_V104W_PG_DSN not set, skipping real-PostgreSQL SLA tier probe")
	}
	// 库名护栏：本探针会建表并写入，配错 DSN 会破坏真实业务库。
	// 同时支持 keyword=value 与 URL 两种形态（与仓库既有 PG 守卫同约定）。
	name := dsn
	if idx := strings.Index(dsn, "dbname="); idx >= 0 {
		name = dsn[idx+len("dbname="):]
		if sp := strings.IndexAny(name, " \t'"); sp >= 0 {
			name = name[:sp]
		}
	} else if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
		if q := strings.Index(name, "?"); q >= 0 {
			name = name[:q]
		}
	}
	require.True(t, strings.HasPrefix(name, "itsm_v104w_"),
		"V104W_BLOCKED: DSN 指向的库不满足 itsm_v104w_ 前缀护栏——拒绝连接（当前 %q）", name)
	return dsn
}

func v104wNewStack(t *testing.T, dsn string) *v104wStack {
	t.Helper()
	logger := zap.NewNop().Sugar()
	client := enttest.Open(t, "postgres", dsn)

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err, "V104W_BLOCKED: 独立回读连接打不开")
	require.NoError(t, db.Ping(), "V104W_BLOCKED: PostgreSQL 无响应")

	// 复刻 internal/bootstrap/app.go 的工单装配：SLA monitor 必须带 sla.Store，
	// 否则 requireSLAStore 会让 reprice 直接返回 503，度量不到绑定。
	monitor := services.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))

	repoImpl := repository_ticket.NewEntRepository(client, logger)
	legacy := services.NewTicketService(&services.TicketServiceConfig{
		Repository: repoImpl, Client: client, Logger: logger,
	})
	domainRepo := ticketdom.NewEntRepository(repoImpl, client)
	domainSvc := ticketdom.NewService(domainRepo, legacy, monitor, logger)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, &RouterConfig{
		JWTSecret:     v104wFixtureKey,
		Logger:        logger,
		Client:        client,
		TicketHandler: ticketdom.NewHandler(domainSvc),
	})

	// 与 app.go:856 同源：注入统一域配置服务，使 calculateSLADeadline 走真实
	// 「无配置命中 → legacy 定义选择」分支（本腿判定的正是那条选择逻辑）。
	slaSvc := services.NewTicketSLAService(client, logger)
	slaSvc.SetConfigResolver(services.NewConfigInheritanceService(client, logger))

	return &v104wStack{
		client: client, sqlDB: db, router: r,
		label:  os.Getenv("ITSM_V104W_LABEL"),
		logger: logger, slaSvc: slaSvc,
		cleanup: func() { _ = db.Close(); client.Close() },
	}
}

func (s *v104wStack) seedTenant(t *testing.T, ctx context.Context, code string) (int, string) {
	t.Helper()
	tenant, err := s.client.Tenant.Create().
		SetName("V104W tenant " + code).
		SetCode(code).
		SetDomain(code + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err, "V104W_SEED_FAIL: 建租户 %s", code)

	admin, err := s.client.User.Create().
		SetUsername(code + "-admin").
		SetEmail(code + "-admin@example.com").
		SetName(code + "-admin").
		SetPasswordHash("hash").
		SetRole("super_admin").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err, "V104W_SEED_FAIL: 建用户 %s", code)
	s.adminID = admin.ID

	token, err := middleware.GenerateAccessToken(admin.ID, admin.Username, "super_admin", tenant.ID, v104wFixtureKey, time.Hour)
	require.NoError(t, err, "V104W_SEED_FAIL: 签发令牌")
	return tenant.ID, token
}

func (s *v104wStack) seedDef(t *testing.T, ctx context.Context, tenantID int, name, serviceType, priority string, resp, reso int) int {
	t.Helper()
	b := s.client.SLADefinition.Create().
		SetName(name).
		SetServiceType(serviceType).
		SetResponseTime(resp).
		SetResolutionTime(reso).
		SetIsActive(true).
		SetTenantID(tenantID)
	if priority != "" {
		b = b.SetPriority(priority)
	}
	// priority 为 Optional 非 Nillable 字段：刻意不设置即写入 NULL，
	// 对应「未标优先级的通用定义」，与同文件 getSLADefinition 的 PriorityIsNil 分支同语义。
	def, err := b.Save(ctx)
	require.NoError(t, err, "V104W_SEED_FAIL: 建 SLA 定义 %s", name)
	return def.ID
}

// seedTicket 建一张指定优先级、已绑定 active sla_states 的工单。
// created_at 刻意回拨 10 分钟，使不同档位的解决截止时间差（60 分钟）远大于时钟误差，
// 断言「绑到哪条定义」时不会被业务小时平移掩盖。
func (s *v104wStack) seedTicket(t *testing.T, ctx context.Context, tenantID int, priority string) (int, time.Time) {
	t.Helper()
	start := time.Now().Add(-10 * time.Minute)
	ticket, err := s.client.Ticket.Create().
		SetTicketNumber(fmt.Sprintf("V104W-%d-%d", tenantID, time.Now().UnixNano())).
		SetTitle("V104W SLA 档位探针工单").
		SetStatus("in_progress").
		SetType("incident").
		SetPriority(priority).
		SetRequesterID(s.adminID).
		SetTenantID(tenantID).
		SetCreatedAt(start).
		SetUpdatedAt(start).
		SetVersion(1).
		Save(ctx)
	require.NoError(t, err, "V104W_SEED_FAIL: 建工单")

	_, err = s.client.SLAState.Create().
		SetTenantID(tenantID).
		SetAggregateType("ticket").
		SetAggregateID(ticket.ID).
		SetStatus("active").
		SetResponseDeadline(start.Add(2 * time.Hour)).
		SetResolutionDeadline(start.Add(40 * time.Hour)).
		SetCreatedAt(start).
		Save(ctx)
	require.NoError(t, err, "V104W_SEED_FAIL: 建 sla_states（reprice 缺行会早退，度量不到绑定）")
	return ticket.ID, start
}

type v104wBinding struct {
	TicketDefID   int
	StateDefID    int
	Priority      string
	ResolutionMin int
}

func (s *v104wStack) binding(t *testing.T, ticketID int) v104wBinding {
	t.Helper()
	var b v104wBinding
	var ticketDef sql.NullInt64
	var resDeadline, createdAt sql.NullTime
	require.NoError(t, s.sqlDB.QueryRow(
		`SELECT t.sla_definition_id, t.priority, ss.sla_definition_id, ss.resolution_deadline, t.created_at
		   FROM tickets t
		   LEFT JOIN sla_states ss ON ss.tenant_id = t.tenant_id
		     AND ss.aggregate_type = 'ticket' AND ss.aggregate_id = t.id
		  WHERE t.id = $1`, ticketID,
	).Scan(&ticketDef, &b.Priority, &b.StateDefID, &resDeadline, &createdAt), "V104W_BLOCKED: 绑定行读不到")
	if ticketDef.Valid {
		b.TicketDefID = int(ticketDef.Int64)
	}
	if resDeadline.Valid && createdAt.Valid {
		b.ResolutionMin = int(resDeadline.Time.Sub(createdAt.Time).Round(time.Minute) / time.Minute)
	}
	return b
}

func (s *v104wStack) call(t *testing.T, method, path, token string, body interface{}) (int, map[string]interface{}) {
	t.Helper()
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	req.Host = "v104w.example.com"
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	var out map[string]interface{}
	if len(rec.Body.Bytes()) > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func v104wFact(t *testing.T, format string, args ...interface{}) {
	t.Helper()
	t.Logf("V104W_FACT "+format, args...)
}

// TestV104WEscalateBindsOwnTier：QA-0449 主判据（真实 HTTP 入口）。
// 不变量：升级到 urgent 后，绑定的必须是**本租户 urgent 档位**的定义（响应 15/解决 120），
// 而不是被静默改写成 critical 档位（5/60）。函数自身的文档就写着「按新优先级重算」。
func TestV104WEscalateBindsOwnTier(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, token := s.seedTenant(t, ctx, "v104w-esc-own")
	urgentID := s.seedDef(t, ctx, tenantID, "Incident-urgent", "incident", "urgent", 15, 120)
	criticalID := s.seedDef(t, ctx, tenantID, "Incident-critical", "incident", "critical", 5, 60)
	ticketID, _ := s.seedTicket(t, ctx, tenantID, "high")

	status, body := s.call(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", ticketID), token,
		map[string]interface{}{"reason": "V104W 腿W 升级验收"})
	v104wFact(t, "label=%s case=escalate_own_tier http=%d code=%v message=%v", s.label, status, body["code"], body["message"])
	require.Equal(t, http.StatusOK, status, "V104W_BLOCKED: 升级路由未通（HTTP 层先失败，无法度量 SLA 重绑）")

	b := s.binding(t, ticketID)
	v104wFact(t, "label=%s case=escalate_own_tier tenant=%d urgent=%d critical=%d ticket_def=%d state_def=%d priority=%s resolution_min=%d",
		s.label, tenantID, urgentID, criticalID, b.TicketDefID, b.StateDefID, b.Priority, b.ResolutionMin)

	require.Equal(t, "urgent", b.Priority, "V104W_BLOCKED: 阶梯未把 high 升到 urgent，本用例无法判定档位绑定")
	if b.TicketDefID != urgentID || b.StateDefID != urgentID || b.ResolutionMin != 120 {
		t.Errorf("V104W_DEFECT V104W-01(QA-0449): 升级到 urgent 后绑定的不是 urgent 档位定义 "+
			"（tickets.sla_definition_id=%d, sla_states.sla_definition_id=%d, resolution_min=%d），"+
			"期望 urgent=%d / resolution_min=120；根因是 legacySLADeadlineFromRequest 与 "+
			"findEscalationSLADefinition 把 urgent 静默改写成 critical",
			b.TicketDefID, b.StateDefID, b.ResolutionMin, urgentID)
	}
	if b.StateDefID == criticalID {
		t.Logf("V104W_DETAIL label=%s 实测被改写到 critical 档位（%d）", s.label, criticalID)
	}
}

// TestV104WCreatePathBindsOwnTier：同一根因在建单/请求侧的第二个独立复现面。
// 走生产 TicketSLAService.CalculateSLADeadlineFromRequest（incident/problem/service_request
// 与 internal/services/incident_service.go:315 同一入口），断言返回的 SLADefinitionID。
func TestV104WCreatePathBindsOwnTier(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, _ := s.seedTenant(t, ctx, "v104w-req-own")
	urgentID := s.seedDef(t, ctx, tenantID, "Incident-urgent", "incident", "urgent", 15, 120)
	criticalID := s.seedDef(t, ctx, tenantID, "Incident-critical", "incident", "critical", 5, 60)

	res, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "urgent")
	require.NoError(t, err, "V104W_BLOCKED: 生产计算入口报错")
	v104wFact(t, "label=%s case=create_path tenant=%d urgent=%d critical=%d bound=%d",
		s.label, tenantID, urgentID, criticalID, res.SLADefinitionID)
	if res.SLADefinitionID != urgentID {
		t.Errorf("V104W_DEFECT V104W-01(QA-0449) 建单侧: priority=urgent 绑到 definition=%d，期望 %d（urgent）",
			res.SLADefinitionID, urgentID)
	}
}

// TestV104WGenericPreferredOverLooserTier：QA-0450 判别面。
// 租户只有 low 档位定义 + 一条未标优先级的通用定义时，critical 工单必须绑**通用定义**
// （与同文件 getSLADefinition 的第二段同口径），而不是任意一条其它档位定义。
// 旧实现：兜底查询不带优先级谓词、无 ORDER BY，First() 直接捞到 low（240/1440），
// 使最严重工单拿到最宽松目标。
func TestV104WGenericPreferredOverLooserTier(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, _ := s.seedTenant(t, ctx, "v104w-generic")
	lowID := s.seedDef(t, ctx, tenantID, "Incident-low", "incident", "low", 240, 1440)
	genericID := s.seedDef(t, ctx, tenantID, "Incident-generic", "incident", "", 60, 480)

	res, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "critical")
	require.NoError(t, err, "V104W_BLOCKED: 生产计算入口报错")
	v104wFact(t, "label=%s case=generic_preferred tenant=%d low=%d generic=%d bound=%d",
		s.label, tenantID, lowID, genericID, res.SLADefinitionID)
	if res.SLADefinitionID != genericID {
		t.Errorf("V104W_DEFECT V104W-02(QA-0450): critical 工单绑到 definition=%d（低档位定义），"+
			"期望通用定义 %d（未标优先级）；兜底查询缺优先级谓词且无 ORDER BY",
			res.SLADefinitionID, genericID)
	}
}

// TestV104WUrgentStillDegradesToCritical：非判别控制项（存量行为必须保持）。
// 内置 seed 只有 urgent 没有 critical（config/seed/default.json:41-44），反向场景
// （只有 critical）下 urgent 仍应退化到 critical，否则本修复会让存量租户失去 SLA 绑定。
func TestV104WUrgentStillDegradesToCritical(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, _ := s.seedTenant(t, ctx, "v104w-degrade")
	criticalID := s.seedDef(t, ctx, tenantID, "Incident-critical-only", "incident", "critical", 5, 60)

	res, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "urgent")
	require.NoError(t, err, "V104W_BLOCKED: 生产计算入口报错")
	v104wFact(t, "label=%s case=degrade tenant=%d critical=%d bound=%d", s.label, tenantID, criticalID, res.SLADefinitionID)
	require.Equal(t, criticalID, res.SLADefinitionID,
		"V104W_REGRESSION: 无 urgent 定义时退化到 critical 的存量行为被破坏")
}

// TestV104WNoDefinitionYieldsZeroID：非判别控制项。
// 无匹配时必须返回 SLADefinitionID=0，这是 root_cause_analysis_sla_binding_test.go
// 已锁定的契约（问题域刻意不套用默认 SLA），本修复不得改变。
func TestV104WNoDefinitionYieldsZeroID(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, _ := s.seedTenant(t, ctx, "v104w-empty")
	res, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "problem", "critical")
	require.NoError(t, err, "V104W_BLOCKED: 生产计算入口报错")
	v104wFact(t, "label=%s case=no_def tenant=%d bound=%d", s.label, tenantID, res.SLADefinitionID)
	require.Zero(t, res.SLADefinitionID, "V104W_REGRESSION: 无定义时应保持 SLADefinitionID=0（RCA 契约）")
}

// TestV104WSameTierSelectionStable：非判别控制项（修复前也大概率绿）。
// 同档多候选时两次调用必须绑到同一条定义。旧实现没有 ORDER BY，
// 该断言在 PostgreSQL 上常因物理顺序而偶然成立，故它**不能**单独证明缺陷已修；
// 真正的判别面是上一条（兜底缺优先级谓词）。
func TestV104WSameTierSelectionStable(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, _ := s.seedTenant(t, ctx, "v104w-stable")
	h1 := s.seedDef(t, ctx, tenantID, "Incident-high-A", "incident", "high", 30, 240)
	h2 := s.seedDef(t, ctx, tenantID, "Incident-high-B", "incident", "high", 45, 360)

	first, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "high")
	require.NoError(t, err)
	second, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "high")
	require.NoError(t, err)
	v104wFact(t, "label=%s case=stable tenant=%d h1=%d h2=%d bound=%d/%d",
		s.label, tenantID, h1, h2, first.SLADefinitionID, second.SLADefinitionID)
	require.Equal(t, first.SLADefinitionID, second.SLADefinitionID,
		"V104W_DEFECT V104W-02(QA-0450): 同档多候选命中不稳定（%d vs %d）",
		first.SLADefinitionID, second.SLADefinitionID)
	require.Equal(t, h1, first.SLADefinitionID,
		"V104W_DEFECT V104W-02(QA-0450): 同档多候选未落在确定性首位（id 最小 = %d）", h1)
}

// TestV104WCrossTenantDefinitionNeverBound：租户隔离红线（AGENTS §8）。
// 租户 A 的 urgent 工单只能绑 A 自己的定义；B 的同档定义不得越租命中。
func TestV104WCrossTenantDefinitionNeverBound(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantA, _ := s.seedTenant(t, ctx, "v104w-iso-a")
	tenantB, _ := s.seedTenant(t, ctx, "v104w-iso-b")
	defA := s.seedDef(t, ctx, tenantA, "A-Incident-urgent", "incident", "urgent", 15, 120)
	defB := s.seedDef(t, ctx, tenantB, "B-Incident-urgent", "incident", "urgent", 7, 90)

	resA, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantA, "incident", "urgent")
	require.NoError(t, err)
	resB, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantB, "incident", "urgent")
	require.NoError(t, err)
	v104wFact(t, "label=%s case=cross_tenant a=%d b=%d bound_a=%d bound_b=%d",
		s.label, defA, defB, resA.SLADefinitionID, resB.SLADefinitionID)
	require.Equal(t, defA, resA.SLADefinitionID,
		"V104W_DEFECT: 租户 A 未绑到自己的 urgent 定义（实测 %d）——绑到其它值即越租，绑 0 即档位丢失", resA.SLADefinitionID)
	require.Equal(t, defB, resB.SLADefinitionID,
		"V104W_DEFECT: 租户 B 未绑到自己的 urgent 定义（实测 %d）——绑到其它值即越租，绑 0 即档位丢失", resB.SLADefinitionID)
}

// TestV104WEscalateToCriticalBindsCritical：非判别控制项。
// urgent→critical 这一步本来就精确命中，修复前后都应绑 critical。
func TestV104WEscalateToCriticalBindsCritical(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, token := s.seedTenant(t, ctx, "v104w-esc-crit")
	urgentID := s.seedDef(t, ctx, tenantID, "Incident-urgent", "incident", "urgent", 15, 120)
	criticalID := s.seedDef(t, ctx, tenantID, "Incident-critical", "incident", "critical", 5, 60)
	ticketID, _ := s.seedTicket(t, ctx, tenantID, "urgent")

	status, _ := s.call(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", ticketID), token,
		map[string]interface{}{"reason": "V104W 腿W 升至最高档"})
	require.Equal(t, http.StatusOK, status, "V104W_BLOCKED: 升级路由未通")

	b := s.binding(t, ticketID)
	v104wFact(t, "label=%s case=escalate_to_critical tenant=%d urgent=%d critical=%d ticket_def=%d state_def=%d priority=%s resolution_min=%d",
		s.label, tenantID, urgentID, criticalID, b.TicketDefID, b.StateDefID, b.Priority, b.ResolutionMin)
	require.Equal(t, "critical", b.Priority, "V104W_BLOCKED: 阶梯未到顶，用例前提不成立")
	require.Equal(t, criticalID, b.StateDefID, "V104W_REGRESSION: 升级到 critical 应绑 critical 档位（60 分钟）")
	require.Equal(t, 60, b.ResolutionMin)
}

// TestV104WTierCandidateOrderIsSingleSource：非判别一致性守卫（随 QA-0449 修复，无独立台账号）。
// 两条生产路径（建单 legacy 与升级 monitor）必须共用同一档位口径，否则同一工单
// 在两条路径上会得到不同定义——`internal/services/ticket_sla_service.go` 里既有注释
// 抱怨的「同一工单两路径结论相反」正是这类分叉。旧实现两处都做 urgent→critical
// 改写，因此本用例修复前后都可能为绿；它只锁「不再出现第二份口径」，不单独证明缺陷已修。
// 判定方式：同一租户同一档位下，两条入口绑到同一条定义。
func TestV104WTierCandidateOrderIsSingleSource(t *testing.T) {
	dsn := v104wDSN(t)
	s := v104wNewStack(t, dsn)
	defer s.cleanup()
	ctx := context.Background()

	tenantID, token := s.seedTenant(t, ctx, "v104w-twopath")
	urgentID := s.seedDef(t, ctx, tenantID, "Incident-urgent", "incident", "urgent", 15, 120)
	criticalID := s.seedDef(t, ctx, tenantID, "Incident-critical", "incident", "critical", 5, 60)
	ticketID, _ := s.seedTicket(t, ctx, tenantID, "high")

	res, err := s.slaSvc.CalculateSLADeadlineFromRequest(ctx, tenantID, "incident", "urgent")
	require.NoError(t, err, "V104W_BLOCKED: 建单侧入口报错")
	status, _ := s.call(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", ticketID), token,
		map[string]interface{}{"reason": "V104W 腿W 双路径一致性"})
	require.Equal(t, http.StatusOK, status, "V104W_BLOCKED: 升级路由未通")

	b := s.binding(t, ticketID)
	v104wFact(t, "label=%s case=two_path urgent=%d critical=%d request_bound=%d escalate_bound=%d",
		s.label, urgentID, criticalID, res.SLADefinitionID, b.StateDefID)
	require.Equal(t, res.SLADefinitionID, b.StateDefID,
		"V104W_DEFECT V104W-03: 建单侧与升级侧对同一档位绑到不同定义（%d vs %d），档位口径出现第二份实现",
		res.SLADefinitionID, b.StateDefID)
}

var _ = sladefinition.FieldID
