package service

import (
	"context"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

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
