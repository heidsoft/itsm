package bpmn

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processauditlog"
	"itsm-backend/ent/processtask"
	service "itsm-backend/internal/services"
	bpmndomain "itsm-backend/service/bpmn"
)

// ReassignTask 事务内授权的连接池自锁回归（真实 PostgreSQL）。
//
// 缺陷形态：ReassignTask 在 tx := s.client.Tx(ctx) 已占用一条池连接后，仍在
// 事务内调用 s.AuthorizeTaskAccess(ctx, task, true)。该授权函数三处均使用
// 根 client：
//
//   - middleware.AuthorizeResourceForRole(ctx, s.client, ...) 会查询权限表；
//   - s.client.User.Query().Where(user.ID(userID), ...) 查操作人；
//   - s.completeTaskEngine().authorizeTaskActorWithClient(ctx, s.client, ...)
//     再查一次用户与候选人。
//
// 生产装配把同一根 client 注入引擎与任务服务，因此该路径必然触发：
//
//   - MaxOpenConns=1 时，每一次重新分配都永久阻塞（不是慢，是永不返回）；
//   - MaxOpenConns=N 时，N 个并发重新分配各持一条事务连接、又都等第 N+1
//     条连接，整个进程连接池被自己耗死，连无关请求一起挂住。
//
// 重新分配是「审批人休假/离职」的恢复路径，挂死意味着流程再也无法推进，
// 审计底账也无法落库。这里刻意不删授权：断言目标处理人、任务状态与审计
// 记录都真实落库，防止把根因「修」成直接跳过归属校验。
//
// 正确边界：公开 AuthorizeTaskAccess 委托给接收显式 client 的包内变体，
// ReassignTask 在事务内传入 tx.Client()，其余调用方维持原语义不变。

// reassignPoolDSN 未设置则跳过整组用例，避免没有真实 PG 的环境假绿。
func reassignPoolDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_BPMN_REASSIGN_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_REASSIGN_DSN not set, skipping real-PostgreSQL pool test")
	}
	return dsn
}

// ensureReassignSchema 用默认池建表；被测客户端另用受限池，避免 Schema.Create
// 的多次元数据查询在 MaxOpenConns=1 下互相干扰。
func ensureReassignSchema(t *testing.T, dsn string) {
	t.Helper()
	enttest.Open(t, "postgres", dsn)
}

func newReassignPoolClient(t *testing.T, dsn string, maxOpen int) *ent.Client {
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

type reassignPoolFixture struct {
	tenantID int
	actorID  int
	targetID int
	runID    string
}

func newReassignPoolFixture(t *testing.T, client *ent.Client) *reassignPoolFixture {
	t.Helper()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	tenant := client.Tenant.Create().
		SetName("BPMN Reassign Pool Tenant").SetCode("REASSIGN-POOL-" + suffix).
		SetDomain("reassign-pool.test").SetStatus("active").SaveX(ctx)
	actor := client.User.Create().
		SetUsername("reassign-actor-" + suffix).
		SetEmail("reassign-actor-" + suffix + "@example.com").
		SetName("Reassign Actor").SetPasswordHash("hash").
		SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	target := client.User.Create().
		SetUsername("reassign-target-" + suffix).
		SetEmail("reassign-target-" + suffix + "@example.com").
		SetName("Reassign Target").SetPasswordHash("hash").
		SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	return &reassignPoolFixture{tenantID: tenant.ID, actorID: actor.ID, targetID: target.ID, runID: suffix}
}

// newAssignedTask 建一条「已认领」任务：Assignee 非空才会走 AuthorizeTaskAccess，
// 这正是会触发自锁的分支。空 assignee 的用例会跳过授权而假绿。
func (f *reassignPoolFixture) newAssignedTask(t *testing.T, client *ent.Client, suffix string) *ent.ProcessTask {
	t.Helper()
	ctx := context.Background()
	unique := f.runID + "-" + suffix
	deployment := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-REASSIGN-" + unique).
		SetDeploymentName("Reassign " + unique).
		SetDeploymentTime(time.Now()).SetDeployedBy("test").
		SetIsActive(true).SetTenantID(f.tenantID).SaveX(ctx)
	def := client.ProcessDefinition.Create().
		SetKey("reassign_pool_" + unique).SetName("Reassign " + unique).
		SetVersion("1").SetIsLatest(true).
		SetBpmnXML([]byte("<definitions/>")).
		SetDeploymentID(deployment.ID).SetDeployedAt(time.Now()).
		SetTenantID(f.tenantID).SaveX(ctx)
	instance := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-REASSIGN-" + unique).
		SetProcessDefinitionKey(def.Key).SetProcessDefinitionID(def.ID).
		SetStatus("running").SetVariables(map[string]interface{}{"business_type": "change"}).
		SetTenantID(f.tenantID).SaveX(ctx)
	return client.ProcessTask.Create().
		SetTaskID("TASK-REASSIGN-" + unique).
		SetTaskDefinitionKey("node_" + unique).
		SetTaskName("Reassign Task " + unique).
		SetProcessDefinitionKey(def.Key).SetProcessInstanceID(instance.ID).
		SetAssignee(strconv.Itoa(f.actorID)).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetTenantID(f.tenantID).SaveX(ctx)
}

func (f *reassignPoolFixture) ctx() context.Context {
	ctx := context.WithValue(context.Background(), bpmndomain.BPMNUserIDContextKey, f.actorID)
	return context.WithValue(ctx, bpmndomain.BPMNTenantIDContextKey, f.tenantID)
}

// TestPostgres_Pool1_ReassignTaskCompletesWithoutSelfLock 锁住「池=1 时重新分配
// 不得永久阻塞」，同时验证审计与任务改派真实发生。
func TestPostgres_Pool1_ReassignTaskCompletesWithoutSelfLock(t *testing.T) {
	dsn := reassignPoolDSN(t)
	ensureReassignSchema(t, dsn)

	client := newReassignPoolClient(t, dsn, 1)
	f := newReassignPoolFixture(t, client)
	task := f.newAssignedTask(t, client, "pool1")
	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar())

	// 真实时钟看门狗：ctx 超时会把「等连接」伪装成 deadline exceeded，
	// 掩盖「事务内自锁」这个根因。
	done := make(chan error, 1)
	go func() {
		done <- engine.TaskService().ReassignTask(f.ctx(), task.TaskID, f.targetID, "原审批人休假")
	}()
	select {
	case err := <-done:
		require.NoError(t, err, "池=1 时重新分配应成功返回，不得等待第二连接")
	case <-time.After(8 * time.Second):
		t.Fatal("池=1 重新分配超时：事务已占用唯一连接，授权仍在根 client 等待连接（连接池自锁）")
	}

	updated := client.ProcessTask.Query().Where(processtask.TaskID(task.TaskID)).OnlyX(f.ctx())
	require.Equal(t, strconv.Itoa(f.targetID), updated.Assignee, "目标处理人必须真实落库")
	require.Equal(t, common.ProcessTaskStatusAssigned, updated.Status)
	count := client.ProcessAuditLog.Query().Where(
		processauditlog.ActionEQ(service.AuditActionTaskReassigned),
		processauditlog.TenantID(f.tenantID),
	).CountX(f.ctx())
	require.Equal(t, 1, count, "恢复动作审计不得因自锁丢失")
}

// TestPostgres_Pool5_ConcurrentReassignsDoNotExhaustPool 锁住 N 并发场景：
// 旧实现中 N 个事务占满 N 条连接后互相等待，整池（含无关请求）耗尽。
func TestPostgres_Pool5_ConcurrentReassignsDoNotExhaustPool(t *testing.T) {
	dsn := reassignPoolDSN(t)
	ensureReassignSchema(t, dsn)

	const workers = 5
	client := newReassignPoolClient(t, dsn, workers)
	f := newReassignPoolFixture(t, client)
	tasks := make([]*ent.ProcessTask, 0, workers)
	for i := 0; i < workers; i++ {
		tasks = append(tasks, f.newAssignedTask(t, client, "pool5-"+strconv.Itoa(i)))
	}
	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar())

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for _, task := range tasks {
		wg.Add(1)
		go func(taskID string) {
			defer wg.Done()
			errs <- engine.TaskService().ReassignTask(f.ctx(), taskID, f.targetID, "批量恢复")
		}(task.TaskID)
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
		close(errs)
		for err := range errs {
			require.NoError(t, err, "并发重新分配不应耗尽连接池")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("池=5 的 5 路并发重新分配超时：每个事务各占一条连接，授权又在根 client 等连接")
	}

	count := client.ProcessAuditLog.Query().Where(
		processauditlog.ActionEQ(service.AuditActionTaskReassigned),
		processauditlog.TenantID(f.tenantID),
	).CountX(f.ctx())
	require.Equal(t, workers, count, "每路恢复都必须留下审计记录")
}
