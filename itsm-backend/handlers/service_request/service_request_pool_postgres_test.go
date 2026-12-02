package service_request

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"
)

// 连接池受控实验（真实 PostgreSQL）。
//
// 这组用例针对一个具体的自锁形态：仓储在唯一约束冲突后，**在事务仍然持有连接时**
// 调用 r.idempotentLookup，而回查走的是 r.client（需要第二条连接）。于是：
//
//   - MaxOpenConns=1 时，连「串行重复提交」都会永久阻塞；
//   - MaxOpenConns=N 时，只要同时有 ≥N 个重复请求撞到约束错误，N 条连接全部被
//     各自的事务占住、又都在等第 N+1 条连接，池被自己耗死。
//
// 生产默认 MaxOpenConns=25，所以这不是理论问题：25 个并发重复提交（双击、
// 网关超时重发、客户端重试）就能把连接池打死，且不报错、只挂住。
//
// 正确的兄弟实现就在同文件：CreateWithWorkflowCommand 在回查前先 tx.Rollback()。

// srPoolDSN 读取真实 PostgreSQL DSN；未设置则跳过整组用例。
func srPoolDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_SR_IDEM_DSN")
	if dsn == "" {
		t.Skip("ITSM_SR_IDEM_DSN not set, skipping real-PostgreSQL pool test")
	}
	return dsn
}

// ensureSRSchema 用默认连接池把表建好。被测客户端故意使用受限池：Schema.Create
// 自身会做多次元数据查询，在 MaxOpenConns=1 下会把唯一连接占满，干扰断言。
func ensureSRSchema(t *testing.T, dsn string) {
	t.Helper()
	// enttest.Open 内部即执行 Schema.Create，并在 t.Cleanup 中关闭自己的池。
	enttest.Open(t, "postgres", dsn)
}

// newPoolLimitedClient 以指定 MaxOpenConns 打开真实 PostgreSQL，返回 ent 客户端
// 及其底层 *sql.DB（用于断言池内连接确实被归还）。
func newPoolLimitedClient(t *testing.T, dsn string, maxOpen int) (*ent.Client, *entsql.Driver) {
	t.Helper()
	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	db := drv.DB()
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(5 * time.Minute)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })
	return client, drv
}

// srPoolFixture 只建 repo 层需要的最小数据（租户/申请人/目录），不牵动审批链。
type srPoolFixture struct {
	tenantID  int
	userID    int
	catalogID int
}

func newSRPoolFixture(t *testing.T, client *ent.Client) *srPoolFixture {
	t.Helper()
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("Pool Tenant").SetCode("POOL-" + srUID()).
		SetDomain("pool.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	user, err := client.User.Create().
		SetUsername("pool-" + srUID()).SetEmail("pool-" + srUID() + "@example.com").
		SetName("Requester").SetPasswordHash("hash").SetRole("manager").
		SetDepartment("IT").SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	catalog, err := client.ServiceCatalog.Create().
		SetName("Pool Laptop").SetCategory("hardware").SetDescription("Laptop").
		SetDeliveryTime(1).SetTenantID(tenant.ID).SetStatus("enabled").
		SetRequiresApproval(false).Save(ctx)
	require.NoError(t, err)

	return &srPoolFixture{tenantID: tenant.ID, userID: user.ID, catalogID: catalog.ID}
}

func (f *srPoolFixture) newRequest(key string) *ServiceRequest {
	expire := time.Now().Add(48 * time.Hour)
	return &ServiceRequest{
		TenantID: f.tenantID, CatalogID: f.catalogID, RequesterID: f.userID,
		RequestKey: &key, Status: SRStatusSubmitted, Title: "Pool laptop",
		ComplianceAck: true, DataClassification: "internal", ExpireAt: &expire,
	}
}

// TestPostgres_Pool1_DuplicateCreateDoesNotBlockForever 锁住「池=1 时重复提交
// 不得永久阻塞」：唯一约束冲突后必须先释放事务连接，再去回查既有行。
//
// 旧实现（回查时 tx 尚未回滚）在池=1 下必挂——不是慢，是永不返回。
func TestPostgres_Pool1_DuplicateCreateDoesNotBlockForever(t *testing.T) {
	dsn := srPoolDSN(t)
	ensureSRSchema(t, dsn)

	client, _ := newPoolLimitedClient(t, dsn, 1)
	f := newSRPoolFixture(t, client)
	repo := NewEntRepository(client)
	ctx := context.Background()

	key := "pool1-dup-" + srUID()
	req := f.newRequest(key)

	first, err := repo.Create(ctx, req, nil)
	require.NoError(t, err, "首次创建应成功")

	// 第二次走约束冲突分支。用真实时钟看门狗而不是 ctx 超时：ctx 超时会把
	// 「等连接」变成 context deadline exceeded，掩盖「自锁」这个根因。
	type result struct {
		req *ServiceRequest
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, e := repo.Create(ctx, req, nil)
		done <- result{req: r, err: e}
	}()

	select {
	case got := <-done:
		require.NoError(t, got.err, "重复提交应幂等返回既有申请，而非报错")
		require.NotNil(t, got.req)
		require.Equal(t, first.ID, got.req.ID, "重复提交必须返回同一条申请")
	case <-time.After(10 * time.Second):
		t.Fatal("池=1 时重复提交永久阻塞：事务持有唯一连接期间又申请第二条连接做幂等回查（自锁）")
	}

	count, err := client.ServiceRequest.Query().
		Where(servicerequest.RequestKeyEQ(key)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count, "同一 requestKey 只允许一条申请")
}

// TestPostgres_PoolSaturation_ConcurrentConflictsDoNotExhaustPool 复现生产规模：
// 并发冲突数 = 池容量时，若每个撞约束的请求都「持连接等连接」，池会被自己耗死。
//
// 用仓储层而非 Service 层构造：Service 在进事务前还有若干次独立查询
// （GetUserContext / 目录校验），这些查询会各自占用并释放连接，使 goroutine
// 无法同时停在事务里——那样即使注回缺陷也测不出来（假绿）。
// 这里预置一行已提交的申请，N 个 goroutine 在栅栏后同时 repo.Create：
// 每个都立刻撞唯一约束、每个都持有自己的事务连接、每个都需要第二条连接回查。
func TestPostgres_PoolSaturation_ConcurrentConflictsDoNotExhaustPool(t *testing.T) {
	dsn := srPoolDSN(t)
	ensureSRSchema(t, dsn)

	const maxOpen = 5
	const workers = maxOpen

	client, drv := newPoolLimitedClient(t, dsn, maxOpen)
	f := newSRPoolFixture(t, client)
	repo := NewEntRepository(client)
	ctx := context.Background()

	key := "pool-sat-" + srUID()
	winner, err := repo.Create(ctx, f.newRequest(key), nil)
	require.NoError(t, err, "预置行应创建成功")

	ids := make([]int, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			created, err := repo.Create(ctx, f.newRequest(key), nil)
			if err != nil {
				errs[i] = err
				return
			}
			ids[i] = created.ID
		}(i)
	}
	close(start)

	allDone := make(chan struct{})
	go func() { wg.Wait(); close(allDone) }()
	select {
	case <-allDone:
	case <-time.After(30 * time.Second):
		t.Fatalf("池=%d、并发冲突=%d 时未在 30s 内完成：连接池被事务自锁耗尽", maxOpen, workers)
	}

	for i, err := range errs {
		require.NoError(t, err, "并发冲突第 %d 个失败", i)
		require.Equal(t, winner.ID, ids[i], "第 %d 个请求返回了不同申请（应为同一条）", i)
	}

	count, err := client.ServiceRequest.Query().
		Where(servicerequest.RequestKeyEQ(key)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count, "同一 requestKey 只允许一条申请")

	// 连接归还：突发结束后池内不应残留被占用的连接。
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := drv.DB().Stats()
		if st.InUse == 0 {
			require.LessOrEqual(t, st.OpenConnections, maxOpen, "打开连接数不得超过池上限")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("突发结束后仍有 %d 条连接被占用（疑似泄漏）", st.InUse)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
