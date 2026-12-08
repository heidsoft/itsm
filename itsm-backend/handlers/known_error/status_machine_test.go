package known_error

// 契约把「KE 需要 workaround 和受影响范围」写成不变量，但 UpdateKnownError
// 此前直接 SetStatus(*input.Status)：draft 一步跳到 deprecated、resolved 退回
// active、任意字符串都能落库，KE 生命周期无从审计。本文件锁住两件事：
//   1. 状态迁移必须过闭集（未知/非法迁移一律 409，不得静默写入）；
//   2. 进入 resolved 必须至少有一份可执行依据（workaround 或 resolution）。
// 用真实 ent（sqlite）装配，断言落库结果而不是对内存值做判断。

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type keFixture struct {
	svc      *Service
	ctx      context.Context
	tenantID int
	userID   int
}

func newKEFixture(t *testing.T) *keFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ke_state_machine_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	ctx := context.Background()
	tenant := client.Tenant.Create().SetName("KE租户").SetCode("ke-sm").
		SetDomain("ke-sm.example.com").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("ke-sm-u").SetEmail("ke-sm@example.com").
		SetName("U").SetPasswordHash("hash").SetRole("it_admin").SetActive(true).
		SetTenantID(tenant.ID).SaveX(ctx)

	return &keFixture{svc: NewService(client), ctx: ctx, tenantID: tenant.ID, userID: user.ID}
}

func (f *keFixture) seed(t *testing.T, status string, workaround, resolution string) int {
	t.Helper()
	ke, err := f.svc.CreateKnownError(f.ctx, &KnownErrorCreateInput{
		TenantID:   f.tenantID,
		Title:      "KE " + status,
		Status:     status,
		Workaround: workaround,
		Resolution: resolution,
		CreatedBy:  f.userID,
		Severity:   "medium",
	})
	require.NoError(t, err)
	return ke.ID
}

// ── 迁移闭集 ─────────────────────────────────────────────────────────────

// 纯函数层：迁移表逐例等价，防止后续有人「顺手放宽」再让 HTTP 层失去约束。
func TestIsValidKnownErrorTransition_ClosedSet(t *testing.T) {
	cases := []struct {
		from, to string
		want     bool
	}{
		{"draft", "active", true},
		{"draft", "deprecated", true},
		{"draft", "resolved", false},   // 草稿不能直接宣布已解决
		{"active", "resolved", true},   // 找到永久修复
		{"active", "deprecated", true}, // 不再跟踪
		{"active", "draft", false},     // 不可退回草稿
		{"resolved", "active", true},   // 回归（同一错误再次发生）
		{"resolved", "deprecated", true},
		{"deprecated", "active", false}, // 归档为终态，要重开请新建记录
		{"deprecated", "resolved", false},
		{"active", "active", true}, // 同状态回传（前端每次保存都带 status）
		{"bogus", "active", false}, // 未知状态失败关闭
		{"active", "bogus", false},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, IsValidKnownErrorTransition(c.from, c.to),
			"%s → %s", c.from, c.to)
	}
}

// HTTP/服务层：非法迁移必须 409 且不落库（不能出现「返回错误但状态已变」）。
func TestUpdateKnownError_InvalidTransitionRejected(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusDraft, "", "")

	status := KnownErrorStatusResolved
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{
		Status:     &status,
		Resolution: strPtr("重启服务"),
	})
	require.Error(t, err, "draft 不得一步跳到 resolved")
	assert.ErrorIs(t, err, ErrInvalidKnownErrorTransition, "必须是可分类的哨兵错误")

	ke, getErr := f.svc.GetKnownError(f.ctx, f.tenantID, id)
	require.NoError(t, getErr)
	assert.Equal(t, KnownErrorStatusDraft, ke.Status, "拒绝时状态必须停在原地")
}

// deprecated 是终态：任何迁移都被拒。
func TestUpdateKnownError_DeprecatedIsTerminal(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusDeprecated, "临时绕行", "")

	status := KnownErrorStatusActive
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidKnownErrorTransition)
}

// 未知状态字符串不得落库（此前任意字符串都会被写进 status 列）。
func TestUpdateKnownError_UnknownStatusRejected(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "临时绕行", "")

	status := "archived" // 词表里没有的值
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})
	require.Error(t, err, "未登记的状态值必须失败关闭")
}

// ── 进入 resolved 必须有依据 ─────────────────────────────────────────────

func TestUpdateKnownError_ResolvedRequiresFix(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "", "") // 既无 workaround 也无 resolution

	status := KnownErrorStatusResolved
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})
	require.Error(t, err, "无任何修复依据的『已解决』必须被拦")
	assert.ErrorIs(t, err, ErrResolutionRequiresFix)
}

// 同一次请求里给出修复方案：放行，且真的落库。
func TestUpdateKnownError_ResolvedWithFixInSameRequestPasses(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "", "")

	status := KnownErrorStatusResolved
	resolution := "升级到 1.6.74 并重启网关"
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{
		Status:     &status,
		Resolution: &resolution,
	})
	require.NoError(t, err)

	ke, getErr := f.svc.GetKnownError(f.ctx, f.tenantID, id)
	require.NoError(t, getErr)
	assert.Equal(t, KnownErrorStatusResolved, ke.Status)
	assert.Equal(t, resolution, ke.Resolution)
}

// 修复依据已在库里：本次只改状态也放行（不能强迫每次重复填）。
func TestUpdateKnownError_ResolvedWithExistingWorkaroundPasses(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "重启 release-and-deploy 流水线", "")

	status := KnownErrorStatusResolved
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})
	require.NoError(t, err)
}

// 只给空白的修复方案不算依据（空白字符串不等于填了）。
func TestUpdateKnownError_ResolvedWithBlankFixRejected(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "", "")

	status := KnownErrorStatusResolved
	blank := "   "
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{
		Status:     &status,
		Workaround: &blank,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrResolutionRequiresFix)
}

// 回归：resolved → active 必须放行（同一错误再次发生是最常见的真实场景）。
func TestUpdateKnownError_ResolvedToActiveRegressionAllowed(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusResolved, "临时绕行", "根治方案")

	status := KnownErrorStatusActive
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})
	require.NoError(t, err)

	ke, getErr := f.svc.GetKnownError(f.ctx, f.tenantID, id)
	require.NoError(t, getErr)
	assert.Equal(t, KnownErrorStatusActive, ke.Status)
}

// 非法迁移必须是分类过的 AppError（409），否则 handler 会兜成 500。
func TestUpdateKnownError_InvalidTransitionIsClassifiedAppError(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusDraft, "", "")

	status := KnownErrorStatusResolved
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID, id, &KnownErrorUpdateInput{Status: &status})

	var appErr *common.AppError
	require.ErrorAs(t, err, &appErr, "状态机拒绝必须走 AppError（否则 500）")
	assert.Equal(t, http.StatusConflict, appErr.HTTPStatus)
}

// 跨租户更新必须在状态校验前就被拒，不能泄漏「这条记录的状态」。
func TestUpdateKnownError_ForeignTenantRejected(t *testing.T) {
	f := newKEFixture(t)
	id := f.seed(t, KnownErrorStatusActive, "临时绕行", "")

	status := KnownErrorStatusResolved
	_, err := f.svc.UpdateKnownError(f.ctx, f.tenantID+999, id, &KnownErrorUpdateInput{Status: &status})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrKnownErrorNotFound)
}

func strPtr(s string) *string { return &s }
