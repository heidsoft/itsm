package ai_test

// 审批有效期在复核读面的一致性回归。
//
// 背景：决策侧与执行侧都已拒绝过期审批，但 `ReviewInvocation` 只按策略/主体
// 判定，会把一条必然被 409 拒绝的调用展示成 allowed=true。复核读面的职责是
// 「这条调用现在还该放行吗」，有效期必须与放行/执行使用同一基准，否则审批人
// 看到的是一个永远无法兑现的结论。

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"itsm-backend/ent/toolinvocation"
)

// ageInvocation 直插后回填时间戳：复核读面只看落库时间，如何产生记录无关。
func ageInvocation(t *testing.T, f *dryRunFixture, invocationID int, state string, createdAt, approvedAt time.Time) {
	t.Helper()
	update := f.client.ToolInvocation.UpdateOneID(invocationID).SetApprovalState(state)
	if !createdAt.IsZero() {
		update.SetCreatedAt(createdAt)
	}
	if !approvedAt.IsZero() {
		update.SetApprovedAt(approvedAt)
	}
	update.SaveX(context.Background())
}

// 过期待批调用：复核必须报「不可用」，而不是 allowed=true。
func TestReview_ExpiredPendingReportsNotAllowed(t *testing.T) {
	f := newDryRunFixture(t, "review_expiry_pending")
	invID := pendingInvocationForReview(t, f, "probe_write_ticket", "")
	ageInvocation(t, f, invID, "pending_agent", time.Now().Add(-25*time.Hour), time.Time{})

	status, resp := reviewAs(t, f.handler, f.tenantID, f.userID, invID)
	require.Equal(t, 200, status)
	require.False(t, resp.Data.Allowed, "过期调用不得在复核里显示为可执行")
	require.False(t, resp.Data.NeedsApproval, "过期调用不能再进入待审批")
	require.Empty(t, resp.Data.ApprovalState, "过期后不得继续展示审批态")
	require.Contains(t, resp.Data.Reason, "有效期")

	// 零副作用：复核不得把记录改写成 expired，也不得改执行状态。
	stored := f.client.ToolInvocation.GetX(context.Background(), invID)
	require.Equal(t, "pending_agent", stored.ApprovalState)
	require.Equal(t, "pending", stored.Status)

	// 审计必须与结论一致：一条 dry_run_denied，而不是 dry_run_allowed。
	require.Equal(t, 1, f.client.ToolInvocation.Query().
		Where(
			toolinvocation.DryRunEQ(true),
			toolinvocation.StatusEQ("dry_run_denied"),
		).
		CountX(context.Background()))
}

// 双人审批的有效期基准是首审时间，不是创建时间：
// 首票新鲜时，即使记录创建于 26 小时前，也必须仍然可复核。
func TestReview_AwaitingSecondUsesFirstApprovalTime(t *testing.T) {
	f := newDryRunFixture(t, "review_expiry_second_fresh")
	invID := pendingInvocationForReview(t, f, "probe_write_ticket", "")
	ageInvocation(t, f, invID, "awaiting_second", time.Now().Add(-26*time.Hour), time.Now().Add(-time.Hour))

	_, resp := reviewAs(t, f.handler, f.tenantID, f.userID, invID)
	require.True(t, resp.Data.Allowed,
		"首审仍在有效期内时，不得因记录创建久远而判过期")
}

// 反向：首审本身已过期，第二票不得再被展示为可执行。
func TestReview_ExpiredAwaitingSecondReportsNotAllowed(t *testing.T) {
	f := newDryRunFixture(t, "review_expiry_second_stale")
	invID := pendingInvocationForReview(t, f, "probe_write_ticket", "")
	ageInvocation(t, f, invID, "awaiting_second", time.Now().Add(-26*time.Hour), time.Now().Add(-25*time.Hour))

	_, resp := reviewAs(t, f.handler, f.tenantID, f.userID, invID)
	require.False(t, resp.Data.Allowed)
	require.Contains(t, resp.Data.Reason, "有效期")
}

// 已批准但未执行的调用：复核与执行侧同口径，超期即不可执行。
func TestReview_ExpiredApprovedReportsNotAllowed(t *testing.T) {
	f := newDryRunFixture(t, "review_expiry_approved")
	invID := pendingInvocationForReview(t, f, "probe_write_ticket", "")
	ageInvocation(t, f, invID, "approved", time.Now().Add(-26*time.Hour), time.Now().Add(-25*time.Hour))

	_, resp := reviewAs(t, f.handler, f.tenantID, f.userID, invID)
	require.False(t, resp.Data.Allowed)
	require.Contains(t, resp.Data.Reason, "有效期")
}

// 边界：仍在有效期内的待批调用必须保持 allowed=true，防止「一律拒绝」的假修复。
func TestReview_FreshPendingStillAllowed(t *testing.T) {
	f := newDryRunFixture(t, "review_expiry_fresh")
	invID := pendingInvocationForReview(t, f, "probe_write_ticket", "")
	ageInvocation(t, f, invID, "pending_agent", time.Now().Add(-time.Hour), time.Time{})

	_, resp := reviewAs(t, f.handler, f.tenantID, f.userID, invID)
	require.True(t, resp.Data.Allowed)
	require.Equal(t, "pending_agent", resp.Data.ApprovalState)
}
