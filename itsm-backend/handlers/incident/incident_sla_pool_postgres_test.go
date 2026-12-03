package incident

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/slastate"
	service "itsm-backend/internal/services"
	"itsm-backend/service/sla"
)

// 创建期 SLA 绑定的连接池自锁回归（真实 PostgreSQL）。
//
// 缺陷形态：IncidentService.createIncident 在 tx := s.client.Tx(ctx) 已经占用一条
// 连接池连接之后，仍在事务内调用 s.slaSvc.CalculateSLADeadlineFromRequest（根
// client 查 SLADefinition）与 store.SaveDeadlines（根 client 查/写 sla_states）。
// 于是：
//
//   - MaxOpenConns=1 时，每一次新建事件都永久阻塞（不是慢，是永不返回）；
//   - MaxOpenConns=N 时，N 个并发新建事件各自持有一条事务连接、又都在等第 N+1
//     条连接，整个进程连接池被自己耗死，连无关请求一起挂住。
//
// 生产装配 internal/bootstrap/app.go 把同一个根 client 同时注入 IncidentService
// 与 TicketSLAService，因此该路径必然触发，不是罕见错误分支。
//
// 正确边界：SLA 计算（只读）提到事务之前；内联截止时间仍在事务内写；sla_states
// 双写移到 Commit 之后。三者的降级语义（失败仅告警、不阻断建单）保持不变。

// incidentPoolDSN 未设置则跳过整组用例，避免无真实 PG 的环境假绿。
func incidentPoolDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_INCIDENT_SLA_DSN")
	if dsn == "" {
		t.Skip("ITSM_INCIDENT_SLA_DSN not set, skipping real-PostgreSQL pool test")
	}
	return dsn
}

// ensureIncidentSchema 用默认池建表；被测客户端另用受限池，避免 Schema.Create
// 的多次元数据查询在 MaxOpenConns=1 下互相干扰。
func ensureIncidentSchema(t *testing.T, dsn string) {
	t.Helper()
	enttest.Open(t, "postgres", dsn)
}

func newIncidentPoolClient(t *testing.T, dsn string, maxOpen int) *ent.Client {
	t.Helper()
	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	db := drv.DB()
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(5 * time.Minute)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })
	return client
}

type incidentPoolFixture struct {
	tenantID int
	userID   int
}

func newIncidentPoolFixture(t *testing.T, client *ent.Client) *incidentPoolFixture {
	t.Helper()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	tenant := client.Tenant.Create().
		SetName("Incident Pool Tenant").SetCode("INC-POOL-" + suffix).
		SetDomain("incident-pool.test").SetStatus("active").SaveX(ctx)
	user := client.User.Create().
		SetUsername("incident-pool-" + suffix).
		SetEmail("incident-pool-" + suffix + "@example.com").
		SetName("Incident Reporter").SetPasswordHash("hash").
		SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	return &incidentPoolFixture{tenantID: tenant.ID, userID: user.ID}
}

func (f *incidentPoolFixture) newRequest(title string) *dto.CreateIncidentRequest {
	return &dto.CreateIncidentRequest{
		Title:       title,
		Description: "pool self-lock regression",
		Priority:    "high",
		Severity:    "medium",
		Category:    "database",
		Source:      "monitoring",
	}
}

// newPoolIncidentService 按生产装配形态接线：同一根 client 同时给事件服务与 SLA 服务，
// 并注入 sla_states 双写 store。这正是会触发自锁的装配。
func newPoolIncidentService(client *ent.Client) *service.IncidentService {
	logger := zap.NewNop().Sugar()
	slaSvc := service.NewTicketSLAService(client, logger)
	slaSvc.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	return service.NewIncidentService(client, logger, slaSvc)
}

// TestPostgres_Pool1_IncidentCreateBindsSLAWithoutDeadlock 锁住「池=1 时新建事件
// 不得永久阻塞」。同时断言 SLA 双写仍真实发生，防止把根因「修」成直接删掉双写。
func TestPostgres_Pool1_IncidentCreateBindsSLAWithoutDeadlock(t *testing.T) {
	dsn := incidentPoolDSN(t)
	ensureIncidentSchema(t, dsn)

	client := newIncidentPoolClient(t, dsn, 1)
	f := newIncidentPoolFixture(t, client)
	svc := newPoolIncidentService(client)
	ctx := context.Background()

	type result struct {
		resp *dto.IncidentResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := svc.CreateIncident(ctx, f.newRequest("pool1-incident-sla"), f.tenantID, f.userID)
		done <- result{resp: resp, err: err}
	}()

	// 用真实时钟看门狗而不是 ctx 超时：超时会把「等连接」变成 deadline exceeded，
	// 掩盖「事务自锁」这个根因。
	select {
	case got := <-done:
		require.NoError(t, got.err, "池=1 时新建事件应成功返回")
		require.NotNil(t, got.resp)

		created := client.Incident.Query().
			Where(incident.IDEQ(got.resp.ID), incident.TenantIDEQ(f.tenantID)).OnlyX(ctx)
		require.False(t, created.SLAResponseDeadline.IsZero(), "内联响应截止时间必须在同一事务内落库")
		require.False(t, created.SLAResolutionDeadline.IsZero(), "内联解决截止时间必须在同一事务内落库")

		state, err := client.SLAState.Query().
			Where(
				slastate.TenantID(f.tenantID),
				slastate.AggregateTypeEQ("incident"),
				slastate.AggregateIDEQ(got.resp.ID),
			).Only(ctx)
		require.NoError(t, err, "提交后仍需完成 sla_states 双写")
		require.False(t, state.ResponseDeadline.IsZero(), "sla_states 响应截止时间不得丢失")
	case <-time.After(10 * time.Second):
		t.Fatal("池=1 时新建事件永久阻塞：事务持有唯一连接期间又用根 client 查询 SLA（连接池自锁）")
	}
}

// TestPostgres_PoolSaturation_ConcurrentIncidentCreatesDoNotExhaustPool 复现生产
// 规模：并发新建数 = 池容量时，若每个创建都「持事务连接等第二条连接」，池会被
// 自己耗死。用 Service 层并发即可——SLA 计算已移到事务前，各连接随查随还。
func TestPostgres_PoolSaturation_ConcurrentIncidentCreatesDoNotExhaustPool(t *testing.T) {
	dsn := incidentPoolDSN(t)
	ensureIncidentSchema(t, dsn)

	const maxOpen = 5
	client := newIncidentPoolClient(t, dsn, maxOpen)
	f := newIncidentPoolFixture(t, client)
	svc := newPoolIncidentService(client)
	ctx := context.Background()

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, maxOpen)
	for i := 0; i < maxOpen; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = svc.CreateIncident(ctx, f.newRequest(fmt.Sprintf("sat-incident-%d", i)), f.tenantID, f.userID)
		}(i)
	}
	close(start)

	allDone := make(chan struct{})
	go func() { wg.Wait(); close(allDone) }()
	select {
	case <-allDone:
	case <-time.After(30 * time.Second):
		t.Fatalf("池=%d、并发新建=%d 时未在 30s 内完成：连接池被事务自锁耗尽", maxOpen, maxOpen)
	}
	for i, err := range errs {
		require.NoError(t, err, "并发新建第 %d 个事件应成功", i)
	}

	count, err := client.Incident.Query().Where(incident.TenantIDEQ(f.tenantID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, maxOpen, count, "所有并发新建事件都应落库")
}
