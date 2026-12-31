package service_request

// V13.0 P0-A 服务请求审批规则一致性红绿测试（2026-12-26）。
//
// 三个缺陷的「修复前失败」已在 itsm-v13-mainline 真实 PG + HTTP 复现（证据
// docs/audits/2026-12-26-v13-p0a-approval-rule-consistency.md）：
//   A. 四级必需审批链提交后静默截断为三级（levels[:3] + 仅 Warn），HTTP 200，
//      第 4 级必需审批被丢弃且 LOG_LEVEL=error 下日志不可见；
//   B. 会签阈值 2 配 1 名可批人时被 normalizeApprovalPlan 静默钳制为 1，HTTP 200；
//   C. 审批链解析异常（perr≠nil）被 Warn 后回退默认三级，绕过已配置审批链
//      （与 blocked 分支的失败关闭语义自相矛盾）。
//
// 本文件按「修复后行为」断言：A/B/C 必须失败关闭（拒绝提交且零落库）；
// 两个控制组保护存量正确路径：无链默认三级、三级足额会签阈值原样保留。

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// srRealChainResolver 返回与生产同源的审批链求值引擎（真实解析，含租户过滤）。
func srRealChainResolver(c *ent.Client, l *zap.SugaredLogger) ApprovalChainResolver {
	return service.NewApprovalChainService(c, l)
}

// srFailingChainResolver 模拟审批链解析基础设施异常（PG 断连/查询失败）。
// FindActiveChainByEntityType 返回存在的链，随后求值失败 —— 覆盖
// 「链已配置但解析异常」这一必须失败关闭的分支。
type srFailingChainResolver struct{}

func (srFailingChainResolver) ResolveApprovalPlan(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int) (*dto.ApprovalChainEvaluation, error) {
	return nil, errors.New("pg: connection reset by peer")
}

func (srFailingChainResolver) ShadowCompare(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int, directPlan *dto.ApprovalChainEvaluation, directErr error) *dto.ShadowResult {
	return &dto.ShadowResult{}
}

func (srFailingChainResolver) FindActiveChainByEntityType(ctx context.Context, tenantID int, entityType string) (*ent.ApprovalChain, error) {
	return &ent.ApprovalChain{ID: 7, EntityType: entityType, Status: "active"}, nil
}

// GetChainByID 模拟目录专属审批链取链。目录绑定链走这条路径：取链成功但求值失败，
// 覆盖「目录绑定了链、解析异常」这一必须失败关闭的分支。
func (srFailingChainResolver) GetChainByID(ctx context.Context, tenantID, chainID int) (*ent.ApprovalChain, error) {
	return &ent.ApprovalChain{ID: chainID, TenantID: tenantID, EntityType: "service_request", Status: "active"}, nil
}

func (srFailingChainResolver) ResolvePlanForChain(ctx context.Context, tenantID int, chain *ent.ApprovalChain, evalCtx dto.ApprovalEvalContext) (*dto.ApprovalChainEvaluation, error) {
	return nil, errors.New("pg: connection reset by peer")
}

type srChainRulesFixture struct {
	r         *gin.Engine
	client    *ent.Client
	tenantID  int
	requester int
	approver  [4]int
	catID     int
}

func srSetupChainRules(t *testing.T, mkResolver func(c *ent.Client, l *zap.SugaredLogger) ApprovalChainResolver) *srChainRulesFixture {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_chain_rules_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	logger := zaptest.NewLogger(t).Sugar()
	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("SRChainTenant").
		SetCode("SRC" + srUID()).
		SetDomain("sr-chain.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	cat, err := createServiceCatalogForTest(ctx, scSvc, "SRCatalog-"+srUID(), "software", "P0-A rule consistency", 0, tenant.ID, "enabled", 0, 0)
	require.NoError(t, err)
	repo := NewEntRepository(client)
	cmdbRepo := cmdb.NewEntRepository(client)
	svc := newTestService(repo, scRepo, cmdbRepo, client, logger, mkResolver(client, logger))
	h := NewHandler(svc)

	requester, err := client.User.Create().
		SetUsername("sr-chain-req-" + srUID()).
		SetEmail("sr-chain-req-" + srUID() + "@example.com").
		SetName("SR Chain Requester").
		SetPasswordHash("hash").
		SetRole("agent").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	f := &srChainRulesFixture{client: client, tenantID: tenant.ID, requester: requester.ID, catID: cat.ID}
	for i := 0; i < 4; i++ {
		u, err := client.User.Create().
			SetUsername(fmt.Sprintf("sr-chain-appr-%s-%d", srUID(), i)).
			SetEmail(fmt.Sprintf("sr-chain-appr-%s-%d@example.com", srUID(), i)).
			SetName("SR Chain Approver").
			SetPasswordHash("hash").
			SetRole("manager").
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, err)
		f.approver[i] = u.ID
	}

	f.r = gin.New()
	f.r.Use(srAuthRoleActors(tenant.ID, requester.ID, f.approver[0], "manager", "IT"))
	f.r.POST("/api/v1/service-requests", h.Create)
	return f
}

func (f *srChainRulesFixture) createActiveChain(t *testing.T, name string, steps []schema.ApprovalChainStep) {
	t.Helper()
	now := time.Now()
	_, err := f.client.ApprovalChain.Create().
		SetName(name).
		SetDescription("P0-A rule consistency").
		SetEntityType("service_request").
		SetChain(steps).
		SetStatus("active").
		SetTenantID(f.tenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(context.Background())
	require.NoError(t, err)
}

func (f *srChainRulesFixture) submit(t *testing.T, title string) *common.Response {
	t.Helper()
	return srDoReq(t, f.r, "POST", "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID:     f.catID,
		Title:         title,
		Reason:        "P0-A rule consistency",
		ComplianceAck: true,
		RequestID:     "p0a-" + srUID(),
	})
}

func srCountServiceRequests(t *testing.T, client *ent.Client) int {
	t.Helper()
	n, err := client.ServiceRequest.Query().Count(context.Background())
	require.NoError(t, err)
	return n
}

func srOnlyServiceRequest(t *testing.T, client *ent.Client) *ent.ServiceRequest {
	t.Helper()
	req, err := client.ServiceRequest.Query().First(context.Background())
	require.NoError(t, err)
	return req
}

func srThresholdAtLevel(t *testing.T, client *ent.Client, requestID, level int) int {
	t.Helper()
	row, err := client.ServiceRequestApproval.Query().
		Where(
			servicerequestapproval.ServiceRequestIDEQ(requestID),
			servicerequestapproval.LevelEQ(level),
		).
		Only(context.Background())
	require.NoError(t, err)
	th, _ := row.Node["quorum_threshold"].(float64)
	return int(th)
}

// A. 超过三级审批必须拒绝提交（不得静默截断必需审批步骤）。
func TestSubmit_RejectsApprovalChainBeyondThreeLevels_FailClosed(t *testing.T) {
	f := srSetupChainRules(t, srRealChainResolver)
	f.createActiveChain(t, "p0a-four-levels", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: f.approver[0], IsRequired: true},
		{Level: 2, ApproverID: f.approver[1], IsRequired: true},
		{Level: 3, ApproverID: f.approver[2], IsRequired: true},
		{Level: 4, ApproverID: f.approver[3], IsRequired: true, Name: "L4-REQUIRED"},
	})

	resp := f.submit(t, "P0-A beyond three levels")

	assert.NotEqual(t, 0, resp.Code,
		"四级必需审批链不得静默截断为三级后提交成功；实际 resp=%s", srStr(resp))
	assert.Contains(t, srStr(resp), "审批链",
		"拒绝文案必须可行动，指明审批链层级约束")
	assert.Equal(t, 0, srCountServiceRequests(t, f.client),
		"拒绝提交时不得落库任何服务请求")
}

// B. 会签阈值超过可批人数必须失败关闭（不得静默钳制降低）。
func TestSubmit_RejectsQuorumThresholdExceedingEligibleApprovers_FailClosed(t *testing.T) {
	f := srSetupChainRules(t, srRealChainResolver)
	f.createActiveChain(t, "p0a-quorum-infeasible", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: f.approver[0], IsRequired: true, ApprovalType: "parallel", Threshold: 2},
		{Level: 2, ApproverID: f.approver[1], IsRequired: true},
	})

	resp := f.submit(t, "P0-A infeasible quorum")

	assert.NotEqual(t, 0, resp.Code,
		"会签阈值 2 配 1 名可批人不得静默钳制为 1（等于篡改审批规则）；实际 resp=%s", srStr(resp))
	assert.Contains(t, srStr(resp), "会签",
		"拒绝文案必须可行动，指明会签阈值与可批人数")
	assert.Equal(t, 0, srCountServiceRequests(t, f.client),
		"拒绝提交时不得落库任何服务请求")
}

// C. 审批链解析异常必须失败关闭（不得回退默认三级绕过已配置审批链）。
func TestSubmit_ResolutionFailureRejectsInsteadOfDefaultChain_FailClosed(t *testing.T) {
	f := srSetupChainRules(t, func(c *ent.Client, l *zap.SugaredLogger) ApprovalChainResolver {
		return srFailingChainResolver{}
	})

	resp := f.submit(t, "P0-A resolution failure")

	assert.NotEqual(t, 0, resp.Code,
		"审批链解析异常不得回退默认三级（构成审批绕过）；实际 resp=%s", srStr(resp))
	assert.Equal(t, 0, srCountServiceRequests(t, f.client),
		"失败关闭时不得落库任何服务请求")
}

// 控制组 1：无激活链时默认三级保持不变（存量设计）。
func TestSubmit_DefaultThreeLevelsWhenNoActiveChain_Unchanged(t *testing.T) {
	f := srSetupChainRules(t, srRealChainResolver)

	resp := f.submit(t, "P0-A control default chain")

	require.Equal(t, 0, resp.Code, "无激活链时默认三级是存量设计，不得被破坏；实际 resp=%s", srStr(resp))
	req := srOnlyServiceRequest(t, f.client)
	assert.Equal(t, 3, req.TotalLevels)
	n, err := f.client.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(req.ID)).
		Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 3, n)
}

// 控制组 2：三级内足额会签必须原样保留阈值（既不钳制也不拒绝）。
func TestSubmit_FeasibleQuorumThresholdPreserved(t *testing.T) {
	f := srSetupChainRules(t, srRealChainResolver)
	f.createActiveChain(t, "p0a-feasible-quorum", []schema.ApprovalChainStep{
		{Level: 1, ApproverID: f.approver[0], IsRequired: true, ApprovalType: "parallel", Threshold: 2},
		{Level: 1, ApproverID: f.approver[1], IsRequired: true, ApprovalType: "parallel"},
		{Level: 2, ApproverID: f.approver[2], IsRequired: true},
	})

	resp := f.submit(t, "P0-A feasible quorum")

	require.Equal(t, 0, resp.Code, "足额会签必须正常提交；实际 resp=%s", srStr(resp))
	req := srOnlyServiceRequest(t, f.client)
	assert.Equal(t, 2, req.TotalLevels)
	assert.Equal(t, 2, srThresholdAtLevel(t, f.client, req.ID, 1),
		"会签阈值 2 配 2 名可批人必须原样保留")
}
