package bpmn

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processauditlog"
	service "itsm-backend/internal/services"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 任务领取（claim）必须留下可追溯的审计事实。
//
// 不变量 I-CLAIM-AUDIT：任务「实际责任人」从空到某人（或从某人换到另一人）的每一次
// 真实变更，必须且只能产生一条审计事实，包含 action、前后责任人、操作人、租户与
// 节点定位；幂等重复领取不得产生第二条事实；被拒绝的领取不得留下任何事实。
//
// 缺陷形态（修复前，真实主干 fe3aea5ce 的隔离生产栈实测）：
// PUT /api/v1/bpmn/tasks/:id/claim 走 WorkflowHandler.ClaimTask →
// TaskService().ClaimTaskByID → claimTask，事务里只改了
// process_tasks.assignee/status/assigned_time，**没有写 process_audit_logs**。
//
//	http=200 {"code":0,"message":"任务认领成功"}
//	process_tasks: status=assigned assignee=1 assigned_time=2027-01-02 08:48:08
//	process_audit_logs where action='claimed' → 0 行
//	该实例审计流仅 "started x1"
//
// 影响：审批中心「领取」按钮（WorkflowApi.claimMyTask）成功之后，实例详情
// 「执行历史」（/bpmn/monitoring/instances/:instanceId/timeline，数据源就是
// process_audit_logs）里看不到任何「谁在何时领取」的事实；同一业务动作的四条
// 写路径审计不对称——reassign 写审计、delegate 写决策行、complete 写审计，
// 唯独最高频的 claim 什么都没有。
//
// 同时锁住假绿：BPMNAuditService.RecordTaskClaimed 与 AuditActionTaskClaimed
// 此前只被 bpmn_process_executor_audit_test.go 以 helper 直调方式覆盖，从未接线到
// 生产路径；本文件的断言全部走真实路由 + 真实引擎 + 真实数据库。

const claimAuditBPMNXML = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL"
                  id="Definitions_1" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="Process_Claim" isExecutable="true">
    <bpmn:startEvent id="Start_1" name="开始"/>
    <bpmn:userTask id="Task_Claim" name="审批"/>
    <bpmn:endEvent id="End_1" name="结束"/>
    <bpmn:sequenceFlow id="Flow_0" sourceRef="Start_1" targetRef="Task_Claim"/>
    <bpmn:sequenceFlow id="Flow_1" sourceRef="Task_Claim" targetRef="End_1"/>
  </bpmn:process>
</bpmn:definitions>`

type claimAuditFixture struct {
	router   *gin.Engine
	tenantID int
	userID   int
	otherID  int
	task     *ent.ProcessTask
	instance *ent.ProcessInstance
}

// newClaimAuditFixture 造「候选取自 BPMN candidateUsers、assignee 为空」的待认领任务。
// candidateUsers 写用户名（设计器静态候选人形态），领取方必须能凭 username 命中候选人。
func newClaimAuditFixture(t *testing.T, client *ent.Client, suffix string) *claimAuditFixture {
	t.Helper()
	ctx := context.Background()
	tenant := client.Tenant.Create().
		SetName("领取审计租户" + suffix).SetCode("claim_audit" + suffix).
		SetDomain("claim-audit" + suffix + ".test").SetStatus("active").
		SaveX(ctx)
	user := client.User.Create().
		SetUsername("claimant" + suffix).SetEmail("claimant" + suffix + "@test.com").
		SetName("领取人" + suffix).SetPasswordHash("hash").SetRole("agent").
		SetActive(true).SetTenantID(tenant.ID).
		SaveX(ctx)
	other := client.User.Create().
		SetUsername("other" + suffix).SetEmail("other" + suffix + "@test.com").
		SetName("他人" + suffix).SetPasswordHash("hash").SetRole("agent").
		SetActive(true).SetTenantID(tenant.ID).
		SaveX(ctx)

	deployment := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-CLAIM-" + suffix).SetDeploymentName("Claim Audit Deploy").
		SetDeploymentTime(time.Now()).SetDeployedBy("test").SetIsActive(true).
		SetTenantID(tenant.ID).
		SaveX(ctx)
	definition := client.ProcessDefinition.Create().
		SetKey("claim_audit_process").SetName("领取审计流程").SetVersion("1").
		SetBpmnXML([]byte(claimAuditBPMNXML)).SetDeploymentID(deployment.ID).
		SetDeployedAt(time.Now()).SetTenantID(tenant.ID).
		SaveX(ctx)
	instance := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-CLAIM-" + suffix).
		SetProcessDefinitionKey(definition.Key).
		SetProcessDefinitionID(definition.ID).
		SetBusinessKey("ticket:1").
		SetStatus("running").
		SetTenantID(tenant.ID).
		SaveX(ctx)
	task := client.ProcessTask.Create().
		SetTaskID("TASK-CLAIM-" + suffix).
		SetProcessInstanceID(instance.ID).
		SetProcessDefinitionKey(definition.Key).
		SetTaskDefinitionKey("Task_Claim").
		SetTaskName("审批").
		SetTaskType("user_task").
		SetStatus("created").
		SetCandidateUsers(user.Username).
		SetTaskVariables(map[string]interface{}{"assignmentState": "pool"}).
		SetTenantID(tenant.ID).
		SetCreatedTime(time.Now()).
		SaveX(ctx)

	handler := NewWorkflowHandler(service.NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()), nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		// 生产中间件写入的鉴权态：租户、用户、主角色与 ent client（RequirePermission 用）。
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", user.ID)
		c.Set("role", "admin")
		c.Set("client", client)
		c.Next()
	})
	handler.RegisterRoutes(r.Group("/api/v1"))

	return &claimAuditFixture{
		router:   r,
		tenantID: tenant.ID, userID: user.ID, otherID: other.ID,
		task: task, instance: instance,
	}
}

func (f *claimAuditFixture) claim(t *testing.T) {
	t.Helper()
	w := doAuthedRequest(t, f.router, http.MethodPut,
		"/api/v1/bpmn/tasks/"+strconv.Itoa(f.task.ID)+"/claim", nil, f.tenantID, f.userID)
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), "body=%s", w.Body.String())
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
}

func claimAuditLogs(t *testing.T, client *ent.Client, tenantID int) []*ent.ProcessAuditLog {
	t.Helper()
	logs, err := client.ProcessAuditLog.Query().
		Where(
			processauditlog.ActionEQ(service.AuditActionTaskClaimed),
			processauditlog.TenantID(tenantID),
		).
		All(context.Background())
	require.NoError(t, err)
	return logs
}

// TestClaimRouteRecordsClaimAuditFact 锁住生产路由上「领取即留痕」。
func TestClaimRouteRecordsClaimAuditFact(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:claim_audit_route?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	f := newClaimAuditFixture(t, client, "a")

	f.claim(t)

	task := client.ProcessTask.GetX(context.Background(), f.task.ID)
	assert.Equal(t, strconv.Itoa(f.userID), task.Assignee, "领取后实际责任人必须是领取人")
	assert.Equal(t, "assigned", task.Status)

	logs := claimAuditLogs(t, client, f.tenantID)
	require.Len(t, logs, 1, "领取必须且只能产生一条 claimed 审计事实")
	fact := logs[0]
	assert.Equal(t, f.tenantID, fact.TenantID)
	assert.Equal(t, f.userID, fact.UserID, "审计必须记录领取人")
	assert.Equal(t, f.userID, fact.AssigneeID, "审计必须记录变更后的责任人")
	assert.Equal(t, "Task_Claim", fact.ActivityID, "审计必须能定位到领取的节点")
	assert.Equal(t, "审批", fact.ActivityName)
	assert.Equal(t, f.instance.ProcessInstanceID, fact.ProcessInstanceKey)
	assert.Equal(t, f.instance.ID, fact.ProcessInstanceID)
	assert.Equal(t, "", fmt.Sprint(fact.VariablesBefore["assignee"]), "审计必须留下变更前的责任人（空=未指派）")
	assert.Equal(t, strconv.Itoa(f.userID), fmt.Sprint(fact.VariablesAfter["assignee"]))
}

// TestClaimRouteRepeatClaimIsIdempotentWithoutDuplicateAudit 锁住幂等领取不重复留痕。
func TestClaimRouteRepeatClaimIsIdempotentWithoutDuplicateAudit(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:claim_audit_idem?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	f := newClaimAuditFixture(t, client, "b")

	f.claim(t)
	f.claim(t)

	assert.Len(t, claimAuditLogs(t, client, f.tenantID), 1,
		"重复领取是幂等操作，不得产生第二条审计事实")
}

// TestClaimRouteRejectedClaimWritesNoAudit 锁住失败领取不留痕（无审计污染）。
func TestClaimRouteRejectedClaimWritesNoAudit(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:claim_audit_reject?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	f := newClaimAuditFixture(t, client, "c")
	// 已被他人认领：候选校验与归属判定都必须拒绝，且不得改写责任人。
	client.ProcessTask.UpdateOneID(f.task.ID).
		SetAssignee(strconv.Itoa(f.otherID)).
		SetStatus("assigned").
		ExecX(context.Background())

	w := doAuthedRequest(t, f.router, http.MethodPut,
		"/api/v1/bpmn/tasks/"+strconv.Itoa(f.task.ID)+"/claim", nil, f.tenantID, f.userID)
	assert.Equal(t, http.StatusConflict, w.Code, "body=%s", w.Body.String())
	assert.Empty(t, claimAuditLogs(t, client, f.tenantID), "被拒绝的领取不得留下审计事实")
	assert.Equal(t, strconv.Itoa(f.otherID), client.ProcessTask.GetX(context.Background(), f.task.ID).Assignee)
}
