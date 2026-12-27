package service

import (
	"context"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/tickettype"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestResolveApprover_DynamicRoleUsesRequestContext 验证 i2 当 assigneeType
// 是 dept_manager/team_leader/project_manager 时，优先使用 ApprovalTriggerRequest 中的
// DepartmentID/TeamID/ProjectID，不再硬依赖从 assigneeValue 解析。
//
// 由于数据库查询路径需要 ent+sqlite，本测试只覆盖「上下文选择 + assigneeValue 解析」分支：
// 通过 nil req 或显式 req.DepartmentID 都能进入一致的逻辑路径。
func TestResolveApprover_DynamicRoleUsesRequestContext(t *testing.T) {
	service := &ApprovalService{
		client: nil, // 不会被本测试调用，因为解析前会因 scopeID=0 提前返回
		logger: zaptest.NewLogger(t).Sugar(),
	}
	ctx := context.Background()

	tests := []struct {
		name          string
		assigneeType  string
		assigneeValue string
		req           *ApprovalTriggerRequest
		wantErrSubstr string
	}{
		{
			name:          "dept_manager without req context returns explicit error",
			assigneeType:  "dept_manager",
			assigneeValue: "",
			req:           nil,
			wantErrSubstr: "缺少有效的范围 ID",
		},
		{
			name:          "dept_manager with req context still errors on missing id",
			assigneeType:  "dept_manager",
			assigneeValue: "",
			req:           &ApprovalTriggerRequest{TenantID: 1},
			wantErrSubstr: "缺少有效的范围 ID",
		},
		{
			name:          "team_leader falls through to error without scope id",
			assigneeType:  "team_leader",
			assigneeValue: "",
			req:           &ApprovalTriggerRequest{TenantID: 1},
			wantErrSubstr: "缺少有效的范围 ID",
		},
		{
			name:          "project_manager falls through to error without scope id",
			assigneeType:  "project_manager",
			assigneeValue: "",
			req:           &ApprovalTriggerRequest{TenantID: 1},
			wantErrSubstr: "缺少有效的范围 ID",
		},
		{
			name:          "temp_team_leader falls through to error without scope id",
			assigneeType:  "temp_team_leader",
			assigneeValue: "",
			req:           &ApprovalTriggerRequest{TenantID: 1},
			wantErrSubstr: "缺少有效的范围 ID",
		},
		{
			name:          "amount_based with empty assignee value returns explicit error",
			assigneeType:  "amount_based",
			assigneeValue: "",
			req:           &ApprovalTriggerRequest{TenantID: 1, Amount: 100},
			wantErrSubstr: "requires assignee_value thresholds",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := service.resolveApprover(ctx, tt.assigneeType, tt.assigneeValue, 1, 100, tt.req)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErrSubstr)
		})
	}
}

// TestResolveTenantAdminApprover_RequiresClientAndTenant 验证服务未初始化或租户
// 无效时立即返回错误（fail closed）。
func TestResolveTenantAdminApprover_RequiresClientAndTenant(t *testing.T) {
	service := &ApprovalService{client: nil, logger: zaptest.NewLogger(t).Sugar()}

	t.Run("nil client returns error", func(t *testing.T) {
		_, _, err := service.resolveTenantAdminApprover(context.Background(), 1)
		require.Error(t, err)
	})

	t.Run("zero tenant returns error", func(t *testing.T) {
		_, _, err := service.resolveTenantAdminApprover(context.Background(), 0)
		require.Error(t, err)
	})
}

// TestEnrichApproverContext_NilSafe 验证 enrichApproverContext 对 nil req 不会 panic，
// 且对显式给出的 ID 不会被覆盖。
func TestEnrichApproverContext_NilSafe(t *testing.T) {
	service := &ApprovalService{client: nil, logger: zaptest.NewLogger(t).Sugar()}

	t.Run("nil request is a no-op", func(t *testing.T) {
		assert.NotPanics(t, func() {
			service.enrichApproverContext(context.Background(), nil)
		})
	})

	t.Run("explicit department id is preserved", func(t *testing.T) {
		req := &ApprovalTriggerRequest{
			TenantID:     1,
			TicketID:     999,
			RequesterID:  123,
			DepartmentID: 42,
		}
		// client=nil 导致后续查询会失败，但显式 ID 必须保留
		service.enrichApproverContext(context.Background(), req)
		assert.Equal(t, 42, req.DepartmentID)
	})
}

// QA-0336 — 规则自动分派把工单指派给跨租户/已停用用户（P1，API 200 但 DB 状态错误 +
// 跨租户引用注入）。
//
// 规则由租户管理员创建，actions.value 是一个用户 ID。`executeRuleAction` 只做类型断言
// 与取模，不校验该 ID 是否属于当前租户、是否激活；`AutoAssignWithRule` 与
// `tryRuleBasedAssignment` 拿到这个裸 ID 后直接 `SetAssigneeID` 落库。对比之下，
// `ForwardTicket`（`POST /tickets/:id/forward`）与 `AssignTicket`（手动/智能分配）
// 都带 `user.TenantIDEQ(tenantID)` + `Active(true)` 谓词。于是：
//
//	① 管理员误配或被篡改的规则指向他租用户 → 工单 assignee_id 指向他租账号，
//	   本租处理人看不到、他租账号也查不到这张单（跨租户悬空引用）；
//	② 指向已停用用户 → 工单指派给无法登录的账号，业务闭环断裂；
//	③ API 仍返回 200 + AssignedTo，数据库状态与「成功分派」语义不符。
//
// 本用例覆盖 TicketType 绑定规则入口（AutoAssignWithRule，工单创建即自动分派）与
// auto-assign 入口（tryRuleBasedAssignment）共用的被指派人解析面。
func TestRuleAutoAssignRejectsForeignAndInactiveAssignee(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenantA := client.Tenant.Create().SetName("qa0336-a").SetCode("qa0336-a").
		SetDomain("a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("qa0336-b").SetCode("qa0336-b").
		SetDomain("b.example.com").SetStatus("active").SaveX(ctx)

	mkUser := func(username string, tenant *ent.Tenant, active bool) *ent.User {
		return client.User.Create().
			SetUsername(username).SetEmail(username + "@example.com").SetName(username).
			SetPasswordHash("hash").SetRole("agent").SetActive(active).SetTenantID(tenant.ID).SaveX(ctx)
	}
	validInA := mkUser("qa0336-valid", tenantA, true)
	foreignInB := mkUser("qa0336-foreign", tenantB, true)
	inactiveInA := mkUser("qa0336-inactive", tenantA, false)

	ruleSvc := NewTicketAssignmentRuleService(client, logger)
	smartSvc := NewTicketAssignmentSmartService(client, logger,
		NewTicketAssignmentService(client, logger), ruleSvc)

	// mkRule 造一条无条件的 user 动作规则，value 为被指派人 ID。
	mkRule := func(name string, assigneeID int) *ent.TicketAssignmentRule {
		return client.TicketAssignmentRule.Create().
			SetName(name).SetPriority(10).SetConditions(nil).
			SetActions(map[string]interface{}{"type": "user", "value": float64(assigneeID)}).
			SetIsActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	}

	newTicket := func(number string) *ent.Ticket {
		return client.Ticket.Create().SetTicketNumber(number).SetTitle("QA0336").
			SetStatus("open").SetPriority("high").SetRequesterID(validInA.ID).
			SetTenantID(tenantA.ID).SaveX(ctx)
	}

	t.Run("cross-tenant assignee rejected by bound-rule entry", func(t *testing.T) {
		rule := mkRule("foreign", foreignInB.ID)
		tk := newTicket("QA0336-FOREIGN")
		_, err := smartSvc.AutoAssignWithRule(ctx, tk.ID, tenantA.ID, rule.ID)
		require.Error(t, err, "他租用户不得作为被指派人：必须拒绝而不是 200 落库")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		require.NotEqual(t, foreignInB.ID, fresh.AssigneeID, "他租用户 ID 不得写入 assignee_id")
	})

	t.Run("inactive assignee rejected by bound-rule entry", func(t *testing.T) {
		rule := mkRule("inactive", inactiveInA.ID)
		tk := newTicket("QA0336-INACTIVE")
		_, err := smartSvc.AutoAssignWithRule(ctx, tk.ID, tenantA.ID, rule.ID)
		require.Error(t, err, "已停用用户不得作为被指派人")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		require.NotEqual(t, inactiveInA.ID, fresh.AssigneeID)
	})

	t.Run("valid active same-tenant assignee still accepted", func(t *testing.T) {
		rule := mkRule("valid", validInA.ID)
		tk := newTicket("QA0336-VALID")
		resp, err := smartSvc.AutoAssignWithRule(ctx, tk.ID, tenantA.ID, rule.ID)
		require.NoError(t, err, "正控制：本租激活用户必须仍可自动分派")
		require.NotNil(t, resp)
		require.NotNil(t, resp.AssignedTo)
		require.Equal(t, validInA.ID, *resp.AssignedTo)
		fresh := client.Ticket.GetX(ctx, tk.ID)
		require.Equal(t, validInA.ID, fresh.AssigneeID)
	})

	t.Run("cross-tenant assignee rejected by auto-assign entry", func(t *testing.T) {
		// tryRuleBasedAssignment 按优先级降序取第一条匹配规则。给本子例规则最高优先级，
		// 保证它先于其它子例规则被命中：修复前必然写入他租 ID（精确红），修复后被拒
		// 并 continue 到下一条合法规则。
		rule := client.TicketAssignmentRule.Create().
			SetName("foreign-auto").SetPriority(100).SetConditions(nil).
			SetActions(map[string]interface{}{"type": "user", "value": float64(foreignInB.ID)}).
			SetIsActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
		require.NotZero(t, rule.ID)
		tk := newTicket("QA0336-AUTO")
		resp, err := smartSvc.AutoAssign(ctx, tk.ID, tenantA.ID)
		require.NoError(t, err, "规则被拒后应降级到其它规则/智能分配，而不是整体失败")
		if resp != nil && resp.AssignedTo != nil {
			require.NotEqual(t, foreignInB.ID, *resp.AssignedTo)
		}
		fresh := client.Ticket.GetX(ctx, tk.ID)
		require.NotEqual(t, foreignInB.ID, fresh.AssigneeID, "auto-assign 入口同样不得写入他租 assignee")
	})
}

// QA-0444 — 工单类型绑定分派规则执行成功却不落执行统计（executionCount 恒 0、
// lastExecutedAt 为空）。`AutoAssignWithRule` 是工单类型绑定规则的运行时入口
// （ticket_service.CreateTicket → AutoAssignWithRule），它在写入 assignee_id 后直接返回，
// 漏掉了与 tryRuleBasedAssignment 相同的规则执行统计更新；更严重的是 round_robin 动作
// 以 `rule.ExecutionCount % len(users)` 轮转，不计数会让绑定到工单类型的轮询规则
// 永远命中第一个候选人。本用例走真实绑定规则入口断言统计落库与轮询轮转。
func TestBoundAssignmentRuleRecordsExecutionStatsAndRotatesRoundRobin(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant := client.Tenant.Create().SetName("qa0444").SetCode("qa0444").
		SetDomain("qa0444.example.com").SetStatus("active").SaveX(ctx)
	mkAgent := func(username string) *ent.User {
		return client.User.Create().
			SetUsername(username).SetEmail(username + "@example.com").SetName(username).
			SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	}
	agentA := mkAgent("qa0444-agent-a")
	agentB := mkAgent("qa0444-agent-b")

	rule := client.TicketAssignmentRule.Create().
		SetName("qa0444-round-robin").SetPriority(10).SetConditions(nil).
		SetActions(map[string]interface{}{
			"type":  "round_robin",
			"value": []interface{}{float64(agentA.ID), float64(agentB.ID)},
		}).
		SetIsActive(true).SetTenantID(tenant.ID).SaveX(ctx)

	ruleSvc := NewTicketAssignmentRuleService(client, logger)
	smartSvc := NewTicketAssignmentSmartService(client, logger,
		NewTicketAssignmentService(client, logger), ruleSvc)

	newTicket := func(number string) *ent.Ticket {
		return client.Ticket.Create().SetTicketNumber(number).SetTitle("QA0444").
			SetStatus("open").SetPriority("high").SetRequesterID(agentA.ID).
			SetTenantID(tenant.ID).SaveX(ctx)
	}

	first := newTicket("QA0444-1")
	resp1, err := smartSvc.AutoAssignWithRule(ctx, first.ID, tenant.ID, rule.ID)
	require.NoError(t, err)
	require.NotNil(t, resp1.AssignedTo)
	assert.Equal(t, agentA.ID, *resp1.AssignedTo, "首次执行应命中轮询列表第一个候选人")

	afterFirst := client.TicketAssignmentRule.GetX(ctx, rule.ID)
	assert.Equal(t, 1, afterFirst.ExecutionCount, "绑定规则入口执行成功必须累加 execution_count")
	assert.False(t, afterFirst.LastExecutedAt.IsZero(), "绑定规则入口执行成功必须记录 last_executed_at")
	listed, err := ruleSvc.GetAssignmentRule(ctx, rule.ID, tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, listed.ExecutionCount, "规则详情 API 必须回显真实执行次数")
	require.NotNil(t, listed.LastExecutedAt, "规则详情 API 必须回显真实最后执行时间")

	second := newTicket("QA0444-2")
	resp2, err := smartSvc.AutoAssignWithRule(ctx, second.ID, tenant.ID, rule.ID)
	require.NoError(t, err)
	require.NotNil(t, resp2.AssignedTo)
	assert.Equal(t, agentB.ID, *resp2.AssignedTo, "第二次执行应轮转到下一个候选人（依赖 execution_count 递增）")

	afterSecond := client.TicketAssignmentRule.GetX(ctx, rule.ID)
	assert.Equal(t, 2, afterSecond.ExecutionCount)
}

// QA-0444 — 工单类型绑定分派规则但未开启自动分派时，CreateTicket 的自动分派闸门
// （configuredType.AutoAssignEnabled）直接跳过规则，规则永不执行且保存时没有任何提示。
// 修复后在工单类型保存时强制「绑定规则 ⇒ 开启自动分派」：非法组合拒绝保存（零副作用），
// 关闭自动分派必须先解除规则绑定；合法绑定与无关字段更新不受影响。
func TestTicketTypeRejectsRuleBindingWithoutAutoAssign(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant := client.Tenant.Create().SetName("qa0444-type").SetCode("qa0444-type").
		SetDomain("qa0444-type.example.com").SetStatus("active").SaveX(ctx)
	operator := client.User.Create().
		SetUsername("qa0444-operator").SetEmail("qa0444-operator@example.com").SetName("operator").
		SetPasswordHash("hash").SetRole("admin").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	agent := client.User.Create().
		SetUsername("qa0444-type-agent").SetEmail("qa0444-type-agent@example.com").SetName("agent").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	rule := client.TicketAssignmentRule.Create().
		SetName("qa0444-type-rule").SetPriority(10).SetConditions(nil).
		SetActions(map[string]interface{}{"type": "user", "value": float64(agent.ID)}).
		SetIsActive(true).SetTenantID(tenant.ID).SaveX(ctx)
	typeSvc := NewTicketTypeService(client, logger)

	createBound := func(code string) *dto.TicketTypeDefinition {
		created, err := typeSvc.CreateTicketType(ctx, &dto.CreateTicketTypeRequest{
			Code: code, Name: code, DefaultPriority: "medium",
			AutoAssignEnabled: true, AssignmentRuleID: &rule.ID,
		}, tenant.ID, operator.ID)
		require.NoError(t, err)
		return created
	}

	t.Run("create bound rule with auto assign disabled is rejected", func(t *testing.T) {
		_, err := typeSvc.CreateTicketType(ctx, &dto.CreateTicketTypeRequest{
			Code: "qa0444_bound_off", Name: "QA0444 Bound Off", DefaultPriority: "medium",
			AutoAssignEnabled: false, AssignmentRuleID: &rule.ID,
		}, tenant.ID, operator.ID)
		require.Error(t, err, "绑定规则却未开启自动分派必须被拒绝，而不是保存后静默不执行")
		exists, qerr := client.TicketType.Query().Where(tickettype.CodeEQ("qa0444_bound_off")).Exist(ctx)
		require.NoError(t, qerr)
		assert.False(t, exists, "被拒绝的创建不得落库")
	})

	t.Run("create bound rule with auto assign enabled still accepted", func(t *testing.T) {
		created := createBound("qa0444_bound_on")
		require.NotNil(t, created)
		assert.True(t, created.AutoAssignEnabled)
	})

	t.Run("update disabling auto assign while rule stays bound is rejected", func(t *testing.T) {
		created := createBound("qa0444_bound_disable")
		disabled := false
		_, err := typeSvc.UpdateTicketType(ctx, created.ID, &dto.UpdateTicketTypeRequest{
			AutoAssignEnabled: &disabled,
		}, tenant.ID, operator.ID)
		require.Error(t, err, "规则仍绑定时关闭自动分派必须被拒绝")
		stored := client.TicketType.GetX(ctx, created.ID)
		assert.True(t, stored.AutoAssignEnabled, "被拒绝的更新不得落库")
		assert.Equal(t, rule.ID, stored.AssignmentRuleID)
	})

	t.Run("update clearing rule binding and disabling auto assign together is accepted", func(t *testing.T) {
		created := createBound("qa0444_bound_clear")
		disabled := false
		zero := 0
		updated, err := typeSvc.UpdateTicketType(ctx, created.ID, &dto.UpdateTicketTypeRequest{
			AutoAssignEnabled: &disabled, AssignmentRuleID: &zero,
		}, tenant.ID, operator.ID)
		require.NoError(t, err)
		assert.False(t, updated.AutoAssignEnabled)
	})

	t.Run("unrelated update of valid bound type is accepted", func(t *testing.T) {
		created := createBound("qa0444_bound_rename")
		name := "QA0444 Renamed"
		updated, err := typeSvc.UpdateTicketType(ctx, created.ID, &dto.UpdateTicketTypeRequest{Name: &name}, tenant.ID, operator.ID)
		require.NoError(t, err)
		assert.Equal(t, name, updated.Name)
	})
}
