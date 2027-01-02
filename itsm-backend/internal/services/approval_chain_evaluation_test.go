package service

import (
	"context"
	"errors"
	"testing"

	"github.com/lib/pq"
	"github.com/lib/pq/pqerror"
	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== 审批链 fallback 求值引擎测试 ====================
// 覆盖审计标记的缺陷：层级顺序、会签(AND)/或签(OR)、兜底四策略、
// 跨租户隔离（堵「无审批人时自审批 / 跨租户注入」）、非必需层自动通过。

func newEvalClient(t *testing.T) (*ent.Client, *ApprovalChainService, context.Context) {
	client := enttest.Open(t, "sqlite3", testDSN())
	logger := zaptest.NewLogger(t).Sugar()
	svc := NewApprovalChainService(client, logger)
	return client, svc, context.Background()
}

func mkEvalTenant(t *testing.T, ctx context.Context, client *ent.Client, suffix string) *ent.Tenant {
	tn, err := client.Tenant.Create().
		SetName("TN-" + suffix).
		SetCode("tn" + suffix).
		SetDomain("tn" + suffix + ".com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	return tn
}

func mkEvalUser(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, role, suffix string) *ent.User {
	u, err := client.User.Create().
		SetUsername("u_" + suffix).
		SetEmail("u_" + suffix + "@example.com").
		SetName("User " + suffix).
		SetPasswordHash("h").
		SetRole(user.Role(role)).
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

// 直接构造一条审批链实体（绕过 service 以便精准构造各层级/会签/兜底字段）。
func mkChainEntity(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, entityType string, steps []schema.ApprovalChainStep) *ent.ApprovalChain {
	c, err := client.ApprovalChain.Create().
		SetName("chain-" + entityType).
		SetEntityType(entityType).
		SetChain(steps).
		SetStatus("active").
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return c
}

// ---- 1. 层级顺序：乱序输入应升序求值 ----
func TestEvaluateApprovalChain_LevelOrdering(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "ord")
	mgr := mkEvalUser(t, ctx, client, tn.ID, "manager", "m")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 3, Role: "manager", Name: "L3", IsRequired: true},
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true},
		{Level: 2, Role: "manager", Name: "L2", IsRequired: true},
	})

	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID, RequesterID: mgr.ID}, nil)
	require.NoError(t, err)
	require.Len(t, res.Levels, 3)
	assert.Equal(t, []int{1, 2, 3}, []int{res.Levels[0].Level, res.Levels[1].Level, res.Levels[2].Level})
	assert.Equal(t, 1, res.PendingLevel) // 首层未批准 → 待办=1
	assert.False(t, res.Passed)
}

// ---- 2. 会签(AND)：需全部批准 ----
func TestEvaluateApprovalChain_QuorumAND(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "and")
	u1 := mkEvalUser(t, ctx, client, tn.ID, "manager", "a")
	u2 := mkEvalUser(t, ctx, client, tn.ID, "manager", "b")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "会签", IsRequired: true, ApprovalType: "parallel"},
	})

	// 无人批准
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	require.Len(t, res.Levels, 1)
	assert.Equal(t, 2, res.Levels[0].Threshold, "会签默认阈值=审批人数")
	assert.Equal(t, "pending", res.Levels[0].Status)

	// 仅一人批准 → 仍 pending
	res, err = svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, map[int][]int{1: {u1.ID}})
	require.NoError(t, err)
	assert.Equal(t, "pending", res.Levels[0].Status)

	// 两人都批准 → satisfied
	res, err = svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, map[int][]int{1: {u1.ID, u2.ID}})
	require.NoError(t, err)
	assert.Equal(t, "satisfied", res.Levels[0].Status)
	assert.True(t, res.Passed)
}

// ---- 3. 或签(OR)：任一批准即可 ----
func TestEvaluateApprovalChain_QuorumOR(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "or")
	u1 := mkEvalUser(t, ctx, client, tn.ID, "manager", "a")
	mkEvalUser(t, ctx, client, tn.ID, "manager", "b")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "或签", IsRequired: true, ApprovalType: "serial"},
	})

	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Levels[0].Threshold, "或签阈值=1")
	assert.Equal(t, "pending", res.Levels[0].Status)

	res, err = svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, map[int][]int{1: {u1.ID}})
	require.NoError(t, err)
	assert.Equal(t, "satisfied", res.Levels[0].Status)
	assert.True(t, res.Passed)
}

// ---- 4. fallback=block（默认，失败关闭）----
func TestEvaluateApprovalChain_FallbackBlock(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "blk")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true, FallbackAction: FallbackBlock},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	require.Len(t, res.Levels, 1)
	assert.True(t, res.Levels[0].FallbackTriggered)
	assert.Equal(t, "blocked", res.Levels[0].Status)
	assert.True(t, res.Blocked)
	assert.False(t, res.Passed)
}

// ---- 5. fallback=auto_approve ----
func TestEvaluateApprovalChain_FallbackAutoApprove(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "aa")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true, FallbackAction: FallbackAutoApprove},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.True(t, res.Levels[0].FallbackTriggered)
	assert.Equal(t, "satisfied", res.Levels[0].Status)
	assert.True(t, res.Passed)
}

// ---- 6. fallback=escalate（升级到显式兜底审批人）----
func TestEvaluateApprovalChain_FallbackEscalate(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "esc")
	esc := mkEvalUser(t, ctx, client, tn.ID, "manager", "esc")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{
			Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true,
			FallbackAction: FallbackEscalate, FallbackApproverID: esc.ID,
		},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.True(t, res.Levels[0].FallbackTriggered)
	assert.Equal(t, "pending", res.Levels[0].Status, "升级后转为待新审批人处理")
	assert.True(t, intInSlice(esc.ID, res.Levels[0].ApproverIDs), "兜底审批人应出现在候选中")
	assert.False(t, res.Blocked)
}

// ---- 7. fallback=auto_reject ----
func TestEvaluateApprovalChain_FallbackAutoReject(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "ar")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true, FallbackAction: FallbackAutoReject},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.Equal(t, "blocked", res.Levels[0].Status)
	assert.True(t, res.Blocked)
}

// ---- 8. 跨租户隔离：显式 ApproverID 属于其他租户 → 解析为空 → fallback（堵跨租户注入）----
func TestEvaluateApprovalChain_CrossTenantIsolation(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tnA := mkEvalTenant(t, ctx, client, "A")
	tnB := mkEvalTenant(t, ctx, client, "B")
	uB := mkEvalUser(t, ctx, client, tnB.ID, "manager", "other") // 属于租户 B

	// 在租户 A 的求值上下文里，引用租户 B 的用户作为审批人
	chain := mkChainEntity(t, ctx, client, tnA.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: uB.ID, Role: "", Name: "越权审批人", IsRequired: true, FallbackAction: FallbackBlock},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tnA.ID}, nil)
	require.NoError(t, err)
	// 跨租户用户被拒绝 → 该层无人可审 → 触发 block fallback
	assert.True(t, res.Levels[0].FallbackTriggered)
	assert.Equal(t, "blocked", res.Levels[0].Status)
	assert.True(t, res.Blocked, "跨租户注入必须失败关闭，绝不能默认自审批")
}

// ---- 9. 非必需层无人 → 自动通过 ----
func TestEvaluateApprovalChain_NonRequiredEmpty(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "nr")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, Role: "no_such_role", Name: "可选层无人", IsRequired: false},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.Equal(t, "satisfied", res.Levels[0].Status)
	assert.True(t, res.Passed)
}

// ---- 10. 端到端：经 service 建链 + ResolveApprovalPlan 消费（含 DTO 往返校验）----
func TestResolveApprovalPlan_EndToEnd(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "e2e")
	m1 := mkEvalUser(t, ctx, client, tn.ID, "manager", "m1")
	m2 := mkEvalUser(t, ctx, client, tn.ID, "manager", "m2")
	esc := mkEvalUser(t, ctx, client, tn.ID, "security_admin", "esc")

	created, err := svc.CreateApprovalChain(ctx, &dto.ApprovalChainRequest{
		Name:       "E2E 链",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "manager", Name: "主管会签", IsRequired: true, ApprovalType: "parallel", Threshold: 2},
			{
				Level: 2, Role: "no_such_role", Name: "必需无人层", IsRequired: true,
				FallbackAction: FallbackEscalate, FallbackApproverID: esc.ID,
			},
		},
	}, tn.ID)
	require.NoError(t, err)

	// 读回校验：会签/兜底字段应持久化并往返
	got, err := svc.GetApprovalChain(ctx, created.ID, tn.ID)
	require.NoError(t, err)
	require.Len(t, got.Chain, 2)
	assert.Equal(t, "parallel", got.Chain[0].ApprovalType)
	assert.Equal(t, 2, got.Chain[0].Threshold)
	assert.Equal(t, FallbackEscalate, got.Chain[1].FallbackAction)
	assert.Equal(t, esc.ID, got.Chain[1].FallbackApproverID)

	// 经统一入口求值
	plan, err := svc.ResolveApprovalPlan(ctx, tn.ID, "service_request", ApprovalEvalContext{}, nil)
	require.NoError(t, err)
	require.Len(t, plan.Levels, 2)
	assert.Equal(t, 1, plan.PendingLevel)
	assert.False(t, plan.Passed) // L1 会签未批 + L2 升级待办

	// L1 应解析出两名 manager
	assert.ElementsMatch(t, []int{m1.ID, m2.ID}, plan.Levels[0].ApproverIDs)
	assert.Equal(t, 2, plan.Levels[0].Threshold)

	// L2 必需无人 → 升级到 esc
	assert.True(t, plan.Levels[1].FallbackTriggered)
	assert.Equal(t, "pending", plan.Levels[1].Status)
	assert.True(t, intInSlice(esc.ID, plan.Levels[1].ApproverIDs))
}

// ---- 11. 无匹配链 → ResolveApprovalPlan 报错（fail-closed，不默认放行）----
func TestResolveApprovalPlan_NoChain(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "nc")

	_, err := svc.ResolveApprovalPlan(ctx, tn.ID, "change", ApprovalEvalContext{}, nil)
	require.Error(t, err, "未配置审批链时必须显式报错，绝不能默认免审/自审批")
}

// ==================== 显式 ApproverID 的 active 校验（V3.0 r24）====================
// 根因：resolveChainApprovers / resolveFallbackApprovers 的显式 ID 分支只校验租户，
// 未校验 active；对照 usersByRole 已过滤 Active(true)。禁用用户仍进入候选名单、
// 抬高 parallel/all 会签阈值、并被指派为待办 → 永久无人可批的审批死锁。
// 口径：与 bpmn.ActiveGroupMembers / bpmn_task_service.validateTargetUser 一致，
// 禁用用户不得作为审批人。

// mkEvalInactiveUser 造同租户的停用用户（active=false），模拟 DeleteUser / ChangeUserStatus(false)。
func mkEvalInactiveUser(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, suffix string) *ent.User {
	u, err := client.User.Create().
		SetUsername("u_inactive_" + suffix).
		SetEmail("u_inactive_" + suffix + "@example.com").
		SetName("Inactive " + suffix).
		SetPasswordHash("h").
		SetRole(user.Role("manager")).
		SetActive(false).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

// ---- 11. 主修复点：显式 ApproverID 指向停用用户 → 无人可审 → block fail-closed ----
func TestEvaluateApprovalChain_InactiveExplicitApproverBlocked(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "inex")
	inactive := mkEvalInactiveUser(t, ctx, client, tn.ID, "explicit")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: inactive.ID, Role: "", Name: "停用审批人", IsRequired: true, FallbackAction: FallbackBlock},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.NotContains(t, res.Levels[0].ApproverIDs, inactive.ID, "停用用户不得进入候选审批人名单")
	assert.Equal(t, "blocked", res.Levels[0].Status)
	assert.True(t, res.Blocked, "必需层唯一审批人已停用必须失败关闭，不得指派给无法登录的人")
}

// ---- 12. 防「一律拒绝」假修复：active 的显式 ApproverID 必须仍可审批 ----
func TestEvaluateApprovalChain_ActiveExplicitApproverStillWorks(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "aex")
	active := mkEvalUser(t, ctx, client, tn.ID, "manager", "activex")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: active.ID, Role: "", Name: "有效审批人", IsRequired: true, FallbackAction: FallbackBlock},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.Contains(t, res.Levels[0].ApproverIDs, active.ID, "active 的显式审批人必须保留")
	assert.Equal(t, "pending", res.Levels[0].Status)
	assert.False(t, res.Blocked)
}

// ---- 13. 第二修复点：escalate 兜底审批人停用 → 兜底无效 → block ----
func TestEvaluateApprovalChain_InactiveFallbackApproverBlocked(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "ifb")
	inactiveFallback := mkEvalInactiveUser(t, ctx, client, tn.ID, "fallback")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{
			Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true,
			FallbackAction: FallbackEscalate, FallbackApproverID: inactiveFallback.ID,
		},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.True(t, res.Levels[0].FallbackTriggered)
	assert.NotContains(t, res.Levels[0].ApproverIDs, inactiveFallback.ID, "停用的兜底审批人不得进入候选")
	assert.Equal(t, "blocked", res.Levels[0].Status, "兜底审批人已停用必须失败关闭")
	assert.True(t, res.Blocked)
}

// ---- 14. 防「一律拒绝」假修复：active 的兜底审批人仍可升级处理 ----
func TestEvaluateApprovalChain_ActiveFallbackStillWorks(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "afb")
	activeFallback := mkEvalUser(t, ctx, client, tn.ID, "manager", "afallback")

	chain := mkChainEntity(t, ctx, client, tn.ID, "ticket", []schema.ApprovalChainStep{
		{
			Level: 1, Role: "no_such_role", Name: "必需但无人", IsRequired: true,
			FallbackAction: FallbackEscalate, FallbackApproverID: activeFallback.ID,
		},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tn.ID}, nil)
	require.NoError(t, err)
	assert.Contains(t, res.Levels[0].ApproverIDs, activeFallback.ID, "active 的兜底审批人必须保留")
	assert.Equal(t, "pending", res.Levels[0].Status)
	assert.False(t, res.Blocked)
}

// ---- 15. QA-0330：评审组审批人解析必须租户隔离 + 仅活跃成员 ----
// resolveReviewMembers 注释声明「租户隔离、仅活跃成员」，但成员行 user_id 是无 FK
// 整数的历史遗留字段：成员行经 TenantID 谓词筛出后，用户详情却用无租户谓词的
// User.Get(ctx, m.UserID) 解析。历史脏数据（成员行指向他租用户 / 用户跨租户重装
// 后主键复用）会把外租用户 ID 与姓名注入本租变更审批链，外租人员成为本租变更的
// 合法审批人——既是跨租户身份泄漏，也是审批绕过（P0-04 + P0-01）。
// 同样地，停用的成员用户（active=false）不应作为审批人，否则指派给无法登录的
// 账号会造成永久无人可批；与主路径 resolveChainApprovers 的 Active(true) 口径一致。
func TestEvaluateApprovalChain_ReviewMembersTenantScopedAndActive(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tnA := mkEvalTenant(t, ctx, client, "rm-a")
	tnB := mkEvalTenant(t, ctx, client, "rm-b")

	// 本租活跃成员：正控制，必须仍被解析为审批人。
	local := mkEvalUser(t, ctx, client, tnA.ID, "manager", "rm-local")
	// 他租用户：成员行被塞进本租评审组（模拟历史脏数据 / 主键复用）。
	stranger := mkEvalUser(t, ctx, client, tnB.ID, "manager", "rm-stranger")
	// 本租停用用户：不得作为审批人。
	inactive := mkEvalInactiveUser(t, ctx, client, tnA.ID, "rm-inactive")

	for _, row := range []struct {
		userID int
	}{
		{local.ID}, {stranger.ID}, {inactive.ID},
	} {
		_, err := client.ChangeReviewMember.Create().
			SetUserID(row.userID).
			SetType("REVIEW").
			SetRole("member").
			SetIsActive(true).
			SetTenantID(tnA.ID).
			Save(ctx)
		require.NoError(t, err)
	}

	chain := mkChainEntity(t, ctx, client, tnA.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "review:REVIEW", Name: "评审组审批", IsRequired: true},
	})
	res, err := svc.Evaluate(ctx, chain, ApprovalEvalContext{TenantID: tnA.ID, EntityType: "change"}, nil)
	require.NoError(t, err)
	require.Len(t, res.Levels, 1)
	ids := res.Levels[0].ApproverIDs
	names := res.Levels[0].ApproverNames

	assert.Contains(t, ids, local.ID, "本租活跃成员必须保留（防「一律拒绝」假修复）")
	assert.Contains(t, names, local.Name)
	assert.NotContains(t, ids, stranger.ID, "他租用户不得成为本租审批人")
	assert.NotContains(t, names, stranger.Name, "他租用户姓名不得泄漏进本租审批链")
	assert.NotContains(t, ids, inactive.ID, "停用成员不得作为审批人")
	assert.NotContains(t, names, inactive.Name)
}

// 防「只删评审组路径」假修复：直接解析函数也必须租户隔离，
// 保证除 Evaluate 之外的调用点同样安全。
func TestResolveReviewMembers_TenantScopedAndActive(t *testing.T) {
	client, _, ctx := newEvalClient(t)
	defer client.Close()
	tnA := mkEvalTenant(t, ctx, client, "rs-a")
	tnB := mkEvalTenant(t, ctx, client, "rs-b")
	local := mkEvalUser(t, ctx, client, tnA.ID, "manager", "rs-local")
	stranger := mkEvalUser(t, ctx, client, tnB.ID, "manager", "rs-stranger")
	inactive := mkEvalInactiveUser(t, ctx, client, tnA.ID, "rs-inactive")

	for _, userID := range []int{local.ID, stranger.ID, inactive.ID} {
		_, err := client.ChangeReviewMember.Create().
			SetUserID(userID).SetType("EREVIEW").SetIsActive(true).SetTenantID(tnA.ID).Save(ctx)
		require.NoError(t, err)
	}

	ids, names, err := resolveReviewMembers(ctx, client, tnA.ID, "EREVIEW")
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{local.ID}, ids)
	assert.ElementsMatch(t, []string{local.Name}, names)
}

// ---- 16. 内核公共契约：ActionableLevels 只返回待审批（pending）层 ----
// 求值引擎是审批计划的唯一事实源；各业务领域（change / service_request）
// 生成审批行时必须共用同一判据。条件跳过、非必需层无人、显式 auto_approve
// 均产出 satisfied，blocked 由调用方失败关闭——三者都不得成为人工审批动作。
// 若消费方直接遍历 Levels 或自行用 ApproverIDs 是否为空推断，口径会分叉：
// service_request 曾在 satisfied 层上生成待审批行，把已放行层级变成人工卡点。
func TestApprovalChainEvaluation_ActionableLevels(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "act")
	mgr := mkEvalUser(t, ctx, client, tn.ID, "manager", "act-m")

	chain := mkChainEntity(t, ctx, client, tn.ID, "service_request", []schema.ApprovalChainStep{
		// L1 条件不匹配 → 跳过（satisfied + Skipped）
		{Level: 1, Role: "manager", Name: "条件跳过层", IsRequired: true, ConditionPriorities: []string{"critical"}},
		// L2 必需但无审批人 + auto_approve → satisfied（FallbackTriggered）
		{Level: 2, Role: "no_such_role_actionable", Name: "自动通过层", IsRequired: true, FallbackAction: FallbackAutoApprove},
		// L3 必需且解析到审批人 → 唯一待审批层
		{Level: 3, Role: "manager", Name: "待审批层", IsRequired: true},
	})
	res, err := svc.Evaluate(ctx, chain,
		ApprovalEvalContext{TenantID: tn.ID, EntityType: "service_request", Priority: "low"}, nil)
	require.NoError(t, err)
	require.Len(t, res.Levels, 3)

	assert.True(t, res.Levels[0].Skipped)
	assert.Equal(t, dto.ApprovalLevelStatusSatisfied, res.Levels[0].Status)
	assert.False(t, res.Levels[0].Actionable(), "条件跳过的 satisfied 层不可动作化")

	assert.True(t, res.Levels[1].FallbackTriggered)
	assert.Equal(t, dto.ApprovalLevelStatusSatisfied, res.Levels[1].Status)
	assert.False(t, res.Levels[1].Actionable(), "fallback=auto_approve 的 satisfied 层不可动作化")

	assert.Equal(t, dto.ApprovalLevelStatusPending, res.Levels[2].Status)
	assert.True(t, res.Levels[2].Actionable())

	actionable := res.ActionableLevels()
	require.Len(t, actionable, 1, "只有 pending 层需要生成人工审批动作")
	assert.Equal(t, 3, actionable[0].Level, "保留原层级号")
	assert.Equal(t, []int{mgr.ID}, actionable[0].ApproverIDs)

	// blocked 不是可执行审批动作：调用方必须先失败关闭，不得把它当普通待办。
	blocked := &dto.ApprovalChainEvaluation{Blocked: true, Levels: []dto.ApprovalLevelEval{
		{Level: 1, Status: dto.ApprovalLevelStatusBlocked},
	}}
	assert.False(t, blocked.Levels[0].Actionable())
	assert.Empty(t, blocked.ActionableLevels())

	// nil 接收者防御：返回空而不是 panic。
	var nilEval *dto.ApprovalChainEvaluation
	assert.Nil(t, nilEval.ActionableLevels())
}

func TestEvaluateApprovalChain_InfraErrorDoesNotAutoApprove(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "infra-auto")
	chain := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "group:managers", Name: "L1", IsRequired: true, ApprovalType: "serial", FallbackAction: FallbackAutoApprove},
	})
	evalCtx := ApprovalEvalContext{TenantID: tn.ID, EntityType: "change", RequesterID: 1}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	plan, err := svc.Evaluate(canceled, chain, evalCtx, nil)
	require.Error(t, err, "审批人解析发生基础设施异常时必须失败关闭，不得自动审批")
	require.Nil(t, plan)
}

// 角色解析路径同样不得忽略调用方 ctx（usersByRole 曾使用 context.Background()）。
func TestEvaluateApprovalChain_UsersByRoleRespectsContext(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "infra-role")
	mkEvalUser(t, ctx, client, tn.ID, "manager", "infra-role-mgr")
	chain := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true, ApprovalType: "serial", FallbackAction: FallbackAutoApprove},
	})
	evalCtx := ApprovalEvalContext{TenantID: tn.ID, EntityType: "change", RequesterID: 1}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	plan, err := svc.Evaluate(canceled, chain, evalCtx, nil)
	require.Error(t, err, "ctx 已取消时角色解析必须失败关闭，不得继续求值")
	require.Nil(t, plan)
}

// 合法配置语义不变：无匹配审批人（非基础设施异常）仍按显式 auto_approve 通过。
func TestEvaluateApprovalChain_ConfigUnavailableStillAutoApproves(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "cfg-auto")
	chain := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "group:no_such_group", Name: "L1", IsRequired: true, ApprovalType: "serial", FallbackAction: FallbackAutoApprove},
	})
	evalCtx := ApprovalEvalContext{TenantID: tn.ID, EntityType: "change", RequesterID: 1}

	plan, err := svc.Evaluate(ctx, chain, evalCtx, nil)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.True(t, plan.Passed)
	assert.False(t, plan.Blocked)
	require.Len(t, plan.Levels, 1)
	assert.Equal(t, "satisfied", plan.Levels[0].Status)
	assert.True(t, plan.Levels[0].FallbackTriggered)
}

// 真实 PostgreSQL 验证：审批人解析基础设施异常必须失败关闭，不得静默 auto_approve。
// 复用同包既有的隔离 schema 夹具（ITSM_CI_LINK_TEST_DSN），零新增基础设施。
func TestPostgresApprovalEvalInfraFailClosed(t *testing.T) {
	ctx, client := newCILinkPostgresSchema(t)
	svc := NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	tn := mkEvalTenant(t, ctx, client, "pg-infra")
	chain := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "group:managers", Name: "L1", IsRequired: true, ApprovalType: "serial", FallbackAction: FallbackAutoApprove},
	})
	evalCtx := ApprovalEvalContext{TenantID: tn.ID, EntityType: "change", RequesterID: 1}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	plan, err := svc.Evaluate(canceled, chain, evalCtx, nil)
	require.Error(t, err, "真实 PG 上查询上下文取消必须失败关闭，不得自动审批")
	require.Nil(t, plan)

	// 控制组：正常上下文下组不存在仍按显式 auto_approve 放行（不破坏合法配置语义）。
	plan, err = svc.Evaluate(ctx, chain, evalCtx, nil)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.True(t, plan.Passed)
	assert.False(t, plan.Blocked)
	require.Len(t, plan.Levels, 1)
	assert.Equal(t, "satisfied", plan.Levels[0].Status)

	// 真实事务进入失败态，ctx 仍有效。普通查询错误也必须阻断自动审批。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Tenant.Create().SetName(tn.Name).SetCode(tn.Code).SetDomain(tn.Domain).SetStatus("active").Save(ctx)
	require.True(t, ent.IsConstraintError(err), "期望重复租户触发约束错误，实际 %v", err)
	broken := NewApprovalChainService(tx.Client(), zaptest.NewLogger(t).Sugar())
	evalCtx.Amount = 50
	for _, role := range []string{"dept_manager:1", "team_leader:1", "temp_team_leader:1", "project_manager:1", "amount_based:0-100:manager"} {
		t.Run(role, func(t *testing.T) {
			chain.Chain[0].Role = role
			// 同一配置在正常连接上确实无人可审，允许显式 fallback。
			normal, err := svc.Evaluate(ctx, chain, evalCtx, nil)
			require.NoError(t, err)
			require.True(t, normal.Passed)
			require.True(t, normal.Levels[0].FallbackTriggered)
			failed, err := broken.Evaluate(ctx, chain, evalCtx, nil)
			require.NoError(t, ctx.Err())
			require.Error(t, err, "查询异常不得触发 auto_approve，实际计划 %+v", failed)
			require.Nil(t, failed)
			var pgErr *pq.Error
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, pqerror.InFailedSQLTransaction, pgErr.Code)
		})
	}
	t.Run("escalate_by_id", func(t *testing.T) {
		chain.Chain[0] = schema.ApprovalChainStep{Level: 1, IsRequired: true, FallbackAction: FallbackEscalate, FallbackApproverID: 1}
		normal, err := svc.Evaluate(ctx, chain, evalCtx, nil)
		require.NoError(t, err)
		require.True(t, normal.Blocked)
		failed, err := broken.Evaluate(ctx, chain, evalCtx, nil)
		require.Error(t, err)
		require.Nil(t, failed)
		var pgErr *pq.Error
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, pqerror.InFailedSQLTransaction, pgErr.Code)
	})
}

// 强制验收矩阵：全部 blocked、pending 与 blocked 混合时求值结果不得被当作通过。
func TestEvaluateApprovalChain_BlockedMatrix(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "blocked-matrix")
	mkEvalUser(t, ctx, client, tn.ID, "manager", "blocked-mgr")

	// 全部 blocked：两层必需且均无审批人，默认 fallback=block
	allBlocked := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "group:no_group_1", Name: "L1", IsRequired: true, FallbackAction: FallbackBlock},
		{Level: 2, Role: "group:no_group_2", Name: "L2", IsRequired: true, FallbackAction: FallbackBlock},
	})
	plan, err := svc.Evaluate(ctx, allBlocked, ApprovalEvalContext{TenantID: tn.ID, EntityType: "change"}, nil)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.True(t, plan.Blocked, "全部 blocked 必须置 Blocked=true")
	assert.False(t, plan.Passed, "全部 blocked 不得被视为通过")
	assert.Equal(t, 1, plan.PendingLevel)
	require.Len(t, plan.Levels, 2)
	for _, lv := range plan.Levels {
		assert.Equal(t, "blocked", lv.Status)
	}

	// pending + blocked 混合：L1 有审批人（pending），L2 必需层无审批人（blocked）
	mixed := mkChainEntity(t, ctx, client, tn.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true, FallbackAction: FallbackBlock},
		{Level: 2, Role: "group:no_group_2", Name: "L2", IsRequired: true, FallbackAction: FallbackBlock},
	})
	plan, err = svc.Evaluate(ctx, mixed, ApprovalEvalContext{TenantID: tn.ID, EntityType: "change"}, nil)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.True(t, plan.Blocked, "混合 blocked 必须置 Blocked=true")
	assert.False(t, plan.Passed, "混合 blocked 不得被视为通过")
	require.Len(t, plan.Levels, 2)
	assert.Equal(t, "pending", plan.Levels[0].Status)
	assert.Equal(t, "blocked", plan.Levels[1].Status)
}

func TestResolveApprovalPlan_NoChainSentinel(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "sentinel-none")
	_, err := svc.ResolveApprovalPlan(ctx, tn.ID, "change", ApprovalEvalContext{
		TenantID: tn.ID, EntityType: "change",
	}, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, dto.ErrNoActiveApprovalChain, "无激活链必须返回可区分哨兵错误")
}

func TestResolveApprovalPlan_DBErrorIsNotNoChain(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "sentinel-db")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := svc.ResolveApprovalPlan(canceled, tn.ID, "change", ApprovalEvalContext{
		TenantID: tn.ID, EntityType: "change",
	}, nil)
	require.Error(t, err)
	assert.NotErrorIs(t, err, dto.ErrNoActiveApprovalChain, "数据库/上下文异常不得被误认为无激活链")
}

func TestResolveApprovalPlan_InvalidContextFailsClosed(t *testing.T) {
	client, svc, ctx := newEvalClient(t)
	defer client.Close()
	tn := mkEvalTenant(t, ctx, client, "sentinel-ctx")
	for _, tc := range []struct {
		tenantID   int
		entityType string
	}{
		{0, "change"},
		{-1, "change"},
		{tn.ID, ""},
		{tn.ID, "   "},
	} {
		_, err := svc.ResolveApprovalPlan(ctx, tc.tenantID, tc.entityType, ApprovalEvalContext{}, nil)
		require.Error(t, err, "租户或实体类型上下文不合法必须失败关闭")
		assert.NotErrorIs(t, err, dto.ErrNoActiveApprovalChain, "非法上下文不得退化为无链信号")
	}
}

// 真实 PostgreSQL 验证 ResolveApprovalPlan 的错误契约：
// 无激活链/停用链/跨租户 → 哨兵；DB 异常 → 非哨兵失败关闭。
func TestPostgresResolveApprovalPlanErrorContract(t *testing.T) {
	ctx, client := newCILinkPostgresSchema(t)
	svc := NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	tnA := mkEvalTenant(t, ctx, client, "pg-contract-a")
	tnB := mkEvalTenant(t, ctx, client, "pg-contract-b")
	chain := mkChainEntity(t, ctx, client, tnA.ID, "change", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true, ApprovalType: "serial"},
	})
	evalCtx := ApprovalEvalContext{TenantID: tnA.ID, EntityType: "change"}

	// 租户 A 有激活链 → 正常求值
	plan, err := svc.ResolveApprovalPlan(ctx, tnA.ID, "change", evalCtx, nil)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.Equal(t, chain.ID, plan.ChainID)

	// 租户 B 无激活链（跨租户隔离）→ 哨兵
	_, err = svc.ResolveApprovalPlan(ctx, tnB.ID, "change", ApprovalEvalContext{TenantID: tnB.ID, EntityType: "change"}, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, dto.ErrNoActiveApprovalChain))

	// 链停用 → 视为无激活链哨兵
	_, err = client.ApprovalChain.UpdateOneID(chain.ID).SetStatus("inactive").Save(ctx)
	require.NoError(t, err)
	_, err = svc.ResolveApprovalPlan(ctx, tnA.ID, "change", evalCtx, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, dto.ErrNoActiveApprovalChain))

	// 数据库上下文取消 → 非哨兵错误，调用方必须失败关闭
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = svc.ResolveApprovalPlan(canceled, tnA.ID, "change", evalCtx, nil)
	require.Error(t, err)
	assert.False(t, errors.Is(err, dto.ErrNoActiveApprovalChain))
}
