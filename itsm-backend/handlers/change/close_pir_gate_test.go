package change

// 商业契约把「高风险变更必须回滚计划」与「PIR 不可跳过」列为变更域上线门禁，
// 但两处判定在代码中都不成立：
//   - validateSubmitGate 只看 AffectedCIs，risk_level=high/critical 但没绑 CI 的
//     变更可以零计划提交审批（未完成 CMDB 建模的紧急变更正好落进这个缺口）。
//   - 只有 PIR 创建侧收紧，关闭侧不管：实施完成 → POST /changes/:id/close
//     中间没有 PIR 也合法，PIR 事实上可永久缺席。
//
// 本文件锁住这两条门禁，用真实 ent（sqlite）装配而不是 mock，避免把「门禁是否
// 真的读到 PIR 行」变成对内存 map 的断言。

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"itsm-backend/common"

	"itsm-backend/ent"
	"itsm-backend/ent/change"

	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type closeGateFixture struct {
	svc       *Service
	ctx       context.Context
	tenantID  int
	userID    int
	changeSeq int
	client    *ent.Client
}

func newCloseGateFixture(t *testing.T) *closeGateFixture {
	t.Helper()
	ctx := context.Background()

	// 用原生 *sql.DB 装配（而非 enttest.Open）：生产的关闭分支要开原生事务
	// （WorkflowTx），没有 rawDB 会退化成「事务不可用」而不是走到门禁。
	dsn := fmt.Sprintf("file:change_close_gate_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := ent.NewClient(ent.Driver(entsql.OpenDB("sqlite3", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx))

	// change_approval_chains 无 ent schema，迁移里是原生表；关闭分支的审批链收口需要它。
	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS change_approvals (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			approver_id INTEGER NOT NULL, status TEXT NOT NULL, comment TEXT, approved_at DATETIME, created_at DATETIME, updated_at DATETIME
		);
		CREATE TABLE IF NOT EXISTS change_approval_chains (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			level INTEGER NOT NULL, approver_id INTEGER NOT NULL, role TEXT NOT NULL, status TEXT NOT NULL,
			is_required BOOLEAN NOT NULL, approval_type TEXT NOT NULL DEFAULT 'serial', threshold INTEGER NOT NULL DEFAULT 1, created_at DATETIME
		);
	`)
	require.NoError(t, err)

	tenant := client.Tenant.Create().SetName("门禁租户").SetCode("close-gate").
		SetDomain("close-gate.example.com").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("close-gate-u").SetEmail("close-gate@example.com").
		SetName("U").SetPasswordHash("hash").SetRole("it_admin").SetActive(true).
		SetTenantID(tenant.ID).SaveX(ctx)

	svc := newTestService(NewEntRepository(client, db), client, zaptest.NewLogger(t).Sugar(), nil)
	return &closeGateFixture{svc: svc, ctx: ctx, tenantID: tenant.ID, userID: user.ID, client: client}
}

// seed 造一条指定状态/类型/风险的变更单，返回 ID。
func (f *closeGateFixture) seed(t *testing.T, status, changeType, riskLevel string) int {
	t.Helper()
	f.changeSeq++
	c := &Change{
		Title:     fmt.Sprintf("门禁变更-%d", f.changeSeq),
		Status:    status,
		Type:      changeType,
		Priority:  "medium",
		RiskLevel: riskLevel,
		CreatedBy: f.userID,
		TenantID:  f.tenantID,
	}
	created, err := f.svc.CreateChange(f.ctx, c)
	require.NoError(t, err)
	// CreateChange 会把状态写回 draft（新建语义），这里按需覆写为测试起点。
	if status != "draft" {
		_, err = f.client.Change.UpdateOneID(created.ID).
			SetStatus(change.Status(status)).
			Save(f.ctx)
		require.NoError(t, err)
	}
	return created.ID
}

func (f *closeGateFixture) seedPIR(t *testing.T, changeID int) {
	t.Helper()
	_, err := f.client.ChangePIR.Create().
		SetChangeID(changeID).
		SetOverallResult("successful").
		SetTenantID(f.tenantID).
		SetReviewDate(time.Now()).
		Save(f.ctx)
	require.NoError(t, err)
}

// ── 门禁一：高风险变更必须有计划 ────────────────────────────────────────────

// risk_level=high 且未绑任何 CI：仍必须补齐实施+回滚计划。
// 这是「高风险变更可零回滚计划」缺陷的直接回归——此前 AffectedCIs 为空即放行。
func TestValidateSubmitGate_HighRiskWithoutCIRequiresPlans(t *testing.T) {
	f := newCloseGateFixture(t)

	err := f.svc.validateSubmitGate(&Change{RiskLevel: common.RiskLevelHigh})
	require.Error(t, err, "高风险变更即便没绑 CI，也必须强制计划")
	appErr, ok := common.AsAppError(err)
	require.True(t, ok, "门禁错误必须是 *AppError")
	assert.Equal(t, common.ErrCodeValidation, appErr.Code)
	assert.Contains(t, appErr.Message, "回滚计划", "文案要点名缺失的回滚计划")
}

// critical 同样强制。
func TestValidateSubmitGate_CriticalRiskWithoutCIRequiresPlans(t *testing.T) {
	f := newCloseGateFixture(t)

	err := f.svc.validateSubmitGate(&Change{RiskLevel: common.RiskLevelCritical})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "critical")
}

// 高风险补齐两份计划后放行。
func TestValidateSubmitGate_HighRiskWithPlansPasses(t *testing.T) {
	f := newCloseGateFixture(t)

	err := f.svc.validateSubmitGate(&Change{
		RiskLevel:          common.RiskLevelHigh,
		ImplementationPlan: "灰度切流",
		RollbackPlan:       "回滚镜像并摘流",
	})
	assert.NoError(t, err)
}

// 低/中风险且无 CI 的纯文档型变更不受约束（不误伤既有合法场景）。
func TestValidateSubmitGate_LowRiskNoCINotBlocked(t *testing.T) {
	f := newCloseGateFixture(t)

	for _, risk := range []string{"low", "medium", ""} {
		require.NoError(t, f.svc.validateSubmitGate(&Change{RiskLevel: risk}),
			"风险等级 '%s' 且无 CI 不应拦截", risk)
	}
}

// 只给实施计划不给回滚计划的 high 风险变更仍被拦（回滚是这两条里更关键的一条）。
func TestValidateSubmitGate_HighRiskMissingRollbackOnly(t *testing.T) {
	f := newCloseGateFixture(t)

	err := f.svc.validateSubmitGate(&Change{
		RiskLevel:          common.RiskLevelHigh,
		ImplementationPlan: "灰度切流",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "回滚计划")
	assert.NotContains(t, err.Error(), "实施计划（implementationPlan）")
}

// ── 门禁二：关闭前必须有 PIR ──────────────────────────────────────────────

// normal 变更 completed → closed 且无 PIR：必须被拦。
func TestTransitionStatus_CloseWithoutPIRRejectedForNormalChange(t *testing.T) {
	f := newCloseGateFixture(t)
	id := f.seed(t, "completed", "normal", "medium")

	_, err := f.svc.TransitionStatus(f.ctx, id, f.tenantID, f.userID, "closed", "归档", "it_admin")
	require.Error(t, err, "无 PIR 的正常变更不得关闭")
	appErr, ok := common.AsAppError(err)
	require.True(t, ok, "必须是分类过的 AppError（否则 500）")
	assert.Equal(t, common.ErrCodeValidation, appErr.Code)
	assert.Contains(t, appErr.Message, "PIR")

	// 状态不得推进（失败关闭，不能出现「已关闭」+「无 PIR」的记录）
	fresh, getErr := f.client.Change.Get(f.ctx, id)
	require.NoError(t, getErr)
	assert.Equal(t, "completed", string(fresh.Status))
}

// 有 PIR 时正常放行，状态真的变成 closed。
func TestTransitionStatus_CloseWithPIRPassesForNormalChange(t *testing.T) {
	f := newCloseGateFixture(t)
	id := f.seed(t, "completed", "normal", "medium")
	f.seedPIR(t, id)

	_, err := f.svc.TransitionStatus(f.ctx, id, f.tenantID, f.userID, "closed", "归档", "it_admin")
	require.NoError(t, err)

	fresh, getErr := f.client.Change.Get(f.ctx, id)
	require.NoError(t, getErr)
	assert.Equal(t, "closed", string(fresh.Status), "放行时状态必须真的落库")
}

// 标准变更保留跳过通道（快速恢复优先，强加复盘会诱导改标类型）。
func TestTransitionStatus_CloseWithoutPIRAllowedForStandardChange(t *testing.T) {
	f := newCloseGateFixture(t)
	id := f.seed(t, "completed", "standard", "low")

	_, err := f.svc.TransitionStatus(f.ctx, id, f.tenantID, f.userID, "closed", "归档", "it_admin")
	require.NoError(t, err, "标准变更应允许跳过 PIR")
}

// 紧急变更同样保留跳过通道。
func TestTransitionStatus_CloseWithoutPIRAllowedForEmergencyChange(t *testing.T) {
	f := newCloseGateFixture(t)
	id := f.seed(t, "completed", "emergency", "high")

	_, err := f.svc.TransitionStatus(f.ctx, id, f.tenantID, f.userID, "closed", "归档", "it_admin")
	require.NoError(t, err)
}

// 别人租户的 PIR 不能顶替本租户的复盘记录：PIR 查询必须带租户谓词。
func TestTransitionStatus_CloseIgnoresForeignTenantPIR(t *testing.T) {
	f := newCloseGateFixture(t)

	otherTenant := f.client.Tenant.Create().SetName("别家").SetCode("other-tenant").
		SetDomain("other.example.com").SetStatus("active").SaveX(f.ctx)

	id := f.seed(t, "completed", "normal", "medium")

	// 在别的租户下建一条挂在同一 change_id 上的 PIR（模拟历史脏数据/越权写入）
	_, err := f.client.ChangePIR.Create().
		SetChangeID(id).
		SetOverallResult("successful").
		SetTenantID(otherTenant.ID).
		SetReviewDate(time.Now()).
		Save(f.ctx)
	require.NoError(t, err)

	_, err = f.svc.TransitionStatus(f.ctx, id, f.tenantID, f.userID, "closed", "归档", "it_admin")
	require.Error(t, err, "异租户 PIR 不构成本租户的复盘证据")
	assert.Contains(t, err.Error(), "PIR")
}
