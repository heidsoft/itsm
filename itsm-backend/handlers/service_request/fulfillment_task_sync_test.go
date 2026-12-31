package service_request

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processdefinition"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
)

// V19 P0-B：服务请求履约责任人（service_requests.processor_id）与 BPMN
// 「执行服务」任务（Activity_Execute.assignee）的一致性。
//
// 缺陷证据（service_request:6）：SR 已 delivered、processor_id=4，但
// Activity_Execute.assignee=3（申请人）——受理/分派只写业务归属，流程待办
// 仍是发起人兜底，实际执行人与合法履约负责人分叉。
//
// 修复后不变量：
//  1. 受理（→ provisioning）在同一事务内把活动 Activity_Execute 任务改派给受理人；
//  2. 分派/转派在同一事务内同步活动任务；重复分派幂等；
//  3. 已完成/已取消的历史任务与「用户确认」任务（Activity_Confirm）不被改写；
//  4. 任务同步失败时受理/分派整体回滚，不落「业务已归属、待办仍属他人」中间态；
//  5. 终态实例、跨租户实例不受影响（迟到消息幂等、租户隔离）。

type fulfillmentFlow struct {
	srID          int
	instanceID    int
	activeTaskID  int
	confirmTaskID int
	historyTaskID int
}

// seedFulfillmentFlow 建一条已通过审批、尚未受理的服务请求及其流程实例：
// 活动 Activity_Execute（历史遗留：assignee=申请人 11）、活动 Activity_Confirm
// （申请人确认，assignee=11）、已完成的历史 Activity_Execute（assignee=11）。
func seedFulfillmentFlow(t *testing.T, client *ent.Client, tenantID, requesterID int, tag string) fulfillmentFlow {
	t.Helper()
	ctx := context.Background()
	sr := client.ServiceRequest.Create().
		SetTenantID(tenantID).SetCatalogID(1).SetRequesterID(requesterID).
		SetStatus(SRStatusSecurityApproved).SetComplianceAck(true).
		SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
		SetTitle("履约责任人同步-" + tag).
		SaveX(ctx)
	def, defErr := client.ProcessDefinition.Query().
		Where(processdefinition.TenantIDEQ(tenantID), processdefinition.KeyEQ("service_request_flow")).
		First(ctx)
	if defErr != nil {
		deployment := client.ProcessDeployment.Create().
			SetDeploymentID(fmt.Sprintf("deploy-v19-%s-%d", tag, time.Now().UnixNano())).
			SetDeploymentName("V19 履约同步").SetTenantID(tenantID).SaveX(ctx)
		def = client.ProcessDefinition.Create().
			SetKey("service_request_flow").SetName("服务请求流程").SetVersion("2.1.0").
			SetBpmnXML([]byte("<definitions/>")).
			SetIsActive(true).SetIsLatest(true).SetDeploymentID(deployment.ID).SetTenantID(tenantID).
			SaveX(ctx)
	}
	inst := client.ProcessInstance.Create().
		SetProcessInstanceID(fmt.Sprintf("PI-V19-%s-%d", tag, time.Now().UnixNano())).
		SetProcessDefinitionKey("service_request_flow").
		SetProcessDefinitionID(def.ID).
		SetBusinessKey(fmt.Sprintf("service_request:%d", sr.ID)).
		SetStatus("running").
		SetTenantID(tenantID).
		SetVariables(map[string]interface{}{"requester_id": requesterID}).
		SaveX(ctx)
	mkTask := func(defKey, status, assignee string) int {
		return client.ProcessTask.Create().
			SetTaskID(fmt.Sprintf("TASK-%s-%d", defKey, time.Now().UnixNano())).
			SetProcessInstanceID(inst.ID).
			SetProcessDefinitionKey("service_request_flow").
			SetTaskDefinitionKey(defKey).
			SetTaskName(defKey).
			SetTaskType("user_task").
			SetStatus(status).
			SetAssignee(assignee).
			SetTaskVariables(map[string]interface{}{"assignmentSource": "requester_id"}).
			SetTenantID(tenantID).
			SaveX(ctx).ID
	}
	return fulfillmentFlow{
		srID:          sr.ID,
		instanceID:    inst.ID,
		activeTaskID:  mkTask("Activity_Execute", common.ProcessTaskStatusCreated, fmt.Sprint(requesterID)),
		confirmTaskID: mkTask("Activity_Confirm", common.ProcessTaskStatusCreated, fmt.Sprint(requesterID)),
		historyTaskID: mkTask("Activity_Execute", common.ProcessTaskStatusCompleted, fmt.Sprint(requesterID)),
	}
}

func newFulfillmentTenant(t *testing.T, client *ent.Client, name string) int {
	t.Helper()
	code := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	return client.Tenant.Create().
		SetName(code).SetCode(code).SetDomain(code + ".test").SetStatus("active").
		SaveX(context.Background()).ID
}

func taskAssignee(t *testing.T, client *ent.Client, taskID int) string {
	t.Helper()
	task := client.ProcessTask.GetX(context.Background(), taskID)
	return task.Assignee
}

func TestFulfillmentTaskSyncOnAcceptAndAssign(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "fulfillment.db")+"?_fk=1")
	defer client.Close()
	checkFulfillmentTaskSyncAcceptAndAssign(t, client)
}

func TestPostgresFulfillmentTaskSyncAcceptAndAssign(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkFulfillmentTaskSyncAcceptAndAssign(t, client)
}

func checkFulfillmentTaskSyncAcceptAndAssign(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(
		NewEntRepository(client),
		service_catalog.NewEntRepository(client),
		cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil))
	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	tenantID := newFulfillmentTenant(t, client, "FulfillT1")
	seedUser := func(suffix, role string) int {
		name := "v19-" + suffix + "-" + runID
		return client.User.Create().
			SetTenantID(tenantID).SetUsername(name).SetEmail(name + "@example.com").
			SetName(suffix).SetPasswordHash("hash").SetRole(entuser.Role(role)).SetDepartment("IT").
			SetActive(true).SaveX(ctx).ID
	}
	requester := seedUser("requester", "end_user")
	desk := seedUser("desk", "agent")
	exec1 := seedUser("exec1", "technician")
	exec2 := seedUser("exec2", "technician")

	router := func(actor int, role string) *gin.Engine {
		r := gin.New()
		r.Use(srQueueAuth(tenantID, actor, role, []string{role}, client))
		r.PUT("/api/v1/service-requests/:id/status", h.UpdateStatus)
		r.POST("/api/v1/service-requests/:id/assign", h.Assign)
		return r
	}
	flow := seedFulfillmentFlow(t, client, tenantID, requester, "accept-"+runID)

	// 1. 受理：业务归属与活动履约任务同事务落到受理人。
	status, resp := srDoHTTPReq(t, router(desk, "agent"), http.MethodPut,
		fmt.Sprintf("/api/v1/service-requests/%d/status", flow.srID), map[string]string{"status": SRStatusProvisioning})
	require.Equal(t, http.StatusOK, status, srStr(resp))
	sr := client.ServiceRequest.GetX(ctx, flow.srID)
	require.Equal(t, SRStatusProvisioning, sr.Status)
	require.Equal(t, desk, sr.ProcessorID)
	assert.Equal(t, fmt.Sprint(desk), taskAssignee(t, client, flow.activeTaskID), "活动履约任务必须归属受理人")
	active := client.ProcessTask.GetX(ctx, flow.activeTaskID)
	assert.Equal(t, "service_request_processor", active.TaskVariables["assignmentSource"])
	assert.Equal(t, "assigned", active.TaskVariables["assignmentState"])
	// 申请人确认任务保持申请人，独立语义不被履约同步改写。
	assert.Equal(t, fmt.Sprint(requester), taskAssignee(t, client, flow.confirmTaskID), "Activity_Confirm 仍归申请人")
	// 已完成的历史任务不得被回写。
	assert.Equal(t, fmt.Sprint(requester), taskAssignee(t, client, flow.historyTaskID), "历史已完成任务不得改写")

	// 2. 合法转派：活动任务跟随新履约责任人。
	status, resp = srDoHTTPReq(t, router(desk, "agent"), http.MethodPost,
		fmt.Sprintf("/api/v1/service-requests/%d/assign", flow.srID), map[string]int{"assigneeId": exec1})
	require.Equal(t, http.StatusOK, status, srStr(resp))
	assert.Equal(t, fmt.Sprint(exec1), taskAssignee(t, client, flow.activeTaskID))
	sr = client.ServiceRequest.GetX(ctx, flow.srID)
	assert.Equal(t, exec1, sr.ProcessorID)
	versionAfterFirstAssign := sr.Version

	// 3. 重复分派（幂等）：不推进版本，不改写任务。
	status, resp = srDoHTTPReq(t, router(exec1, "technician"), http.MethodPost,
		fmt.Sprintf("/api/v1/service-requests/%d/assign", flow.srID), map[string]int{"assigneeId": exec1})
	require.Equal(t, http.StatusOK, status, srStr(resp))
	sr = client.ServiceRequest.GetX(ctx, flow.srID)
	assert.Equal(t, versionAfterFirstAssign, sr.Version, "重复分派不得推进版本")
	assert.Equal(t, fmt.Sprint(exec1), taskAssignee(t, client, flow.activeTaskID))

	// 4. 无权限分派（原服务台已非经办人）：403 且任务归属不变。
	status, resp = srDoHTTPReq(t, router(desk, "agent"), http.MethodPost,
		fmt.Sprintf("/api/v1/service-requests/%d/assign", flow.srID), map[string]int{"assigneeId": exec2})
	require.Equal(t, http.StatusForbidden, status, srStr(resp))
	assert.Equal(t, fmt.Sprint(exec1), taskAssignee(t, client, flow.activeTaskID))
	assert.Equal(t, fmt.Sprint(requester), taskAssignee(t, client, flow.confirmTaskID))
	assert.Equal(t, fmt.Sprint(requester), taskAssignee(t, client, flow.historyTaskID))
}

func TestFulfillmentTaskSyncRollbackOnTaskConflict(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "fulfillment-rollback.db")+"?_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenantID := newFulfillmentTenant(t, client, "FulfillRollback")
	flow := seedFulfillmentFlow(t, client, tenantID, 11, "rollback")
	repo := NewEntRepository(client)

	// 让事务内对 ProcessTask 的同步写入失败：受理必须整体回滚，不得留下
	// 「SR 已 provisioning、任务仍归申请人」的分叉。
	client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if m.Type() == "ProcessTask" {
				return nil, errors.New("injected task sync failure")
			}
			return next.Mutate(ctx, m)
		})
	})
	req, _, err := repo.GetWithApprovals(ctx, flow.srID, tenantID)
	require.NoError(t, err)
	err = repo.UpdateStatus(ctx, req, SRStatusProvisioning, 13)
	require.Error(t, err, "任务同步失败时受理必须失败")

	after := client.ServiceRequest.GetX(ctx, flow.srID)
	assert.Equal(t, SRStatusSecurityApproved, after.Status, "回滚后状态必须保持未受理")
	assert.Zero(t, after.ProcessorID, "回滚后不得写入 processor_id")
	assert.Equal(t, req.Version, after.Version, "回滚后版本不得推进")
	assert.Equal(t, "11", taskAssignee(t, client, flow.activeTaskID), "回滚后任务归属保持原样")
}

func TestFulfillmentTaskSyncTerminalAndCrossTenant(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "fulfillment-scope.db")+"?_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantA := newFulfillmentTenant(t, client, "FulfillScopeA")
	tenantB := newFulfillmentTenant(t, client, "FulfillScopeB")

	// 终态实例：迟到消息不得改写任何任务（含活动态残留任务）。
	flow := seedFulfillmentFlow(t, client, tenantA, 11, "terminal")
	require.NoError(t, client.ProcessInstance.UpdateOneID(flow.instanceID).SetStatus("completed").Exec(ctx))
	require.NoError(t, syncServiceRequestFulfillmentTask(ctx, client, tenantA, flow.srID, 13))
	assert.Equal(t, "11", taskAssignee(t, client, flow.activeTaskID), "终态实例任务不得被迟到消息改写")

	// 跨租户隔离：租户 A 的受理只影响租户 A 的实例与任务。
	flowA := seedFulfillmentFlow(t, client, tenantA, 11, "tenant-a")
	flowB := seedFulfillmentFlow(t, client, tenantB, 11, "tenant-b")
	reqA, _, err := repo.GetWithApprovals(ctx, flowA.srID, tenantA)
	require.NoError(t, err)
	require.NoError(t, repo.UpdateStatus(ctx, reqA, SRStatusProvisioning, 13))
	assert.Equal(t, "13", taskAssignee(t, client, flowA.activeTaskID))
	assert.Equal(t, "11", taskAssignee(t, client, flowB.activeTaskID), "跨租户任务不得被同步")
	instB := client.ProcessInstance.GetX(ctx, flowB.instanceID)
	assert.Equal(t, "running", instB.Status)
}

// TestPostgresFulfillmentTaskSyncDeterministicConcurrency 用真实 PostgreSQL 验证：
// 同一版本并发分派时恰有一个赢家，且活动履约任务归属与该赢家一致（确定性屏障）。
func TestPostgresFulfillmentTaskSyncDeterministicConcurrency(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID := newFulfillmentTenant(t, client, "FulfillRace")
	flow := seedFulfillmentFlow(t, client, tenantID, 11, fmt.Sprintf("race-%d", time.Now().UnixNano()))

	// 先合法受理，使 SR 进入 provisioning 并建立任务归属。
	req, _, err := repo.GetWithApprovals(ctx, flow.srID, tenantID)
	require.NoError(t, err)
	require.NoError(t, repo.UpdateStatus(ctx, req, SRStatusProvisioning, 13))
	require.Equal(t, "13", taskAssignee(t, client, flow.activeTaskID))

	// 两名分派者读同一版本，栅栏同时起跑。
	base, _, err := repo.GetWithApprovals(ctx, flow.srID, tenantID)
	require.NoError(t, err)
	require.Equal(t, SRStatusProvisioning, base.Status)
	reqs := []ServiceRequest{*base, *base}

	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, target := range []int{14, 15} {
		wg.Add(1)
		go func(idx, assignee int) {
			defer wg.Done()
			<-start
			errs[idx] = repo.AssignProcessor(ctx, &reqs[idx], assignee)
		}(i, target)
	}
	close(start)
	wg.Wait()

	successes := 0
	winner := 0
	for i, err := range errs {
		if err == nil {
			successes++
			winner = []int{14, 15}[i]
		} else {
			assert.True(t, ent.IsNotFound(err), "失败方必须是版本 CAS 未命中（NotFound），实际: %v", err)
		}
	}
	require.Equal(t, 1, successes, "并发分派必须恰好一个成功，errs=%v", errs)
	after := client.ServiceRequest.GetX(ctx, flow.srID)
	assert.Equal(t, winner, after.ProcessorID, "业务履约责任人必须是赢家")
	assert.Equal(t, fmt.Sprint(winner), taskAssignee(t, client, flow.activeTaskID), "履约任务归属必须与赢家一致")
	assert.Equal(t, fmt.Sprint(11), taskAssignee(t, client, flow.confirmTaskID))
}
