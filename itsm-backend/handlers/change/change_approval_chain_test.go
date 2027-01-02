package change

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	entuser "itsm-backend/ent/user"
	"itsm-backend/internal/services"

	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// setupChangeChainTest 组装带审批链求值引擎的变更 Service（测试库隔离）。
func setupChangeChainTest(t *testing.T) (*Service, *ent.Client, *sql.DB, int) {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("sqlite3", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(context.Background()))
	_, err = db.ExecContext(context.Background(), `
		CREATE TABLE change_approvals (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			approver_id INTEGER NOT NULL, status TEXT NOT NULL, comment TEXT, approved_at DATETIME, created_at DATETIME, updated_at DATETIME
		);
		CREATE TABLE change_approval_chains (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			level INTEGER NOT NULL, approver_id INTEGER NOT NULL, role TEXT NOT NULL, status TEXT NOT NULL,
			is_required BOOLEAN NOT NULL, approval_type TEXT NOT NULL DEFAULT 'serial', threshold INTEGER NOT NULL DEFAULT 1, created_at DATETIME
		);
	`)
	require.NoError(t, err)

	tenant, err := client.Tenant.Create().SetName("ChangeChainTenant").SetCode("CC" + strings.ReplaceAll(t.Name(), "/", "-")).
		SetDomain("cc.test").SetStatus("active").Save(context.Background())
	require.NoError(t, err)

	repo := NewEntRepository(client, db)
	logger := zaptest.NewLogger(t).Sugar()
	svc := &Service{
		repo:          repo,
		logger:        logger,
		entClient:     client,
		approvalChain: service.NewApprovalChainService(client, logger),
		// 与生产 NewService 同源：审批决定经 BPMN 桥接写 ProcessApprovalDecision。
		// 未绑定流程实例时桥接是良性 no-op（findApprovalTask 返回 bound=false）。
		approvalBridge: service.NewBPMNApprovalBridge(client, logger),
	}
	return svc, client, db, tenant.ID
}

func mkChangeUser(t *testing.T, client *ent.Client, tenantID int, role string) int {
	t.Helper()
	u, err := client.User.Create().
		SetUsername("cc-" + role + "-" + strings.ReplaceAll(t.Name(), "/", "-")).
		SetEmail(role + "-" + strings.ReplaceAll(t.Name(), "/", "-") + "@example.com").
		SetName("CC " + role).SetPasswordHash("h").SetRole(entuser.Role(role)).SetActive(true).SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return u.ID
}

func mkChangeDraft(t *testing.T, client *ent.Client, tenantID, creatorID int) int {
	t.Helper()
	c, err := client.Change.Create().SetTitle("Chain Change").SetDescription("test").
		SetStatus("draft").SetCreatedBy(creatorID).SetTenantID(tenantID).Save(context.Background())
	require.NoError(t, err)
	return c.ID
}

func queryChangeChainApprovers(t *testing.T, db *sql.DB, changeID, tenantID int) []int {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		`SELECT approver_id FROM change_approval_chains WHERE change_id=$1 AND tenant_id=$2 ORDER BY level, approver_id`,
		changeID, tenantID)
	require.NoError(t, err)
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		require.NoError(t, rows.Scan(&id))
		out = append(out, id)
	}
	return out
}

// TestChange_SubmitChange_UsesResolvedChainApprovers 验证：提交变更时若存在激活的
// "change" 审批链，则以链解析出的审批人（租户隔离）生成审批链，而非调用方传入/创建人自审。
func TestChange_SubmitChange_UsesResolvedChainApprovers(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Change Chain",
		EntityType: "change",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "manager", Name: "L1", IsRequired: true, ApprovalType: "serial"},
			{Level: 2, Role: "security_admin", Name: "L2", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	mgr := mkChangeUser(t, client, tenantID, "manager")
	sec := mkChangeUser(t, client, tenantID, "security_admin")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	// 调用方未传审批人 → 应被链解析出的 [mgr, sec] 覆盖，而非创建人自审
	req := &dto.SubmitChangeRequest{ApproverIDs: nil, Comment: "submit"}
	_, err = svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.NoError(t, err)

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Equal(t, []int{mgr, sec}, approvers, "审批链应解析出 manager+security，而非创建人自审")
	require.NotContains(t, approvers, creator, "创建人不应出现在审批人中")
}

// TestChange_SubmitChange_SatisfiedLevelNotProjected 锁定跨领域复用的内核契约
// （dto.ApprovalChainEvaluation.ActionableLevels）：L2 配置了不匹配当前上下文的
// 条件（critical），引擎判定 skipped+satisfied，不得投影为待审批层级。
// 变更域此前靠「ApproverIDs 是否为空」自行推断跳过，与 service_request 口径分叉；
// 改用公共契约后行为保持等价（仍只投影 pending 层），且不再依赖空名单启发式。
func TestChange_SubmitChange_SatisfiedLevelNotProjected(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Change Conditional Chain",
		EntityType: "change",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "manager", Name: "L1 待审批", IsRequired: true, ApprovalType: "serial"},
			{
				Level: 2, Role: "security_admin", Name: "L2 仅 critical", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"critical"},
			},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	mgr := mkChangeUser(t, client, tenantID, "manager")
	sec := mkChangeUser(t, client, tenantID, "security_admin")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	_, err = svc.SubmitChange(ctx, changeID, tenantID, creator, &dto.SubmitChangeRequest{Comment: "submit"})
	require.NoError(t, err)

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Equal(t, []int{mgr}, approvers, "条件跳过的 satisfied 层不得投影为审批人")
	require.NotContains(t, approvers, sec, "被跳过层的 security_admin 不得进入审批链")
}

// TestChange_SubmitChange_ChainBlockedFailsClosed 验证：激活链存在但必需层无审批人且
// 策略为阻断时，提交失败关闭（不创建审批记录、变更保持 draft）。
func TestChange_SubmitChange_ChainBlockedFailsClosed(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	// 必需层绑定一个租户内不存在的角色 → 解析不到审批人 → 默认 fallback=block → 阻塞
	chainReq := &dto.ApprovalChainRequest{
		Name:       "Blocking Chain",
		EntityType: "change",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "no_such_role_xyz", Name: "L1", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	req := &dto.SubmitChangeRequest{ApproverIDs: nil, Comment: "submit"}
	_, err = svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.Error(t, err, "链阻塞应失败关闭")

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Empty(t, approvers, "阻塞时不应写入任何审批记录")
}

// TestChange_SubmitChange_NoChainRejectsSelfApproval 验证职责分离：
// 旧逻辑在 approverIds 缺省时回落到创建人，admin 可以自审自己的变更。
// 现在必须失败关闭，并且不落任何审批链行。
func TestChange_SubmitChange_NoChainRejectsSelfApproval(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	req := &dto.SubmitChangeRequest{ApproverIDs: nil, Comment: "submit"}
	_, err := svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.Error(t, err, "无审批人时必须失败关闭，禁止回落创建人自审")
	require.Contains(t, err.Error(), "禁止创建人自审")

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Empty(t, approvers, "提交被拒绝时不得写入审批链")
}

// TestChange_SubmitChange_NoChainExcludesCreator 验证显式审批人里混进创建人时，
// 不再静默剔除（会让调用方误以为自己指定的人接了单、实际接单的是另一个人，
// 审批责任被悄悄转移），而是直接拒绝；合法非创建人审批人则正常提交且重复 ID 去重。
func TestChange_SubmitChange_NoChainExcludesCreator(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	creator := mkChangeUser(t, client, tenantID, "end_user")
	approver := mkChangeUser(t, client, tenantID, "manager")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	// 显式把创建人塞进审批人列表：职责分离要求直接拒绝，而不是悄悄替成别人。
	req := &dto.SubmitChangeRequest{ApproverIDs: []int{creator, approver}, Comment: "submit"}
	_, err := svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.Error(t, err, "显式指定创建人为审批人必须被拒绝")
	require.Contains(t, err.Error(), "创建人不能审批自己提交的变更")

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Empty(t, approvers, "提交被拒绝时不得写入审批链")

	// 合法非创建人审批人：正常提交，重复 ID 去重后只剩该审批人。
	req2 := &dto.SubmitChangeRequest{ApproverIDs: []int{approver, approver}, Comment: "submit"}
	_, err = svc.SubmitChange(ctx, changeID, tenantID, creator, req2)
	require.NoError(t, err)
	approvers = queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Equal(t, []int{approver}, approvers, "重复 ID 去重后只留合法非创建人审批人")
}

// queryChangeStatus 读取变更当前状态。
func queryChangeStatus(t *testing.T, client *ent.Client, changeID int) string {
	t.Helper()
	c, err := client.Change.Get(context.Background(), changeID)
	require.NoError(t, err)
	return string(c.Status)
}

// TestChange_Advancement_ParallelAllMustApprove 验证：同一级 parallel（会签）要求
// 全部候选人通过；少一人仍 pending，集齐后整体 approved。走 TransitionStatus
// 生产入口（唯一写路径）：每一票经 BPMN 桥接落审计行后同事务求值。
func TestChange_Advancement_ParallelAllMustApprove(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	a := mkChangeUser(t, client, tenantID, "manager")
	b := mkChangeUser(t, client, tenantID, "security_admin")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	plan := []ApprovalLevelPlan{{Level: 1, ApprovalType: "parallel", Threshold: 2, Required: true, ApproverIDs: []int{a, b}}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))
	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Equal(t, []int{a, b}, approvers)

	// 仅一人批准 → 仍 pending（桥接写决策行，但未达阈值不放行）
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("par-a-%d", changeID), fmt.Sprintf("change:%d", changeID), a)
	updated, err := svc.TransitionStatus(ctx, changeID, tenantID, a, "approved", "同意", "manager")
	require.NoError(t, err, "记录审批决定本身不应报错")
	require.Equal(t, string(dto.ChangeStatusPending), updated.Status, "会签未集齐应仍 pending")
	require.Equal(t, string(dto.ChangeStatusPending), queryChangeStatus(t, client, changeID))

	// 第二人批准 → approved（同一任务多行审计，验证唯一索引已放宽）
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("par-b-%d", changeID), fmt.Sprintf("change:%d", changeID), b)
	updated, err = svc.TransitionStatus(ctx, changeID, tenantID, b, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusApproved), updated.Status)
	require.Equal(t, string(dto.ChangeStatusApproved), queryChangeStatus(t, client, changeID))
}

// TestChange_Advancement_OrTwoChooseOne 验证：or（或签，阈值=1）任意一人批准即整体 approved。
func TestChange_Advancement_OrTwoChooseOne(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	a := mkChangeUser(t, client, tenantID, "manager")
	b := mkChangeUser(t, client, tenantID, "security_admin")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	plan := []ApprovalLevelPlan{{Level: 1, ApprovalType: "or", Threshold: 1, Required: true, ApproverIDs: []int{a, b}}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))
	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Equal(t, []int{a, b}, approvers)

	// 第一人批准即满足阈值 → approved
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("or-a-%d", changeID), fmt.Sprintf("change:%d", changeID), a)
	updated, err := svc.TransitionStatus(ctx, changeID, tenantID, a, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusApproved), updated.Status)
}

// TestChange_Advancement_ThresholdNofM 验证：parallel 但阈值<N（3 候选需 2 票）的多数决。
func TestChange_Advancement_ThresholdNofM(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	a := mkChangeUser(t, client, tenantID, "manager")
	b := mkChangeUser(t, client, tenantID, "security_admin")
	c := mkChangeUser(t, client, tenantID, "technician")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	plan := []ApprovalLevelPlan{{Level: 1, ApprovalType: "parallel", Threshold: 2, Required: true, ApproverIDs: []int{a, b, c}}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))
	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.ElementsMatch(t, []int{a, b, c}, approvers)

	// 1 票 → 仍 pending
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("nofm-a-%d", changeID), fmt.Sprintf("change:%d", changeID), a)
	updated, err := svc.TransitionStatus(ctx, changeID, tenantID, a, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusPending), updated.Status, "2 票阈值未达时应仍 pending")
	require.Equal(t, string(dto.ChangeStatusPending), queryChangeStatus(t, client, changeID))

	// 2 票 → approved
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("nofm-b-%d", changeID), fmt.Sprintf("change:%d", changeID), b)
	updated, err = svc.TransitionStatus(ctx, changeID, tenantID, b, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusApproved), updated.Status, "达到 2 票阈值应 approved")
}

// TestChange_Advancement_ReviewResolver 验证：审批链步骤 role=review:REVIEW 时，引擎解析出
// 评审组活跃成员作为审批人；parallel 需全员通过才整体 approved（消除原独立评审双路径）。
func TestChange_Advancement_ReviewResolver(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	ca := mkChangeUser(t, client, tenantID, "manager")
	cb := mkChangeUser(t, client, tenantID, "security_admin")
	_, err := client.ChangeReviewMember.Create().SetUserID(ca).SetType("REVIEW").SetRole("member").SetTenantID(tenantID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	_, err = client.ChangeReviewMember.Create().SetUserID(cb).SetType("REVIEW").SetRole("member").SetTenantID(tenantID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)

	// 激活链：评审步骤（review:REVIEW），parallel 全员通过。
	chainReq := &dto.ApprovalChainRequest{
		Name:       "Review Chain",
		EntityType: "change",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "review:REVIEW", Name: "Review", IsRequired: true, ApprovalType: "parallel"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err = acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	req := &dto.SubmitChangeRequest{ApproverIDs: nil, Comment: "submit"}
	_, err = svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.NoError(t, err)

	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.ElementsMatch(t, []int{ca, cb}, approvers, "review:REVIEW 步骤应解析出评审组活跃成员")

	// 评审 parallel 全员通过：先一人 → pending，再一人 → approved
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("rev-a-%d", changeID), fmt.Sprintf("change:%d", changeID), ca)
	updated, err := svc.TransitionStatus(ctx, changeID, tenantID, ca, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusPending), updated.Status)
	createChangeBridgeProcessFixture(t, client, tenantID, fmt.Sprintf("rev-b-%d", changeID), fmt.Sprintf("change:%d", changeID), cb)
	updated, err = svc.TransitionStatus(ctx, changeID, tenantID, cb, "approved", "同意", "manager")
	require.NoError(t, err)
	require.Equal(t, string(dto.ChangeStatusApproved), updated.Status)
}

// ---------------------------------------------------------------------------
// 审批链解析错误分类（V17.2 P0-A：与 service_request 域口径对齐）
//
// 修复前缺陷：resolveChangeChainPlan 把「租户无激活链」与「解析基础设施
// 异常」混在同一个 err != nil 分支里降级为旧逻辑。共享层
// ResolveApprovalPlan 对「无链」返回 error（与基础设施异常混淆），于是：
// 链已配置 + 数据库抖动/求值异常 → 降级旧逻辑 → 调用方自选的
// ApproverIDs 直接生效 → 审批层级/阈值/审批人约束全部丢失。
// 与 service_request 域修复的 P0-A 缺陷 C（errApprovalChainUnavailable）
// 同构——service_request 域修了，change 域漏了。
//
// 修复后：先调 FindActiveChainByEntityType 区分两类状态；链存在但查询/
// 求值异常 → 失败关闭（提交被拒、不落任何审批链行）。
// ---------------------------------------------------------------------------

// errChainResolverStub 模拟「链已存在但解析时基础设施异常」的 resolver。
// FindActiveChainByEntityType 返回一条链（存在性查询成功），
// ResolveApprovalPlan 返回 context.DeadlineExceeded（模拟 DB 超时）。
type errChainResolverStub struct {
	chain *ent.ApprovalChain
}

func (s *errChainResolverStub) ResolveApprovalPlan(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int) (*dto.ApprovalChainEvaluation, error) {
	return nil, context.DeadlineExceeded
}

func (s *errChainResolverStub) ShadowCompare(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int, directPlan *dto.ApprovalChainEvaluation, directErr error) *dto.ShadowResult {
	return nil
}

func (s *errChainResolverStub) FindActiveChainByEntityType(ctx context.Context, tenantID int, entityType string) (*ent.ApprovalChain, error) {
	if s.chain != nil {
		return s.chain, nil
	}
	return &ent.ApprovalChain{ID: 1}, nil
}

// TestChange_SubmitChange_ChainResolutionErrorFailsClosed 验证：链存在但求值
// 异常时提交失败关闭——不得降级为旧逻辑让调用方自选审批人绕过已配置链。
func TestChange_SubmitChange_ChainResolutionErrorFailsClosed(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	creator := mkChangeUser(t, client, tenantID, "end_user")
	callerPick := mkChangeUser(t, client, tenantID, "manager")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	// 注入「链存在但求值必失败」（模拟 DB 抖动）。
	svc.approvalChain = &errChainResolverStub{}

	// 调用方显式指定审批人：修复前这条路径会提交成功（降级 + 自选生效），
	// 审批层级/阈值/审批人约束全部丢失。
	req := &dto.SubmitChangeRequest{ApproverIDs: []int{callerPick}, Comment: "submit"}
	_, err := svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.Error(t, err, "链存在但求值异常必须失败关闭，不得降级为旧逻辑")

	// 失败关闭必须零副作用：不落任何审批链行，变更保持 draft。
	approvers := queryChangeChainApprovers(t, db, changeID, tenantID)
	require.Empty(t, approvers, "解析异常被拒绝时不得写入任何审批记录")
}

// TestChange_SubmitChange_NoChainStillFallsBack 验证：租户真的没配置链时
// 仍回退旧逻辑（合法配置状态，不是异常）——修复不能把「无链」也变成失败。
func TestChange_SubmitChange_NoChainStillFallsBack(t *testing.T) {
	svc, client, _, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	// 不建任何链；resolver 报告「无链」。
	svc.approvalChain = &errChainResolverStub{chain: nil}

	// 修正：无链时 FindActiveChainByEntityType 应返回 (nil, nil)。
	// errChainResolverStub 的 chain==nil 分支返回 &ent.ApprovalChain{ID:1}
	// 会走「链存在」路径——这里用一个真正返回 nil 的桩。
	svc.approvalChain = &noChainResolverStub{}

	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	// 无链 → 回退旧逻辑：无审批人时失败关闭（不自审），错误信息是
	//「没有可用的变更审批人」而不是「审批链解析失败」——两类错误可区分。
	req := &dto.SubmitChangeRequest{ApproverIDs: nil, Comment: "submit"}
	_, err := svc.SubmitChange(ctx, changeID, tenantID, creator, req)
	require.Error(t, err, "无链且无可用审批人时应失败关闭（禁止自审）")
	require.NotContains(t, err.Error(), "审批链解析失败", "无链回退不得误报为解析异常")
}

// noChainResolverStub 模拟「租户无激活链」（合法配置状态），按 K1.1 P1-A
// 公共哨兵契约返回 dto.ErrNoActiveApprovalChain；与 errChainResolverStub
// 的 context.DeadlineExceeded（基础设施异常）严格区分。
type noChainResolverStub struct{}

func (s *noChainResolverStub) ResolveApprovalPlan(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int) (*dto.ApprovalChainEvaluation, error) {
	return nil, dto.ErrNoActiveApprovalChain
}

func (s *noChainResolverStub) ShadowCompare(ctx context.Context, tenantID int, entityType string, evalCtx dto.ApprovalEvalContext, approvals map[int][]int, directPlan *dto.ApprovalChainEvaluation, directErr error) *dto.ShadowResult {
	return nil
}

func (s *noChainResolverStub) FindActiveChainByEntityType(ctx context.Context, tenantID int, entityType string) (*ent.ApprovalChain, error) {
	return nil, nil
}

// ---------------------------------------------------------------------------
// PostgreSQL 变体（V17.2 §10：隔离真实 PostgreSQL 环境中的业务测试）
//
// 复用 assessment_postgres_test 的 DSN 约定（ITSM_CHANGE_ASSESSMENT_DSN），
// 未设置时 t.Skip（配合守卫零 SKIP 哨兵的既有口径，不静默假绿）。
// ---------------------------------------------------------------------------

func TestPostgresChange_ChainResolutionErrorFailsClosed(t *testing.T) {
	dsn := os.Getenv("ITSM_CHANGE_ASSESSMENT_DSN")
	if dsn == "" {
		t.Skip("ITSM_CHANGE_ASSESSMENT_DSN not set, skipping real-PostgreSQL approval-chain test")
	}
	// change 域 raw SQL 路径需要 *sql.DB：标准模式（rollback_step_repository_test.go）
	// 是自己 sql.Open 再用 entsql.OpenDB 包 ent client，两个句柄都拿到。
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(context.Background()))
	ctx := context.Background()

	// PG 是共享测试库：租户 code / 用户名加 UnixNano 后缀，避免唯一约束冲突
	// （第二次运行即撞 tenants_code_key——SQLite 每次新内存库看不出来）。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tenant := client.Tenant.Create().SetName("PG链异常" + suffix).SetCode("pgchain" + suffix).
		SetDomain("pgchain" + suffix + ".test").SetStatus("active").SaveX(ctx)

	mkUser := func(role string) int {
		return client.User.Create().SetUsername("pgc-" + role + "-" + suffix).SetEmail(role + "-" + suffix + "@example.com").
			SetName("PG " + role).SetPasswordHash("h").SetRole(entuser.Role(role)).
			SetActive(true).SetTenantID(tenant.ID).SaveX(ctx).ID
	}
	creator := mkUser("end_user")

	ch := client.Change.Create().SetTitle("PG 链异常用例").SetDescription("test").
		SetStatus("draft").SetCreatedBy(creator).SetTenantID(tenant.ID).SaveX(ctx)

	// PG 上要建 change_approvals / change_approval_chains 原生表（该域 raw SQL 路径）。
	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS change_approvals (
			id SERIAL PRIMARY KEY, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			approver_id INTEGER NOT NULL, status TEXT NOT NULL, comment TEXT, approved_at TIMESTAMPTZ, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
		);
		CREATE TABLE IF NOT EXISTS change_approval_chains (
			id SERIAL PRIMARY KEY, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			level INTEGER NOT NULL, approver_id INTEGER NOT NULL, role TEXT NOT NULL, status TEXT NOT NULL,
			is_required BOOLEAN NOT NULL, approval_type TEXT NOT NULL DEFAULT 'serial', threshold INTEGER NOT NULL DEFAULT 1, created_at TIMESTAMPTZ
		);
	`)
	require.NoError(t, err)

	repo := NewEntRepository(client, db)
	logger := zaptest.NewLogger(t).Sugar()
	svc := &Service{
		repo:           repo,
		logger:         logger,
		entClient:      client,
		approvalChain:  &errChainResolverStub{},
		approvalBridge: service.NewBPMNApprovalBridge(client, logger),
	}

	callerPick := mkUser("manager")
	req := &dto.SubmitChangeRequest{ApproverIDs: []int{callerPick}, Comment: "submit"}
	_, err = svc.SubmitChange(ctx, ch.ID, tenant.ID, creator, req)
	require.Error(t, err, "真实 PG 上：链存在但求值异常必须失败关闭")

	// 零副作用：不落任何审批链行。
	rows, rerr := db.QueryContext(ctx,
		`SELECT count(*) FROM change_approval_chains WHERE change_id=$1 AND tenant_id=$2`, ch.ID, tenant.ID)
	require.NoError(t, rerr)
	defer rows.Close()
	require.True(t, rows.Next())
	var n int
	require.NoError(t, rows.Scan(&n))
	require.Zero(t, n, "解析异常被拒绝时不得写入任何审批记录")
}
