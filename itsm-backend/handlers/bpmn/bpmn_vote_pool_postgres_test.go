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
	"itsm-backend/ent/processapprovaldecision"
	"itsm-backend/ent/processtask"
	service "itsm-backend/internal/services"
	bpmndomain "itsm-backend/service/bpmn"
)

// Vote 事务内授权的连接池自锁回归（真实 PostgreSQL）。
//
// 缺陷形态：Vote（会签投票，PUT /api/v1/bpmn/tasks/:id/vote）在
// tx := s.client.Tx(ctx) 已占用一条池连接之后，仍在事务内用**根 client**
// 做了两次数据访问：
//
//  1. resolveCounterSignTask(ctx, s.client, taskID, tenantID) —— 查任务；
//  2. NewCustomProcessEngine(s.client, s.logger) 得到的 engine 上的
//     authorizeTaskActor(ctx, task) → authorizeTaskActorWithClient(ctx, e.client, task)
//     —— 查操作人（client.User.Query）。
//
// 生产装配把同一个根 client 注入引擎与任务服务，因此该路径必然触发：
//
//   - MaxOpenConns=1 时，每一次会签投票都永久阻塞（不是慢，是永不返回）；
//   - MaxOpenConns=N 时，N 个并发投票各持有一条事务连接、又都等第 N+1
//     条连接，整个进程连接池被自己耗死，连无关请求一起挂住。
//
// 会签投票是「多人审批必须逐个点头」的唯一入口，挂死意味着任何一票都投不出，
// 审批链在会签节点上永久卡住；事务未提交，连审批决策底账也不会落库。
//
// 正确边界：事务内的只读判定（任务解析 + 归属授权）一律复用 tx.Client()，
// 判定语义逐字不变。外部服务与工单等无关请求不再被这次自锁连带拖死。
//
// 与 V3.0 第 26 轮（ReassignTask 的同类自锁）是同一根因的两个入口：
// 那次修的是 bpmnTaskService.AuthorizeTaskAccess 内的三处根 client 访问，
// 这次修的是 Vote 内的两处。

// votePoolDSN 未设置则跳过整组用例，避免没有真实 PG 的环境假绿。
func votePoolDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_BPMN_VOTE_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_VOTE_DSN not set, skipping real-PostgreSQL pool test")
	}
	return dsn
}

// ensureVoteSchema 用默认池建表；被测客户端另用受限池，避免 Schema.Create
// 的多次元数据查询在 MaxOpenConns=1 下互相干扰。
func ensureVoteSchema(t *testing.T, dsn string) {
	t.Helper()
	enttest.Open(t, "postgres", dsn)
}

func newVotePoolClient(t *testing.T, dsn string, maxOpen int) *ent.Client {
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

type votePoolFixture struct {
	tenantID int
	actorID  int
	runID    string
}

// newVotePoolFixture 造出一个最小可投票世界：租户、活跃投票人、已部署的流程
// 定义与运行中的实例。会签子任务由 newCountersignTask 单独创建（父任务 + 子任务），
// 这样投票路径上的「任务解析」与「归属授权」两处判定都会被真实走到。
func newVotePoolFixture(t *testing.T, client *ent.Client) *votePoolFixture {
	t.Helper()
	ctx := context.Background()
	runID := fmt.Sprintf("%d", time.Now().UnixNano())

	tenant := client.Tenant.Create().
		SetName("BPMN Vote Pool Tenant").SetCode("VOTE-POOL-" + runID).
		SetDomain("vote-pool.test").SetStatus("active").SaveX(ctx)
	actor := client.User.Create().
		SetUsername("vote-actor-" + runID).
		SetEmail("vote-actor-" + runID + "@example.com").
		SetName("Vote Actor").SetPasswordHash("hash").
		SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	return &votePoolFixture{tenantID: tenant.ID, actorID: actor.ID, runID: runID}
}

// newCountersignTask 造出「父任务 + 一个已指派给投票人的会签子任务」。
// 子任务的 assignee 必须是投票人本人，否则 authorizeTaskActor 会以
// 「当前用户不是该任务的审批人或候选人」把用例挡在授权之前，测不到自锁。
func (f *votePoolFixture) newCountersignTask(t *testing.T, client *ent.Client, suffix string) *ent.ProcessTask {
	t.Helper()
	ctx := context.Background()
	unique := f.runID + "-" + suffix

	deployment := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-VOTE-" + unique).
		SetDeploymentName("Vote " + unique).
		SetDeploymentTime(time.Now()).SetDeployedBy("test").
		SetIsActive(true).SetTenantID(f.tenantID).SaveX(ctx)
	// 用可执行的真实 BPMN（与 countersign_addressing_test.go 同一份）：
	// 末票达标后父任务会被系统推进，走的是完整 BPMN 校验 + 流程推进路径。
	def := client.ProcessDefinition.Create().
		SetKey("vote_pool_" + unique).SetName("Vote " + unique).
		SetVersion("1").SetIsLatest(true).
		SetBpmnXML([]byte(countersignWireBPMN)).
		SetDeploymentID(deployment.ID).SetDeployedAt(time.Now()).
		SetTenantID(f.tenantID).SaveX(ctx)
	instance := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-VOTE-" + unique).
		SetProcessDefinitionKey(def.Key).SetProcessDefinitionID(def.ID).
		SetStatus("running").SetCurrentActivityID("CounterSignTask").
		SetVariables(map[string]interface{}{"business_type": "change", "business_id": "CHG-" + unique}).
		SetTenantID(f.tenantID).SaveX(ctx)

	// 父任务节点键必须与 BPMN 里的 userTask id 一致（"CounterSignTask"），
	// 否则末票达标后的父任务推进找不到出边（与 countersign_addressing_test.go 同口径）。
	parent := client.ProcessTask.Create().
		SetTaskID("VOTE-PARENT-" + unique).
		SetTaskDefinitionKey("CounterSignTask").
		SetTaskName("会签父任务 " + unique).
		SetProcessDefinitionKey(def.Key).SetProcessInstanceID(instance.ID).
		SetStatus("assigned").SetAssignee(strconv.Itoa(f.actorID)).
		SetTenantID(f.tenantID).SaveX(ctx)

	// 子任务：父任务业务键 + 会签后缀，与 createCounterSignTasksWithClient
	// 生成的命名口径一致（父任务业务键_countersign_N），父任务指针写业务键。
	return client.ProcessTask.Create().
		SetTaskID(parent.TaskID + "_countersign_0").
		SetTaskDefinitionKey(parent.TaskDefinitionKey + "_counter").
		SetTaskName("会签子任务 " + unique).
		SetProcessDefinitionKey(def.Key).SetProcessInstanceID(instance.ID).
		SetParentTaskID(parent.TaskID).SetRootTaskID(parent.TaskID).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetAssignee(strconv.Itoa(f.actorID)).
		SetTenantID(f.tenantID).SaveX(ctx)
}

func (f *votePoolFixture) ctx() context.Context {
	ctx := context.WithValue(context.Background(), bpmndomain.BPMNUserIDContextKey, f.actorID)
	return context.WithValue(ctx, bpmndomain.BPMNTenantIDContextKey, f.tenantID)
}

// TestPostgres_Pool1_CounterSignVoteCompletesWithoutSelfLock 锁住「池=1 时会签投票
// 不得永久阻塞」，同时验证这一票真的投出去了：子任务落 completed、审批决策底账
// 落库。防止把根因「修」成直接跳过投票或跳过授权。
func TestPostgres_Pool1_CounterSignVoteCompletesWithoutSelfLock(t *testing.T) {
	dsn := votePoolDSN(t)
	ensureVoteSchema(t, dsn)

	client := newVotePoolClient(t, dsn, 1)
	f := newVotePoolFixture(t, client)
	child := f.newCountersignTask(t, client, "pool1")
	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar()).(*service.CustomProcessEngine)

	// 真实时钟看门狗：ctx 超时会把「等连接」伪装成 deadline exceeded，
	// 掩盖「事务内自锁」这个根因。
	done := make(chan error, 1)
	go func() {
		done <- engine.TaskService().Vote(f.ctx(), child.TaskID, &service.VoteRequest{
			Approved: true,
			Comment:  "同意",
		})
	}()
	select {
	case err := <-done:
		require.NoError(t, err, "池=1 时会签投票应成功返回，不得等待第二条连接")
	case <-time.After(8 * time.Second):
		t.Fatal("池=1 会签投票超时：事务已占用唯一连接，任务解析/归属授权仍在根 client 上等连接（连接池自锁）")
	}

	updated := client.ProcessTask.Query().Where(processtask.TaskID(child.TaskID)).OnlyX(f.ctx())
	require.Equal(t, common.ProcessTaskStatusCompleted, updated.Status, "这一票必须真实落库为已完成")

	decisions := client.ProcessApprovalDecision.Query().
		Where(processapprovaldecision.TaskID(child.TaskID)).
		AllX(f.ctx())
	require.Len(t, decisions, 1, "会签投票必须留下审批决策底账")
	require.Equal(t, "approve", decisions[0].Action)
	require.Equal(t, "approved", decisions[0].Decision)
}

// TestPostgres_Pool1_CounterSignVoteRejectsNonAssignee 锁住「归属判定不能被修掉」。
// 非候选人投票必须仍然被拒，且不得留下任何决策底账或状态变更——
// 防止有人用「把授权整段删掉」来消除自锁。
func TestPostgres_Pool1_CounterSignVoteRejectsNonAssignee(t *testing.T) {
	dsn := votePoolDSN(t)
	ensureVoteSchema(t, dsn)

	client := newVotePoolClient(t, dsn, 1)
	f := newVotePoolFixture(t, client)
	child := f.newCountersignTask(t, client, "pool1-denied")

	// 另起一个同租户、活跃但不是该子任务 assignee 的用户。
	other := client.User.Create().
		SetUsername("vote-other-" + f.runID).
		SetEmail("vote-other-" + f.runID + "@example.com").
		SetName("Vote Other").SetPasswordHash("hash").
		SetRole("agent").SetActive(true).SetTenantID(f.tenantID).SaveX(context.Background())

	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar()).(*service.CustomProcessEngine)
	otherCtx := context.WithValue(context.Background(), bpmndomain.BPMNUserIDContextKey, other.ID)
	otherCtx = context.WithValue(otherCtx, bpmndomain.BPMNTenantIDContextKey, f.tenantID)

	done := make(chan error, 1)
	go func() {
		done <- engine.TaskService().Vote(otherCtx, child.TaskID, &service.VoteRequest{
			Approved: true,
			Comment:  "越权投票",
		})
	}()
	select {
	case err := <-done:
		require.Error(t, err, "非候选人投票必须被拒")
	case <-time.After(8 * time.Second):
		t.Fatal("池=1 非候选人投票超时：事务内仍在根 client 上等连接（连接池自锁）")
	}

	updated := client.ProcessTask.Query().Where(processtask.TaskID(child.TaskID)).OnlyX(f.ctx())
	require.Equal(t, common.ProcessTaskStatusAssigned, updated.Status, "被拒的投票不得改动子任务状态")
	count := client.ProcessApprovalDecision.Query().
		Where(processapprovaldecision.TaskID(child.TaskID)).
		CountX(f.ctx())
	require.Zero(t, count, "被拒的投票不得留下审批决策底账")
}

// TestPostgres_Pool5_ConcurrentCounterSignVotesDoNotExhaustPool 锁住 N 并发场景：
// 旧实现中 N 个事务占满 N 条连接后互相等待，整池（含无关请求）耗尽。
func TestPostgres_Pool5_ConcurrentCounterSignVotesDoNotExhaustPool(t *testing.T) {
	dsn := votePoolDSN(t)
	ensureVoteSchema(t, dsn)

	const workers = 5
	client := newVotePoolClient(t, dsn, workers)
	f := newVotePoolFixture(t, client)
	children := make([]*ent.ProcessTask, 0, workers)
	for i := 0; i < workers; i++ {
		children = append(children, f.newCountersignTask(t, client, "pool5-"+strconv.Itoa(i)))
	}
	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar()).(*service.CustomProcessEngine)

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for _, child := range children {
		wg.Add(1)
		go func(taskID string) {
			defer wg.Done()
			errs <- engine.TaskService().Vote(f.ctx(), taskID, &service.VoteRequest{
				Approved: true,
				Comment:  "并发投票",
			})
		}(child.TaskID)
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
		close(errs)
		for err := range errs {
			require.NoError(t, err, "并发会签投票不应耗尽连接池")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("池=5 的 5 路并发会签投票超时：每个事务各占一条连接，任务解析/归属授权又在根 client 等连接")
	}

	for _, child := range children {
		updated := client.ProcessTask.Query().Where(processtask.TaskID(child.TaskID)).OnlyX(f.ctx())
		require.Equal(t, common.ProcessTaskStatusCompleted, updated.Status)
	}
}
