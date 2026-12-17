package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/middleware"
	"itsm-backend/service/bpmn"
)

// AuthorizeTaskAccess 接收调用方传入的任务实体，而 task:admin 短路按 task.TenantID
// 取角色定义：传入非本租户任务时，当前用户会拿「对方租户」的角色配置换到授权。
// 现有生产调用方都先按请求租户收窄再判定，所以这不是已发生的越权，而是这条公开
// 接口自身缺的边界。本契约把它锁死，同时保留同租户内 admin / 处理人 / 非处理人
// 三条既有语义，以及 CancelTask 的租户收窄。

var taskAuthScopeSeq atomic.Int64

type taskAuthScopeFixture struct {
	engine  *CustomProcessEngine
	tenantA *ent.Tenant
	tenantB *ent.Tenant
	adminA  *ent.User
	agentA  *ent.User
	otherA  *ent.User
	taskA   *ent.ProcessTask
	taskB   *ent.ProcessTask
}

func seedTaskAuthScopeFixture(t *testing.T, client *ent.Client) *taskAuthScopeFixture {
	t.Helper()
	ctx := context.Background()

	// 真实 PostgreSQL 上多个子用例共用同一个库，租户 code / 用户名 / 邮箱 / 流程键
	// 都是唯一键，必须带运行时唯一后缀，否则第二个子用例会撞唯一约束。
	tag := strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.FormatInt(taskAuthScopeSeq.Add(1), 10)

	newTenant := func(suffix string) *ent.Tenant {
		tenantEntity, err := client.Tenant.Create().
			SetName("授权边界租户 " + suffix).
			SetCode("as-" + tag + "-" + suffix).
			SetDomain("as-" + tag + "-" + suffix + ".example.com").
			SetStatus("active").
			Save(ctx)
		require.NoError(t, err)
		return tenantEntity
	}

	newUser := func(tenantEntity *ent.Tenant, suffix string, role user.Role) *ent.User {
		userEntity, err := client.User.Create().
			SetUsername("as-" + tag + "-" + suffix).
			SetEmail("as-" + tag + "-" + suffix + "@example.com").
			SetName("授权边界用户 " + suffix).
			SetPasswordHash("hash").
			SetRole(role).
			SetActive(true).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		return userEntity
	}

	newTask := func(tenantEntity *ent.Tenant, assignee *ent.User, suffix string) *ent.ProcessTask {
		deployment, err := client.ProcessDeployment.Create().
			SetDeploymentID("DEP-AS-" + tag + "-" + suffix).
			SetDeploymentName("授权边界流程 " + suffix).
			SetIsActive(true).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		definition, err := client.ProcessDefinition.Create().
			SetKey("auth_scope_" + tag + "_" + suffix).
			SetName("授权边界流程 " + suffix).
			SetVersion("1").
			SetIsLatest(true).
			SetIsActive(true).
			SetBpmnXML([]byte("<bpmn/>")).
			SetDeploymentID(deployment.ID).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		instance, err := client.ProcessInstance.Create().
			SetProcessInstanceID("PI-AS-" + tag + "-" + suffix).
			SetProcessDefinitionKey(definition.Key).
			SetProcessDefinitionID(definition.ID).
			SetStatus("running").
			SetVariables(map[string]interface{}{}).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		task, err := client.ProcessTask.Create().
			SetTaskID("TASK-AS-" + tag + "-" + suffix).
			SetTaskDefinitionKey("T").
			SetTaskName("审批").
			SetProcessDefinitionKey(definition.Key).
			SetProcessInstanceID(instance.ID).
			SetStatus("assigned").
			SetAssignee(assignee.Username).
			SetTenantID(tenantEntity.ID).
			SetTaskVariables(map[string]interface{}{}).
			Save(ctx)
		require.NoError(t, err)
		return task
	}

	tenantA := newTenant("a")
	tenantB := newTenant("b")
	adminA := newUser(tenantA, "admin-a", user.RoleAdmin)
	agentA := newUser(tenantA, "agent-a", user.RoleAgent)
	otherA := newUser(tenantA, "other-a", user.RoleAgent)
	agentB := newUser(tenantB, "agent-b", user.RoleAgent)

	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)

	return &taskAuthScopeFixture{
		engine:  engine,
		tenantA: tenantA,
		tenantB: tenantB,
		adminA:  adminA,
		agentA:  agentA,
		otherA:  otherA,
		taskA:   newTask(tenantA, agentA, "a"),
		taskB:   newTask(tenantB, agentB, "b"),
	}
}

// actorCtx 构造服务层看到的请求上下文：租户、操作人、RBAC 角色。
// tenantID<=0 表示不注入租户上下文，用于验证缺租户时的 fail-closed。
func (f *taskAuthScopeFixture) actorCtx(tenantID, userID int, role string) context.Context {
	ctx := context.WithValue(context.Background(), bpmn.BPMNUserIDContextKey, userID)
	if tenantID > 0 {
		ctx = context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
	}
	return middleware.WithRBACRole(ctx, role)
}

func requireTaskNotFound(t *testing.T, err error, reason string) {
	t.Helper()
	require.Error(t, err, reason)
	var businessErr *common.BusinessError
	require.True(t, errors.As(err, &businessErr), reason)
	require.Equal(t, common.NotFoundCode, businessErr.Code, reason)
}

func taskAuthScopeContract(t *testing.T, client *ent.Client) {
	t.Run("跨租户任务不得凭 task:admin 放行", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		// admin 在自己租户里持 task:admin；任务属于另一个租户。
		// 授权判定必须先落在请求租户内，不得拿对方租户的角色配置放行。
		for _, requireActor := range []bool{false, true} {
			err := f.engine.TaskService().AuthorizeTaskAccess(
				f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)), f.taskB, requireActor)
			requireTaskNotFound(t, err, "跨租户任务必须按不存在处理，且不得泄漏归属")
		}
	})

	t.Run("缺租户上下文不得放行", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().AuthorizeTaskAccess(
			f.actorCtx(0, f.adminA.ID, string(user.RoleAdmin)), f.taskA, false)
		require.Error(t, err, "缺租户上下文必须 fail-closed")
	})

	t.Run("本租户 task:admin 仍然放行", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().AuthorizeTaskAccess(
			f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)), f.taskA, true)
		require.NoError(t, err)
	})

	t.Run("本租户处理人仍然放行", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().AuthorizeTaskAccess(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)), f.taskA, true)
		require.NoError(t, err)
	})

	t.Run("本租户非处理人仍然拒绝", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().AuthorizeTaskAccess(
			f.actorCtx(f.tenantA.ID, f.otherA.ID, string(user.RoleAgent)), f.taskA, true)
		require.Error(t, err)
	})

	t.Run("取消任务不得跨租户生效", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().CancelTask(
			f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)), f.taskB.TaskID, "越权取消")
		require.Error(t, err, "其他租户的任务不得被取消")

		reloaded, err := client.ProcessTask.Get(context.Background(), f.taskB.ID)
		require.NoError(t, err)
		require.Equal(t, "assigned", reloaded.Status, "其他租户任务状态必须零变化")
	})

	t.Run("本租户取消仍然生效", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)

		err := f.engine.TaskService().CancelTask(
			f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)), f.taskA.TaskID, "本租户取消")
		require.NoError(t, err)

		reloaded, err := client.ProcessTask.Get(context.Background(), f.taskA.ID)
		require.NoError(t, err)
		require.Equal(t, "cancelled", reloaded.Status)
	})
}

func TestTaskObjectAuth_TenantScope_SQLite(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_task_auth_scope?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	taskAuthScopeContract(t, client)
}

// taskAuthScopeTestDBPrefix 是本守卫的库名前缀护栏。
//
// 为什么必须校验库名：DSN 一旦拼错（例如误指向生产库），本守卫会
// `client.Schema.Create(ctx)` **建表**并写入夹具数据——对生产库是破坏性操作。
// 与 ci_ticket_link_tenant_postgres_test.go 的 ciLinkTestDBPrefix 同一约定：
// 不满足前缀就 fail-closed 报错，而不是继续跑。
const taskAuthScopeTestDBPrefix = "itsm_init_test_bpmn_task_auth"

// validateTaskAuthScopeTestDatabase 校验 DSN 指向的库名满足护栏。
//
// 判据：库名必须以 itsm_init_test_bpmn_task_auth 开头——前缀本身（恰好相等）
// 也接受，因为 CI 与本地都用这一个库名；护栏拦的是「完全不同的库」
// （生产库、其它守卫的库）。
func validateTaskAuthScopeTestDatabase(dsn string) error {
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	if !strings.HasPrefix(name, taskAuthScopeTestDBPrefix) {
		return errors.New("this regression requires a database named " + taskAuthScopeTestDBPrefix + "...")
	}
	return nil
}

func openTaskAuthScopePGClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_BPMN_TASK_AUTH_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_TASK_AUTH_DSN not set; skipping real PostgreSQL task authorization test")
	}
	require.NoError(t, validateTaskAuthScopeTestDatabase(dsn),
		"DSN 指向的库不满足 %s 前缀护栏——拒绝连接（守卫会建表写入，配错会破坏目标库）",
		taskAuthScopeTestDBPrefix)
	ctx := context.Background()

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx), "client.Schema.Create on PostgreSQL")
	return client
}

func TestTaskObjectAuth_TenantScope_Postgres(t *testing.T) {
	taskAuthScopeContract(t, openTaskAuthScopePGClient(t))
}

// GetTaskStatistics 的租户范围错误。
//
// 根因（真实缺陷）：service 层原实现是
//
//	if req.TenantID > 0 { query = query.Where(processtask.TenantID(req.TenantID)) }
//
// 租户为 0 时过滤谓词整体被跳过，统计口径从「本租户任务」退化为「全部租户任务」，
// 且结果会回吐各租户的 assignee 分布（同域的 GetInstanceStatistics 早已用
// requireBPMNTenantContext 取上下文租户并拒绝不一致，两者口径不一致）。
//
// 修复后：租户只认上下文（引擎侧注入），缺上下文即 fail-closed；
// 请求体里的 tenant_id 与上下文不一致时直接拒绝。
//
// 本文件覆盖三个子用例：跨租户不泄漏、无上下文 fail-closed、口径不一致被拒。

func newTaskStatsFixture(t *testing.T) (*ent.Client, *CustomProcessEngine, context.Context) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:bpmn_task_stats_scope_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)
	return client, engine, ctx
}

// seedTenantUser 建一个租户并返回其 ID。
func seedTenantUser(t *testing.T, client *ent.Client, ctx context.Context, code string) int {
	t.Helper()
	tenantEntity, err := client.Tenant.Create().
		SetName("统计租户 " + code).
		SetCode(code).
		SetDomain(code + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	return tenantEntity.ID
}

// seedTask 建一条流程任务（ProcessTask），返回其 ID。
//
// ProcessTask.process_instance_id 有真实 FK 指向 ProcessInstance，
// ProcessInstance.process_definition_id 又指向 ProcessDefinition，
// 因此必须建完整链路（Deployment → Definition → Instance → Task），
// 不能伪造主键。
func seedTask(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, taskID, assignee string) int {
	t.Helper()

	dep, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-STATS-" + taskID).
		SetDeploymentName("统计夹具部署").
		SetDeploymentTime(time.Now()).
		SetTenantID(tenantID).
		SetDeployedBy("test").
		Save(ctx)
	require.NoError(t, err)

	def, err := client.ProcessDefinition.Create().
		SetKey("stats-flow-" + taskID).
		SetName("统计夹具定义").
		SetVersion("1").
		SetBpmnXML([]byte("<bpmn/>")).
		SetIsActive(true).
		SetIsLatest(true).
		SetTenantID(tenantID).
		SetDeploymentID(dep.ID).
		SetDeployedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-STATS-" + taskID).
		SetProcessDefinitionKey(def.Key).
		SetProcessDefinitionID(def.ID).
		SetStatus("running").
		SetTenantID(tenantID).
		SetStartTime(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	task, err := client.ProcessTask.Create().
		SetTaskID(taskID).
		SetTenantID(tenantID).
		SetProcessInstanceID(instance.ID).
		SetProcessDefinitionKey(def.Key).
		SetTaskDefinitionKey("stats-node").
		SetTaskName("统计夹具任务").
		SetTaskType("user_task").
		SetAssignee(assignee).
		SetStatus("pending").
		SetPriority("normal").
		SetCreatedTime(time.Now()).
		Save(ctx)
	require.NoError(t, err)
	return task.ID
}

// tenantCtx 构造带租户上下文的 context（模拟 handler 侧 getBPMNTenantContext 的注入）。
func tenantCtx(ctx context.Context, tenantID int) context.Context {
	return context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
}

// 核心不变式：任务统计只能看见本租户的任务。
//
// 真实漏洞路径：请求体的 tenant_id 为 0（旧 handler 用 `ctx.Get("tenant_id")`
// 裸取值，只判 exists 不判 >0，tenant_id=0 时原样塞进 req.TenantID），
// service 层 `if req.TenantID > 0 { ... }` 的过滤谓词整体被跳过，
// 统计口径从「本租户任务」退化为「全部租户任务」，并把各租户的 assignee 回吐出来。
//
// 因此本用例必须用 TenantID=0（而不是显式传本租户 ID），
// 否则旧代码在这一场景下本来就过滤正确，测不出缺陷。
func TestGetTaskStatistics_ExcludesOtherTenantTasks(t *testing.T) {
	client, engine, ctx := newTaskStatsFixture(t)

	tenantA := seedTenantUser(t, client, ctx, "stats-a")
	tenantB := seedTenantUser(t, client, ctx, "stats-b")

	seedTask(t, client, ctx, tenantA, "task-a-1", "agent-a")
	seedTask(t, client, ctx, tenantA, "task-a-2", "agent-a")
	seedTask(t, client, ctx, tenantB, "task-b-1", "agent-b")

	stats, err := engine.TaskService().GetTaskStatistics(
		tenantCtx(ctx, tenantA),
		&TaskStatisticsRequest{TenantID: 0},
	)
	require.NoError(t, err)

	assert.Equal(t, 2, stats.TotalTasks, "统计总数只能含本租户任务，他租任务不得混入")
	assert.Equal(t, 2, stats.AssigneeBreakdown["agent-a"], "本租户处理人分布应完整")
	assert.NotContains(t, stats.AssigneeBreakdown, "agent-b", "他租处理人不得出现在分配分布里")
}

// fail-closed：没有租户上下文时必须拒绝，不得退化成「统计全部租户」。
func TestGetTaskStatistics_WithoutTenantContextFailsClosed(t *testing.T) {
	client, engine, ctx := newTaskStatsFixture(t)

	tenantA := seedTenantUser(t, client, ctx, "stats-nocontext-a")
	tenantB := seedTenantUser(t, client, ctx, "stats-nocontext-b")
	seedTask(t, client, ctx, tenantA, "task-na-1", "agent-a")
	seedTask(t, client, ctx, tenantB, "task-nb-1", "agent-b")

	stats, err := engine.TaskService().GetTaskStatistics(ctx, &TaskStatisticsRequest{})
	require.Error(t, err, "缺少租户上下文时必须拒绝，不得统计全租户任务")
	assert.Nil(t, stats, "失败时不得返回统计结果")
}

// 口径不一致即拒绝：请求体的 tenant_id 与上下文租户不符时必须报错。
func TestGetTaskStatistics_TenantMismatchRejected(t *testing.T) {
	client, engine, ctx := newTaskStatsFixture(t)

	tenantA := seedTenantUser(t, client, ctx, "stats-mismatch-a")
	tenantB := seedTenantUser(t, client, ctx, "stats-mismatch-b")
	seedTask(t, client, ctx, tenantA, "task-ma-1", "agent-a")

	stats, err := engine.TaskService().GetTaskStatistics(
		tenantCtx(ctx, tenantA),
		&TaskStatisticsRequest{TenantID: tenantB},
	)
	require.Error(t, err, "请求租户与上下文租户不一致时必须拒绝")
	assert.Nil(t, stats)
}

// 正控制：同租户统计正常工作（防止「一律拒绝」的假修复）。
func TestGetTaskStatistics_SameTenantWorks(t *testing.T) {
	client, engine, ctx := newTaskStatsFixture(t)

	tenantA := seedTenantUser(t, client, ctx, "stats-same-a")
	seedTask(t, client, ctx, tenantA, "task-same-1", "agent-a")
	seedTask(t, client, ctx, tenantA, "task-same-2", "agent-a")

	stats, err := engine.TaskService().GetTaskStatistics(
		tenantCtx(ctx, tenantA),
		&TaskStatisticsRequest{TenantID: tenantA},
	)
	require.NoError(t, err, "同租户统计必须正常工作")
	assert.Equal(t, 2, stats.TotalTasks)
	assert.Equal(t, 2, stats.PendingTasks)
}
