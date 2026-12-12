package service

import (
	"context"
	"database/sql"
	"errors"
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
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/service/bpmn"
)

// 任务处理人匹配里的用户名分支没有校验操作人租户，而用户名唯一性是
// (tenant_id, username) 组合唯一（ent/schema/user.go）。经 SwitchTenant 拿到
// 客户租户令牌的委托操作人（MSP 员工 / super_admin，users.tenant_id 仍是原租户）
// 只要与任务租户内某个用户同名，就能凭 assignee / candidateUsers 里的用户名
// 顶替对方处理审批。按用户 ID 指派是显式指向，不受同名影响。
//
// 口径：操作人租户与任务租户不同、且任务租户内存在同名用户时按歧义拒绝；
// 任务租户内无同名用户时保留既有跨租户用户名指派（MSP 委托不回归）。
// 本契约锁死这两侧，并覆盖「同租户匹配仍放行 / 非处理人仍拒绝」防止修复过度放宽。

var actorUsernameSeq atomic.Int64

type actorUsernameFixture struct {
	engine        *CustomProcessEngine
	client        *ent.Client
	tenantA       *ent.Tenant
	tenantB       *ent.Tenant
	dupA          *ent.User
	dupB          *ent.User
	soloB         *ent.User
	otherA        *ent.User
	taskClaimName *ent.ProcessTask
	taskClaimID   *ent.ProcessTask
	taskCandidate *ent.ProcessTask
	taskSolo      *ent.ProcessTask
}

func seedActorUsernameFixture(t *testing.T, client *ent.Client) *actorUsernameFixture {
	t.Helper()
	ctx := context.Background()

	// 真实 PostgreSQL 上多个子用例共用同一个库，租户 code / 域名 / 流程键是唯一键，
	// 必须带运行时唯一后缀；同名用户名本身是有意构造的跨租户冲突。
	tag := strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.FormatInt(actorUsernameSeq.Add(1), 10)
	dupUsername := "dup-" + tag
	soloUsername := "solo-" + tag

	newTenant := func(suffix string) *ent.Tenant {
		tenantEntity, err := client.Tenant.Create().
			SetName("处理人同名租户 " + suffix).
			SetCode("un-" + tag + "-" + suffix).
			SetDomain("un-" + tag + "-" + suffix + ".example.com").
			SetStatus("active").
			Save(ctx)
		require.NoError(t, err)
		return tenantEntity
	}

	newUser := func(tenantEntity *ent.Tenant, username string) *ent.User {
		userEntity, err := client.User.Create().
			SetUsername(username).
			SetEmail(username + "@example.com").
			SetName("处理人同名用户 " + username).
			SetPasswordHash("hash").
			SetRole(user.RoleAgent).
			SetActive(true).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		return userEntity
	}

	newTask := func(tenantEntity *ent.Tenant, suffix, assignee, candidateUsers, status string) *ent.ProcessTask {
		deployment, err := client.ProcessDeployment.Create().
			SetDeploymentID("DEP-UN-" + tag + "-" + suffix).
			SetDeploymentName("处理人同名流程 " + suffix).
			SetIsActive(true).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		definition, err := client.ProcessDefinition.Create().
			SetKey("actor_username_" + tag + "_" + suffix).
			SetName("处理人同名流程 " + suffix).
			SetVersion("1").
			SetIsLatest(true).
			SetIsActive(true).
			SetBpmnXML([]byte("<bpmn/>")).
			SetDeploymentID(deployment.ID).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		instance, err := client.ProcessInstance.Create().
			SetProcessInstanceID("PI-UN-" + tag + "-" + suffix).
			SetProcessDefinitionKey(definition.Key).
			SetProcessDefinitionID(definition.ID).
			SetStatus("running").
			SetVariables(map[string]interface{}{}).
			SetTenantID(tenantEntity.ID).
			Save(ctx)
		require.NoError(t, err)
		task, err := client.ProcessTask.Create().
			SetTaskID("TASK-UN-" + tag + "-" + suffix).
			SetTaskDefinitionKey("T").
			SetTaskName("审批").
			SetProcessDefinitionKey(definition.Key).
			SetProcessInstanceID(instance.ID).
			SetStatus(status).
			SetAssignee(assignee).
			SetCandidateUsers(candidateUsers).
			SetTenantID(tenantEntity.ID).
			SetTaskVariables(map[string]interface{}{}).
			Save(ctx)
		require.NoError(t, err)
		return task
	}

	tenantA := newTenant("a")
	tenantB := newTenant("b")
	dupA := newUser(tenantA, dupUsername)
	dupB := newUser(tenantB, dupUsername)
	soloB := newUser(tenantB, soloUsername)
	otherA := newUser(tenantA, "other-"+tag)

	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)

	return &actorUsernameFixture{
		engine:  engine,
		client:  client,
		tenantA: tenantA,
		tenantB: tenantB,
		dupA:    dupA,
		dupB:    dupB,
		soloB:   soloB,
		otherA:  otherA,
		// 认领态：assignee 是租户 A 同名用户的用户名。
		taskClaimName: newTask(tenantA, "claim-name", dupUsername, "", common.ProcessTaskStatusAssigned),
		// 认领态：assignee 是租户 B 操作人的用户 ID（显式指向）。
		taskClaimID: newTask(tenantA, "claim-id", strconv.Itoa(dupB.ID), "", common.ProcessTaskStatusAssigned),
		// 未认领：只有 candidateUsers 命中同名用户名。
		taskCandidate: newTask(tenantA, "candidate", "", dupUsername, common.ProcessTaskStatusCreated),
		// 认领态：assignee 是租户 B 独有的用户名，租户 A 内无同名用户。
		taskSolo: newTask(tenantA, "solo", soloUsername, "", common.ProcessTaskStatusAssigned),
	}
}

// actorCtx 构造服务层看到的请求上下文：请求租户 + 操作人。
func (f *actorUsernameFixture) actorCtx(tenantID, userID int) context.Context {
	ctx := context.WithValue(context.Background(), bpmn.BPMNUserIDContextKey, userID)
	if tenantID > 0 {
		ctx = context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
	}
	return ctx
}

func requireForbidden(t *testing.T, err error, reason string) {
	t.Helper()
	require.Error(t, err, reason)
	var businessErr *common.BusinessError
	require.True(t, errors.As(err, &businessErr), "%s（必须是可映射 403 的业务错误，不得退化成 500；实际 err=%v）", reason, err)
	require.Equal(t, common.ForbiddenErrorCode, businessErr.Code, reason)
}

func actorUsernameContract(t *testing.T, client *ent.Client) {
	t.Run("跨租户同名用户名不得顶替认领人", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.dupB.ID), f.client, f.taskClaimName)
		requireForbidden(t, err, "任务租户内存在同名用户时，跨租户操作人不得凭用户名顶替认领人")
	})

	t.Run("跨租户同名用户名不得顶替候选人", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.dupB.ID), f.client, f.taskCandidate)
		requireForbidden(t, err, "candidateUsers 同样不得被跨租户同名用户顶替")
	})

	t.Run("跨租户同名用户名不得完成任务", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.CompleteTask(
			f.actorCtx(f.tenantA.ID, f.dupB.ID), f.taskClaimName.TaskID, map[string]interface{}{})
		requireForbidden(t, err, "CompleteTask 必须在校验处理人归属时拒绝跨租户同名顶替")

		reloaded, err := client.ProcessTask.Get(context.Background(), f.taskClaimName.ID)
		require.NoError(t, err)
		require.Equal(t, common.ProcessTaskStatusAssigned, reloaded.Status, "被拒绝的完成请求不得改变任务状态")
	})

	t.Run("租户内无同名时跨租户用户名指派仍然放行", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.soloB.ID), f.client, f.taskSolo)
		require.NoError(t, err, "任务租户内无同名用户时，MSP 委托用户名指派不得回归")
	})

	t.Run("按用户ID指派不受同名影响", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.dupB.ID), f.client, f.taskClaimID)
		require.NoError(t, err, "用户 ID 是显式指向，跨租户同名不得连带拒绝")
	})

	t.Run("同租户用户名匹配仍然放行", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.dupA.ID), f.client, f.taskClaimName)
		require.NoError(t, err, "同租户内用户名唯一，匹配必须继续放行")
	})

	t.Run("同租户非处理人仍然拒绝", func(t *testing.T) {
		f := seedActorUsernameFixture(t, client)

		err := f.engine.authorizeTaskActorWithClient(
			f.actorCtx(f.tenantA.ID, f.otherA.ID), f.client, f.taskClaimName)
		requireForbidden(t, err, "收紧不得把非处理人一起放行")
	})
}

func TestTaskActorUsernameCollision_SQLite(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_actor_username?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	actorUsernameContract(t, client)
}

// actorUsernameTestDBPrefix 是本守卫的库名前缀护栏。
//
// 为什么必须校验库名：DSN 一旦拼错（例如误指向生产库），本守卫会
// `client.Schema.Create(ctx)` **建表**并写入夹具数据——对生产库是破坏性操作。
// 与 ci_ticket_link_tenant_postgres_test.go 的 ciLinkTestDBPrefix 同一约定：
// 不满足前缀就 fail-closed 报错，而不是继续跑。
const actorUsernameTestDBPrefix = "itsm_init_test_actor_username"

// validateActorUsernameTestDatabase 校验 DSN 指向的库名满足护栏。
//
// 判据：库名必须以 itsm_init_test_actor_username 开头——前缀本身（恰好相等）
// 也接受，因为 CI 与本地都用这一个库名；护栏拦的是「完全不同的库」
// （生产库、其它守卫的库）。
func validateActorUsernameTestDatabase(dsn string) error {
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	if !strings.HasPrefix(name, actorUsernameTestDBPrefix) {
		return errors.New("this regression requires a database named " + actorUsernameTestDBPrefix + "...")
	}
	return nil
}

func openActorUsernamePGClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_BPMN_ACTOR_USERNAME_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_ACTOR_USERNAME_DSN not set; skipping real PostgreSQL actor username test")
	}
	require.NoError(t, validateActorUsernameTestDatabase(dsn),
		"DSN 指向的库不满足 %s 前缀护栏——拒绝连接（守卫会建表写入，配错会破坏目标库）",
		actorUsernameTestDBPrefix)
	ctx := context.Background()

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx), "client.Schema.Create on PostgreSQL")
	return client
}

func TestTaskActorUsernameCollision_Postgres(t *testing.T) {
	actorUsernameContract(t, openActorUsernamePGClient(t))
}
