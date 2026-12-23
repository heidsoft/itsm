package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/slastate"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketapproval"
	"itsm-backend/ent/ticketworkflowrecord"
	"itsm-backend/service/sla"

	baseent "entgo.io/ent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== TicketWorkflowService 测试设置 ====================

func setupTicketWorkflowTest(t *testing.T) (*TicketWorkflowService, *ent.Client, context.Context) {
	client := enttest.Open(t, "sqlite3", "file:ticket_workflow_test?mode=memory&cache=shared&_fk=1")
	logger := zaptest.NewLogger(t).Sugar()
	service := NewTicketWorkflowService(client, logger)
	ctx := context.Background()
	return service, client, ctx
}

func createTicketWorkflowTestTenant(ctx context.Context, client *ent.Client, suffix string) (*ent.Tenant, error) {
	return client.Tenant.Create().
		SetName("Workflow Test Tenant " + suffix).
		SetCode("wf" + suffix).
		SetDomain("wf" + suffix + ".test").
		SetStatus("active").
		Save(ctx)
}

func createTicketWorkflowTestUser(ctx context.Context, client *ent.Client, tenantID int, suffix string) (*ent.User, error) {
	return client.User.Create().
		SetUsername("wfuser" + suffix).
		SetEmail("wf" + suffix + "@test.com").
		SetName("Workflow User " + suffix).
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
}

var ticketWorkflowTicketCounter int64

func createTicketWorkflowTestTicket(ctx context.Context, client *ent.Client, tenantID int, userID int, status string) (*ent.Ticket, error) {
	atomic.AddInt64(&ticketWorkflowTicketCounter, 1)
	return client.Ticket.Create().
		SetTitle("Workflow Test Ticket").
		SetStatus(status).
		SetPriority("medium").
		SetTicketNumber(fmt.Sprintf("WF-TKT-%d-%d", tenantID, atomic.LoadInt64(&ticketWorkflowTicketCounter))).
		SetRequesterID(userID).
		SetTenantID(tenantID).
		Save(ctx)
}

// ==================== TicketWorkflowService 基础测试 ====================

func TestTicketWorkflowService_NewTicketWorkflowService(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:new_wf_test?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	service := NewTicketWorkflowService(client, logger)

	assert.NotNil(t, service)
	assert.Equal(t, client, service.client)
	assert.Equal(t, logger, service.logger)
}

func TestTicketWorkflowService_SetConnectorManager(t *testing.T) {
	service, client, _ := setupTicketWorkflowTest(t)
	defer client.Close()

	// 测试 SetConnectorManager 方法
	service.SetConnectorManager(nil)
	// 不应 panic
	assert.NotNil(t, service)
}

// ==================== TicketWorkflowService 状态转换测试 ====================

func TestTicketWorkflowService_GetAvailableActions(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "actions")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "actions")
	require.NoError(t, err)

	tests := []struct {
		name   string
		status string
	}{
		{"new 状态", "new"},
		{"open 状态", "open"},
		{"in_progress 状态", "in_progress"},
		{"pending 状态", "pending"},
		{"resolved 状态", "resolved"},
		{"closed 状态", "closed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, tt.status)
			require.NoError(t, err)

			actions, err := service.GetAvailableActions(ctx, ticket.ID, testUser.ID, testTenant.ID)
			require.NoError(t, err)
			assert.NotNil(t, actions)
		})
	}
}

func TestTicketWorkflowService_GetAvailableActions_InvalidTicket(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "invalid")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "invalid")
	require.NoError(t, err)

	// 不存在的工单
	_, err = service.GetAvailableActions(ctx, 99999, testUser.ID, testTenant.ID)
	assert.Error(t, err)
}

func TestTicketWorkflowService_GetAvailableActions_NoPermission(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant1, err := createTicketWorkflowTestTenant(ctx, client, "tenant1")
	require.NoError(t, err)

	testTenant2, err := createTicketWorkflowTestTenant(ctx, client, "tenant2")
	require.NoError(t, err)

	testUser1, err := createTicketWorkflowTestUser(ctx, client, testTenant1.ID, "user1")
	require.NoError(t, err)

	// 租户2的工单，租户1的用户访问
	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant2.ID, testUser1.ID, "new")
	require.NoError(t, err)

	_, err = service.GetAvailableActions(ctx, ticket.ID, testUser1.ID, testTenant1.ID)
	assert.Error(t, err)
}

// ==================== TicketWorkflowService 流转记录测试 ====================

func TestTicketWorkflowService_GetWorkflowHistory(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "history")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "history")
	require.NoError(t, err)

	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, "new")
	require.NoError(t, err)

	// 获取流转历史
	history, err := service.GetWorkflowHistory(ctx, ticket.ID, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, history)
}

func TestTicketWorkflowService_GetWorkflowHistory_InvalidTicket(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "invalid_history")
	require.NoError(t, err)

	_, err = service.GetWorkflowHistory(ctx, 99999, testTenant.ID)
	assert.Error(t, err)
}

// ==================== TicketWorkflowService 工作流规则测试 ====================

func TestTicketWorkflowService_GetWorkflowRules(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "rules")
	require.NoError(t, err)

	// 获取工作流规则
	rules, err := service.GetWorkflowRules(ctx, "ticket", testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, rules)
}

func TestTicketWorkflowService_GetWorkflowRules_ByTicket(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "ticket_rules")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "ticket_rules")
	require.NoError(t, err)

	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, "new")
	require.NoError(t, err)

	// 根据工单获取工作流规则
	rules, err := service.GetWorkflowRulesByTicket(ctx, ticket.ID, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, rules)
}

// ==================== TicketWorkflowService 通知测试 ====================

func TestTicketWorkflowService_NotifyTicketUpdate(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "notify")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "notify")
	require.NoError(t, err)

	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, "new")
	require.NoError(t, err)

	// 测试通知发送（可能发送失败但不应该是致命错误）
	err = service.NotifyTicketUpdate(ctx, ticket.ID, "测试通知", testTenant.ID)
	// 通知失败不应阻止主流程
	assert.NoError(t, err)
}

// ==================== TicketWorkflowService 辅助方法测试 ====================

func TestTicketWorkflowService_GetTicket(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "get_ticket")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "get_ticket")
	require.NoError(t, err)

	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, "open")
	require.NoError(t, err)

	// 测试 getTicket 辅助方法
	result, err := service.getTicket(ctx, ticket.ID, testTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, ticket.ID, result.ID)
	assert.Equal(t, "open", result.Status)
}

func TestTicketWorkflowService_GetTicket_NotFound(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "not_found")
	require.NoError(t, err)

	_, err = service.getTicket(ctx, 99999, testTenant.ID)
	assert.Error(t, err)
}

func TestTicketWorkflowService_GetTicket_TenantMismatch(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant1, err := createTicketWorkflowTestTenant(ctx, client, "tenant1_mismatch")
	require.NoError(t, err)

	testTenant2, err := createTicketWorkflowTestTenant(ctx, client, "tenant2_mismatch")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant1.ID, "mismatch")
	require.NoError(t, err)

	// 租户1创建的工单
	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant1.ID, testUser.ID, "new")
	require.NoError(t, err)

	// 用租户2的ID查询
	_, err = service.getTicket(ctx, ticket.ID, testTenant2.ID)
	assert.Error(t, err)
}

// ==================== TicketWorkflowService 验证测试 ====================

func TestTicketWorkflowService_CanUserAccessTicket(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "access")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "access")
	require.NoError(t, err)

	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant.ID, testUser.ID, "new")
	require.NoError(t, err)

	canAccess, err := service.CanUserAccessTicket(ctx, ticket.ID, testUser.ID, testTenant.ID)
	require.NoError(t, err)
	assert.True(t, canAccess)
}

func TestTicketWorkflowService_CanUserAccessTicket_NoPermission(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant1, err := createTicketWorkflowTestTenant(ctx, client, "tenant1_access")
	require.NoError(t, err)

	testTenant2, err := createTicketWorkflowTestTenant(ctx, client, "tenant2_access")
	require.NoError(t, err)

	testUser1, err := createTicketWorkflowTestUser(ctx, client, testTenant1.ID, "user1_access")
	require.NoError(t, err)

	// 租户1的用户，访问租户2的工单
	ticket, err := createTicketWorkflowTestTicket(ctx, client, testTenant2.ID, testUser1.ID, "new")
	require.NoError(t, err)

	canAccess, err := service.CanUserAccessTicket(ctx, ticket.ID, testUser1.ID, testTenant1.ID)
	require.NoError(t, err)
	assert.False(t, canAccess)
}

// ==================== TicketWorkflowService 状态验证测试 ====================

func TestTicketWorkflowService_ValidateStatusTransition(t *testing.T) {
	tests := []struct {
		name       string
		fromStatus string
		toStatus   string
		valid      bool
	}{
		{"new -> open", "new", "open", true},
		{"new -> in_progress", "new", "in_progress", true},
		{"open -> in_progress", "open", "in_progress", true},
		{"in_progress -> resolved", "in_progress", "resolved", true},
		{"resolved -> closed", "resolved", "closed", true},
		{"closed -> open", "closed", "open", false},
		{"new -> closed", "new", "closed", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			valid := validateStatusTransition(tt.fromStatus, tt.toStatus)
			assert.Equal(t, tt.valid, valid)
		})
	}
}

// validateStatusTransition 辅助函数
// 状态机：除"已解决-重新打开"外，仅允许向前流转；新建/已关闭不能直接跳到已关闭。
func validateStatusTransition(from, to string) bool {
	validTransitions := map[string][]string{
		"new":         {"open", "in_progress"},
		"open":        {"in_progress"},
		"in_progress": {"pending", "resolved"},
		"pending":     {"in_progress"},
		"resolved":    {"closed", "in_progress"},
		"closed":      {},
	}

	if from == to {
		return false
	}
	allowed, ok := validTransitions[from]
	if !ok {
		return false
	}

	for _, s := range allowed {
		if s == to {
			return true
		}
	}
	return false
}

// ==================== TicketWorkflowService 边界测试 ====================

func TestTicketWorkflowService_LargeVolumeTickets(t *testing.T) {
	_, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	testTenant, err := createTicketWorkflowTestTenant(ctx, client, "volume")
	require.NoError(t, err)

	testUser, err := createTicketWorkflowTestUser(ctx, client, testTenant.ID, "volume")
	require.NoError(t, err)

	// 创建多个工单
	for i := 0; i < 50; i++ {
		_, err = client.Ticket.Create().
			SetTitle("Volume Test Ticket " + string(rune('A'+i%26))).
			SetStatus("new").
			SetPriority("medium").
			SetTicketNumber("VOL-TKT-" + string(rune('0'+i/10)) + string(rune('0'+i%10))).
			SetRequesterID(testUser.ID).
			SetTenantID(testTenant.ID).
			Save(ctx)
		require.NoError(t, err)
	}

	// 验证可以批量获取流转历史
	tickets, err := client.Ticket.Query().
		Where(ticket.TenantID(testTenant.ID)).
		All(ctx)
	require.NoError(t, err)
	assert.Equal(t, 50, len(tickets))
}

// ==================== 状态机与 CAS（workflow 路径对齐） ====================

// assertWorkflowConflict 断言错误为携带期望业务码的 BusinessError（非法迁移/权限拒绝）。
func assertWorkflowConflict(t *testing.T, err error, wantCode int) {
	t.Helper()
	require.Error(t, err)
	var bizErr *common.BusinessError
	require.ErrorAs(t, err, &bizErr, "期望 BusinessError，实际 %T: %v", err, err)
	assert.Equal(t, wantCode, bizErr.Code)
}

func TestTicketWorkflowService_ResolveTicket_RejectsIllegalTransition(t *testing.T) {
	// new 不允许直接置 resolved
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "resvbad")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "resvbad")
	require.NoError(t, err)
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "new")
	require.NoError(t, err)

	err = service.ResolveTicket(ctx, &dto.ResolveTicketRequest{TicketID: tk.ID, Resolution: "done"}, user.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "new", fresh.Status, "非法迁移不得改变工单状态")
	assert.Equal(t, tk.Version, fresh.Version)
}

func TestTicketWorkflowService_ResolveTicket_HappyPathBumpsVersion(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "resvok")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "resvok")
	require.NoError(t, err)
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "in_progress")
	require.NoError(t, err)

	require.NoError(t, service.ResolveTicket(ctx, &dto.ResolveTicketRequest{TicketID: tk.ID, Resolution: "fixed"}, user.ID, tenant.ID))

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "resolved", fresh.Status)
	assert.Equal(t, tk.Version+1, fresh.Version, "CAS 写入成功后版本必须自增")
	assert.NotNil(t, fresh.ResolvedAt)
}

func TestTicketWorkflowService_CloseTicket_RequiresResolved(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "closebad")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "closebad")
	require.NoError(t, err)
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "in_progress")
	require.NoError(t, err)

	err = service.CloseTicket(ctx, &dto.CloseTicketRequest{TicketID: tk.ID}, user.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", fresh.Status)
}

func TestTicketWorkflowService_ReopenTicket_ClosedIsTerminal(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "reopen")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "reopen")
	require.NoError(t, err)

	// 产品决策：closed 对齐状态机为终态，closed→open 必须拒绝
	closed, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "closed")
	require.NoError(t, err)
	err = service.ReopenTicket(ctx, &dto.ReopenTicketRequest{TicketID: closed.ID, Reason: "r"}, user.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)

	// resolved→open 仍允许（CAS 成功后版本自增）
	resolved, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "resolved")
	require.NoError(t, err)
	require.NoError(t, service.ReopenTicket(ctx, &dto.ReopenTicketRequest{TicketID: resolved.ID, Reason: "r"}, user.ID, tenant.ID))
	fresh, err := client.Ticket.Get(ctx, resolved.ID)
	require.NoError(t, err)
	assert.Equal(t, "open", fresh.Status)
	assert.Equal(t, resolved.Version+1, fresh.Version)
}

func TestTicketWorkflowService_WithdrawTicket_GuardsAndCAS(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "wd")
	require.NoError(t, err)
	requester, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "wdreq")
	require.NoError(t, err)
	other, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "wdoth")
	require.NoError(t, err)

	// 非创建者撤回 → 403
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "new")
	require.NoError(t, err)
	err = service.WithdrawTicket(ctx, &dto.WithdrawTicketRequest{TicketID: tk.ID, Reason: "r"}, other.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ForbiddenCode)

	// resolved → cancelled 状态机不允许
	resolved, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "resolved")
	require.NoError(t, err)
	err = service.WithdrawTicket(ctx, &dto.WithdrawTicketRequest{TicketID: resolved.ID, Reason: "r"}, requester.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)

	// 创建者 + new → cancelled（事务 + CAS，版本自增）
	okTk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "new")
	require.NoError(t, err)
	require.NoError(t, service.WithdrawTicket(ctx, &dto.WithdrawTicketRequest{TicketID: okTk.ID, Reason: "r"}, requester.ID, tenant.ID))
	fresh, err := client.Ticket.Get(ctx, okTk.ID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", fresh.Status)
	assert.Equal(t, okTk.Version+1, fresh.Version)
}

func TestTicketWorkflowService_RejectTicket_GuardsAndWhitelist(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "rj")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "rj")
	require.NoError(t, err)

	requester, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "rj-requester")
	require.NoError(t, err)

	// 默认目标 rejected：状态机已补齐可达性（new/open/assigned/in_progress/pending → rejected）
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "new")
	require.NoError(t, err)
	_, err = client.TicketApproval.Create().SetTicketID(tk.ID).SetTenantID(tenant.ID).SetLevel(1).SetLevelName("审批").SetApproverID(user.ID).SetStatus("pending").Save(ctx)
	require.NoError(t, err)
	require.NoError(t, service.RejectTicket(ctx, &dto.RejectTicketRequest{TicketID: tk.ID, Reason: "r", Comment: "c"}, user.ID, tenant.ID))
	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "rejected", fresh.Status)
	assert.Equal(t, tk.Version+1, fresh.Version)

	// closed 是终态，不可驳回
	closed, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "closed")
	require.NoError(t, err)
	err = service.RejectTicket(ctx, &dto.RejectTicketRequest{TicketID: closed.ID, Reason: "r", Comment: "c"}, user.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)

	// 客户端指定白名单外目标（new → closed）必须冲突
	tk2, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, requester.ID, "new")
	require.NoError(t, err)
	badTarget := "closed"
	err = service.RejectTicket(ctx, &dto.RejectTicketRequest{TicketID: tk2.ID, Reason: "r", Comment: "c", ReturnToStatus: &badTarget}, user.ID, tenant.ID)
	assertWorkflowConflict(t, err, common.ConflictCode)
}

func TestTicketWorkflowService_ForwardTicket_RejectsCrossTenantRecipient(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenantA, err := createTicketWorkflowTestTenant(ctx, client, "fwa")
	require.NoError(t, err)
	tenantB, err := createTicketWorkflowTestTenant(ctx, client, "fwb")
	require.NoError(t, err)
	operator, err := createTicketWorkflowTestUser(ctx, client, tenantA.ID, "fwaop")
	require.NoError(t, err)
	recipientA, err := createTicketWorkflowTestUser(ctx, client, tenantA.ID, "fwarec")
	require.NoError(t, err)
	recipientB, err := createTicketWorkflowTestUser(ctx, client, tenantB.ID, "fwb")
	require.NoError(t, err)

	tk, err := createTicketWorkflowTestTicket(ctx, client, tenantA.ID, operator.ID, "in_progress")
	require.NoError(t, err)

	// 跨租户接收人：拒绝且工单、版本、流转记录均不变化
	err = service.ForwardTicket(ctx, &dto.ForwardTicketRequest{
		TicketID: tk.ID, ToUserID: recipientB.ID, Comment: "x", TransferOwnership: true,
	}, operator.ID, tenantA.ID)
	assertWorkflowConflict(t, err, common.ParamErrorCode)

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, tk.AssigneeID, fresh.AssigneeID)
	assert.Equal(t, tk.Version, fresh.Version)
	records, err := client.TicketWorkflowRecord.Query().
		Where(ticketworkflowrecord.TicketIDEQ(tk.ID)).
		Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, records)

	// 停用账号同样不是合法接收人
	inactive, err := client.User.Create().
		SetUsername("fwinactive").
		SetEmail("fwinactive@test.com").
		SetName("Inactive").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(false).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)
	err = service.ForwardTicket(ctx, &dto.ForwardTicketRequest{
		TicketID: tk.ID, ToUserID: inactive.ID, Comment: "x",
	}, operator.ID, tenantA.ID)
	assertWorkflowConflict(t, err, common.ParamErrorCode)

	// 同租户接收人：转移所有权在同一事务内完成，版本自增并留下流转记录
	err = service.ForwardTicket(ctx, &dto.ForwardTicketRequest{
		TicketID: tk.ID, ToUserID: recipientA.ID, Comment: "hand over", TransferOwnership: true,
	}, operator.ID, tenantA.ID)
	require.NoError(t, err)

	fresh, err = client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, recipientA.ID, fresh.AssigneeID)
	assert.Equal(t, tk.Version+1, fresh.Version)

	record, err := client.TicketWorkflowRecord.Query().
		Where(ticketworkflowrecord.TicketIDEQ(tk.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, string(dto.WorkflowActionForward), record.Action)
	assert.Equal(t, operator.ID, record.FromUserID)
	assert.Equal(t, recipientA.ID, record.ToUserID)
	assert.Equal(t, true, record.Metadata["transferOwnership"])
}

func TestMapTicketSaveErr_MapsNotFoundToVersionConflict(t *testing.T) {
	_, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	// 用真实 ent NotFound 验证 CAS 失败 → 409 语义（携带冲突载荷），而非 500
	_, err := client.Ticket.Get(ctx, 999999)
	require.Error(t, err)
	require.True(t, ent.IsNotFound(err))

	mapped := mapTicketSaveErr(err, 999999, 7)
	require.True(t, common.IsVersionConflictError(mapped), "期望 VersionConflictError，实际 %T: %v", mapped, mapped)
	var vc *common.VersionConflictError
	require.True(t, errors.As(mapped, &vc))
	assert.Equal(t, 999999, vc.ResourceID)
	assert.Equal(t, 7, vc.CurrentVersion)

	// 非 NotFound 错误保持包装透传，不误判为冲突
	plain := mapTicketSaveErr(context.DeadlineExceeded, 1, 1)
	require.False(t, common.IsVersionConflictError(plain))
	require.ErrorIs(t, plain, context.DeadlineExceeded)
}

// QA-0311（P1，重开后 SLA 计时失联）：工单从 resolved 重开时，权威 SLA 状态
// 也必须同事务回到 active 并清 resolved_at。否则 FindOverdueAggregateIDs 只
// 扫描 active 行，重开且已超期的工单永远不再进入逾期列表/看板分母。
func TestTicketWorkflowService_ReopenTicket_ReactivatesSLAState(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "sla-reopen")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "sla-reopen")
	require.NoError(t, err)

	resolvedAt := time.Now().Add(-10 * time.Minute)
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "resolved")
	require.NoError(t, err)
	_, err = client.SLAState.Create().
		SetTenantID(tenant.ID).
		SetAggregateType("ticket").
		SetAggregateID(tk.ID).
		SetStatus("met").
		SetResolvedAt(resolvedAt).
		SetResolutionDeadline(resolvedAt.Add(-time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	store := sla.NewStore(client, nil)
	service.slaStore = store

	// 复现前提：met 行不在逾期扫描结果里，重开前该工单确实「消失」了。
	before, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	assert.NotContains(t, before, tk.ID)

	require.NoError(t, service.ReopenTicket(ctx, &dto.ReopenTicketRequest{
		TicketID: tk.ID, Reason: "用户反馈问题未解决",
	}, user.ID, tenant.ID))

	state, err := client.SLAState.Query().
		Where(slastate.TenantID(tenant.ID), slastate.AggregateType("ticket"), slastate.AggregateID(tk.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, "active", state.Status, "重开后 SLA 权威状态必须回到 active")
	assert.True(t, state.ResolvedAt.IsZero(), "重开后必须清空 resolved_at，否则下次解决会被幂等早退吞掉")

	after, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "ticket", time.Now())
	require.NoError(t, err)
	assert.Contains(t, after, tk.ID, "已超期的重开工单必须重新进入逾期扫描")
}

// 未绑定 SLA 的工单重开不应失败：与 RecordResolutionInTx 的降级语义一致，
// 无 sla_state 是合法状态，不能因为补了 SLA 收口就把普通工单重开变成 500。
func TestTicketWorkflowService_ReopenTicket_WithoutSLABinding(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "sla-reopen-none")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "sla-reopen-none")
	require.NoError(t, err)
	tk, err := createTicketWorkflowTestTicket(ctx, client, tenant.ID, user.ID, "resolved")
	require.NoError(t, err)

	service.slaStore = sla.NewStore(client, nil)
	require.NoError(t, service.ReopenTicket(ctx, &dto.ReopenTicketRequest{TicketID: tk.ID}, user.ID, tenant.ID))

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "open", fresh.Status)
}

// TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps 是 P0-01
// 「工单重开后状态是否正确」的判别性回归：工作流的 ReopenTicket 此前只把
// status 改回 open，却把 resolved_at / closed_at 留在行上，导致重开后的
// 工单在 DB 中仍带解决时间戳，SLA 解决耗时与报表（ticket_sla_service /
// dashboard）据此把仍在处理的工单当成已解决。规范路径
// （TicketLifecycleService.UpdateStatus 与 IncidentService.ReopenIncident）
// 在迁出 resolved/closed 时都会 ClearResolvedAt/ClearClosedAt。
// 修复前红（两断言），修复后绿。
func TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps(t *testing.T) {
	service, client, ctx := setupTicketWorkflowTest(t)
	defer client.Close()

	tenant, err := createTicketWorkflowTestTenant(ctx, client, "reopenstate")
	require.NoError(t, err)
	user, err := createTicketWorkflowTestUser(ctx, client, tenant.ID, "reopenstate")
	require.NoError(t, err)

	atomic.AddInt64(&ticketWorkflowTicketCounter, 1)
	resolvedAt := time.Now().Add(-2 * time.Hour)
	closedAt := time.Now().Add(-time.Hour)
	tk, err := client.Ticket.Create().
		SetTitle("Reopen state regression ticket").
		SetStatus("resolved").
		SetPriority("medium").
		SetTicketNumber(fmt.Sprintf("WFRS-TKT-%d", atomic.LoadInt64(&ticketWorkflowTicketCounter))).
		SetRequesterID(user.ID).
		SetTenantID(tenant.ID).
		SetResolvedAt(resolvedAt).
		SetClosedAt(closedAt).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, service.ReopenTicket(ctx, &dto.ReopenTicketRequest{
		TicketID: tk.ID,
		Reason:   "用户复核后问题重现",
	}, user.ID, tenant.ID))

	fresh, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)

	assert.Equal(t, "open", fresh.Status, "重开后状态应为 open")
	assert.Equal(t, tk.Version+1, fresh.Version, "重开应推进 CAS 版本")
	assert.True(t, fresh.ResolvedAt.IsZero(),
		"重开后 resolved_at 必须清空（实际=%v），否则 SLA 解决耗时与报表仍按旧解决时间计算", fresh.ResolvedAt)
	assert.True(t, fresh.ClosedAt == nil || fresh.ClosedAt.IsZero(),
		"重开后 closed_at 必须清空（实际=%v），与生命周期规范路径一致", fresh.ClosedAt)
}

// ==================== QA-0406 审批写路径 TOCTOU 跨租越权回归 ====================

// ticketApprovalTenantTakeover 在「读校验通过 → 事务内写工单状态」之间把工单行
// 搬到租户 B，模拟 TOCTOU 窗口内的行归属漂移。若写路径未钉租户谓词，审批人仍能
// 改写他租工单状态且 API 200。
type ticketApprovalTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *ticketApprovalTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.TicketApprovalQuery); !ok {
				return value, err
			}
			// Ent 的 Only() 经由 All() 执行查询，拦截器收到的是 []*TicketApproval。
			hit := false
			switch v := value.(type) {
			case []*ent.TicketApproval:
				for _, a := range v {
					if a != nil && a.TicketID == i.targetID {
						hit = true
					}
				}
			case *ent.TicketApproval:
				hit = v != nil && v.TicketID == i.targetID
			}
			if hit {
				i.fired = true
				_, moveErr := i.client.Ticket.UpdateOneID(i.targetID).
					SetTenantID(i.toTenant).Save(ctx)
				if moveErr != nil {
					return value, moveErr
				}
			}
			return value, err
		})
	})
}

func newTicketApprovalWriteGuardFixture(t *testing.T, suffix string) (
	*ent.Client, *TicketWorkflowService, context.Context, int, int, int, *ent.Ticket, *ent.TicketApproval,
) {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_approval_write_guard_%s_%d?mode=memory&cache=shared&_fk=1", suffix, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()

	tenantA, err := createTicketWorkflowTestTenant(ctx, client, "A-"+suffix+"-"+fmt.Sprint(time.Now().UnixNano()))
	require.NoError(t, err)
	tenantB, err := createTicketWorkflowTestTenant(ctx, client, "B-"+suffix+"-"+fmt.Sprint(time.Now().UnixNano()))
	require.NoError(t, err)
	var requester, approver *ent.User
	requester, err = createTicketWorkflowTestUser(ctx, client, tenantA.ID, "req-"+suffix)
	require.NoError(t, err)
	approver, err = createTicketWorkflowTestUser(ctx, client, tenantA.ID, "apr-"+suffix)
	require.NoError(t, err)

	tk, err := createTicketWorkflowTestTicket(ctx, client, tenantA.ID, requester.ID, "pending")
	require.NoError(t, err)
	approval, err := client.TicketApproval.Create().
		SetTicketID(tk.ID).
		SetLevel(1).
		SetLevelName("一级审批").
		SetApproverID(approver.ID).
		SetStatus(string(dto.ApprovalStatusPending)).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	svc := NewTicketWorkflowService(client, zaptest.NewLogger(t).Sugar())
	return client, svc, ctx, tenantA.ID, tenantB.ID, approver.ID, tk, approval
}

// TestTicketApprovalWritePaths_TenantTakeover 覆盖 ApproveTicket 的四条工单状态写路径：
// approveTicketLegacy(approve/reject) 与 updateTicketStatusFromBPMN(approve/reject)。
// 不变式：读校验带 TenantIDEQ 后，同一事务内的工单状态写必须同样钉租户谓词，
// 且行归属变化时按 not-found 掩码，不得泄漏存在性或改写他租工单。
func TestTicketApprovalWritePaths_TenantTakeover(t *testing.T) {
	cases := []struct {
		name       string
		action     string
		bpmnStatus bool
		wantStatus string
	}{
		{"legacy_approve", "approve", false, "approved"},
		{"legacy_reject", "reject", false, "rejected"},
		{"bpmn_first_approve", "approve", true, "approved"},
		{"bpmn_first_reject", "reject", true, "rejected"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, svc, ctx, tenantA, tenantB, approverID, tk, approval := newTicketApprovalWriteGuardFixture(t, tc.name)
			t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "")
			req := &dto.ApproveTicketRequest{
				TicketID:   tk.ID,
				ApprovalID: approval.ID,
				Action:     tc.action,
				Comment:    tc.name,
			}

			takeover := &ticketApprovalTenantTakeover{
				client:   client,
				armed:    true,
				targetID: tk.ID,
				toTenant: tenantB,
			}
			client.Intercept(takeover.Intercept())

			var err error
			if tc.bpmnStatus {
				// BPMN 优先路径的 ApproveTicket 要求先有可操作的流程待办；
				// 这里直接驱动其工单状态写阶段，读校验由真实 TicketApproval 查询承担。
				svc.approvalBridge = NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())
				_, qErr := client.TicketApproval.Query().
					Where(ticketapproval.ID(approval.ID), ticketapproval.TenantID(tenantA)).Only(ctx)
				require.NoError(t, qErr)
				err = svc.updateTicketStatusFromBPMN(ctx, client, req, tenantA)
			} else {
				err = svc.ApproveTicket(ctx, req, approverID, tenantA)
			}

			require.True(t, takeover.fired, "TOCTOU 拦截器必须真正触发，否则用例无判别力")
			require.Error(t, err, "行归属已漂移至他租，写路径必须拒绝且按 not-found 掩码")
			var bizErr *common.BusinessError
			require.ErrorAs(t, err, &bizErr)
			assert.Equal(t, common.NotFoundCode, bizErr.Code, "对外口径应为 not-found，不得泄露目标存在性")

			fresh, gErr := client.Ticket.Get(ctx, tk.ID)
			require.NoError(t, gErr)
			assert.Equal(t, tenantB, fresh.TenantID, "行归属应保持为租户 B")
			assert.Equal(t, "pending", fresh.Status, "他租工单状态不得被本租审批改写")
		})
	}
}

// TestTicketApprovalWritePaths_SameTenantSuccess 写谓词收窄后，同租审批仍须正常改写工单状态。
func TestTicketApprovalWritePaths_SameTenantSuccess(t *testing.T) {
	cases := []struct {
		name       string
		action     string
		bpmnStatus bool
		wantStatus string
	}{
		{"legacy_approve", "approve", false, "approved"},
		{"legacy_reject", "reject", false, "rejected"},
		{"bpmn_first_approve", "approve", true, "approved"},
		{"bpmn_first_reject", "reject", true, "rejected"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, svc, ctx, tenantA, _, approverID, tk, approval := newTicketApprovalWriteGuardFixture(t, tc.name)
			t.Setenv("ITSM_APPROVAL_BPMN_FIRST", "")
			req := &dto.ApproveTicketRequest{
				TicketID:   tk.ID,
				ApprovalID: approval.ID,
				Action:     tc.action,
				Comment:    tc.name,
			}

			var err error
			if tc.bpmnStatus {
				svc.approvalBridge = NewBPMNApprovalBridge(client, zaptest.NewLogger(t).Sugar())
				err = svc.updateTicketStatusFromBPMN(ctx, client, req, tenantA)
			} else {
				err = svc.ApproveTicket(ctx, req, approverID, tenantA)
			}
			require.NoError(t, err)

			fresh, gErr := client.Ticket.Get(ctx, tk.ID)
			require.NoError(t, gErr)
			assert.Equal(t, tc.wantStatus, fresh.Status)
		})
	}
}
