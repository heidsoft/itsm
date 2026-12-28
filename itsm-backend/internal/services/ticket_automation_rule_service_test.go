package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"

	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticketautomationrule"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func setupAutomationRuleTest(t *testing.T) (*ent.Client, *TicketAutomationRuleService, context.Context) {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		"file:automation_rule_test_"+t.Name()+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	logger := zaptest.NewLogger(t).Sugar()
	svc := NewTicketAutomationRuleService(client, logger)
	ctx := context.Background()
	return client, svc, ctx
}

// TestAutomationSetStatusRespectsStateMachine 自动化 set_status 必须走权威状态机：
// 非法迁移拒绝、resolved 必须带解决方案、同状态幂等跳过、合法迁移 CAS 推进版本并留审计。
func TestAutomationSetStatusRespectsStateMachine(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()
	tn, err := createIncidentTestTenant(ctx, client, "autost")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tn.ID, "autost")
	require.NoError(t, err)

	mkTicket := func(t *testing.T, status string, resolution string) *ent.Ticket {
		t.Helper()
		create := client.Ticket.Create().
			SetTitle("自动化状态机工单").
			SetTicketNumber("TKT-AUTO-ST-" + status + "-" + t.Name()).
			SetStatus(status).
			SetPriority("medium").
			SetType("incident").
			SetTenantID(tn.ID).
			SetRequesterID(user.ID)
		if resolution != "" {
			create = create.SetResolution(resolution)
		}
		tk, err := create.Save(ctx)
		require.NoError(t, err)
		return tk
	}
	mkRule := func(t *testing.T, name string) *ent.TicketAutomationRule {
		t.Helper()
		rule, err := client.TicketAutomationRule.Create().
			SetName(name).
			SetPriority(10).
			SetConditions([]map[string]interface{}{}).
			SetActions([]map[string]interface{}{
				{"type": "set_status", "status": "in_progress"},
			}).
			SetIsActive(true).
			SetCreatedBy(user.ID).
			SetTenantID(tn.ID).
			Save(ctx)
		require.NoError(t, err)
		return rule
	}
	countStatusAudit := func(t *testing.T, ticketID int) int {
		t.Helper()
		n, err := client.AuditLog.Query().
			Where(
				auditlog.TenantIDEQ(tn.ID),
				auditlog.ActionEQ("automation_set_status"),
				auditlog.ResourceEQ("ticket:"+strconv.Itoa(ticketID)),
			).
			Count(ctx)
		require.NoError(t, err)
		return n
	}
	mkRule(t, "状态机规则")

	cases := []struct {
		name            string
		startStatus     string
		resolution      string
		wantStatus      string
		wantVersionBump bool
		wantAudit       int
	}{
		{"open→in_progress 合法", "open", "", "in_progress", true, 1},
		{"closed→in_progress 拒绝", "closed", "", "closed", false, 0},
		{"cancelled→in_progress 拒绝", "cancelled", "", "cancelled", false, 0},
		{"resolved 缺解决方案 →in_progress 仍合法（门槛只挡进入 resolved）", "resolved", "", "in_progress", true, 1},
		{"resolved 有解决方案 →in_progress 合法", "resolved", "已解决", "in_progress", true, 1},
		{"in_progress→in_progress 幂等跳过", "in_progress", "", "in_progress", false, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := mkTicket(t, tc.startStatus, tc.resolution)
			require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID))

			after, err := client.Ticket.Get(ctx, tk.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantStatus, after.Status)
			if tc.wantVersionBump {
				assert.Equal(t, tk.Version+1, after.Version, "合法迁移必须 CAS 推进版本")
			} else {
				assert.Equal(t, tk.Version, after.Version, "拒绝/幂等不得改写版本")
			}
			assert.Equal(t, tc.wantAudit, countStatusAudit(t, tk.ID))
		})
	}
}

// TestAutomationSetStatusCrossRuleReload 规则执行后必须重载工单：
// 规则 A 把状态推进到 in_progress 后，规则 B 的 status 条件必须能基于最新状态匹配。
func TestAutomationSetStatusCrossRuleReload(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()
	tn, err := createIncidentTestTenant(ctx, client, "autoreload")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tn.ID, "autoreload")
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("跨规则重载工单").
		SetTicketNumber("TKT-AUTO-RELOAD").
		SetStatus("open").
		SetPriority("low").
		SetType("incident").
		SetTenantID(tn.ID).
		SetRequesterID(user.ID).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.TicketAutomationRule.Create().
		SetName("A-推进状态").
		SetPriority(20).
		SetConditions([]map[string]interface{}{}).
		SetActions([]map[string]interface{}{
			{"type": "set_status", "status": "in_progress"},
		}).
		SetIsActive(true).
		SetCreatedBy(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.TicketAutomationRule.Create().
		SetName("B-依赖A结果").
		SetPriority(10).
		SetConditions([]map[string]interface{}{
			{"field": "status", "operator": "equals", "value": "in_progress"},
		}).
		SetActions([]map[string]interface{}{
			{"type": "set_priority", "priority": "high"},
		}).
		SetIsActive(true).
		SetCreatedBy(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID))

	after, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", after.Status)
	assert.Equal(t, "high", after.Priority, "规则 B 必须基于规则 A 重载后的状态匹配")
}

// TestAutomationAssignValidatesTargetTenant 自动化 assign 的目标必须同租户且活跃。
func TestAutomationAssignValidatesTargetTenant(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()
	tnA, err := createIncidentTestTenant(ctx, client, "autoassA")
	require.NoError(t, err)
	tnB, err := createIncidentTestTenant(ctx, client, "autoassB")
	require.NoError(t, err)
	userA, err := createIncidentTestUser(ctx, client, tnA.ID, "autoassA")
	require.NoError(t, err)
	userB, err := createIncidentTestUser(ctx, client, tnB.ID, "autoassB")
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("assign 租户校验工单").
		SetTicketNumber("TKT-AUTO-ASSIGN").
		SetStatus("open").
		SetPriority("medium").
		SetType("incident").
		SetTenantID(tnA.ID).
		SetRequesterID(userA.ID).
		Save(ctx)
	require.NoError(t, err)

	mkAssignRule := func(targetID int) *ent.TicketAutomationRule {
		rule, err := client.TicketAutomationRule.Create().
			SetName("assign 规则").
			SetPriority(10).
			SetConditions([]map[string]interface{}{}).
			SetActions([]map[string]interface{}{
				{"type": "assign", "user_id": float64(targetID)},
			}).
			SetIsActive(true).
			SetCreatedBy(userA.ID).
			SetTenantID(tnA.ID).
			Save(ctx)
		require.NoError(t, err)
		return rule
	}

	// 跨租户目标：拒绝，处理人不变。
	ruleCross := mkAssignRule(userB.ID)
	require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID))
	after, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.False(t, after.AssigneeID > 0 && after.AssigneeID == userB.ID, "跨租户目标不得被指派")
	_, err = client.TicketAutomationRule.Delete().
		Where(ticketautomationrule.ID(ruleCross.ID), ticketautomationrule.TenantIDEQ(tnA.ID)).
		Exec(ctx)
	require.NoError(t, err)

	// 本租户活跃目标：成功。
	mkAssignRule(userA.ID)
	require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID))
	after, err = client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, userA.ID, after.AssigneeID, "同租户活跃目标必须被指派")
}

// TestAutomationCommandHandlerEntryAppliesStateMachine 命令入口（worker 消费）同样走状态机：
// 终态工单不得被自动化复活。
func TestAutomationCommandHandlerEntryAppliesStateMachine(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()
	tn, err := createIncidentTestTenant(ctx, client, "autocmd")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tn.ID, "autocmd")
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("命令入口状态机工单").
		SetTicketNumber("TKT-AUTO-CMD").
		SetStatus("closed").
		SetPriority("medium").
		SetType("incident").
		SetTenantID(tn.ID).
		SetRequesterID(user.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.TicketAutomationRule.Create().
		SetName("复活规则").
		SetPriority(10).
		SetConditions([]map[string]interface{}{}).
		SetActions([]map[string]interface{}{
			{"type": "set_status", "status": "in_progress"},
		}).
		SetIsActive(true).
		SetCreatedBy(user.ID).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)

	handler := NewTicketAutomationCommandHandler(svc)
	err = handler.Handle(ctx, &ent.OperationalCommand{
		TenantID:      tn.ID,
		CommandType:   "ticket_automation",
		AggregateType: "ticket",
		AggregateID:   tk.ID,
	})
	require.NoError(t, err, "业务拒绝不冒充命令失败")

	after, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "closed", after.Status, "终态工单不得被自动化复活")
}

// TestAutomationRuleCreatorTenantScope 读面富化租户边界：
// 自动化规则 created_by 是指向 User 主键的裸 FK（schema 无租户约束）。历史跨租脏引用
// 或主键复用可让 tenant A 的规则 created_by 指向 tenant B 用户。列表/详情的 creator
// 富化必须限定请求租户，绝不把他租用户身份（Username/Name/Email/Role）以 API 200 回显。
// 同租正控制必须保留正常富化，避免「一律清空」式假修。
// QA-0377 covers cross-tenant creator enrichment in both list and detail responses.
func TestAutomationRuleCreatorTenantScope(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()

	tenantA, err := createIncidentTestTenant(ctx, client, "arule-a")
	require.NoError(t, err)
	tenantB, err := createIncidentTestTenant(ctx, client, "arule-b")
	require.NoError(t, err)

	// 租户 B 的「陌生人」用户，带可判别身份标记。
	stranger, err := client.User.Create().
		SetUsername("arule_stranger_b").
		SetEmail("arule-stranger-b@example.com").
		SetName("LEAK-Stranger-B").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantB.ID).
		Save(ctx)
	require.NoError(t, err)

	// 租户 A 的同租用户，用于正控制。
	owner, err := client.User.Create().
		SetUsername("arule_owner_a").
		SetEmail("arule-owner-a@example.com").
		SetName("Owner-A").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	mkRule := func(name string, createdBy int) *ent.TicketAutomationRule {
		t.Helper()
		r, e := client.TicketAutomationRule.Create().
			SetName(name).
			SetPriority(1).
			SetConditions([]map[string]interface{}{}).
			SetActions([]map[string]interface{}{}).
			SetIsActive(true).
			SetCreatedBy(createdBy).
			SetTenantID(tenantA.ID).
			Save(ctx)
		require.NoError(t, e)
		return r
	}

	// 脏数据：tenant A 的规则 created_by 指向 tenant B 用户。
	dirty := mkRule("dirty-rule", stranger.ID)
	// 正控制：tenant A 的规则 created_by 指向同租用户。
	clean := mkRule("clean-rule", owner.ID)

	t.Run("List no cross-tenant creator identity", func(t *testing.T) {
		list, err := svc.ListAutomationRules(ctx, tenantA.ID)
		require.NoError(t, err)
		byName := map[string]bool{}
		for _, resp := range list {
			byName[resp.Name] = true
			if resp.Name == "dirty-rule" {
				assert.Nil(t, resp.Creator, "跨租 creator 必须留空，不得回显他租身份")
				if resp.Creator != nil {
					assert.NotContains(t, resp.Creator.Name, "LEAK-Stranger-B")
					assert.NotContains(t, resp.Creator.Email, "arule-stranger-b@example.com")
					assert.NotContains(t, resp.Creator.Username, "arule_stranger_b")
				}
			}
			if resp.Name == "clean-rule" {
				require.NotNil(t, resp.Creator, "同租 creator 必须正常富化")
				assert.Equal(t, "Owner-A", resp.Creator.Name)
			}
		}
		assert.True(t, byName["dirty-rule"])
		assert.True(t, byName["clean-rule"])
	})

	t.Run("Get no cross-tenant creator identity", func(t *testing.T) {
		got, err := svc.GetAutomationRule(ctx, dirty.ID, tenantA.ID)
		require.NoError(t, err)
		assert.Nil(t, got.Creator, "详情跨租 creator 必须留空")
		if got.Creator != nil {
			assert.NotContains(t, got.Creator.Name, "LEAK-Stranger-B")
		}

		gotClean, err := svc.GetAutomationRule(ctx, clean.ID, tenantA.ID)
		require.NoError(t, err)
		require.NotNil(t, gotClean.Creator, "同租 creator 必须正常富化")
		assert.Equal(t, "Owner-A", gotClean.Creator.Name)
	})

	t.Run("reject missing and foreign creators before persistence", func(t *testing.T) {
		req := &dto.CreateAutomationRuleRequest{Name: "new-rule", Conditions: []map[string]interface{}{}, Actions: []map[string]interface{}{}}
		before := client.TicketAutomationRule.Query().CountX(ctx)
		for _, actor := range []int{0, stranger.ID, 999999} {
			_, err := svc.CreateAutomationRule(ctx, req, actor, tenantA.ID)
			assert.Error(t, err)
		}
		require.Equal(t, before, client.TicketAutomationRule.Query().CountX(ctx))
		created, err := svc.CreateAutomationRule(ctx, req, owner.ID, tenantA.ID)
		require.NoError(t, err)
		require.NotNil(t, created.Creator)
		require.Equal(t, owner.ID, created.Creator.ID)
	})
	t.Run("deleted creator never reappears", func(t *testing.T) {
		client.User.UpdateOneID(owner.ID).SetDeletedAt(time.Now()).ExecX(ctx)
		got, err := svc.GetAutomationRule(ctx, clean.ID, tenantA.ID)
		require.NoError(t, err)
		require.Nil(t, got.Creator)
	})
	t.Run("no tenant", func(t *testing.T) {
		_, err := svc.ListAutomationRules(ctx, 0)
		require.Error(t, err)
	})
}

// TestAutomationSetCategoryRejectsInvalidTarget 自动化 set_category 必须按工单租户校验分类归属：
// 跨租分类 / 悬空主键 / 非法动作值一律拒绝写入，且规则不得记为已执行（executionCount 不增）。
func TestAutomationSetCategoryRejectsInvalidTarget(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	tnA, err := createIncidentTestTenant(ctx, client, "autocatA")
	require.NoError(t, err)
	tnB, err := createIncidentTestTenant(ctx, client, "autocatB")
	require.NoError(t, err)
	userA, err := createIncidentTestUser(ctx, client, tnA.ID, "autocatA")
	require.NoError(t, err)

	catA := client.TicketCategory.Create().
		SetName("A 租分类").SetCode("AUTO-CAT-A").SetTenantID(tnA.ID).SaveX(ctx)
	catA2 := client.TicketCategory.Create().
		SetName("A 租分类2").SetCode("AUTO-CAT-A2").SetTenantID(tnA.ID).SaveX(ctx)
	catB := client.TicketCategory.Create().
		SetName("B 租分类").SetCode("AUTO-CAT-B").SetTenantID(tnB.ID).SaveX(ctx)

	mkTicket := func(t *testing.T, number string) *ent.Ticket {
		t.Helper()
		tk, err := client.Ticket.Create().
			SetTitle("自动化分类归属工单").
			SetTicketNumber(number).
			SetStatus("open").SetPriority("medium").SetType("incident").
			SetTenantID(tnA.ID).SetRequesterID(userA.ID).SetCategoryID(catA.ID).
			Save(ctx)
		require.NoError(t, err)
		return tk
	}
	mkCategoryRule := func(t *testing.T, name string, priority int, action map[string]interface{}) *ent.TicketAutomationRule {
		t.Helper()
		rule, err := client.TicketAutomationRule.Create().
			SetName(name).
			SetTenantID(tnA.ID).
			SetPriority(priority).
			SetIsActive(true).
			SetConditions([]map[string]interface{}{}).
			SetActions([]map[string]interface{}{action}).
			SetCreatedBy(userA.ID).
			Save(ctx)
		require.NoError(t, err)
		return rule
	}
	clearRules := func(t *testing.T) {
		t.Helper()
		_, err := client.TicketAutomationRule.Delete().Where(ticketautomationrule.TenantIDEQ(tnA.ID)).Exec(ctx)
		require.NoError(t, err)
	}

	t.Run("cross-tenant category rejected", func(t *testing.T) {
		clearRules(t)
		rule := mkCategoryRule(t, "跨租分类", 10, map[string]interface{}{"type": "set_category", "category_id": float64(catB.ID)})
		tk := mkTicket(t, "TKT-AUTO-CAT-CROSS")
		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID)
		require.Error(t, err, "跨租分类必须显式失败，不得静默成功")
		require.True(t, common.IsTerminalError(err),
			"跨租分类是确定性拒绝：不标记则 worker 会按瞬时错误烧满退避，并把 escalate 副作用叠到 urgent")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		assert.Equal(t, catA.ID, fresh.CategoryID, "跨租分类不得写入工单")
		reloaded := client.TicketAutomationRule.GetX(ctx, rule.ID)
		assert.Equal(t, 0, reloaded.ExecutionCount, "被拒绝的规则不得计为已执行")
	})

	t.Run("dangling category rejected", func(t *testing.T) {
		clearRules(t)
		rule := mkCategoryRule(t, "悬空分类", 10, map[string]interface{}{"type": "set_category", "category_id": float64(999999)})
		tk := mkTicket(t, "TKT-AUTO-CAT-DANGLING")
		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID)
		require.Error(t, err, "悬空分类主键必须显式失败")
		require.True(t, common.IsTerminalError(err), "悬空分类属配置性拒绝，必须标记为不可重试")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		assert.Equal(t, catA.ID, fresh.CategoryID, "悬空分类不得写入工单")
		reloaded := client.TicketAutomationRule.GetX(ctx, rule.ID)
		assert.Equal(t, 0, reloaded.ExecutionCount)
	})

	t.Run("malformed action value rejected", func(t *testing.T) {
		clearRules(t)
		mkCategoryRule(t, "缺分类值", 10, map[string]interface{}{"type": "set_category"})
		mkCategoryRule(t, "零分类值", 9, map[string]interface{}{"type": "set_category", "category_id": float64(0)})
		tk := mkTicket(t, "TKT-AUTO-CAT-MALFORMED")
		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID)
		require.Error(t, err, "非法动作值必须显式失败")
		require.True(t, common.IsTerminalError(err), "非法动作值属配置性拒绝，必须标记为不可重试")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		assert.Equal(t, catA.ID, fresh.CategoryID)
	})

	t.Run("same-tenant category applied and counted", func(t *testing.T) {
		clearRules(t)
		rule := mkCategoryRule(t, "同租分类", 10, map[string]interface{}{"type": "set_category", "category_id": float64(catA2.ID)})
		tk := mkTicket(t, "TKT-AUTO-CAT-OK")
		require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID))
		fresh := client.Ticket.GetX(ctx, tk.ID)
		assert.Equal(t, catA2.ID, fresh.CategoryID, "同租分类必须正常写入")
		reloaded := client.TicketAutomationRule.GetX(ctx, rule.ID)
		assert.Equal(t, 1, reloaded.ExecutionCount)
	})

	t.Run("failed rule does not block other rules", func(t *testing.T) {
		clearRules(t)
		mkCategoryRule(t, "高优先跨租分类", 20, map[string]interface{}{"type": "set_category", "category_id": float64(catB.ID)})
		mkCategoryRule(t, "低优先设优先级", 10, map[string]interface{}{"type": "set_priority", "priority": "high"})
		tk := mkTicket(t, "TKT-AUTO-CAT-ISOLATED")
		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tnA.ID)
		require.Error(t, err, "失败规则必须上抛错误")
		require.True(t, common.IsTerminalError(err), "跨租分类拒绝必须标记为不可重试")
		fresh := client.Ticket.GetX(ctx, tk.ID)
		assert.Equal(t, catA.ID, fresh.CategoryID, "跨租分类不得写入")
		assert.Equal(t, "high", fresh.Priority, "其它合法规则仍应执行")
	})
}

// TestAutomationSetPriorityRejectsIllegalAction 自动化 set_priority 必须与兄弟动作
// set_category 同口径：词表外取值、缺参、命中 0 行一律作为动作失败上抛（配置类拒绝标记
// 为不可重试），不得静默成功、不得计入执行次数；创建/更新入口同样 fail closed。
// 断言顺序刻意是「库内状态 → 执行计数 → 错误」，修复前的失败输出即缺陷本体。
func TestAutomationSetPriorityRejectsIllegalAction(t *testing.T) {
	client, svc, ctx := setupAutomationRuleTest(t)
	defer client.Close()

	tn, err := createIncidentTestTenant(ctx, client, "prio")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tn.ID, "prio")
	require.NoError(t, err)

	mkTicket := func(t *testing.T, number string, deleted bool) *ent.Ticket {
		t.Helper()
		create := client.Ticket.Create().
			SetTitle("自动化优先级工单").
			SetTicketNumber(number).
			SetStatus("open").
			SetPriority(common.PriorityMedium).
			SetType("incident").
			SetTenantID(tn.ID).
			SetRequesterID(user.ID)
		if deleted {
			create = create.SetDeletedAt(time.Now())
		}
		return create.SaveX(ctx)
	}
	mkRule := func(t *testing.T, name string, action map[string]interface{}) *ent.TicketAutomationRule {
		t.Helper()
		return client.TicketAutomationRule.Create().
			SetName(name).
			SetPriority(10).
			SetConditions([]map[string]interface{}{}).
			SetActions([]map[string]interface{}{action}).
			SetIsActive(true).
			SetCreatedBy(user.ID).
			SetTenantID(tn.ID).
			SaveX(ctx)
	}
	clearRules := func(t *testing.T) {
		t.Helper()
		_, err := client.TicketAutomationRule.Delete().Exec(ctx)
		require.NoError(t, err)
	}

	t.Run("词表外优先级拒绝写入并上抛", func(t *testing.T) {
		clearRules(t)
		tk := mkTicket(t, "TKT-AUTO-PRIO-BAD", false)
		rule := mkRule(t, "坏优先级", map[string]interface{}{"type": "set_priority", "priority": "critcial"})

		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID)
		assert.Equal(t, common.PriorityMedium, client.Ticket.GetX(ctx, tk.ID).Priority, "词表外取值不得落库")
		assert.Equal(t, 0, client.TicketAutomationRule.GetX(ctx, rule.ID).ExecutionCount, "失败动作不得计入执行次数")
		require.Error(t, err, "词表外 set_priority 必须上抛错误")
		require.True(t, common.IsTerminalError(err), "配置类拒绝必须标记为不可重试")
	})

	t.Run("缺 priority 参数不得静默成功", func(t *testing.T) {
		clearRules(t)
		tk := mkTicket(t, "TKT-AUTO-PRIO-MISSING", false)
		rule := mkRule(t, "缺参优先级", map[string]interface{}{"type": "set_priority"})

		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID)
		assert.Equal(t, common.PriorityMedium, client.Ticket.GetX(ctx, tk.ID).Priority)
		assert.Equal(t, 0, client.TicketAutomationRule.GetX(ctx, rule.ID).ExecutionCount, "未执行的动作不得计数")
		require.Error(t, err, "动作参数缺失必须上抛，不得记为成功")
		require.True(t, common.IsTerminalError(err))
	})

	t.Run("命中 0 行视为动作失败", func(t *testing.T) {
		clearRules(t)
		tk := mkTicket(t, "TKT-AUTO-PRIO-DELETED", true)
		rule := mkRule(t, "合法档位命中软删单", map[string]interface{}{"type": "set_priority", "priority": common.PriorityHigh})

		err := svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID)
		assert.Equal(t, common.PriorityMedium, client.Ticket.GetX(ctx, tk.ID).Priority, "软删除工单不得被动作改写")
		assert.Equal(t, 0, client.TicketAutomationRule.GetX(ctx, rule.ID).ExecutionCount, "写 0 行不得按成功计数")
		require.Error(t, err, "写 0 行必须视为动作失败")
	})

	t.Run("词表内 urgent 正常写入", func(t *testing.T) {
		clearRules(t)
		tk := mkTicket(t, "TKT-AUTO-PRIO-URGENT", false)
		rule := mkRule(t, "紧急档位", map[string]interface{}{"type": "set_priority", "priority": "urgent"})

		require.NoError(t, svc.ExecuteRulesForTicket(ctx, tk.ID, tn.ID))
		assert.Equal(t, "urgent", client.Ticket.GetX(ctx, tk.ID).Priority, "正控制：合法规则必须照常执行")
		assert.Equal(t, 1, client.TicketAutomationRule.GetX(ctx, rule.ID).ExecutionCount)
	})

	t.Run("创建入口拒绝坏动作且不落库", func(t *testing.T) {
		clearRules(t)
		_, err := svc.CreateAutomationRule(ctx, &dto.CreateAutomationRuleRequest{
			Name:       "坏动作规则",
			Priority:   10,
			Conditions: []map[string]interface{}{},
			Actions:    []map[string]interface{}{{"type": "set_priority", "priority": "banana"}},
			IsActive:   true,
		}, user.ID, tn.ID)
		assert.Equal(t, 0, client.TicketAutomationRule.Query().CountX(ctx), "被拒规则不得落库")
		require.Error(t, err, "写面必须拒绝词表外动作，不得 200 落库")
	})

	t.Run("更新入口拒绝坏动作且保留原动作", func(t *testing.T) {
		clearRules(t)
		rule, err := svc.CreateAutomationRule(ctx, &dto.CreateAutomationRuleRequest{
			Name:       "合法规则",
			Priority:   10,
			Conditions: []map[string]interface{}{},
			Actions:    []map[string]interface{}{{"type": "set_priority", "priority": common.PriorityHigh}},
			IsActive:   true,
		}, user.ID, tn.ID)
		require.NoError(t, err, "正控制：合法动作必须可创建")

		_, err = svc.UpdateAutomationRule(ctx, rule.ID, &dto.UpdateAutomationRuleRequest{
			Actions: []map[string]interface{}{{"type": "set_priority", "priority": "banana"}},
		}, tn.ID)
		stored := client.TicketAutomationRule.GetX(ctx, rule.ID)
		require.Len(t, stored.Actions, 1)
		assert.Equal(t, common.PriorityHigh, stored.Actions[0]["priority"], "被拒更新不得改动存量动作")
		require.Error(t, err, "更新面必须拒绝词表外动作")
	})
}
