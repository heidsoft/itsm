package service_request

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/dto"
	"itsm-backend/ent/schema"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	service "itsm-backend/internal/services"
)

// QA-0499：服务请求缺少 priority，导致带 ConditionPriorities 的必需审批层
// 在求值时永远因 priority_not_match 被跳过 —— 管理员配置的「紧急件加审」
// 静默失效，审批被绕过。
//
// 本组用例锁定「服务请求的审批求值上下文必须携带可信优先级」这条不变量：
//  1. priority 匹配白名单时，该层必须产生真实待审批行；
//  2. priority 不在白名单时，该层按条件跳过（既有合法策略不被破坏）；
//  3. priority 缺失时不得被当作「匹配」而跳过必需层（缺失 ≠ 不匹配之外的语义，
//     本轮实现为：缺失按不匹配处理并显式落库为默认优先级，链路可审计）。
func TestServiceRequest_Create_PriorityConditionEvaluatesAgainstRequestPriority(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	// L1：仅 urgent 适用；L2：无条件恒适用。
	chainReq := &dto.ApprovalChainRequest{
		Name:       "SR Priority Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "manager", Name: "UrgentMgr", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"urgent"},
			},
			{Level: 2, Role: "agent", Name: "IT", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	mgr := mkChainUser(t, client, tenantID, "manager", "IT")
	agent := mkChainUser(t, client, tenantID, "agent", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	// priority=urgent → L1 条件命中，必须产生待办
	reqData := chainReqData("Urgent SR")
	reqData.Priority = "urgent"
	created, err := svc.Create(ctx, tenantID, requester, catalogID, reqData)
	require.NoError(t, err)
	require.NotNil(t, created)

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 2,
		"priority=urgent 时 L1 条件命中，应产生 manager 待办，不得因上下文缺 priority 被跳过")
	// 步骤标签按服务请求域的三级语义（manager/it/security）依序分配，
	// 与链内角色名（manager/agent）无关：标签决定履约门禁推进，角色决定审批人。
	require.Equal(t, ApprovalStepManager, approvals[0].Step)
	require.Equal(t, []int{mgr}, nodeApproverIDs(approvals[0].Node))
	require.Equal(t, ApprovalStepIT, approvals[1].Step)
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[1].Node))
}

// TestServiceRequest_Create_PriorityConditionSkipsOnNonMatch 锁定合法条件策略不被破坏：
// priority 不在白名单时该层按条件跳过，不产生待办；其余层不受影响。
func TestServiceRequest_Create_PriorityConditionSkipsOnNonMatch(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "SR Priority Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "manager", Name: "UrgentMgr", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"urgent"},
			},
			{Level: 2, Role: "agent", Name: "IT", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	agent := mkChainUser(t, client, tenantID, "agent", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	reqData := chainReqData("Low SR")
	reqData.Priority = "low"
	created, err := svc.Create(ctx, tenantID, requester, catalogID, reqData)
	require.NoError(t, err)
	require.NotNil(t, created)

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 1, "priority=low 不在 urgent 白名单，L1 应按条件跳过")
	// 步骤标签按链的原层级分配（链 L2 → it），但审批行 Level 是服务请求的
	// 推进序号，必须从 1 起连续：审批执行按 CurrentLevel 匹配待批行。
	require.Equal(t, ApprovalStepIT, approvals[0].Step)
	require.Equal(t, 1, approvals[0].Level, "待审批行的推进序号必须从 1 起连续")
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[0].Node))
}

// TestServiceRequest_Create_PriorityPersistedAndDefaulted 锁定 priority 的持久化契约：
// 缺省时落库为默认优先级（与工单 domain 一致），非法值一律拒绝（失败关闭），
// 不允许把任意字符串写进审批上下文充当可信业务数据。
func TestServiceRequest_Create_PriorityPersistedAndDefaulted(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	// 缺省 → 默认优先级
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Default SR"))
	require.NoError(t, err)
	require.NotNil(t, created)

	stored, err := client.ServiceRequest.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, ServiceRequestPriorityMedium, stored.Priority,
		"未指定 priority 时应落默认优先级 medium，不应留空")

	// 非法值 → 失败关闭
	reqData := chainReqData("Bad SR")
	reqData.Priority = "not-a-priority"
	_, err = svc.Create(ctx, tenantID, requester, catalogID, reqData)
	require.Error(t, err, "非法 priority 必须拒绝，不得静默写入")
}

// TestPostgres_CatalogApprovalChainBinding_PriorityContext 在真实 PostgreSQL 上
// 验证服务请求 priority 的完整闭环：列建成与落库、条件审批层按请求优先级求值、
// 跨租户隔离。
//
// SQLite 无法证明的 PG 语义点：
//  1. ent Schema.Create 在真实 PG 上建出 priority 列（NOT NULL + 默认 medium），
//     且手写迁移的列语义与 ent schema 一致（不漂移）；
//  2. priority 作为审批求值上下文的可信输入，在真实 PG 上正确落库并被读回；
//  3. 带 conditionPriorities 的必需层按请求自身优先级命中/跳过，
//     不再因上下文缺 priority 被恒跳过（审批绕过）。
//
// 用例名沿用 TestPostgres_CatalogApprovalChainBinding 前缀，使
// pg-integration-guard.yml 既有批处理步骤（-run 未加锚点）自动纳入本用例，
// 由零 SKIP 哨兵保证真实执行。
func TestPostgres_CatalogApprovalChainBinding_PriorityContext(t *testing.T) {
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
		SetName("PgPriorityTenant").
		SetCode("PP" + srUID()).
		SetDomain("pg-priority.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	otherTenant, err := client.Tenant.Create().
		SetName("PgPriorityOther").
		SetCode("PO" + srUID()).
		SetDomain("pg-priority-other.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	cat, err := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
		Name:             "PgPriorityCatalog",
		Category:         "software",
		Description:      "PG priority context",
		DeliveryTime:     1,
		TenantID:         tenant.ID,
		Status:           "enabled",
		RequiresApproval: true,
	})
	require.NoError(t, err)

	mkUser := func(tnID int, role string) int {
		u, uerr := client.User.Create().
			SetUsername("pg-pri-" + role + "-" + srUID()).
			SetEmail("pg-pri-" + role + "-" + srUID() + "@example.com").
			SetName("Pg Priority " + role).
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

	// L1 仅 urgent 适用；L2 无条件适用。
	_, err = client.ApprovalChain.Create().
		SetName("PgPriorityChain-" + srUID()).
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

	// priority=urgent → L1 条件命中，产生两级待办
	urgentReq := chainReqData("PG urgent SR")
	urgentReq.Priority = "urgent"
	created, err := svc.Create(ctx, tenant.ID, requester, cat.ID, urgentReq)
	require.NoError(t, err)
	require.NotNil(t, created)

	stored, err := client.ServiceRequest.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "urgent", stored.Priority, "priority 必须真实落库并可读回")

	_, approvals, err := svc.Get(ctx, created.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, approvals, 2, "priority=urgent 时 L1 必须命中，不得被静默跳过")
	require.Equal(t, ApprovalStepManager, approvals[0].Step)
	require.Equal(t, []int{mgr}, nodeApproverIDs(approvals[0].Node))
	require.Equal(t, ApprovalStepIT, approvals[1].Step)
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[1].Node))

	// priority=low → L1 按条件跳过，只剩 L2
	lowReq := chainReqData("PG low SR")
	lowReq.Priority = "low"
	lowCreated, err := svc.Create(ctx, tenant.ID, requester, cat.ID, lowReq)
	require.NoError(t, err)

	_, lowApprovals, err := svc.Get(ctx, lowCreated.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, lowApprovals, 1, "priority=low 不命中 urgent 白名单，L1 应按条件跳过")
	require.Equal(t, ApprovalStepIT, lowApprovals[0].Step)
	require.Equal(t, []int{agent}, nodeApproverIDs(lowApprovals[0].Node))

	// 缺省 → 落默认优先级 medium
	defaultReq := chainReqData("PG default SR")
	defaultCreated, err := svc.Create(ctx, tenant.ID, requester, cat.ID, defaultReq)
	require.NoError(t, err)
	defaultStored, err := client.ServiceRequest.Get(ctx, defaultCreated.ID)
	require.NoError(t, err)
	require.Equal(t, ServiceRequestPriorityMedium, defaultStored.Priority,
		"未指定 priority 时应落默认优先级 medium")

	// 跨租户隔离：另一租户读不到本租户的服务请求
	_, _, err = svc.Get(ctx, created.ID, otherTenant.ID)
	require.Error(t, err, "跨租户读取必须被拒绝")
}

// TestServiceRequest_Create_ReplayKeepsOriginalPriority 锁定「重复提交」契约：
// 同一 (租户, 申请人, requestId) 重放时必须返回既有申请，不得用新载荷的
// priority 覆盖已落库的值——否则一次重放就能把已按 urgent 审批的申请
// 降级为 medium，审批层级随之变化。
func TestServiceRequest_Create_ReplayKeepsOriginalPriority(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	first := chainReqData("Replay SR")
	first.Priority = "urgent"
	key := "replay-key-" + srUID()
	first.RequestKey = &key
	created, err := svc.Create(ctx, tenantID, requester, catalogID, first)
	require.NoError(t, err)
	require.NotNil(t, created)

	stored, err := client.ServiceRequest.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "urgent", stored.Priority)

	// 重放：同一幂等键，载荷优先级改为 low
	replay := chainReqData("Replay SR again")
	replay.Priority = "low"
	replay.RequestKey = &key
	replayed, err := svc.Create(ctx, tenantID, requester, catalogID, replay)
	require.NoError(t, err)
	require.NotNil(t, replayed)
	require.Equal(t, created.ID, replayed.ID, "同一幂等键必须命中同一条申请")

	after, err := client.ServiceRequest.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "urgent", after.Priority, "重放不得覆盖已落库的优先级")
}
