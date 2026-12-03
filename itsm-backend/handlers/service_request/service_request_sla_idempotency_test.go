package service_request

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/slastate"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/service/sla"
)

// fakeSRSLAService 用可控时钟产出截止时间，SLAStore 用真实 ent 仓储。
//
// 刻意不用真实 TicketSLAService：本组测试锁的是「创建期 SLA 绑定只发生一次」这条
// 不变量，与「截止时间怎么算出来」无关。用可控时钟才能让第二次绑定算出**不同**的
// 截止时间——否则覆盖发生了也看不出来（两次算出同一个值，断言恒绿）。
type fakeSRSLAService struct {
	store *sla.Store
	now   func() time.Time
	defID int
}

func (f *fakeSRSLAService) CalculateSLADeadlineFromRequest(_ context.Context, _ int, _, _ string) (*dto.SLADeadlineResult, error) {
	base := f.now()
	response := base.Add(30 * time.Minute)
	resolution := base.Add(4 * time.Hour)
	return &dto.SLADeadlineResult{
		SLADefinitionID:    f.defID,
		ResponseDeadline:   &response,
		ResolutionDeadline: &resolution,
	}, nil
}

func (f *fakeSRSLAService) SLAStore() *sla.Store { return f.store }

// fastPathMissRepo 模拟「提交时还看不到对方」的竞态瞬间：第一次幂等回查强制返回未命中，
// 之后的查询照常委派给真实仓储。
//
// 这是复现并发重复提交**唯一**可确定化的接缝：真实竞态里两个请求都通过了提交前的
// 快速回查（此时对方尚未提交），其中一个先插入成功、另一个撞唯一约束后回查既有行。
// 用顺序调用 + 一次「看不见对方」的回查，可以确定性地走到同一条代码路径，
// 而不必依赖调度时序去碰运气（靠并发碰运气的用例，注入缺陷时常常仍然全绿）。
type fastPathMissRepo struct {
	*EntRepository
	mu     sync.Mutex
	missed bool
}

func (r *fastPathMissRepo) GetByRequestKey(ctx context.Context, tenantID, requesterID int, requestKey string) (*ServiceRequest, error) {
	r.mu.Lock()
	if !r.missed {
		r.missed = true
		r.mu.Unlock()
		return nil, nil
	}
	r.mu.Unlock()
	return r.EntRepository.GetByRequestKey(ctx, tenantID, requesterID, requestKey)
}

type srSLAFixture struct {
	client    *ent.Client
	svc       *Service
	scRepo    *service_catalog.EntRepository
	cmdbRepo  *cmdb.EntRepository
	fake      *fakeSRSLAService
	tenantID  int
	userID    int
	catalogID int
	clock     time.Time
}

// newSRSLAFixture 建一个「目录免审批」的服务请求域：Create 只做落库 + SLA 绑定，
// 不牵动审批链/流程引擎，失败点唯一。
func newSRSLAFixture(t *testing.T) *srSLAFixture {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_sla_idem.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return newSRSLAFixtureOn(t, client)
}

// newSRSLAFixtureOn 在给定 client 上装配夹具（sqlite 单测与真实 PostgreSQL 并发测试共用）。
func newSRSLAFixtureOn(t *testing.T, client *ent.Client) *srSLAFixture {
	t.Helper()

	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant, err := client.Tenant.Create().
		SetName("SLA Idem Tenant").SetCode("SLAIDEM-" + srUID()).
		SetDomain("sla-idem.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	user, err := client.User.Create().
		SetUsername("sla-idem-" + srUID()).SetEmail("sla-idem-" + srUID() + "@example.com").
		SetName("Requester").SetPasswordHash("hash").SetRole("manager").
		SetDepartment("IT").SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	def, err := client.SLADefinition.Create().
		SetName("Service Request Standard").SetServiceType("service_request").
		SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	catalog, err := service_catalog.NewService(scRepo, logger).Create(ctx, &service_catalog.ServiceCatalog{
		Name: "Laptop Request", Category: "hardware", Description: "Laptop",
		DeliveryTime: 1, TenantID: tenant.ID, Status: "enabled",
		RequiresApproval: false,
	})
	require.NoError(t, err)

	f := &srSLAFixture{
		client: client, tenantID: tenant.ID, userID: user.ID, catalogID: catalog.ID,
		scRepo: scRepo, cmdbRepo: cmdb.NewEntRepository(client),
	}
	f.clock = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f.fake = &fakeSRSLAService{
		store: sla.NewStore(client, nil),
		defID: def.ID,
		now:   func() time.Time { return f.clock },
	}

	f.svc = newTestService(NewEntRepository(client), scRepo, f.cmdbRepo, client, logger, nil)
	f.svc.SetSLAService(f.fake)
	return f
}

// submit 提交一条带 requestKey 的服务请求。
func (f *srSLAFixture) submit(t *testing.T, key string) *ServiceRequest {
	t.Helper()
	created, err := f.svc.Create(context.Background(), f.tenantID, f.userID, f.catalogID, &ServiceRequest{
		Title: "Laptop for new hire", ComplianceAck: true, DataClassification: "internal",
		ExpireAt: ptrTime(time.Now().Add(48 * time.Hour)), RequestKey: &key,
	})
	require.NoError(t, err)
	return created
}

// submitWith 用指定的 Service（可注入回查接缝）提交同一 requestKey。
func (f *srSLAFixture) submitWith(t *testing.T, svc *Service, key string) *ServiceRequest {
	t.Helper()
	created, err := svc.Create(context.Background(), f.tenantID, f.userID, f.catalogID, &ServiceRequest{
		Title: "Laptop for new hire", ComplianceAck: true, DataClassification: "internal",
		ExpireAt: ptrTime(time.Now().Add(48 * time.Hour)), RequestKey: &key,
	})
	require.NoError(t, err)
	return created
}

func (f *srSLAFixture) slaState(t *testing.T, requestID int) *ent.SLAState {
	t.Helper()
	state, err := f.fake.store.GetState(context.Background(), f.tenantID, "service_request", requestID)
	require.NoError(t, err)
	require.NotNil(t, state)
	return state
}

func (f *srSLAFixture) slaStateCount(t *testing.T, requestID int) int {
	t.Helper()
	n, err := f.client.SLAState.Query().Where(
		slastate.TenantID(f.tenantID),
		slastate.AggregateType("service_request"),
		slastate.AggregateID(requestID),
	).Count(context.Background())
	require.NoError(t, err)
	return n
}

func ptrTime(t time.Time) *time.Time { return &t }

// TestCreate_BindsSLAExactlyOnce 首次创建只初始化一次 SLA。
func TestCreate_BindsSLAExactlyOnce(t *testing.T) {
	f := newSRSLAFixture(t)
	created := f.submit(t, "sla-once-1")

	require.Equal(t, 1, f.slaStateCount(t, created.ID), "首次创建应恰好落一条 SLA 状态")
	state := f.slaState(t, created.ID)
	require.False(t, state.ResponseDeadline.IsZero(), "首次创建必须算出响应截止时间")
}

// TestCreate_RaceReplayDoesNotResetSLA 并发重复提交不得重置 SLA（全链路复现）。
//
// 复现的是提交幂等的真实竞态：两个请求都在对方提交前通过快速回查，一个插入成功，
// 另一个撞唯一约束后回查既有行并**原样返回**——零新业务记录，但 Service.Create
// 拿到既有聚合根后仍会再执行一次创建期绑定。覆盖式绑定会把首次算出的截止时间写掉。
func TestCreate_RaceReplayDoesNotResetSLA(t *testing.T) {
	f := newSRSLAFixture(t)
	key := "sla-race-1"
	created := f.submit(t, key)

	first := f.slaState(t, created.ID)
	require.False(t, first.ResponseDeadline.IsZero(), "前置条件：首次创建应算出响应截止时间")
	firstResponse := first.ResponseDeadline
	firstResolution := first.ResolutionDeadline

	// 2 小时后的重复提交：回查「看不见」既有行，于是走到唯一约束冲突后回查重放。
	f.clock = f.clock.Add(2 * time.Hour)
	replaySvc := newTestService(&fastPathMissRepo{EntRepository: NewEntRepository(f.client)},
		f.scRepo, f.cmdbRepo, f.client, zaptest.NewLogger(t).Sugar(), nil)
	replaySvc.SetSLAService(f.fake)
	replayed := f.submitWith(t, replaySvc, key)

	require.Equal(t, created.ID, replayed.ID, "重放必须返回既有申请（零新业务记录）")
	require.Equal(t, 1, f.slaStateCount(t, created.ID), "重复提交不得产生额外 SLA 记录")

	second := f.slaState(t, created.ID)
	require.True(t, firstResponse.Equal(second.ResponseDeadline),
		"重复提交不得修改响应截止时间：首次 %s，重复后 %s", firstResponse, second.ResponseDeadline)
	require.True(t, firstResolution.Equal(second.ResolutionDeadline),
		"重复提交不得修改解决截止时间：首次 %s，重复后 %s", firstResolution, second.ResolutionDeadline)
}

// TestBindSLAOnCreate_DoesNotResurrectResolvedState 已解决的 SLA 不得被重复提交复活。
//
// 比截止时间漂移更严重的一档：覆盖式写入在既有行上会强制 status=active。
// 一条已 resolved（met/breached）的服务请求，只要再走一次创建期绑定，
// SLA 报表里就会重新变成「进行中」，并重新参与超时扫描。
func TestBindSLAOnCreate_DoesNotResurrectResolvedState(t *testing.T) {
	f := newSRSLAFixture(t)
	ctx := context.Background()
	created := f.submit(t, "sla-resolved-1")

	resolvedAt := f.clock.Add(90 * time.Minute)
	require.NoError(t, f.fake.store.RecordResolution(ctx, f.tenantID, "service_request", created.ID, resolvedAt))
	settled := f.slaState(t, created.ID)
	require.NotEqual(t, "active", settled.Status, "前置条件：解决后状态不应仍是 active")
	settledStatus := settled.Status

	f.clock = f.clock.Add(3 * time.Hour)
	f.svc.bindSLAOnCreate(ctx, f.tenantID, created.ID)

	after := f.slaState(t, created.ID)
	require.Equal(t, settledStatus, after.Status,
		"重复提交不得把已解决的 SLA 状态改回 %q（原状态 %q）", after.Status, settledStatus)
	require.True(t, settled.ResolvedAt.Equal(after.ResolvedAt), "重复提交不得抹掉解决时间")
}

// openIdemPG 打开真实 PostgreSQL（ITSM_SR_IDEM_DSN），未设置则跳过。
func openIdemPGForSLA(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_SR_IDEM_DSN")
	if dsn == "" {
		t.Skip("ITSM_SR_IDEM_DSN not set, skipping real-PostgreSQL SLA binding test")
	}
	client := enttest.Open(t, "postgres", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestPostgres_ConcurrentDuplicateSubmitConvergesToSingleSLA 真实 PostgreSQL 并发回归：
// N 个 goroutine 同时提交同一 requestKey，必须收敛到一条申请、一条 SLA 状态。
//
// 该用例证明的是「收敛」（不产生重复申请/重复 SLA 行）；「重放不覆盖截止时间」由
// TestCreate_RaceReplayDoesNotResetSLA 与 TestPostgres_RaceReplayDoesNotResetSLA 锁定
// ——同一固定时钟下覆盖与只写一次算出同一个值，单靠并发收敛无法区分二者。
func TestPostgres_ConcurrentDuplicateSubmitConvergesToSingleSLA(t *testing.T) {
	client := openIdemPGForSLA(t)
	f := newSRSLAFixtureOn(t, client)
	ctx := context.Background()

	const workers = 8
	key := "pg-sla-concurrent-" + srUID()
	expire := time.Now().Add(48 * time.Hour)

	var wg sync.WaitGroup
	ids := make([]int, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			created, err := f.svc.Create(ctx, f.tenantID, f.userID, f.catalogID, &ServiceRequest{
				Title: "Concurrent laptop", ComplianceAck: true, DataClassification: "internal",
				ExpireAt: &expire, RequestKey: &key,
			})
			if err != nil {
				errs[i] = err
				return
			}
			ids[i] = created.ID
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "并发提交第 %d 个失败", i)
	}
	for i := 1; i < workers; i++ {
		require.Equal(t, ids[0], ids[i], "所有并发提交必须收敛到同一条申请")
	}

	requestID := ids[0]
	require.Equal(t, 1, f.slaStateCount(t, requestID),
		"并发重复提交必须只产生一条 SLA 状态（实际 %d 条）", f.slaStateCount(t, requestID))
	state := f.slaState(t, requestID)
	require.False(t, state.ResponseDeadline.IsZero(), "并发提交后 SLA 必须已绑定且带截止时间")

	// 按 requestKey 计数而非按 tenant：同一测试库被多条 PG 用例共用，
	// 其他用例可能硬编码了同一个小 tenant_id，按租户计数会把他人的行算进来。
	srCount, err := client.ServiceRequest.Query().
		Where(servicerequest.RequestKeyEQ(key)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, srCount, "并发重复提交只应落一行服务申请")
}

// TestPostgres_RaceReplayDoesNotResetSLA 在真实 PostgreSQL 上复现竞态重放：
// 唯一约束冲突（23505）→ 事务回滚 → 事务外回查既有行 → 再走一次创建期绑定。
// sqlite 也能走到这条路径，但 PG 的 25P02（事务已中止）语义才是生产形态。
func TestPostgres_RaceReplayDoesNotResetSLA(t *testing.T) {
	client := openIdemPGForSLA(t)
	f := newSRSLAFixtureOn(t, client)

	key := "pg-sla-race-" + srUID()
	created := f.submit(t, key)

	first := f.slaState(t, created.ID)
	require.False(t, first.ResponseDeadline.IsZero(), "前置条件：首次创建应算出响应截止时间")
	firstResponse := first.ResponseDeadline
	firstResolution := first.ResolutionDeadline

	f.clock = f.clock.Add(2 * time.Hour)
	replaySvc := newTestService(&fastPathMissRepo{EntRepository: NewEntRepository(client)},
		f.scRepo, f.cmdbRepo, client, zaptest.NewLogger(t).Sugar(), nil)
	replaySvc.SetSLAService(f.fake)
	replayed := f.submitWith(t, replaySvc, key)

	require.Equal(t, created.ID, replayed.ID, "PG 下重放必须返回既有申请")
	require.Equal(t, 1, f.slaStateCount(t, created.ID), "PG 下重复提交不得产生额外 SLA 记录")

	second := f.slaState(t, created.ID)
	require.True(t, firstResponse.Equal(second.ResponseDeadline),
		"PG 下重复提交不得修改响应截止时间：首次 %s，重复后 %s", firstResponse, second.ResponseDeadline)
	require.True(t, firstResolution.Equal(second.ResolutionDeadline),
		"PG 下重复提交不得修改解决截止时间：首次 %s，重复后 %s", firstResolution, second.ResolutionDeadline)
}
