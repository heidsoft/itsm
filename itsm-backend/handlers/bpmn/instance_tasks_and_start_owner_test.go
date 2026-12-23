package bpmn

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"itsm-backend/common"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 2026-12-05 工作流域实测回归锁（W6）+ QA-0405（P0 职责分离）：
// 手动「发起流程」创建实例时必须把发起人写进 triggered_by；
// 但未声明 taskPurpose 的审批节点（Task_Approve）不得把发起人写成自己的审批人，
// 须留待指派（业务侧按候选池/审批计划补人），避免提交人自批。
func TestStartProcess_AssignsFirstTaskToStarter(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_start_triggered_by?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	// 认证上下文 user_id = 7（newTaskActorTestRouter 固定注入）。
	r := newTaskActorTestRouter(t, client, 7)
	seedStartableDefinition(t, client, "start-owner", instanceStartWireBPMN)

	status, env := doInstanceAction(t, r, http.MethodPost, "/api/v1/bpmn/process-instances",
		`{"processDefinitionKey":"start-owner","businessKey":"wf-owner"}`, "1")
	require.Equal(t, http.StatusOK, status, "%v", env)
	data, ok := env["data"].(map[string]interface{})
	require.True(t, ok, "%v", env)
	key, _ := data["instanceId"].(string)
	require.NotEmpty(t, key)

	instance := client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(key)).OnlyX(ctx)
	assert.EqualValues(t, 7, instance.Variables["triggered_by"],
		"起流必须写入 triggered_by=发起人")

	tasks := client.ProcessTask.Query().
		Where(processtask.ProcessInstanceID(instance.ID)).AllX(ctx)
	require.Len(t, tasks, 1, "首个用户任务必须创建")
	assert.Empty(t, tasks[0].Assignee,
		"QA-0405：未声明用途的审批节点不得回落给发起人自批")
	assert.Equal(t, "unassigned", tasks[0].TaskVariables["assignmentState"])
	assert.Equal(t, "no_approver_available", tasks[0].TaskVariables["assignmentReason"])
}

// 「试运行此版本」必须真正钉住版本：请求带 processVersion 时，实例必须指向
// 该版本定义，不能被 active+latest 选版静默覆盖成另一个版本。
func TestStartProcess_HonorsRequestedVersion(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_start_version?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	r := newTaskActorTestRouter(t, client, 7)

	// v1 停在用户任务；v2 启动即完成，且设为 latest。若版本参数被忽略，
	// 实例会落到 v2 并直接 completed，两个断言都能发现。
	v1 := seedStartableDefinition(t, client, "start-version", instanceStartWireBPMN)
	v2Deployment, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-start-version-2").SetDeploymentName("start-version-v2").
		SetIsActive(true).SetTenantID(1).Save(ctx)
	require.NoError(t, err)
	v2, err := client.ProcessDefinition.Create().
		SetKey("start-version").SetName("start-version").SetVersion("2").
		SetIsLatest(true).SetIsActive(true).SetBpmnXML([]byte(instanceAutoWireBPMN)).
		SetDeploymentID(v2Deployment.ID).SetTenantID(1).Save(ctx)
	require.NoError(t, err)
	client.ProcessDefinition.UpdateOneID(v1.ID).SetIsLatest(false).ExecX(ctx)

	status, env := doInstanceAction(t, r, http.MethodPost, "/api/v1/bpmn/process-instances",
		`{"processDefinitionKey":"start-version","processVersion":"1","businessKey":"wf-ver"}`, "1")
	require.Equal(t, http.StatusOK, status, "%v", env)
	key, _ := env["data"].(map[string]interface{})["instanceId"].(string)
	require.NotEmpty(t, key)

	instance := client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(key)).OnlyX(ctx)
	assert.Equal(t, v1.ID, instance.ProcessDefinitionID,
		"实例必须指向请求的 v1，而不是 active+latest 的 v2")
	assert.NotEqual(t, v2.ID, instance.ProcessDefinitionID)
	assert.Equal(t, "running", instance.Status, "v1 停在用户任务，不应启动即完成")
}

func TestStartProcess_AuthenticatedStarterIsImmutable(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_start_triggered_by_explicit?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	r := newTaskActorTestRouter(t, client, 7)
	seedStartableDefinition(t, client, "start-owner-explicit", instanceStartWireBPMN)

	status, env := doInstanceAction(t, r, http.MethodPost, "/api/v1/bpmn/process-instances",
		`{"processDefinitionKey":"start-owner-explicit","businessKey":"wf-explicit","variables":{"triggered_by":42,"requester_id":42,"note":"ok"}}`, "1")
	require.Equal(t, http.StatusOK, status, "%v", env)
	data := env["data"].(map[string]interface{})
	key, _ := data["instanceId"].(string)

	instance := client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(key)).OnlyX(ctx)
	assert.EqualValues(t, 0, env["code"])
	assert.EqualValues(t, 7, instance.Variables["triggered_by"])
	assert.EqualValues(t, 7, instance.Variables["requester_id"])
	assert.Equal(t, "ok", instance.Variables["note"])
	task := client.ProcessTask.Query().Where(processtask.ProcessInstanceID(instance.ID)).OnlyX(ctx)
	require.Empty(t, task.Assignee, "QA-0405：审批节点不得回落给发起人，且不可变变量不得被伪造")
	for _, path := range []string{"/process-instances/" + key + "/variables", "/tasks/" + task.TaskID + "/variables", "/tasks/" + task.TaskID + "/complete"} {
		for _, field := range []string{"triggered_by", "requester_id"} {
			status, env = doInstanceAction(t, r, http.MethodPut, "/api/v1/bpmn"+path, `{"variables":{"`+field+`":42,"note":"changed"}}`, "1")
			require.Equal(t, http.StatusBadRequest, status, "%s %v", path, env)
			assert.EqualValues(t, common.BadRequestCode, env["code"])
			assert.Nil(t, env["data"])
		}
	}
	assert.Equal(t, instance.Variables, reloadInstance(t, client, instance.ID).Variables)
	saved := client.ProcessTask.GetX(ctx, task.ID)
	assert.Equal(t, task.Status, saved.Status)
	assert.Equal(t, task.TaskVariables, saved.TaskVariables)
}

// W5 回归锁：实例详情「节点任务」端点必须返回该实例的全部任务
// （含已完成/已取消），而不是按当前用户过滤的「我的任务」。
// 旧实现（/bpmn/tasks?processInstanceKey=）对非受理人恒返回空，
// 与「执行历史」自相矛盾。
func TestListInstanceTasks_ReturnsAllTasksRegardlessOfAssignee(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_instance_tasks_all?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	// 认证身份是 7，但任务受理人是 42：验证读面不按当前用户过滤。
	r := newTaskActorTestRouter(t, client, 7)
	seedStartableDefinition(t, client, "instance-tasks", instanceStartWireBPMN)

	status, env := doInstanceAction(t, r, http.MethodPost, "/api/v1/bpmn/process-instances",
		`{"processDefinitionKey":"instance-tasks","businessKey":"wf-tasks","variables":{"assignee_id":42}}`, "1")
	require.Equal(t, http.StatusOK, status, "%v", env)
	key, _ := env["data"].(map[string]interface{})["instanceId"].(string)
	require.NotEmpty(t, key)

	// 另一租户（tenant=2）读同一实例键：必须为空，不越权。
	status, env = doInstanceAction(t, r, http.MethodGet,
		"/api/v1/bpmn/process-instances/"+key+"/tasks", "", "2")
	require.Equal(t, http.StatusOK, status, "%v", env)
	items, _ := env["data"].(map[string]interface{})["items"].([]interface{})
	assert.Empty(t, items, "跨租户读实例任务必须为空")

	status, env = doInstanceAction(t, r, http.MethodGet,
		"/api/v1/bpmn/process-instances/"+key+"/tasks", "", "1")
	require.Equal(t, http.StatusOK, status, "%v", env)
	items, _ = env["data"].(map[string]interface{})["items"].([]interface{})
	require.Len(t, items, 1, "实例任务端点必须返回该实例的全部节点任务（含非本人受理）")
	first := items[0].(map[string]interface{})
	assert.Equal(t, "Task_Approve", first["taskDefinitionKey"])
	assert.Equal(t, "42", first["assignee"], "受理人必须是显式派单的真实归属人，不是调用者")
	numeric := strconv.Itoa(client.ProcessInstance.Query().OnlyIDX(context.Background()))
	for _, tenant := range []string{"1", "2"} {
		status, env = doInstanceAction(t, r, http.MethodGet, "/api/v1/bpmn/process-instances/"+numeric+"/tasks?processInstanceKey=other", "", tenant)
		require.Equal(t, http.StatusOK, status)
		require.EqualValues(t, 0, env["code"])
		got := env["data"].(map[string]interface{})["items"].([]interface{})
		if tenant == "1" {
			require.Equal(t, items, got)
		} else {
			require.Empty(t, got)
		}
	}
}

func TestStartProcess_RequiresAuthenticatedActor(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_missing_starter?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	seedStartableDefinition(t, client, "missing-actor", instanceStartWireBPMN)
	status, env := doInstanceAction(t, newTaskActorTestRouter(t, client, 0), http.MethodPost, "/api/v1/bpmn/process-instances", `{"processDefinitionKey":"missing-actor","variables":{"triggered_by":42}}`, "1")
	require.Equal(t, http.StatusUnauthorized, status, "%v", env)
	assert.EqualValues(t, common.AuthFailedCode, env["code"])
	assert.Nil(t, env["data"])
	assert.Zero(t, client.ProcessInstance.Query().CountX(context.Background()))
}
