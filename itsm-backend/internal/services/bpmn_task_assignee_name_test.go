package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"

	"go.uber.org/zap/zaptest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestListUserTaskViews_ResolvesAssigneeName 验证「我的待办」视图把数字 assignee
// 解析成 BPMNTaskResponse.AssigneeName，而不是让审批中心渲染裸用户 ID。
func TestListUserTaskViews_ResolvesAssigneeName(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant, err := client.Tenant.Create().
		SetName("Assignee Tenant").SetCode("assignee-t").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	u, err := client.User.Create().
		SetUsername("zhangsan").SetEmail("zhangsan@example.com").SetName("张三").
		SetPasswordHash("x").SetRole("agent").SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	dep, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-AN").SetDeploymentName("an").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	def, err := client.ProcessDefinition.Create().
		SetKey("anDemo").SetName("an").SetBpmnXML([]byte("<x/>")).
		SetDeploymentID(dep.ID).SetTenantID(tenant.ID).SetIsActive(true).SetIsLatest(true).Save(ctx)
	require.NoError(t, err)
	inst, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-AN-1").SetProcessDefinitionKey("anDemo").
		SetProcessDefinitionID(def.ID).SetTenantID(tenant.ID).SetStatus("running").
		SetVariables(map[string]interface{}{}).SetStartTime(time.Now()).Save(ctx)
	require.NoError(t, err)

	_, err = client.ProcessTask.Create().
		SetTaskID("TASK-AN-1").SetProcessInstanceID(inst.ID).
		SetProcessDefinitionKey("anDemo").SetTaskDefinitionKey("UserTask_1").
		SetTaskName("审批").SetTaskType("user_task").SetStatus("created").
		SetAssignee(strconv.Itoa(u.ID)).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	svc := &bpmnTaskService{client: client, logger: logger}
	resp, total, err := svc.ListUserTaskViews(ctx, &ListUserTasksRequest{
		TenantID: tenant.ID,
		AllTasks: true,
	})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, resp, 1)
	assert.Equal(t, strconv.Itoa(u.ID), resp[0].Assignee)
	assert.Equal(t, "张三", resp[0].AssigneeName, "负责人应解析为显示名而非裸 ID")
}

// TestListUserTaskViews_AssigneeName_NoCrossTenantLeak 验证「我的待办」视图的
// assignee 身份富化被限定在请求租户内。process_task.assignee 存的是无租户约束的
// 字符串用户 ID；历史跨租脏引用/主键复用可让本租任务的 assignee 指向他租用户 ID。
// 修复前 ListUserTaskViews 用裸 user.IDIn 反查，会把该他租用户的姓名/用户名回填到
// AssigneeName 并以 API 200 暴露；修复后必须查不到就留空，绝不能回退到裸主键查询。
func TestListUserTaskViews_AssigneeName_NoCrossTenantLeak(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	// 租户 A（请求方）与租户 B（被引用方）
	tenantA, err := client.Tenant.Create().
		SetName("Tenant A").SetCode("tenant-a").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().
		SetName("Tenant B").SetCode("tenant-b").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	// 他租用户 B：带可识别的姓名/用户名，泄漏时会体现在 AssigneeName 上。
	strangerB, err := client.User.Create().
		SetUsername("stranger_b").SetEmail("stranger_b@example.com").SetName("Stranger-B-LEAK").
		SetPasswordHash("x").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).Save(ctx)
	require.NoError(t, err)

	// 本租用户 A：作为正控制，证明修复后本租富化仍正常。
	ownerA, err := client.User.Create().
		SetUsername("owner_a").SetEmail("owner_a@example.com").SetName("Owner-A-OK").
		SetPasswordHash("x").SetRole("agent").SetActive(true).SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	depA, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-XAN").SetDeploymentName("xan").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	defA, err := client.ProcessDefinition.Create().
		SetKey("xanDemo").SetName("xan").SetBpmnXML([]byte("<x/>")).
		SetDeploymentID(depA.ID).SetTenantID(tenantA.ID).SetIsActive(true).SetIsLatest(true).Save(ctx)
	require.NoError(t, err)

	// 两条本租任务：一条 assignee 指向他租用户 B（脏引用），一条指向本租用户 A。
	instLeak, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-XAN-LEAK").SetProcessDefinitionKey("xanDemo").
		SetProcessDefinitionID(defA.ID).SetTenantID(tenantA.ID).SetStatus("running").
		SetVariables(map[string]interface{}{}).SetStartTime(time.Now()).Save(ctx)
	require.NoError(t, err)
	_, err = client.ProcessTask.Create().
		SetTaskID("TASK-XAN-LEAK").SetProcessInstanceID(instLeak.ID).
		SetProcessDefinitionKey("xanDemo").SetTaskDefinitionKey("UserTask_1").
		SetTaskName("审批").SetTaskType("user_task").SetStatus("created").
		SetAssignee(strconv.Itoa(strangerB.ID)).SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	instOK, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-XAN-OK").SetProcessDefinitionKey("xanDemo").
		SetProcessDefinitionID(defA.ID).SetTenantID(tenantA.ID).SetStatus("running").
		SetVariables(map[string]interface{}{}).SetStartTime(time.Now()).Save(ctx)
	require.NoError(t, err)
	_, err = client.ProcessTask.Create().
		SetTaskID("TASK-XAN-OK").SetProcessInstanceID(instOK.ID).
		SetProcessDefinitionKey("xanDemo").SetTaskDefinitionKey("UserTask_1").
		SetTaskName("审批").SetTaskType("user_task").SetStatus("created").
		SetAssignee(strconv.Itoa(ownerA.ID)).SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	svc := &bpmnTaskService{client: client, logger: logger}
	resp, total, err := svc.ListUserTaskViews(ctx, &ListUserTasksRequest{
		TenantID: tenantA.ID,
		AllTasks: true,
	})
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Len(t, resp, 2)

	byAssignee := make(map[string]string, len(resp))
	for _, r := range resp {
		byAssignee[r.Assignee] = r.AssigneeName
	}

	// 核心断言：他租用户身份绝不能出现在响应里（姓名与用户名双断言）。
	leakName := byAssignee[strconv.Itoa(strangerB.ID)]
	assert.NotEqual(t, "Stranger-B-LEAK", leakName, "不得回显他租用户姓名")
	assert.NotEqual(t, "stranger_b", leakName, "不得回显他租用户名")
	assert.Empty(t, leakName, "跨租 assignee 查不到时应留空，不得回退裸主键查询")

	// 正控制：本租用户的显示名仍应正常解析。
	assert.Equal(t, "Owner-A-OK", byAssignee[strconv.Itoa(ownerA.ID)], "本租 assignee 富化应正常")
}
