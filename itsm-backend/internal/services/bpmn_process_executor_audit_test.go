package service

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processauditlog"
	"itsm-backend/ent/processtask"
	"itsm-backend/service/bpmn"
)

const auditBPMNStartEndOnly = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL">
  <bpmn:process id="audit_start_end" name="Audit Start End Only" isExecutable="true">
    <bpmn:startEvent id="start" name="开始"/>
    <bpmn:endEvent id="end" name="结束"/>
    <bpmn:sequenceFlow id="flow1" sourceRef="start" targetRef="end"/>
  </bpmn:process>
</bpmn:definitions>`

const auditBPMNUserTaskFlow = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL">
  <bpmn:process id="audit_complete" name="Audit Complete Task" isExecutable="true">
    <bpmn:startEvent id="start" name="开始"/>
    <bpmn:userTask id="task_review" name="复核"/>
    <bpmn:endEvent id="end" name="结束"/>
    <bpmn:sequenceFlow id="flow1" sourceRef="start" targetRef="task_review"/>
    <bpmn:sequenceFlow id="flow2" sourceRef="task_review" targetRef="end"/>
  </bpmn:process>
</bpmn:definitions>`

func newAuditTestClient(t *testing.T, name string) *ent.Client {
	t.Helper()
	dsn := "file:" + name + "?mode=memory&cache=shared&_fk=1"
	client := enttest.Open(t, dialect.SQLite, dsn)
	t.Cleanup(func() { client.Close() })
	return client
}

func createAuditTenant(t *testing.T, client *ent.Client, suffix string) int {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName("Audit Tenant " + suffix).
		SetCode("audit-" + suffix).
		SetDomain("audit-" + suffix + ".example.com").
		SetStatus("active").
		Save(context.Background())
	require.NoError(t, err)
	return tenant.ID
}

func createAuditUser(t *testing.T, client *ent.Client, tenantID int, username, displayName string) int {
	t.Helper()
	userEntity, err := client.User.Create().
		SetUsername(username).
		SetEmail(username + "@example.com").
		SetName(displayName).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return userEntity.ID
}

func deployAuditProcess(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, key, xml string) int {
	t.Helper()
	deployment, err := client.ProcessDeployment.Create().
		SetDeploymentID("deploy-audit-" + key).
		SetDeploymentName("Audit Deployment " + key).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	def, err := client.ProcessDefinition.Create().
		SetKey(key).
		SetName("Audit Process " + key).
		SetVersion("1.0").
		SetBpmnXML([]byte(xml)).
		SetIsActive(true).
		SetIsLatest(true).
		SetDeploymentID(deployment.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return def.ID
}

// TestStartProcess_AuditUserContextPropagated 验证：StartProcess 通过 typed
// BPMNUserIDContextKey 注入的 actor，最终写进 process_audit_logs 的 user_id 与
// user_name 字段。executor 只认这个 typed key；换成 ctx.Value("user").(*ent.User)
// 取不到 actor，这两列会恒为 0 与空，前端审计列「操作人/受理人」就是空白。
func TestStartProcess_AuditUserContextPropagated(t *testing.T) {
	client := newAuditTestClient(t, "audit_start_process")
	logger := zaptest.NewLogger(t).Sugar()

	tenantID := createAuditTenant(t, client, "sp")
	actorID := createAuditUser(t, client, tenantID, "actor-sp", "审计启动人")

	deployAuditProcess(t, context.Background(), client, tenantID, "audit_start_end", auditBPMNStartEndOnly)
	engine := NewCustomProcessEngine(client, logger).(*CustomProcessEngine)

	ctx := context.WithValue(context.Background(), bpmn.BPMNTenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, bpmn.BPMNUserIDContextKey, actorID)

	instance, err := engine.StartProcess(ctx, "audit_start_end", "BK-AUDIT-SP-001", nil)
	require.NoError(t, err)
	require.NotNil(t, instance)

	logs, err := client.ProcessAuditLog.Query().
		Where(
			processauditlog.ProcessInstanceID(instance.ID),
			processauditlog.ActionEQ("started"),
		).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, logs, 1, "启动流程应当只产出一条 started 审计")

	log := logs[0]
	assert.Equal(t, actorID, log.UserID, "audit log.UserID 必须取自 typed context")
	assert.Equal(t, "审计启动人", log.UserName, "audit log.UserName 必须由事务内 User.Get 解析")
	assert.NotEmpty(t, strings.TrimSpace(log.UserName), "user_name 不应为空字符串")
}

// TestCompleteTask_AuditUserContextPropagated 验证 CompleteTask 路径同样把
// typed context 里的 actor 写入 process_audit_logs 的 completed 行。
func TestCompleteTask_AuditUserContextPropagated(t *testing.T) {
	client := newAuditTestClient(t, "audit_complete_task")
	logger := zaptest.NewLogger(t).Sugar()

	tenantID := createAuditTenant(t, client, "ct")
	actorID := createAuditUser(t, client, tenantID, "actor-ct", "审计完成任务人")

	deployAuditProcess(t, context.Background(), client, tenantID, "audit_complete", auditBPMNUserTaskFlow)
	engine := NewCustomProcessEngine(client, logger).(*CustomProcessEngine)

	ctx := context.WithValue(context.Background(), bpmn.BPMNTenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, bpmn.BPMNUserIDContextKey, actorID)

	instance, err := engine.StartProcess(ctx, "audit_complete", "BK-AUDIT-CT-001", nil)
	require.NoError(t, err)

	tasks, err := client.ProcessTask.Query().
		Where(processtask.TenantID(tenantID)).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, tasks, 1, "启动后应创建一个 user task")

	// 让 actorID 成为 task 的 assignee，否则 authorizeTaskActor 会以
	// "当前用户不是该任务的审批人或候选人" 拦截，错误会盖过我们要验证的 bug。
	_, err = client.ProcessTask.UpdateOneID(tasks[0].ID).
		SetAssignee(strconv.Itoa(actorID)).
		Save(context.Background())
	require.NoError(t, err)

	err = engine.CompleteTask(ctx, tasks[0].TaskID, map[string]interface{}{
		"approvalAction": "approve",
		"approvalResult": "approved",
	})
	require.NoError(t, err)

	completed, err := client.ProcessAuditLog.Query().
		Where(
			processauditlog.ProcessInstanceID(instance.ID),
			processauditlog.ActionEQ("completed"),
		).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, completed, 1, "完成任务应产出一条 completed 审计")

	log := completed[0]
	assert.Equal(t, actorID, log.UserID, "audit log.UserID 必须取自 typed context")
	assert.Equal(t, "审计完成任务人", log.UserName, "audit log.UserName 必须由事务内 User.Get 解析")
	assert.NotEmpty(t, strings.TrimSpace(log.UserName), "user_name 不应为空字符串")
}

// createAuditCrossTenantInstance 在 tenantID 下建一条可直接引用的流程实例。
func createAuditCrossTenantInstance(t *testing.T, client *ent.Client, tenantID int, key string) *ent.ProcessInstance {
	t.Helper()
	defID := deployAuditProcess(t, context.Background(), client, tenantID, key, auditBPMNUserTaskFlow)
	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-" + key).
		SetProcessDefinitionKey(key).
		SetProcessDefinitionID(defID).
		SetStatus("running").
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return instance
}

// createAuditCrossTenantTask 建一条属于 taskTenant、但 process_instance_id 指向
// 另一租户实例（或不存在实例）的任务。process_instance_id 是无 FK edge 的普通
// 整数字段，历史导入 / 跨租户主键复用都可能留下这种悬空引用。
func createAuditCrossTenantTask(t *testing.T, client *ent.Client, taskTenant int, instanceID int, taskID string) *ent.ProcessTask {
	t.Helper()
	task, err := client.ProcessTask.Create().
		SetTaskID(taskID).
		SetProcessInstanceID(instanceID).
		SetProcessDefinitionKey("audit_cross_tenant").
		SetTaskDefinitionKey("task_review").
		SetTaskName("复核").
		SetTenantID(taskTenant).
		SetStatus("assigned").
		Save(context.Background())
	require.NoError(t, err)
	return task
}

// QA-0337: 任务级审计的 TenantID 必须由已校验归属的任务提供，不能从无租户
// 谓词的 ProcessInstance.Get 结果反推。否则 A 租户的任务指向 B 租户实例时，
// 操作人姓名/候选人/变量会写进 B 租户的审计流（跨租户审计污染）。
func TestBPMNAuditTaskClaimsUseTaskTenantWithCrossTenantInstance(t *testing.T) {
	client := newAuditTestClient(t, "audit_tenant_claim")
	logger := zaptest.NewLogger(t).Sugar()
	tenantA := createAuditTenant(t, client, "claim-a")
	tenantB := createAuditTenant(t, client, "claim-b")
	actorA := createAuditUser(t, client, tenantA, "actor-claim", "A租户操作人")
	instanceB := createAuditCrossTenantInstance(t, client, tenantB, "audit_claim_b")
	taskA := createAuditCrossTenantTask(t, client, tenantA, instanceB.ID, "TASK-AUDIT-CLAIM-X")

	svc := NewBPMNAuditService(client, logger)
	require.NoError(t, svc.RecordTaskClaimed(context.Background(), taskA, actorA, "A租户操作人"))

	logs, err := client.ProcessAuditLog.Query().
		Where(processauditlog.ActionEQ(AuditActionTaskClaimed)).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, logs, 1, "认领应产出一条审计")
	assert.Equal(t, tenantA, logs[0].TenantID, "审计归属必须取任务租户，不能被跨租户实例带偏")
	assert.Equal(t, "A租户操作人", logs[0].UserName)
}

// 分派审计同样是任务级写入：指向他租实例时不得把他租身份写进对方审计流。
// （若实例行真的不存在，旧实现还会把 TenantID 写成 0，修复后统一取任务租户。）
func TestBPMNAuditTaskAssignUsesTaskTenantWithCrossTenantInstance(t *testing.T) {
	client := newAuditTestClient(t, "audit_tenant_assign")
	logger := zaptest.NewLogger(t).Sugar()
	tenantA := createAuditTenant(t, client, "assign-a")
	tenantB := createAuditTenant(t, client, "assign-b")
	actorA := createAuditUser(t, client, tenantA, "actor-assign", "A租户分派人")
	instanceB := createAuditCrossTenantInstance(t, client, tenantB, "audit_assign_b")
	taskA := createAuditCrossTenantTask(t, client, tenantA, instanceB.ID, "TASK-AUDIT-ASSIGN-X")

	svc := NewBPMNAuditService(client, logger)
	require.NoError(t, svc.RecordTaskAssigned(context.Background(), taskA, nil, actorA, "A租户分派人"))

	logs, err := client.ProcessAuditLog.Query().
		Where(processauditlog.ActionEQ(AuditActionTaskAssigned)).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, logs, 1, "分派应产出一条审计")
	assert.Equal(t, tenantA, logs[0].TenantID, "分派审计归属必须取任务租户")
}

// RecordTaskCompletedWithClient 是任务完成事务内的审计写入路径，同样不得
// 借无租户谓词的实例查询决定审计归属。
func TestBPMNAuditTaskCompletedUsesTaskTenantWithCrossTenantInstance(t *testing.T) {
	client := newAuditTestClient(t, "audit_tenant_complete")
	logger := zaptest.NewLogger(t).Sugar()
	tenantA := createAuditTenant(t, client, "complete-a")
	tenantB := createAuditTenant(t, client, "complete-b")
	actorA := createAuditUser(t, client, tenantA, "actor-complete", "A租户完成人")
	instanceB := createAuditCrossTenantInstance(t, client, tenantB, "audit_complete_b")
	taskA := createAuditCrossTenantTask(t, client, tenantA, instanceB.ID, "TASK-AUDIT-COMPLETE-X")

	svc := NewBPMNAuditService(client, logger)
	require.NoError(t, svc.RecordTaskCompletedWithClient(context.Background(), client, taskA,
		actorA, "A租户完成人", nil, map[string]interface{}{"approvalResult": "approved"}))

	logs, err := client.ProcessAuditLog.Query().
		Where(processauditlog.ActionEQ(AuditActionTaskCompleted)).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, logs, 1, "完成任务应产出一条审计")
	assert.Equal(t, tenantA, logs[0].TenantID, "完成审计归属必须取任务租户")
}

// 正控制：任务与实例同租户时，除 TenantID 外实例键仍正常回填，避免「一律
// 置空实例信息」的假修复。
func TestBPMNAuditTaskTenantNormalInstanceStillEnriched(t *testing.T) {
	client := newAuditTestClient(t, "audit_tenant_normal")
	logger := zaptest.NewLogger(t).Sugar()
	tenantA := createAuditTenant(t, client, "normal-a")
	actorA := createAuditUser(t, client, tenantA, "actor-normal", "A租户正常操作人")
	instanceA := createAuditCrossTenantInstance(t, client, tenantA, "audit_normal_a")
	taskA := createAuditCrossTenantTask(t, client, tenantA, instanceA.ID, "TASK-AUDIT-NORMAL-X")

	svc := NewBPMNAuditService(client, logger)
	require.NoError(t, svc.RecordTaskClaimed(context.Background(), taskA, actorA, "A租户正常操作人"))

	logs, err := client.ProcessAuditLog.Query().
		Where(processauditlog.ActionEQ(AuditActionTaskClaimed)).
		All(context.Background())
	require.NoError(t, err)
	require.Len(t, logs, 1)
	assert.Equal(t, tenantA, logs[0].TenantID)
	assert.Equal(t, instanceA.ProcessInstanceID, logs[0].ProcessInstanceKey, "同租户实例仍需回填业务键")
	assert.Equal(t, instanceA.ProcessDefinitionID, logs[0].ProcessDefinitionID)
}
