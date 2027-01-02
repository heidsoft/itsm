package service_request

import (
	"context"
	"testing"

	"itsm-backend/ent/schema"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	service "itsm-backend/internal/services"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestPostgres_ApprovalKernelCombinationAcceptance 是 K1.2 P0-B 的组合验收：
// 把 K1.1 各轮独立 PR（QA-0494 公共契约 / QA-0495 失败关闭 / QA-0496 BPMN
// priority / QA-0497 BPMN blocked / QA-0498 无链哨兵 / QA-0499 priority 上下文）
// 与 QA-0506 冻结计划保护组合后，在**真实 PostgreSQL** 上验证端到端不变量。
//
// 组合后最容易出问题的不是单个 PR，而是 PR 之间的语义叠加：
//   - #529 的 ActionableLevels 过滤掉 satisfied 层后，#538 的 Step 按原层级
//     分配是否仍然拿到正确审批人；
//   - #538 引入 priority 后，幂等重放是否会把已按 urgent 审批的申请降级；
//   - #526 冻结计划保护与 #529 投影过滤叠加时，冻结的 node 是否仍完整；
//   - 组合后跨租户读面是否仍然 fail closed。
//
// 复用同包既有隔离库夹具（ITSM_V19_CATALOG_APPROVAL_DSN），零新增基础设施；
// 用例名沿用既有 `-run` 前缀，自动纳入 pg-integration-guard.yml 零 SKIP 哨兵。
func TestPostgres_ApprovalKernelCombinationAcceptance(t *testing.T) {
	client := openCatalogPolicyPG(t)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	for _, del := range []func() error{
		func() error { _, err := client.ServiceRequestApproval.Delete().Exec(ctx); return err },
		func() error { _, err := client.ServiceRequest.Delete().Exec(ctx); return err },
		func() error { _, err := client.ServiceCatalog.Delete().Exec(ctx); return err },
		func() error { _, err := client.ApprovalChain.Delete().Exec(ctx); return err },
		func() error { _, err := client.User.Delete().Exec(ctx); return err },
		func() error { _, err := client.Tenant.Delete().Exec(ctx); return err },
	} {
		require.NoError(t, del())
	}

	tenant, err := client.Tenant.Create().
		SetName("PgComboTenant").
		SetCode("PC" + srUID()).
		SetDomain("pg-combo.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	otherTenant, err := client.Tenant.Create().
		SetName("PgComboOther").
		SetCode("PO" + srUID()).
		SetDomain("pg-combo-other.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	cat, err := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
		Name:             "PgComboCatalog",
		Category:         "software",
		Description:      "K1.2 combination acceptance",
		DeliveryTime:     1,
		TenantID:         tenant.ID,
		Status:           "enabled",
		RequiresApproval: true,
	})
	require.NoError(t, err)

	mkUser := func(tnID int, role string) int {
		u, uerr := client.User.Create().
			SetUsername("pg-combo-" + role + "-" + srUID()).
			SetEmail("pg-combo-" + role + "-" + srUID() + "@example.com").
			SetName("Pg Combo " + role).
			SetPasswordHash("hash").
			SetRole(entuser.Role(role)).
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tnID).
			Save(ctx)
		require.NoError(t, uerr)
		return u.ID
	}
	mgr := mkUser(tenant.ID, "manager")
	agent := mkUser(tenant.ID, "agent")
	requester := mkUser(tenant.ID, "end_user")

	// 链：L1 仅 urgent 适用（条件层）；L2 无条件恒适用。
	// 叠加 QA-0494 后：priority=low 时 L1 为 satisfied，必须被 ActionableLevels
	// 过滤掉，不得成为人工待办；剩余 L2 的 Step 必须按**原层级**（L2→it）
	// 分配，审批人是链内 agent，而不是被错配成 manager。
	_, err = client.ApprovalChain.Create().
		SetName("PgComboChain-" + srUID()).
		SetEntityType("service_request").
		SetStatus("active").
		SetTenantID(tenant.ID).
		SetChain([]schema.ApprovalChainStep{
			{
				Level: 1, Role: "manager", Name: "L1 urgent only", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"urgent"},
			},
			{Level: 2, Role: "agent", Name: "L2 always", IsRequired: true, ApprovalType: "serial"},
		}).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	svc := newTestService(repo, scRepo, cmdb.NewEntRepository(client), client, logger,
		service.NewApprovalChainService(client, logger))

	// ── 场景 A：priority=low → 条件层 satisfied 不产生人工待办 ──
	lowReq := chainReqData("PG combo low")
	lowReq.Priority = "low"
	lowCreated, err := svc.Create(ctx, tenant.ID, requester, cat.ID, lowReq)
	require.NoError(t, err)

	_, lowApprovals, err := svc.Get(ctx, lowCreated.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, lowApprovals, 1, "satisfied 的条件层不得产生人工待办（QA-0494）")
	require.Equal(t, ApprovalStepIT, lowApprovals[0].Step,
		"剩余层必须按链原层级 L2 拿到 it 标签（QA-0499）")
	require.Equal(t, []int{agent}, nodeApproverIDs(lowApprovals[0].Node),
		"审批人必须来自链内角色 agent，不得被标签错配改派")

	// 冻结计划完整性（QA-0506）：待批行的 node 必须带齐冻结标记，
	// 否则启动自愈会按当前角色重算并改派已提交申请的审批人。
	node := lowApprovals[0].Node
	require.NotNil(t, node)
	for _, marker := range []string{"quorum_type", "quorum_threshold", "step_label", "approved_ids", "required"} {
		require.Contains(t, node, marker,
			"待批行必须带冻结标记 %q，否则启动自愈会覆盖已冻结计划（QA-0506）", marker)
	}
	require.Equal(t, ApprovalStepIT, node["step_label"])

	// ── 场景 B：priority=urgent → 条件层命中，审批层级数恢复 ──
	urgentReq := chainReqData("PG combo urgent")
	urgentReq.Priority = "urgent"
	urgentCreated, err := svc.Create(ctx, tenant.ID, requester, cat.ID, urgentReq)
	require.NoError(t, err)

	stored, err := client.ServiceRequest.Get(ctx, urgentCreated.ID)
	require.NoError(t, err)
	require.Equal(t, "urgent", stored.Priority, "priority 必须真实落库（QA-0499）")

	_, urgentApprovals, err := svc.Get(ctx, urgentCreated.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, urgentApprovals, 2, "urgent 命中条件层，必须产生两级待办")
	require.Equal(t, ApprovalStepManager, urgentApprovals[0].Step)
	require.Equal(t, []int{mgr}, nodeApproverIDs(urgentApprovals[0].Node))
	require.Equal(t, ApprovalStepIT, urgentApprovals[1].Step)
	require.Equal(t, []int{agent}, nodeApproverIDs(urgentApprovals[1].Node))

	// ── 场景 C：幂等重放不得降级已落库的优先级（真实 PG 唯一约束路径）──
	key := "pg-combo-replay-" + srUID()
	replayReq := chainReqData("PG combo replay")
	replayReq.Priority = "urgent"
	replayReq.RequestKey = &key
	replayCreated, err := svc.Create(ctx, tenant.ID, requester, cat.ID, replayReq)
	require.NoError(t, err)

	downgrade := chainReqData("PG combo replay downgraded")
	downgrade.Priority = "low"
	downgrade.RequestKey = &key
	replayed, err := svc.Create(ctx, tenant.ID, requester, cat.ID, downgrade)
	require.NoError(t, err)
	require.Equal(t, replayCreated.ID, replayed.ID, "同一幂等键必须命中同一条申请")

	after, err := client.ServiceRequest.Get(ctx, replayCreated.ID)
	require.NoError(t, err)
	require.Equal(t, "urgent", after.Priority,
		"重放不得把已按 urgent 审批的申请降级为 medium（QA-0499）")

	// ── 场景 D：跨租户读面 fail closed ──
	_, _, err = svc.Get(ctx, urgentCreated.ID, otherTenant.ID)
	require.Error(t, err, "跨租户读取必须被拒绝")

	// ── 场景 E：非法 priority 失败关闭，不静默修正 ──
	invalidReq := chainReqData("PG combo invalid")
	invalidReq.Priority = "super-urgent"
	_, err = svc.Create(ctx, tenant.ID, requester, cat.ID, invalidReq)
	require.Error(t, err, "非法优先级必须被拒绝，不得静默归一")
}
