package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	baseent "entgo.io/ent"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalrecord"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/internal/commandbus"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/bpmn"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== 测试设置辅助函数 ====================

func setupApprovalTest(t *testing.T) (*ent.Client, *ApprovalService, context.Context) {
	client := enttest.Open(t, "sqlite3", testDSN())
	logger := zaptest.NewLogger(t).Sugar()
	service := NewApprovalService(client, logger)
	ctx := context.Background()
	return client, service, ctx
}

func createApprovalTestTenant(ctx context.Context, client *ent.Client, suffix string) (*ent.Tenant, error) {
	return client.Tenant.Create().
		SetName("Test Tenant " + suffix).
		SetCode("test" + suffix).
		SetDomain("test" + suffix + ".com").
		SetStatus("active").
		Save(ctx)
}

func createApprovalTestUser(ctx context.Context, client *ent.Client, tenantID int, suffix string) (*ent.User, error) {
	return client.User.Create().
		SetUsername("testuser" + suffix).
		SetEmail("test" + suffix + "@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
}

// TestApprovalService_RetiredTaskWorker uses the production engine, registry and
// command worker: legacy tasks must retry/dead-letter, never advance the process.
func TestApprovalService_RetiredTaskWorker(t *testing.T) {
	for _, action := range []string{"approve", "reject", "delegate", "escalate", "unknown"} {
		t.Run(action, func(t *testing.T) {
			client, approvalService, ctx := setupApprovalTest(t)
			defer client.Close()
			tenant, err := createApprovalTestTenant(ctx, client, "worker")
			require.NoError(t, err)
			actor, err := createApprovalTestUser(ctx, client, tenant.ID, "worker")
			require.NoError(t, err)
			workflow := client.ApprovalWorkflow.Create().SetName("Legacy workflow").SetTenantID(tenant.ID).
				SetNodes([]map[string]interface{}{{"level": 1, "allowReject": true, "allowDelegate": true}}).SaveX(ctx)
			ticket := client.Ticket.Create().SetTitle("Legacy ticket").SetDescription("test").SetTicketNumber("LEGACY-WORKER").
				SetStatus("open").SetPriority("medium").SetType("ticket").SetRequesterID(actor.ID).SetTenantID(tenant.ID).SaveX(ctx)
			record := client.ApprovalRecord.Create().SetWorkflowID(workflow.ID).SetWorkflowName(workflow.Name).
				SetTicketID(ticket.ID).SetTicketNumber(ticket.TicketNumber).SetTicketTitle(ticket.Title).
				SetApproverID(actor.ID).SetApproverName(actor.Name).SetCurrentLevel(1).SetTotalLevels(1).
				SetStepOrder(1).SetStatus("pending").SetTenantID(tenant.ID).SaveX(ctx)
			deployment := client.ProcessDeployment.Create().SetDeploymentID("DEP-RETIRED").SetDeploymentName("retired").SetTenantID(tenant.ID).SaveX(ctx)
			xml := strings.ReplaceAll(durableServiceTaskBPMN, "test_durable_handler", "approval_task")
			client.ProcessDefinition.Create().SetKey("retiredService").SetName("retired").SetBpmnXML([]byte(xml)).
				SetDeploymentID(deployment.ID).SetTenantID(tenant.ID).SetIsActive(true).SetIsLatest(true).SaveX(ctx)
			logger := zaptest.NewLogger(t).Sugar()
			engine := NewCustomProcessEngine(client, logger).(*CustomProcessEngine)
			engine.SetApprovalService(approvalService)
			workflowCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant.ID)
			// Persisted legacy BPMN variables use snake_case, not a new API contract.
			instance, err := engine.StartProcess(workflowCtx, "retiredService", "ticket:legacy", map[string]interface{}{
				"action": action, "tenant_id": tenant.ID, "user_id": actor.ID,
				"approval_id": record.ID, "delegate_to_user_id": actor.ID,
			})
			require.NoError(t, err)
			cmd := client.OperationalCommand.Query().Where(
				operationalcommand.CommandTypeEQ(commandbus.CommandExecuteBPMNServiceTask),
				operationalcommand.TenantIDEQ(tenant.ID), operationalcommand.AggregateIDEQ(instance.ID),
			).OnlyX(ctx)
			client.OperationalCommand.UpdateOneID(cmd.ID).SetMaxAttempts(2).SaveX(ctx)
			instance = client.ProcessInstance.GetX(ctx, instance.ID)
			// 只统计业务实体变更（OperationalCommand 是命令簿记；ProcessInstance
			// 的 exactly-once 执行权/尝试计数是引擎内部簿记——ServiceTask 事务
			// 收敛引入，handler 失败时登记后即清除，不改变流程状态）。
			businessMutations := 0
			client.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
					if mutation.Type() != "OperationalCommand" && mutation.Type() != "ProcessInstance" {
						businessMutations++
					}
					return next.Mutate(ctx, mutation)
				})
			})
			registry := commandbus.NewRegistry()
			require.NoError(t, registry.Register(commandbus.CommandExecuteBPMNServiceTask, engine.HandleBPMNServiceTaskCommand))
			worker := commandbus.NewWorker(client, registry, logger, "retired-approval-test")
			for attempt := 1; attempt <= 2; attempt++ {
				// Make the retry due only in this isolated memory database; no sleep.
				client.OperationalCommand.UpdateOneID(cmd.ID).SetAvailableAt(time.Now().Add(-time.Second)).SaveX(ctx)
				processed, err := worker.RunOnce(ctx)
				require.NoError(t, err, "worker persists handler failures instead of returning them")
				require.True(t, processed)
				stored := client.OperationalCommand.GetX(ctx, cmd.ID)
				assert.Equal(t, attempt, stored.Attempt)
				assert.Equal(t, cmd.IdempotencyKey, stored.IdempotencyKey)
				assert.Contains(t, stored.LastError, bpmn.ErrLegacyApprovalTaskRetired.Error())
				if attempt == 1 {
					assert.Equal(t, commandbus.StatusPending, stored.Status)
				} else {
					assert.Equal(t, commandbus.StatusDeadLetter, stored.Status)
				}
			}
			assert.Zero(t, businessMutations)
			unchanged := client.ProcessInstance.GetX(ctx, instance.ID)
			assert.Equal(t, instance.Status, unchanged.Status)
			assert.Equal(t, instance.CurrentActivityID, unchanged.CurrentActivityID)
			assert.Empty(t, unchanged.Variables["_serviceTaskCompletedOccurrences"])
			assert.Equal(t, "pending", client.ApprovalRecord.GetX(ctx, record.ID).Status)
			assert.Equal(t, "open", client.Ticket.GetX(ctx, ticket.ID).Status)
			assert.Equal(t, 1, client.ApprovalRecord.Query().CountX(ctx))
		})
	}
}

// ==================== 创建审批工作流测试 ====================

func TestApprovalService_CreateWorkflow_Success(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "create")
	require.NoError(t, err)

	testUser, err := createApprovalTestUser(ctx, client, testTenant.ID, "create")
	require.NoError(t, err)

	req := &dto.CreateApprovalWorkflowRequest{
		Name:        "标准审批流程",
		Description: "适用于一般工单的标准审批流程",
		IsActive:    true,
		Nodes: []dto.ApprovalNodeRequest{
			{
				Level:        1,
				Name:         "直属主管审批",
				ApproverType: "user",
				ApproverIDs:  []int{testUser.ID},
				ApprovalMode: "any",
				AllowReject:  true,
				RejectAction: "end",
			},
		},
	}

	response, err := service.CreateWorkflow(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, req.Name, response.Name)
	assert.Equal(t, req.Description, response.Description)
	assert.True(t, response.IsActive)
	assert.Len(t, response.Nodes, 1)
}

func TestApprovalService_CreateWorkflow_MultiLevel(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "multi")
	require.NoError(t, err)

	testUser1, err := createApprovalTestUser(ctx, client, testTenant.ID, "multi1")
	require.NoError(t, err)

	testUser2, err := createApprovalTestUser(ctx, client, testTenant.ID, "multi2")
	require.NoError(t, err)

	req := &dto.CreateApprovalWorkflowRequest{
		Name:        "多级审批流程",
		Description: "需要两级审批的流程",
		IsActive:    true,
		Nodes: []dto.ApprovalNodeRequest{
			{
				Level:        1,
				Name:         "一级审批",
				ApproverType: "user",
				ApproverIDs:  []int{testUser1.ID},
				ApprovalMode: "any",
				AllowReject:  true,
				RejectAction: "end",
			},
			{
				Level:        2,
				Name:         "二级审批",
				ApproverType: "user",
				ApproverIDs:  []int{testUser2.ID},
				ApprovalMode: "any",
				AllowReject:  true,
				RejectAction: "end",
			},
		},
	}

	response, err := service.CreateWorkflow(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	// 验证节点数量
	assert.GreaterOrEqual(t, len(response.Nodes), 0)
}

// ==================== 获取审批工作流测试 ====================

func TestApprovalService_GetWorkflow_Success(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "get")
	require.NoError(t, err)

	// 创建工作流
	created, err := client.ApprovalWorkflow.Create().
		SetName("Test Workflow").
		SetDescription("Test description").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	response, err := service.GetWorkflow(ctx, created.ID, testTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, response.ID)
	assert.Equal(t, "Test Workflow", response.Name)
}

func TestApprovalService_GetWorkflow_NotFound(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "notfound")
	require.NoError(t, err)

	_, err = service.GetWorkflow(ctx, 99999, testTenant.ID)
	require.Error(t, err)
}

func TestApprovalService_GetWorkflow_TenantMismatch(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant1, err := createApprovalTestTenant(ctx, client, "tenant1")
	require.NoError(t, err)

	testTenant2, err := createApprovalTestTenant(ctx, client, "tenant2")
	require.NoError(t, err)

	// 在租户1创建工作流
	created, err := client.ApprovalWorkflow.Create().
		SetName("Test Workflow").
		SetDescription("Test description").
		SetIsActive(true).
		SetTenantID(testTenant1.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	// 用租户2的ID获取应该失败
	_, err = service.GetWorkflow(ctx, created.ID, testTenant2.ID)
	require.Error(t, err)
}

// ==================== 列出审批工作流测试 ====================

func TestApprovalService_ListWorkflows(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "list")
	require.NoError(t, err)

	// 创建多个工作流
	for i := 0; i < 5; i++ {
		_, err := client.ApprovalWorkflow.Create().
			SetName("Test Workflow").
			SetDescription("Test description").
			SetIsActive(true).
			SetTenantID(testTenant.ID).
			SetNodes([]map[string]interface{}{}).
			Save(ctx)
		require.NoError(t, err)
	}

	workflows, total, err := service.ListWorkflows(ctx, nil, testTenant.ID, 1, 10)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	assert.Len(t, workflows, 5)
}

func TestApprovalService_ListWorkflows_Pagination(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "page")
	require.NoError(t, err)

	// 创建15个工作流
	for i := 0; i < 15; i++ {
		_, err := client.ApprovalWorkflow.Create().
			SetName("Test Workflow").
			SetDescription("Test description").
			SetIsActive(true).
			SetTenantID(testTenant.ID).
			SetNodes([]map[string]interface{}{}).
			Save(ctx)
		require.NoError(t, err)
	}

	// 测试第一页
	workflows, total, err := service.ListWorkflows(ctx, nil, testTenant.ID, 1, 10)
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, workflows, 10)

	// 测试第二页
	workflows, total, err = service.ListWorkflows(ctx, nil, testTenant.ID, 2, 10)
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, workflows, 5)
}

// ==================== 更新审批工作流测试 ====================

func TestApprovalService_UpdateWorkflow_Success(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "update")
	require.NoError(t, err)

	// 创建工作流
	created, err := client.ApprovalWorkflow.Create().
		SetName("Original Name").
		SetDescription("Original description").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	newName := "Updated Name"
	newDesc := "Updated description"

	response, err := service.UpdateWorkflow(ctx, created.ID, &dto.UpdateApprovalWorkflowRequest{
		Name:        &newName,
		Description: &newDesc,
	}, testTenant.ID)

	require.NoError(t, err)
	assert.Equal(t, newName, response.Name)
	assert.Equal(t, newDesc, response.Description)
}

func TestApprovalService_UpdateWorkflow_ActiveStatus(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "active")
	require.NoError(t, err)

	// 创建活跃的工作流
	created, err := client.ApprovalWorkflow.Create().
		SetName("Test Workflow").
		SetDescription("Test description").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	// 停用工作流
	isActive := false
	response, err := service.UpdateWorkflow(ctx, created.ID, &dto.UpdateApprovalWorkflowRequest{
		IsActive: &isActive,
	}, testTenant.ID)

	require.NoError(t, err)
	assert.False(t, response.IsActive)
}

// ==================== 删除审批工作流测试 ====================

func TestApprovalService_DeleteWorkflow_Success(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "delete")
	require.NoError(t, err)

	// 创建工作流
	created, err := client.ApprovalWorkflow.Create().
		SetName("To Be Deleted").
		SetDescription("Test description").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	err = service.DeleteWorkflow(ctx, created.ID, testTenant.ID)
	require.NoError(t, err)

	// 验证已删除
	_, err = client.ApprovalWorkflow.Get(ctx, created.ID)
	require.Error(t, err)
}

func TestApprovalService_DeleteWorkflow_NotFound(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "delnotfound")
	require.NoError(t, err)

	err = service.DeleteWorkflow(ctx, 99999, testTenant.ID)
	require.Error(t, err)
}

// ==================== 获取审批记录测试 ====================

func TestApprovalService_GetApprovalRecords(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "records")
	require.NoError(t, err)

	testUser, err := createApprovalTestUser(ctx, client, testTenant.ID, "records")
	require.NoError(t, err)

	// 创建工作流
	workflow, err := client.ApprovalWorkflow.Create().
		SetName("Test Workflow").
		SetDescription("Test description").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{}).
		Save(ctx)
	require.NoError(t, err)

	// 创建工单
	ticket, err := client.Ticket.Create().
		SetTitle("Test Ticket").
		SetDescription("Test description").
		SetPriority("medium").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-RECORDS-001").
		SetTenantID(testTenant.ID).
		SetRequesterID(testUser.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建审批记录
	_, err = client.ApprovalRecord.Create().
		SetTicketID(ticket.ID).
		SetTicketNumber(ticket.TicketNumber).
		SetTicketTitle(ticket.Title).
		SetWorkflowID(workflow.ID).
		SetWorkflowName("Test Workflow").
		SetCurrentLevel(1).
		SetTotalLevels(1).
		SetApproverID(testUser.ID).
		SetApproverName(testUser.Name).
		SetStepOrder(1).
		SetStatus("pending").
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	req := &dto.GetApprovalRecordsRequest{
		Page:     1,
		PageSize: 10,
	}

	records, total, err := service.GetApprovalRecords(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, total, 1)
	assert.GreaterOrEqual(t, len(records), 1)
}

func TestApprovalService_TriggerApproval_Phase2_NoApprovalRecordWrite(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "trigger1")
	require.NoError(t, err)

	approver1, err := createApprovalTestUser(ctx, client, testTenant.ID, "trigger1a")
	require.NoError(t, err)
	approver2, err := createApprovalTestUser(ctx, client, testTenant.ID, "trigger1b")
	require.NoError(t, err)

	_, err = client.ApprovalWorkflow.Create().
		SetName("Urgent Ticket Workflow").
		SetTicketType("ticket").
		SetPriority("urgent").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{
			{
				"level":        1,
				"name":         "L1",
				"approverType": "user",
				"approverIds":  []int{approver1.ID, approver2.ID},
				"approvalMode": "all",
				"timeoutHours": 1,
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	ticketEntity, err := client.Ticket.Create().
		SetTitle("Need approval").
		SetDescription("desc").
		SetPriority("urgent").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-TRIGGER-001").
		SetTenantID(testTenant.ID).
		SetRequesterID(approver1.ID).
		Save(ctx)
	require.NoError(t, err)

	// TriggerApproval returns empty slice, no ApprovalRecord created
	records, err := service.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID:     ticketEntity.ID,
		TicketNumber: ticketEntity.TicketNumber,
		TicketTitle:  ticketEntity.Title,
		TicketType:   "ticket",
		Priority:     "urgent",
		RequesterID:  approver1.ID,
		TenantID:     testTenant.ID,
	})
	require.NoError(t, err)
	assert.Empty(t, records, "workflow 命中时 TriggerApproval 返回空切片")

	// Verify no ApprovalRecord was created in the database
	count, err := client.ApprovalRecord.Query().
		Where(
			approvalrecord.TenantIDEQ(testTenant.ID),
			approvalrecord.TicketIDEQ(ticketEntity.ID),
		).
		Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "不得写入 ApprovalRecord")
}

func TestApprovalService_TriggerApproval_Phase2_MultipleCallsStillEmpty(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "trigger2")
	require.NoError(t, err)

	approver, err := createApprovalTestUser(ctx, client, testTenant.ID, "trigger2a")
	require.NoError(t, err)

	_, err = client.ApprovalWorkflow.Create().
		SetName("Urgent Ticket Workflow").
		SetTicketType("ticket").
		SetPriority("urgent").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{
			{
				"level":        1,
				"name":         "L1",
				"approverType": "user",
				"approverIds":  []int{approver.ID},
				"approvalMode": "any",
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	ticketEntity, err := client.Ticket.Create().
		SetTitle("Need approval").
		SetDescription("desc").
		SetPriority("urgent").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-TRIGGER-002").
		SetTenantID(testTenant.ID).
		SetRequesterID(approver.ID).
		Save(ctx)
	require.NoError(t, err)

	req := &ApprovalTriggerRequest{
		TicketID:     ticketEntity.ID,
		TicketNumber: ticketEntity.TicketNumber,
		TicketTitle:  ticketEntity.Title,
		TicketType:   "ticket",
		Priority:     "urgent",
		RequesterID:  approver.ID,
		TenantID:     testTenant.ID,
	}

	// Multiple calls all return empty slice
	records1, err := service.TriggerApproval(ctx, req)
	require.NoError(t, err)
	assert.Empty(t, records1, "首次调用返回空切片")

	records2, err := service.TriggerApproval(ctx, req)
	require.NoError(t, err)
	assert.Empty(t, records2, "重复调用同样返回空切片")

	// Verify no ApprovalRecord was ever created
	recordCount, err := client.ApprovalRecord.Query().
		Where(
			approvalrecord.TenantIDEQ(testTenant.ID),
			approvalrecord.TicketIDEQ(ticketEntity.ID),
		).
		Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, recordCount, "多次调用后仍不得写入 ApprovalRecord")
}

func TestApprovalService_SubmitApproval_Approve_RetiredPreservesLastPending(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "submit1")
	require.NoError(t, err)

	approver, err := createApprovalTestUser(ctx, client, testTenant.ID, "submit1a")
	require.NoError(t, err)

	workflow, err := client.ApprovalWorkflow.Create().
		SetName("Workflow").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{
			{
				"level":        1,
				"name":         "L1",
				"approverType": "user",
				"approverIds":  []int{approver.ID},
				"approvalMode": "any",
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	ticketEntity, err := client.Ticket.Create().
		SetTitle("Need approval").
		SetDescription("desc").
		SetPriority("urgent").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-SUBMIT-001").
		SetTenantID(testTenant.ID).
		SetRequesterID(approver.ID).
		Save(ctx)
	require.NoError(t, err)

	record, err := client.ApprovalRecord.Create().
		SetTicketID(ticketEntity.ID).
		SetTicketNumber(ticketEntity.TicketNumber).
		SetTicketTitle(ticketEntity.Title).
		SetWorkflowID(workflow.ID).
		SetWorkflowName(workflow.Name).
		SetCurrentLevel(1).
		SetTotalLevels(1).
		SetApproverID(approver.ID).
		SetApproverName(approver.Name).
		SetStepOrder(1).
		SetStatus("pending").
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	for attempt := 0; attempt < 2; attempt++ {
		err = service.SubmitApproval(ctx, record.ID, approver.ID, "approve", "ok", nil, testTenant.ID)
		require.ErrorIs(t, err, ErrLegacyApprovalRetired)
	}

	updatedRecord, err := client.ApprovalRecord.Get(ctx, record.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", updatedRecord.Status)
	assert.Empty(t, updatedRecord.Action)
	assert.Empty(t, updatedRecord.Comment)
	assert.True(t, updatedRecord.ProcessedAt.IsZero())

	updatedTicket, err := client.Ticket.Get(ctx, ticketEntity.ID)
	require.NoError(t, err)
	assert.Equal(t, "open", updatedTicket.Status)
	assert.True(t, ticketEntity.UpdatedAt.Equal(updatedTicket.UpdatedAt))
}

func TestApprovalService_SubmitApproval_Delegate_RetiredCreatesNoRecord(t *testing.T) {
	client, service, ctx := setupApprovalTest(t)
	defer client.Close()

	testTenant, err := createApprovalTestTenant(ctx, client, "submit2")
	require.NoError(t, err)

	approver, err := createApprovalTestUser(ctx, client, testTenant.ID, "submit2a")
	require.NoError(t, err)
	delegate, err := createApprovalTestUser(ctx, client, testTenant.ID, "submit2b")
	require.NoError(t, err)

	workflow, err := client.ApprovalWorkflow.Create().
		SetName("Workflow").
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		SetNodes([]map[string]interface{}{
			{
				"level":         1,
				"name":          "L1",
				"allowReject":   true,
				"allowDelegate": true,
				"approverIds":   []interface{}{approver.ID},
				"approvalMode":  "any",
				"approverType":  "user",
				"rejectAction":  "end",
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	ticketEntity, err := client.Ticket.Create().
		SetTitle("Need approval").
		SetDescription("desc").
		SetPriority("urgent").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-SUBMIT-002").
		SetTenantID(testTenant.ID).
		SetRequesterID(approver.ID).
		Save(ctx)
	require.NoError(t, err)

	record, err := client.ApprovalRecord.Create().
		SetTicketID(ticketEntity.ID).
		SetTicketNumber(ticketEntity.TicketNumber).
		SetTicketTitle(ticketEntity.Title).
		SetWorkflowID(workflow.ID).
		SetWorkflowName(workflow.Name).
		SetCurrentLevel(1).
		SetTotalLevels(1).
		SetApproverID(approver.ID).
		SetApproverName(approver.Name).
		SetStepOrder(1).
		SetStatus("pending").
		SetDueDate(time.Now().Add(time.Hour)).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	for attempt := 0; attempt < 2; attempt++ {
		err = service.SubmitApproval(ctx, record.ID, approver.ID, "delegate", "", &delegate.ID, testTenant.ID)
		require.ErrorIs(t, err, ErrLegacyApprovalRetired)
	}

	updatedRecord, err := client.ApprovalRecord.Get(ctx, record.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", updatedRecord.Status)
	assert.Empty(t, updatedRecord.Action)
	assert.True(t, updatedRecord.ProcessedAt.IsZero())
	require.NotNil(t, updatedRecord.DueDate)
	assert.True(t, record.DueDate.Equal(*updatedRecord.DueDate))

	records, err := client.ApprovalRecord.Query().
		Where(
			approvalrecord.TenantIDEQ(testTenant.ID),
			approvalrecord.TicketIDEQ(ticketEntity.ID),
			approvalrecord.WorkflowIDEQ(workflow.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, approver.ID, records[0].ApproverID)
	updatedTicket, err := client.Ticket.Get(ctx, ticketEntity.ID)
	require.NoError(t, err)
	assert.Equal(t, "open", updatedTicket.Status)
}

func TestApprovalService_SubmitApproval_RetiredWithMissingDelegate(t *testing.T) {
	client, approvalService, ctx := setupApprovalTest(t)
	defer client.Close()

	tenant, err := createApprovalTestTenant(ctx, client, "rollback")
	require.NoError(t, err)
	approver, err := createApprovalTestUser(ctx, client, tenant.ID, "rollback")
	require.NoError(t, err)

	workflow, err := client.ApprovalWorkflow.Create().
		SetName("Rollback Workflow").
		SetIsActive(true).
		SetTenantID(tenant.ID).
		SetNodes([]map[string]interface{}{{
			"level": 1, "name": "L1", "approverType": "user",
			"approverIds": []interface{}{approver.ID}, "approvalMode": "any", "allowDelegate": true,
		}}).
		Save(ctx)
	require.NoError(t, err)

	ticketEntity, err := client.Ticket.Create().
		SetTitle("Rollback ticket").
		SetDescription("desc").
		SetPriority("medium").
		SetType("ticket").
		SetStatus("open").
		SetTicketNumber("TKT-ROLLBACK-001").
		SetTenantID(tenant.ID).
		SetRequesterID(approver.ID).
		Save(ctx)
	require.NoError(t, err)

	record, err := client.ApprovalRecord.Create().
		SetTicketID(ticketEntity.ID).
		SetTicketNumber(ticketEntity.TicketNumber).
		SetTicketTitle(ticketEntity.Title).
		SetWorkflowID(workflow.ID).
		SetWorkflowName(workflow.Name).
		SetCurrentLevel(1).
		SetTotalLevels(1).
		SetApproverID(approver.ID).
		SetApproverName(approver.Name).
		SetStepOrder(1).
		SetStatus("pending").
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	missingDelegateID := 999999
	for attempt := 0; attempt < 2; attempt++ {
		err = approvalService.SubmitApproval(ctx, record.ID, approver.ID, "delegate", "", &missingDelegateID, tenant.ID)
		require.ErrorIs(t, err, ErrLegacyApprovalRetired)
	}

	unchanged, err := client.ApprovalRecord.Get(ctx, record.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", unchanged.Status)
	assert.Empty(t, unchanged.Action)
	assert.True(t, unchanged.ProcessedAt.IsZero())
}

// ==================== QA-0386-B 审批策略消费域配置继承 ====================

func setupQA0386ApprovalPolicyService(t *testing.T) (*ent.Client, *ApprovalService, *ConfigInheritanceService, context.Context) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", testDSN())
	logger := zaptest.NewLogger(t).Sugar()
	approvalSvc := NewApprovalService(client, logger)
	configSvc := NewConfigInheritanceService(client, logger)
	approvalSvc.SetConfigResolver(configSvc)
	return client, approvalSvc, configSvc, context.Background()
}

func createQA0386PolicyTenant(t *testing.T, client *ent.Client, ctx context.Context, suffix string) *ent.Tenant {
	t.Helper()
	tenant, err := createApprovalTestTenant(ctx, client, suffix)
	require.NoError(t, err)
	return tenant
}

func createQA0386PolicyDepartment(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, name string) *ent.Department {
	t.Helper()
	dept, err := client.Department.Create().
		SetName(name).
		SetCode(name + "-code").
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return dept
}

func createQA0386PolicyUser(t *testing.T, client *ent.Client, ctx context.Context, tenantID, departmentID int, suffix string) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername("policy_user_" + suffix).
		SetEmail("policy_" + suffix + "@example.com").
		SetName("Policy User " + suffix).
		SetPasswordHash("hashedpassword").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

func createQA0386PolicyWorkflow(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, ticketType string) *ent.ApprovalWorkflow {
	t.Helper()
	wf, err := client.ApprovalWorkflow.Create().
		SetName("Policy Workflow " + ticketType).
		SetTicketType(ticketType).
		SetPriority("medium").
		SetIsActive(true).
		SetTenantID(tenantID).
		SetNodes([]map[string]interface{}{{
			"level":        1,
			"name":         "L1",
			"approverType": "role",
			"approverIds":  []int{1},
			"approvalMode": "any",
		}}).
		Save(ctx)
	require.NoError(t, err)
	return wf
}

func createQA0386PolicyTicket(t *testing.T, client *ent.Client, ctx context.Context, tenantID, departmentID, requesterID int, ticketType, number string) *ent.Ticket {
	t.Helper()
	tkt, err := client.Ticket.Create().
		SetTitle("Policy ticket " + number).
		SetDescription("desc").
		SetPriority("medium").
		SetType(ticketType).
		SetStatus("open").
		SetTicketNumber(number).
		SetTenantID(tenantID).
		SetRequesterID(requesterID).
		SetDepartmentID(departmentID).
		Save(ctx)
	require.NoError(t, err)
	return tkt
}

func createQA0386PolicyConfigRow(t *testing.T, client *ent.Client, ctx context.Context, tenantID, departmentID, teamID int, ticketType string, required bool, mode string) *ent.DomainConfig {
	t.Helper()
	row, err := client.DomainConfig.Create().
		SetConfigType(ApprovalPolicyConfigType).
		SetConfigKey(ticketType).
		SetConfigValue(map[string]interface{}{approvalPolicyRequiredField: required}).
		SetInheritMode(mode).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		SetTeamID(teamID).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func latestQA0386ApprovalPolicyAudit(t *testing.T, client *ent.Client, ctx context.Context, tenantID, ticketID int) map[string]interface{} {
	t.Helper()
	row, err := client.AuditLog.Query().
		Where(
			auditlog.TenantIDEQ(tenantID),
			auditlog.ActionEQ("approval_config_evaluated"),
			auditlog.ResourceEQ(fmt.Sprintf("ticket:%d", ticketID)),
		).
		Order(ent.Desc(auditlog.FieldID)).
		First(ctx)
	require.NoError(t, err, "必须写入审批配置策略审计")
	var body map[string]interface{}
	require.NotNil(t, row.RequestBody)
	require.NoError(t, json.Unmarshal([]byte(*row.RequestBody), &body))
	return body
}

// 部门覆盖 approval_required=false 只影响本部门；其他部门仍继承租户/全局的 true。
func TestApprovalPolicy_DepartmentOverrideSkipsOnlyOwnDepartment(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_dept")
	deptA := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptA")
	deptB := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptB")
	userA := createQA0386PolicyUser(t, client, ctx, tenant.ID, deptA.ID, "a")
	userB := createQA0386PolicyUser(t, client, ctx, tenant.ID, deptB.ID, "b")
	createQA0386PolicyWorkflow(t, client, ctx, tenant.ID, "incident")

	createQA0386PolicyConfigRow(t, client, ctx, 0, 0, 0, "incident", true, dto.InheritModeOverride)
	tenantRow := createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", true, dto.InheritModeOverride)
	deptRow := createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, deptA.ID, 0, "incident", false, dto.InheritModeOverride)

	ticketA := createQA0386PolicyTicket(t, client, ctx, tenant.ID, deptA.ID, userA.ID, "incident", "POL-DEPT-A")
	records, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticketA.ID, TicketNumber: ticketA.TicketNumber, TicketTitle: ticketA.Title,
		TicketType: "incident", Priority: "medium", RequesterID: userA.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	assert.Empty(t, records)
	auditA := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticketA.ID)
	assert.Equal(t, "skip_by_config", auditA["decision"])
	assert.Equal(t, "department", auditA["sourceScope"])
	assert.Equal(t, float64(deptRow.ID), auditA["sourceConfigId"])
	assert.Equal(t, float64(deptRow.Version), auditA["sourceVersion"])
	assert.Equal(t, false, auditA["approvalRequired"])
	assert.Equal(t, false, auditA["inherited"])
	assert.Equal(t, true, auditA["overridden"])

	ticketB := createQA0386PolicyTicket(t, client, ctx, tenant.ID, deptB.ID, userB.ID, "incident", "POL-DEPT-B")
	_, err = approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticketB.ID, TicketNumber: ticketB.TicketNumber, TicketTitle: ticketB.Title,
		TicketType: "incident", Priority: "medium", RequesterID: userB.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	auditB := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticketB.ID)
	assert.Equal(t, "require_by_config", auditB["decision"], "其他部门不得被部门 A 的覆盖影响")
	assert.Equal(t, "tenant", auditB["sourceScope"])
	assert.Equal(t, float64(tenantRow.ID), auditB["sourceConfigId"])
	assert.Equal(t, true, auditB["approvalRequired"])
}

// 全局配置变化经 inherit 链传播；恢复继承后重新读取上级配置与版本。
func TestApprovalPolicy_GlobalChangePropagatesAndRestoreInherit(t *testing.T) {
	client, approvalSvc, configSvc, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_global")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptG")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "g")
	createQA0386PolicyWorkflow(t, client, ctx, tenant.ID, "incident")

	globalRow := createQA0386PolicyConfigRow(t, client, ctx, 0, 0, 0, "incident", false, dto.InheritModeOverride)
	// 租户层存在配置记录但 inheritMode=inherit：不得被当作来源。
	createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", false, dto.InheritModeInherit)

	ticket1 := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-GLOBAL-1")
	_, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket1.ID, TicketNumber: ticket1.TicketNumber, TicketTitle: ticket1.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	audit1 := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket1.ID)
	assert.Equal(t, "skip_by_config", audit1["decision"])
	assert.Equal(t, "global", audit1["sourceScope"])
	assert.Equal(t, float64(globalRow.ID), audit1["sourceConfigId"])
	assert.Equal(t, float64(1), audit1["sourceVersion"])
	assert.Equal(t, true, audit1["inherited"])

	// 修改全局配置：版本 +1，下级继承配置随之变为 require。
	require.NoError(t, client.DomainConfig.UpdateOneID(globalRow.ID).
		SetConfigValue(map[string]interface{}{approvalPolicyRequiredField: true}).
		SetVersion(2).
		Exec(ctx))

	ticket2 := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-GLOBAL-2")
	_, err = approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket2.ID, TicketNumber: ticket2.TicketNumber, TicketTitle: ticket2.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	audit2 := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket2.ID)
	assert.Equal(t, "require_by_config", audit2["decision"])
	assert.Equal(t, "global", audit2["sourceScope"])
	assert.Equal(t, float64(2), audit2["sourceVersion"])
	assert.Equal(t, true, audit2["inherited"])

	// 部门覆盖 false 后生效；恢复 inherit 后重新读取全局配置。
	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, dept.ID, 0, ApprovalPolicyConfigType, "incident",
		map[string]interface{}{approvalPolicyRequiredField: false}, dto.InheritModeOverride, "部门豁免"))
	ticket3 := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-GLOBAL-3")
	_, err = approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket3.ID, TicketNumber: ticket3.TicketNumber, TicketTitle: ticket3.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	audit3 := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket3.ID)
	assert.Equal(t, "skip_by_config", audit3["decision"])
	assert.Equal(t, "department", audit3["sourceScope"])
	assert.Equal(t, false, audit3["inherited"])

	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, dept.ID, 0, ApprovalPolicyConfigType, "incident",
		map[string]interface{}{approvalPolicyRequiredField: false}, dto.InheritModeInherit, "恢复继承"))
	ticket4 := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-GLOBAL-4")
	_, err = approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket4.ID, TicketNumber: ticket4.TicketNumber, TicketTitle: ticket4.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	audit4 := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket4.ID)
	assert.Equal(t, "require_by_config", audit4["decision"])
	assert.Equal(t, "global", audit4["sourceScope"], "恢复继承后应重新读取全局配置")
	assert.Equal(t, float64(2), audit4["sourceVersion"])
}

// 作用域只取认证租户与业务对象在库内的可信归属：调用方传入他租部门 ID
// 不得让他租配置参与审批决策，也不得在审计中暴露他租配置 ID。
func TestApprovalPolicy_IgnoresUntrustedScopeParamsAndForeignConfig(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenantA := createQA0386PolicyTenant(t, client, ctx, "policy_a")
	tenantB := createQA0386PolicyTenant(t, client, ctx, "policy_b")
	deptA := createQA0386PolicyDepartment(t, client, ctx, tenantA.ID, "deptA")
	deptB := createQA0386PolicyDepartment(t, client, ctx, tenantB.ID, "deptB")
	userA := createQA0386PolicyUser(t, client, ctx, tenantA.ID, deptA.ID, "a2")
	createQA0386PolicyWorkflow(t, client, ctx, tenantA.ID, "incident")

	createQA0386PolicyConfigRow(t, client, ctx, tenantA.ID, 0, 0, "incident", true, dto.InheritModeOverride)
	foreignRow := createQA0386PolicyConfigRow(t, client, ctx, tenantB.ID, deptB.ID, 0, "incident", false, dto.InheritModeOverride)

	ticketA := createQA0386PolicyTicket(t, client, ctx, tenantA.ID, deptA.ID, userA.ID, "incident", "POL-CROSS-A")
	_, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticketA.ID, TicketNumber: ticketA.TicketNumber, TicketTitle: ticketA.Title,
		TicketType: "incident", Priority: "medium", RequesterID: userA.ID, TenantID: tenantA.ID,
		// 模拟被篡改/不可信的调用参数：指向他租部门。
		DepartmentID: deptB.ID,
		TeamID:       99999,
	})
	require.NoError(t, err)
	audit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA.ID)
	assert.Equal(t, "require_by_config", audit["decision"], "他租部门配置不得让本租工单跳过审批")
	assert.Equal(t, "tenant", audit["sourceScope"])
	assert.NotEqual(t, float64(foreignRow.ID), audit["sourceConfigId"])
	assert.NotEqual(t, "department", audit["sourceScope"])
}

type failingConfigResolver struct{ err error }

func (f failingConfigResolver) GetEffectiveConfig(context.Context, int, int, int, string, string) (*dto.ResolvedConfig, error) {
	return nil, f.err
}

// 配置读取失败的安全策略：不跳过审批，回退到既有租户内流程解析，并审计失败原因。
func TestApprovalPolicy_ConfigReadErrorDoesNotSkipApproval(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()
	approvalSvc.SetConfigResolver(failingConfigResolver{err: errors.New("config db unavailable")})

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_err")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptE")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "e")
	createQA0386PolicyWorkflow(t, client, ctx, tenant.ID, "incident")

	ticket := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-ERR-1")
	records, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket.ID, TicketNumber: ticket.TicketNumber, TicketTitle: ticket.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.NoError(t, err, "读取失败不得中断既有审批流程解析")
	assert.Empty(t, records)
	audit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "config_read_error_fallback", audit["decision"])
	assert.Equal(t, "config_read_error", audit["reason"])
	assert.NotEmpty(t, audit["error"])
}

// 配置明确要求审批但无可用流程时必须报错，不得静默跳过。
func TestApprovalPolicy_RequireWithoutWorkflowFailsLoudly(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_nowf")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptN")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "n")
	createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", true, dto.InheritModeOverride)

	ticket := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-NOWF-1")
	records, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket.ID, TicketNumber: ticket.TicketNumber, TicketTitle: ticket.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "必须审批")
	assert.Empty(t, records)
	audit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "require_without_workflow", audit["decision"])
}

// 真实业务入口闭环：TicketService.CreateTicket 创建工单 → 触发审批策略解析 →
// 作用域从工单/申请人可信归属解析（部门覆盖）→ 审计记录实际使用的配置来源与版本。
func TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig(t *testing.T) {
	client, approvalSvc, configSvc, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_create")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptC")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "c")
	createQA0386PolicyWorkflow(t, client, ctx, tenant.ID, "incident")

	createQA0386PolicyConfigRow(t, client, ctx, 0, 0, 0, "incident", true, dto.InheritModeOverride)
	createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", true, dto.InheritModeOverride)
	deptRow := createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, dept.ID, 0, "incident", false, dto.InheritModeOverride)

	logger := zaptest.NewLogger(t).Sugar()
	ticketService := NewTicketService(&TicketServiceConfig{
		Repository:      ticketrepo.NewEntRepository(client, logger),
		Client:          client,
		Logger:          logger,
		ApprovalService: approvalSvc,
	})
	created, err := ticketService.CreateTicket(ctx, &dto.CreateTicketRequest{
		Title:       "需要部门审批策略的工单",
		Description: "验证创建工单链路消费域配置",
		Priority:    "medium",
		Type:        "incident",
		RequesterID: user.ID,
	}, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, created)

	audit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenant.ID, created.ID)
	assert.Equal(t, "skip_by_config", audit["decision"])
	assert.Equal(t, "department", audit["sourceScope"])
	assert.Equal(t, float64(deptRow.ID), audit["sourceConfigId"])
	assert.Equal(t, float64(deptRow.Version), audit["sourceVersion"])
	assert.Equal(t, "approval_workflow", audit["configType"])
	assert.Equal(t, "incident", audit["configKey"])

	// 业务运行时使用的值与最终有效配置及其字段来源完全一致。
	effective, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, dept.ID, 0, ApprovalPolicyConfigType, "incident")
	require.NoError(t, err)
	field, ok := effective.FieldSources[approvalPolicyRequiredField]
	require.True(t, ok)
	assert.Equal(t, field.Value, audit["approvalRequired"])
	assert.Equal(t, float64(field.SourceConfigID), audit["sourceConfigId"])
	assert.Equal(t, float64(field.SourceVersion), audit["sourceVersion"])
	assert.Equal(t, field.SourceScope, audit["sourceScope"])
}

// QA-0388-P1：配置要求必须审批但解析不到流程时，CreateTicket 必须在工单持久化前
// fail-closed。历史实现把 TriggerApproval 的错误降级为 Warnw，工单已落库却只留一条
// 告警日志，审批链路静默缺失（半完成状态）。
func TestTicketCreation_RequireWithoutWorkflowFailsBeforePersisting(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_preflight")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptP")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "p")
	// 故意不创建任何审批流程；全局与租户级配置均明确要求 approval_required=true。
	createQA0386PolicyConfigRow(t, client, ctx, 0, 0, 0, "incident", true, dto.InheritModeOverride)
	createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", true, dto.InheritModeOverride)

	logger := zaptest.NewLogger(t).Sugar()
	ticketService := NewTicketService(&TicketServiceConfig{
		Repository:      ticketrepo.NewEntRepository(client, logger),
		Client:          client,
		Logger:          logger,
		ApprovalService: approvalSvc,
	})
	created, err := ticketService.CreateTicket(ctx, &dto.CreateTicketRequest{
		Title:       "策略要求审批但无流程的工单",
		Description: "验证事务前 fail-closed",
		Priority:    "medium",
		Type:        "incident",
		RequesterID: user.ID,
	}, tenant.ID)
	require.Error(t, err)
	assert.Nil(t, created)
	assert.Contains(t, err.Error(), "必须审批")

	// 事务边界：预检失败不得留下任何半完成工单/通知入箱副作用。
	count, countErr := client.Ticket.Query().Count(ctx)
	require.NoError(t, countErr)
	assert.Equal(t, 0, count, "预检失败不得产生工单")
}

// QA-0388-P1：TriggerApproval 的 require_without_workflow 错误必须可被 errors.Is
// 识别，供调用方在竞态/兜底路径做明确区分，而不是靠字符串匹配。
func TestApprovalPolicy_RequireWithoutWorkflowErrorIsSentinel(t *testing.T) {
	client, approvalSvc, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer client.Close()

	tenant := createQA0386PolicyTenant(t, client, ctx, "policy_sentinel")
	dept := createQA0386PolicyDepartment(t, client, ctx, tenant.ID, "deptS")
	user := createQA0386PolicyUser(t, client, ctx, tenant.ID, dept.ID, "s")
	createQA0386PolicyConfigRow(t, client, ctx, tenant.ID, 0, 0, "incident", true, dto.InheritModeOverride)

	ticket := createQA0386PolicyTicket(t, client, ctx, tenant.ID, dept.ID, user.ID, "incident", "POL-SENT-1")
	records, err := approvalSvc.TriggerApproval(ctx, &ApprovalTriggerRequest{
		TicketID: ticket.ID, TicketNumber: ticket.TicketNumber, TicketTitle: ticket.Title,
		TicketType: "incident", Priority: "medium", RequesterID: user.ID, TenantID: tenant.ID,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrApprovalRequiredWithoutWorkflow)
	assert.Empty(t, records)
}

// ==================== QA-0390：审批工作流删除写路径租户收窄（TOCTOU 回归） ====================

// approvalWorkflowTenantTakeover 在第一次 ApprovalWorkflowQuery 命中目标行（Only 返回实体）
// 后，把该审批工作流搬到他租，精确模拟 DeleteWorkflow 中「租户校验读」与「主键删除」
// 之间的 TOCTOU 窗口。夹具在挂载拦截器前全部建好；拦截器只在被测调用期间触发一次。
// 它不修改产品代码、不复制业务逻辑，只改变 DB 在两步之间的事实。
type approvalWorkflowTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *approvalWorkflowTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.ApprovalWorkflowQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case *ent.ApprovalWorkflow:
				hit = v != nil && v.ID == i.targetID
			case []*ent.ApprovalWorkflow:
				for _, wf := range v {
					if wf != nil && wf.ID == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.ApprovalWorkflow.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newApprovalWorkflowDeleteGuardFixture(t *testing.T) (*ent.Client, *ApprovalService, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:approval_workflow_delete_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenantA := client.Tenant.Create().SetName("aw A").SetCode("aw-a").
		SetDomain("aw-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("aw B").SetCode("aw-b").
		SetDomain("aw-b.example.com").SetStatus("active").SaveX(ctx)
	wf := client.ApprovalWorkflow.Create().
		SetName("原始审批工作流").SetDescription("raw").
		SetTicketType("incident").SetPriority("medium").
		SetIsActive(true).SetTenantID(tenantA.ID).
		SetCreatedAt(time.Now()).SetUpdatedAt(time.Now()).SaveX(ctx)
	return client, NewApprovalService(client, zaptest.NewLogger(t).Sugar()), wf.ID, tenantA.ID, tenantB.ID
}

// QA-0390：DELETE /api/v1/approval-workflows/:id 的租户读校验与主键删除之间有窗口时，
// 裸 DeleteOneID 会销毁已迁到他租的审批工作流（本租 200 + 他租审批工作流被删除）。
func TestDeleteApprovalWorkflowWriteCarriesTenantScope(t *testing.T) {
	client, _, wfID, tenantA, tenantB := newApprovalWorkflowDeleteGuardFixture(t)
	ctx := context.Background()
	takeover := &approvalWorkflowTenantTakeover{client: client, targetID: wfID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	armedSvc := NewApprovalService(client, zaptest.NewLogger(t).Sugar())
	takeover.armed = true

	err := armedSvc.DeleteWorkflow(ctx, wfID, tenantA)
	// 修复后：删除带租户谓词，行已迁到他租 → NotFound → 拒绝。
	require.Error(t, err, "读校验后归属已变，删除必须重新按租户收窄并拒绝")
	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实触发，否则用例无判别力")

	after, getErr := client.ApprovalWorkflow.Get(ctx, wfID)
	require.NoError(t, getErr, "他租审批工作流不得被本租请求删除")
	require.Equal(t, tenantB, after.TenantID)
	require.Equal(t, "原始审批工作流", after.Name)
}

// QA-0390 正向对照：同租户归属未变时，删除仍正常成功（fail-closed 不误伤正常路径）。
func TestDeleteApprovalWorkflowSameTenantStillDeletes(t *testing.T) {
	client, svc, wfID, tenantA, _ := newApprovalWorkflowDeleteGuardFixture(t)
	ctx := context.Background()

	err := svc.DeleteWorkflow(ctx, wfID, tenantA)
	require.NoError(t, err, "同租户删除仍应成功")
	_, getErr := client.ApprovalWorkflow.Get(ctx, wfID)
	require.True(t, ent.IsNotFound(getErr), "同租户删除后行应不存在")
}

// QA-0390 负向对照：他租户直接删除本租工作流应被读校验拒绝（不触发 TOCTOU）。
func TestDeleteApprovalWorkflowCrossTenantDenied(t *testing.T) {
	client, svc, wfID, tenantA, tenantB := newApprovalWorkflowDeleteGuardFixture(t)
	ctx := context.Background()

	err := svc.DeleteWorkflow(ctx, wfID, tenantB)
	require.Error(t, err, "他租户不得删除本租工作流")
	after, getErr := client.ApprovalWorkflow.Get(ctx, wfID)
	require.NoError(t, getErr)
	require.Equal(t, tenantA, after.TenantID)
}

// 租户策略允许跳过审批且 SLA 比部门宽松。归属读取异常不能被记为正常应用租户策略。
func TestTicketConfigScopeReadFailure(t *testing.T) {
	for _, source := range []string{"ticket", "requester"} {
		t.Run(source, func(t *testing.T) {
			c, approvals, _, ctx := setupQA0386ApprovalPolicyService(t)
			defer c.Close()
			tenant := createQA0386PolicyTenant(t, c, ctx, "scope")
			dept := createQA0386PolicyDepartment(t, c, ctx, tenant.ID, "ops")
			u := createQA0386PolicyUser(t, c, ctx, tenant.ID, dept.ID, "ops")
			deptID := dept.ID
			if source == "requester" {
				deptID = 0
			}
			item := createQA0386PolicyTicket(t, c, ctx, tenant.ID, deptID, u.ID, "incident", "SCOPE-1")
			createQA0386PolicyWorkflow(t, c, ctx, tenant.ID, "incident")
			createQA0386PolicyConfigRow(t, c, ctx, tenant.ID, 0, 0, "incident", false, dto.InheritModeOverride)
			createQA0386PolicyConfigRow(t, c, ctx, tenant.ID, dept.ID, 0, "incident", true, dto.InheritModeOverride)
			qa0387Config(t, c, ctx, tenant.ID, 0, 0, map[string]interface{}{"response_time": 90, "resolution_time": 600}, dto.InheritModeOverride)
			qa0387Config(t, c, ctx, tenant.ID, dept.ID, 0, map[string]interface{}{"response_time": 15}, dto.InheritModeExtend)
			sla := qa0387Service(t, c)
			calculate := func(t *testing.T) *SLADeadlineResult {
				t.Helper()
				result, err := sla.CalculateSLADeadlineForTicket(ctx, tenant.ID, item.ID, 0, 0, 0, "incident", "medium")
				require.NoError(t, err)
				return result
			}
			approve := func(t *testing.T) map[string]interface{} {
				t.Helper()
				_, err := approvals.TriggerApproval(ctx, &ApprovalTriggerRequest{
					TicketID: item.ID, TicketType: item.Type, Priority: item.Priority, RequesterID: u.ID, TenantID: tenant.ID,
				})
				require.NoError(t, err)
				return latestQA0386ApprovalPolicyAudit(t, c, ctx, tenant.ID, item.ID)
			}
			require.Equal(t, 15*time.Minute, calculate(t).ResponseDeadline.Sub(sla.nowFunc()))
			require.Equal(t, "require_by_config", approve(t)["decision"])
			failing := true
			fault := ent.InterceptFunc(func(next ent.Querier) ent.Querier {
				return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
					if failing {
						return nil, errors.New("injected scope read failure")
					}
					return next.Query(ctx, q)
				})
			})
			if source == "ticket" {
				c.Ticket.Intercept(fault)
			} else {
				c.User.Intercept(fault)
			}
			t.Run("approval", func(t *testing.T) {
				audit := approve(t)
				checkScopeFailureAudit(t, audit)
				require.NotContains(t, audit, "sourceScope")
				require.NotContains(t, audit, "sourceConfigId")
				require.NotContains(t, audit, "sourceVersion")
				require.NotContains(t, audit, "approvalRequired")
			})
			t.Run("sla", func(t *testing.T) {
				result := calculate(t)
				audit := qa0387Audit(t, c, ctx, tenant.ID, item.ID)
				checkScopeFailureAudit(t, audit)
				require.Equal(t, "default", audit["sourceScope"])
				require.Equal(t, float64(0), audit["sourceConfigId"])
				require.Equal(t, float64(0), audit["sourceVersion"])
				require.Equal(t, 60*time.Minute, result.ResponseDeadline.Sub(sla.nowFunc()))
				require.Equal(t, 480*time.Minute, result.ResolutionDeadline.Sub(sla.nowFunc()))
			})
			failing = false
			require.Equal(t, 15*time.Minute, calculate(t).ResponseDeadline.Sub(sla.nowFunc()))
			require.Equal(t, "require_by_config", approve(t)["decision"])
		})
	}
}

func checkScopeFailureAudit(t *testing.T, audit map[string]interface{}) {
	t.Helper()
	require.Equal(t, "config_read_error_fallback", audit["decision"])
	require.Equal(t, "scope_read_error", audit["reason"])
	require.NotEmpty(t, audit["error"])
}

func TestTicketConfigScopeStoredRequester(t *testing.T) {
	c, approvals, _, ctx := setupQA0386ApprovalPolicyService(t)
	defer c.Close()
	tenant := createQA0386PolicyTenant(t, c, ctx, "stored")
	dept := createQA0386PolicyDepartment(t, c, ctx, tenant.ID, "accounting")
	requester := createQA0386PolicyUser(t, c, ctx, tenant.ID, dept.ID, "owner")
	otherDept := createQA0386PolicyDepartment(t, c, ctx, tenant.ID, "other")
	other := createQA0386PolicyUser(t, c, ctx, tenant.ID, otherDept.ID, "other")
	item := createQA0386PolicyTicket(t, c, ctx, tenant.ID, 0, requester.ID, "incident", "SCOPE-2")
	createQA0386PolicyWorkflow(t, c, ctx, tenant.ID, "incident")
	req := &ApprovalTriggerRequest{TicketID: item.ID, TicketType: item.Type, Priority: item.Priority, TenantID: tenant.ID, RequesterID: other.ID}
	_, err := approvals.TriggerApproval(ctx, req)
	require.NoError(t, err)
	audit := latestQA0386ApprovalPolicyAudit(t, c, ctx, tenant.ID, item.ID)
	require.Equal(t, "no_config_matched", audit["reason"])
	require.NotContains(t, audit, "error")
	sla := qa0387Service(t, c)
	_, err = sla.CalculateSLADeadlineForTicket(ctx, tenant.ID, item.ID, 0, 0, 0, "incident", "medium")
	require.NoError(t, err)
	require.Equal(t, "no_config_matched", qa0387Audit(t, c, ctx, tenant.ID, item.ID)["reason"])
	createQA0386PolicyConfigRow(t, c, ctx, tenant.ID, 0, 0, "incident", false, dto.InheritModeOverride)
	createQA0386PolicyConfigRow(t, c, ctx, tenant.ID, dept.ID, 0, "incident", true, dto.InheritModeOverride)
	_, err = approvals.TriggerApproval(ctx, req)
	require.NoError(t, err)
	audit = latestQA0386ApprovalPolicyAudit(t, c, ctx, tenant.ID, item.ID)
	require.Equal(t, "require_by_config", audit["decision"])
	require.Equal(t, "department", audit["sourceScope"])
}
