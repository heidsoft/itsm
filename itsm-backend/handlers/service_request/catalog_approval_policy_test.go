package service_request

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/servicerequestapproval"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/internal/services"

	"github.com/gin-gonic/gin"
)

// 目录级审批策略闭环验收夹具。
//
// 覆盖两条独立的目录级链路：目录 A 绑审批链 A、目录 B 绑审批链 B，
// 以及「未绑定目录时回退租户激活链」的默认路径。
type catalogPolicyFixture struct {
	r         *gin.Engine
	client    *ent.Client
	tenantID  int
	otherTID  int
	requester int
	approverA int
	approverB int
	catA      int
	catB      int
	catFree   int
	chainA    int
	chainB    int
}

func catalogPolicyUID() string {
	return srUID()
}

func setupCatalogPolicy(t *testing.T) *catalogPolicyFixture {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "catalog_policy_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	logger := zaptest.NewLogger(t).Sugar()
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("CatalogPolicyTenant").
		SetCode("CPT" + catalogPolicyUID()).
		SetDomain("catalog-policy.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	other, err := client.Tenant.Create().
		SetName("CatalogPolicyOther").
		SetCode("CPO" + catalogPolicyUID()).
		SetDomain("catalog-policy-other.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)

	newCatalog := func(name string, requiresApproval bool) int {
		cat, cerr := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
			Name:             name,
			Category:         "software",
			Description:      "目录级审批策略验收",
			DeliveryTime:     1,
			TenantID:         tenant.ID,
			Status:           "enabled",
			RequiresApproval: requiresApproval,
		})
		require.NoError(t, cerr)
		return cat.ID
	}

	f := &catalogPolicyFixture{
		client:   client,
		tenantID: tenant.ID,
		otherTID: other.ID,
		catA:     newCatalog("CatA-"+catalogPolicyUID(), true),
		catB:     newCatalog("CatB-"+catalogPolicyUID(), true),
		catFree:  newCatalog("CatFree-"+catalogPolicyUID(), false),
	}

	requester, err := client.User.Create().
		SetUsername("cp-req-" + catalogPolicyUID()).
		SetEmail("cp-req-" + catalogPolicyUID() + "@example.com").
		SetName("Catalog Policy Requester").
		SetPasswordHash("hash").
		SetRole("agent").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	f.requester = requester.ID

	mkApprover := func(tag string) int {
		u, uerr := client.User.Create().
			SetUsername("cp-" + tag + "-" + catalogPolicyUID()).
			SetEmail("cp-" + tag + "-" + catalogPolicyUID() + "@example.com").
			SetName("Catalog Policy " + tag).
			SetPasswordHash("hash").
			SetRole("manager").
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, uerr)
		return u.ID
	}
	f.approverA = mkApprover("apprA")
	f.approverB = mkApprover("apprB")

	mkChain := func(name, entityType, status string, approverID int, tenantID int) int {
		chain, cerr := client.ApprovalChain.Create().
			SetName(name).
			SetEntityType(entityType).
			SetStatus(status).
			SetTenantID(tenantID).
			SetChain([]schema.ApprovalChainStep{{
				Level:      1,
				ApproverID: approverID,
				Name:       "一级审批",
				IsRequired: true,
			}}).
			Save(ctx)
		require.NoError(t, cerr)
		return chain.ID
	}
	f.chainA = mkChain("ChainA-"+catalogPolicyUID(), "service_request", "active", f.approverA, tenant.ID)
	f.chainB = mkChain("ChainB-"+catalogPolicyUID(), "service_request", "active", f.approverB, tenant.ID)

	repo := NewEntRepository(client)
	cmdbRepo := cmdb.NewEntRepository(client)
	resolver := service.NewApprovalChainService(client, logger)
	svc := newTestService(repo, scRepo, cmdbRepo, client, logger, resolver)
	h := NewHandler(svc)

	f.r = gin.New()
	f.r.Use(srAuthRoleActors(tenant.ID, requester.ID, f.approverA, "manager", "IT"))
	f.r.POST("/api/v1/service-requests", h.Create)
	return f
}

// bindCatalogChain 把目录绑到指定审批链（走真实 service_catalog 写面，
// 顺带验证写面校验链路）。
func (f *catalogPolicyFixture) bindCatalogChain(t *testing.T, catalogID, chainID int) error {
	t.Helper()
	scRepo := service_catalog.NewEntRepository(f.client)
	scSvc := service_catalog.NewService(scRepo, zaptest.NewLogger(t).Sugar())
	// 先读一次确认目录存在（同租户），再走真实写面更新绑定。
	_, err := scSvc.Get(context.Background(), f.tenantID, catalogID)
	require.NoError(t, err)
	patch := &service_catalog.CatalogPatch{ApprovalChainID: &chainID}
	_, err = scSvc.Update(context.Background(), f.tenantID, catalogID, patch)
	return err
}

// createCatalogPolicyRequest 通过真实 HTTP 入口提交一条服务申请，返回请求 ID。
func createCatalogPolicyRequest(t *testing.T, f *catalogPolicyFixture, catalogID int) int {
	t.Helper()
	resp := srDoReq(t, f.r, "POST", "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID:     catalogID,
		Title:         "Policy-" + catalogPolicyUID(),
		Reason:        "目录级审批策略验收",
		ComplianceAck: true,
	})
	require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
	data := resp.Data.(map[string]interface{})
	return int(data["id"].(float64))
}

// approvalsFor 读取某服务请求的审批记录（审批计划落库后的事实源）。
func (f *catalogPolicyFixture) approvalsFor(t *testing.T, requestID int) []*ent.ServiceRequestApproval {
	t.Helper()
	apps, err := f.client.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(requestID)).
		All(context.Background())
	require.NoError(t, err)
	return apps
}

// TestCatalogPolicy_TwoCatalogsUseDifferentChains 是本轮的核心验收：
// 两个目录绑定两条不同审批链后，各自提交的服务申请必须由各自链的审批人审批。
//
// 修复前该行为不存在：目录上没有审批链绑定字段，审批计划一律按租户激活链生成，
// 两个目录无法使用不同审批链。
func TestCatalogPolicy_TwoCatalogsUseDifferentChains(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainA))
	require.NoError(t, f.bindCatalogChain(t, f.catB, f.chainB))

	// 目录 A 提交 → 审批人应是 chainA 的审批人。
	reqA := createCatalogPolicyRequest(t, f, f.catA)
	appsA := f.approvalsFor(t, reqA)
	require.Len(t, appsA, 1, "目录 A 应生成一条审批记录")
	require.Equal(t, []interface{}{float64(f.approverA)}, appsA[0].Node["approver_ids"],
		"目录 A 必须走 chainA 的审批人")

	// 目录 B 提交 → 审批人应是 chainB 的审批人。
	reqB := createCatalogPolicyRequest(t, f, f.catB)
	appsB := f.approvalsFor(t, reqB)
	require.Len(t, appsB, 1, "目录 B 应生成一条审批记录")
	require.Equal(t, []interface{}{float64(f.approverB)}, appsB[0].Node["approver_ids"],
		"目录 B 必须走 chainB 的审批人")

	// 事实源确认：审批人确实来自各自链，而不是来自同一条租户链。
	require.NotEqual(t, f.approverA, f.approverB)
	_ = ctx
}

// TestCatalogPolicy_UnboundCatalogUsesTenantChain 验证未绑定目录专属链时，
// 回退到租户针对 service_request 的激活审批链。
func TestCatalogPolicy_UnboundCatalogUsesTenantChain(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	// 租户激活链：审批人是 approverA。目录不绑定专属链。
	chain, err := f.client.ApprovalChain.Create().
		SetName("TenantChain-" + catalogPolicyUID()).
		SetEntityType("service_request").
		SetStatus("active").
		SetTenantID(f.tenantID).
		SetChain([]schema.ApprovalChainStep{{
			Level: 1, ApproverID: f.approverA, Name: "租户一级审批", IsRequired: true,
		}}).
		Save(ctx)
	require.NoError(t, err)
	require.Positive(t, chain.ID)

	reqID := createCatalogPolicyRequest(t, f, f.catA)
	apps := f.approvalsFor(t, reqID)
	require.Len(t, apps, 1)
	require.Equal(t, []interface{}{float64(f.approverA)}, apps[0].Node["approver_ids"],
		"未绑定目录专属链时应回退租户激活链")
}

// TestCatalogPolicy_BindingCrossTenantChainRejected 验证跨租户审批链绑定被拒绝。
func TestCatalogPolicy_BindingCrossTenantChainRejected(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	otherChain, err := f.client.ApprovalChain.Create().
		SetName("OtherTenantChain-" + catalogPolicyUID()).
		SetEntityType("service_request").
		SetStatus("active").
		SetTenantID(f.otherTID).
		SetChain([]schema.ApprovalChainStep{{
			Level: 1, ApproverID: f.approverB, Name: "他租户审批", IsRequired: true,
		}}).
		Save(ctx)
	require.NoError(t, err)

	err = f.bindCatalogChain(t, f.catA, otherChain.ID)
	require.Error(t, err, "跨租户审批链绑定必须被拒绝")
	require.Contains(t, err.Error(), "租户")
}

// TestCatalogPolicy_BindingMissingChainRejected 验证绑定不存在的审批链被拒绝。
func TestCatalogPolicy_BindingMissingChainRejected(t *testing.T) {
	f := setupCatalogPolicy(t)
	err := f.bindCatalogChain(t, f.catA, 987654)
	require.Error(t, err, "绑定不存在的审批链必须被拒绝")
	require.Contains(t, err.Error(), "不存在")
}

// TestCatalogPolicy_BindingInactiveChainRejected 验证绑定已停用链被拒绝。
func TestCatalogPolicy_BindingInactiveChainRejected(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	inactive, err := f.client.ApprovalChain.Create().
		SetName("InactiveChain-" + catalogPolicyUID()).
		SetEntityType("service_request").
		SetStatus("inactive").
		SetTenantID(f.tenantID).
		SetChain([]schema.ApprovalChainStep{{
			Level: 1, ApproverID: f.approverA, Name: "停用审批", IsRequired: true,
		}}).
		Save(ctx)
	require.NoError(t, err)

	err = f.bindCatalogChain(t, f.catA, inactive.ID)
	require.Error(t, err, "绑定已停用审批链必须被拒绝")
	require.Contains(t, err.Error(), "停用")
}

// TestCatalogPolicy_BindingWrongEntityTypeRejected 验证绑定非 service_request
// 实体的审批链被拒绝（工单链不能绑到服务目录上）。
func TestCatalogPolicy_BindingWrongEntityTypeRejected(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	ticketChain, err := f.client.ApprovalChain.Create().
		SetName("TicketChain-" + catalogPolicyUID()).
		SetEntityType("ticket").
		SetStatus("active").
		SetTenantID(f.tenantID).
		SetChain([]schema.ApprovalChainStep{{
			Level: 1, ApproverID: f.approverA, Name: "工单审批", IsRequired: true,
		}}).
		Save(ctx)
	require.NoError(t, err)

	err = f.bindCatalogChain(t, f.catA, ticketChain.ID)
	require.Error(t, err, "绑定实体类型不符的审批链必须被拒绝")
	require.Contains(t, err.Error(), "service_request")
}

// TestCatalogPolicy_ClearBindingRestoresDefault 验证清除目录绑定后恢复默认策略。
func TestCatalogPolicy_ClearBindingRestoresDefault(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainA))
	zero := 0
	scRepo := service_catalog.NewEntRepository(f.client)
	scSvc := service_catalog.NewService(scRepo, zaptest.NewLogger(t).Sugar())
	_, err := scSvc.Update(ctx, f.tenantID, f.catA, &service_catalog.CatalogPatch{ApprovalChainID: &zero})
	require.NoError(t, err, "清除绑定是合法业务动作")

	cleared, err := scSvc.Get(ctx, f.tenantID, f.catA)
	require.NoError(t, err)
	require.Equal(t, 0, cleared.ApprovalChainID, "清除后不应残留绑定")

	// 清除后目录回到租户激活链 / 系统默认路径：审批人不再是 chainA 的专属审批人。
	reqID := createCatalogPolicyRequest(t, f, f.catA)
	apps := f.approvalsFor(t, reqID)
	require.NotEmpty(t, apps)
	ids, _ := apps[0].Node["approver_ids"].([]interface{})
	require.NotEqual(t, []interface{}{float64(f.approverA)}, ids,
		"清除绑定后不应再走目录专属链的审批人")
}

// TestCatalogPolicy_DisabledChainFailsClosedForNewRequests 验证已绑定链被停用后，
// 新提交的申请失败关闭，而不是静默回退到别的审批链。
func TestCatalogPolicy_DisabledChainFailsClosedForNewRequests(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainA))
	require.NoError(t, f.client.ApprovalChain.UpdateOneID(f.chainA).SetStatus("inactive").Exec(ctx))

	// 失败关闭：拒绝提交。
	_, resp := srDoHTTPReq(t, f.r, "POST", "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID:     f.catA,
		Title:         "停用链后提交-" + catalogPolicyUID(),
		Reason:        "验证停用链失败关闭",
		ComplianceAck: true,
	})
	require.NotNil(t, resp)
	require.NotEqual(t, common.SuccessCode, resp.Code, "已绑定链停用后新申请必须失败关闭，不得静默降级")

	// 零业务数据写入：不得产生服务请求。
	count, err := f.client.ServiceRequest.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, count, 0, "失败关闭路径不得留下部分业务数据")
}

// TestCatalogPolicy_FreeCatalogSkipsApproval 验证免审批目录保持直通行为。
func TestCatalogPolicy_FreeCatalogSkipsApproval(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()

	reqID := createCatalogPolicyRequest(t, f, f.catFree)
	apps := f.approvalsFor(t, reqID)
	require.Len(t, apps, 0, "免审批目录不应生成审批记录")

	sr, err := f.client.ServiceRequest.Get(ctx, reqID)
	require.NoError(t, err)
	require.Equal(t, SRStatusSecurityApproved, sr.Status, "免审批目录应直接进入履约门禁")
}

// TestCatalogPolicy_BindingChangeDoesNotAffectExistingPlan 验证修改目录绑定
// 不影响已生成的审批计划（T12）。
func TestCatalogPolicy_BindingChangeDoesNotAffectExistingPlan(t *testing.T) {
	f := setupCatalogPolicy(t)

	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainA))
	reqID := createCatalogPolicyRequest(t, f, f.catA)
	before := f.approvalsFor(t, reqID)
	require.Len(t, before, 1)
	beforeIDs, _ := before[0].Node["approver_ids"].([]interface{})

	// 改绑到另一条链。
	require.NoError(t, f.bindCatalogChain(t, f.catB, f.chainB))
	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainB))

	after := f.approvalsFor(t, reqID)
	require.Len(t, after, 1, "改绑不得新增审批记录")
	afterIDs, _ := after[0].Node["approver_ids"].([]interface{})
	require.Equal(t, beforeIDs, afterIDs, "已生成的审批计划不得因目录改绑而改变审批人")
}

// TestCatalogPolicy_PolicySourceDistinguishable 验证解析结果能区分四种来源。
func TestCatalogPolicy_PolicySourceDistinguishable(t *testing.T) {
	f := setupCatalogPolicy(t)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()
	scRepo := service_catalog.NewEntRepository(f.client)
	repo := NewEntRepository(f.client)
	cmdbRepo := cmdb.NewEntRepository(f.client)
	resolver := service.NewApprovalChainService(f.client, logger)
	svc := newTestService(repo, scRepo, cmdbRepo, f.client, logger, resolver)

	// 系统默认需要「租户既无激活链也无目录绑定」。
	// f.tenantID 预建了 chainA/chainB 两条 service_request 激活链（那是 T01/T02 的夹具），
	// 所以这里用另一个没有任何审批链的租户来验证第三级。
	policy, err := svc.resolveApprovalPolicy(ctx, f.otherTID, f.requester, 0, "medium")
	require.NoError(t, err)
	require.Equal(t, ApprovalPolicySourceSystemDefault, policy.Source)

	// 目录绑定 → catalog。
	require.NoError(t, f.bindCatalogChain(t, f.catA, f.chainA))
	policy, err = svc.resolveApprovalPolicy(ctx, f.tenantID, f.requester, f.chainA, "medium")
	require.NoError(t, err)
	require.Equal(t, ApprovalPolicySourceCatalog, policy.Source)
	require.Equal(t, f.chainA, policy.ChainID)

	// 租户激活链 → tenant_default。
	policy, err = svc.resolveApprovalPolicy(ctx, f.tenantID, f.requester, 0, "medium")
	require.NoError(t, err)
	require.Equal(t, ApprovalPolicySourceTenantDefault, policy.Source)
}

// TestCatalogPolicy_BoundChainResolverErrorFailsClosed 验证审批链读取异常时不得降级。
func TestCatalogPolicy_BoundChainResolverErrorFailsClosed(t *testing.T) {
	f := setupCatalogPolicy(t)
	logger := zaptest.NewLogger(t).Sugar()
	scRepo := service_catalog.NewEntRepository(f.client)
	repo := NewEntRepository(f.client)
	cmdbRepo := cmdb.NewEntRepository(f.client)
	svc := newTestService(repo, scRepo, cmdbRepo, f.client, logger, &failingCatalogChainResolver{})

	_, err := svc.resolveApprovalPolicy(t.Context(), f.tenantID, f.requester, 4242, "medium")
	require.Error(t, err)
	require.True(t, errors.Is(err, errApprovalChainUnavailable), "读取异常必须失败关闭，不得降级")
}

// failingCatalogChainResolver 让所有取链路径都返回基础设施异常。
type failingCatalogChainResolver struct{}

func (failingCatalogChainResolver) ResolveApprovalPlan(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int) (*dto.ApprovalChainEvaluation, error) {
	return nil, errors.New("pg: connection reset by peer")
}

func (failingCatalogChainResolver) ShadowCompare(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int, directPlan *dto.ApprovalChainEvaluation, directErr error) *dto.ShadowResult {
	return &dto.ShadowResult{}
}

func (failingCatalogChainResolver) FindActiveChainByEntityType(ctx context.Context, tenantID int, entityType string) (*ent.ApprovalChain, error) {
	return nil, errors.New("pg: connection reset by peer")
}

func (failingCatalogChainResolver) GetChainByID(ctx context.Context, tenantID, chainID int) (*ent.ApprovalChain, error) {
	return nil, errors.New("pg: connection reset by peer")
}

func (failingCatalogChainResolver) ResolvePlanForChain(ctx context.Context, tenantID int, chain *ent.ApprovalChain, evalCtx dto.ApprovalEvalContext) (*dto.ApprovalChainEvaluation, error) {
	return nil, errors.New("pg: connection reset by peer")
}
