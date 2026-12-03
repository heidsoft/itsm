package service

import (
	"context"
	"testing"
	"time"

	"itsm-backend/domain/provisioning"
	"itsm-backend/ent"
	"itsm-backend/service/bpmn"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 事务自锁回归锁：连接池只有 1 条连接时，事务内不得再向池里要第二条。
//
// 根因（2026-12-03 实测）：ResolveTaskManually 先 `s.client.Tx(ctx)` 拿住唯一
// 连接，随后调用 assertServiceRequestDeliverable —— 它内部走 `s.client` 查
// service_requests，于是「持连接等连接」。池=1 时永久阻塞（没有超时、没有错误，
// 只有挂住）；池=25 时 25 个并发人工判定即可把整条交付链路占死。
//
// 与 service_request 仓储 Create 的唯一约束回查是同一类缺陷：判据不是「慢」，
// 而是「事务作用域内出现非 tx 句柄」。
//
// 该用例把池压到 1，让竞态变成确定性顺序：只要有人再要一条连接，就一定超时。
// 反向验证：把 assertServiceRequestDeliverable 的第一个参数换回 s.client，
// 本用例 10s 超时失败。
func TestResolveTaskManually_DoesNotSelfLockWithSingleConnection(t *testing.T) {
	client, ctx, tenantID, requesterID := newPoolLimitedRecoveryFixture(t)

	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	_, task := seedProvisioningTask(t, client, ctx, tenantID, requesterID,
		provisioning.TaskFailed, 1, nil, nil)

	type result struct {
		task *ent.ProvisioningTask
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resolved, err := svc.ResolveTaskManually(ctx, task.ID, tenantID, requesterID,
			"delivered", "资源已在平台外核实创建")
		done <- result{task: resolved, err: err}
	}()

	select {
	case got := <-done:
		require.NoError(t, got.err, "单连接池下人工判定必须正常完成")
		require.NotNil(t, got.task)
		require.Equal(t, string(provisioning.TaskSucceeded), got.task.Status)
	case <-time.After(10 * time.Second):
		t.Fatalf("单连接池下人工判定 10s 未返回：事务内又向池里要了第二条连接（自锁）")
	}
}

// 同一类自锁在「事务内调用授权」上的回归锁：ReassignTask 在事务里调用
// AuthorizeTaskAccess，后者要读 user / candidate 表。若仍走 s.client，
// 单连接池下必然挂住。
func TestReassignTask_DoesNotSelfLockWithSingleConnection(t *testing.T) {
	client, ctx, tenantID, requesterID := newPoolLimitedRecoveryFixture(t)

	requester, err := client.User.Get(ctx, requesterID)
	require.NoError(t, err)

	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar())
	ts := engine.TaskService()

	// ProcessTask 对 definition / instance 有外键，必须先把链路建全。
	deployment, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-SELFLOCK").SetDeploymentName("SelfLock Deploy").
		SetIsActive(true).SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	def, err := client.ProcessDefinition.Create().
		SetKey("selflock_test").SetName("自锁回归").SetVersion("1").
		SetIsLatest(true).SetIsActive(true).SetBpmnXML([]byte("<bpmn/>")).
		SetDeploymentID(deployment.ID).SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-SELFLOCK-1").
		SetProcessDefinitionKey(def.Key).SetProcessDefinitionID(def.ID).
		SetStatus("running").
		SetVariables(map[string]interface{}{"business_type": "change", "business_id": "1"}).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	// 任务已有 assignee（操作人自己）才会走 AuthorizeTaskAccess 分支。
	_, err = client.ProcessTask.Create().
		SetTaskID("SELFLOCK-REASSIGN").
		SetTaskDefinitionKey("ApprovalTask").
		SetTaskName("审批").
		SetProcessDefinitionKey(def.Key).
		SetProcessInstanceID(instance.ID).
		SetStatus("assigned").
		SetAssignee(requester.Username).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	newAssignee, err := client.User.Create().
		SetUsername("selflock-assignee").
		SetEmail("selflock-assignee@example.com").
		SetName("Assignee").
		SetPasswordHash("hash").
		SetRole("agent").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	actorCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
	actorCtx = context.WithValue(actorCtx, bpmn.BPMNUserIDContextKey, requesterID)

	done := make(chan error, 1)
	go func() {
		done <- ts.ReassignTask(actorCtx, "SELFLOCK-REASSIGN", newAssignee.ID, "单连接池自锁回归")
	}()

	select {
	case err := <-done:
		require.NoError(t, err, "单连接池下重新分配必须正常完成")
	case <-time.After(10 * time.Second):
		t.Fatalf("单连接池下重新分配 10s 未返回：事务内又向池里要了第二条连接（自锁）")
	}
}

// newPoolLimitedRecoveryFixture 与 newRecoveryFixture 同构，但把底层 *sql.DB
// 压到 1 条连接后再建 schema 与种子数据。
//
// 为什么不复用 enttest.Open：它把 *sql.DB 藏在 ent 驱动里，Client 上没有
// 导出的 Driver() 访问器；自建驱动才能拿到 DB() 并 SetMaxOpenConns。
func newPoolLimitedRecoveryFixture(t *testing.T) (*ent.Client, context.Context, int, int) {
	t.Helper()
	dsn := "file:provisioning_tx_scope_" + t.Name() + "?mode=memory&cache=shared&_fk=1"
	drv, err := entsql.Open(dialect.SQLite, dsn)
	require.NoError(t, err)
	db := drv.DB()
	// 自锁的充分条件：池里只有一条连接。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx), "建 schema 失败")
	tenantID, requesterID := seedProvisioningPrerequisites(t, ctx, client)
	return client, ctx, tenantID, requesterID
}
