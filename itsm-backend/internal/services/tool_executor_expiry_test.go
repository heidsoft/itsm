package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 审批通过后超过有效期（toolapproval.TTL）的调用不得执行。
// 关键不变量：过期判定发生在 claim 之前，因此工具副作用为 0，状态被落成
// expired/failed 供审计，而不是 running（running 会与「执行到一半」混淆）。
func TestToolExecutorRefusesExpiredApproval(t *testing.T) {
	client, tenant, user, executor := newToolExecutorFixture(t)
	ctx := context.Background()
	inv := createInvocation(t, client, tenant.ID, user.ID, "list_tickets", `{}`, "pending", "approved")

	// 模拟「批准后放置超过 24h 才被 outbox 消费」。
	client.ToolInvocation.UpdateOneID(inv.ID).
		SetApprovedAt(time.Now().Add(-25 * time.Hour)).
		SaveX(ctx)

	spy := &executionCounter{}
	executor.tools = spy

	err := executor.ExecuteApprovedInvocation(ctx, inv.ID, tenant.ID)
	require.ErrorContains(t, err, "approval expired")
	require.Zero(t, spy.calls, "过期审批不得产生任何工具副作用")

	stored := client.ToolInvocation.GetX(ctx, inv.ID)
	require.Equal(t, "expired", stored.ApprovalState)
	require.Equal(t, "failed", stored.Status)
	require.Equal(t, "denied", stored.PermissionCheck)
	require.Contains(t, stored.PermissionReason, "有效期")
	require.Nil(t, stored.Result)
}

// 边界：仍在有效期内的批准必须正常执行，防止「一律拒绝」的假修复。
func TestToolExecutorExecutesApprovalInsideWindow(t *testing.T) {
	client, tenant, user, executor := newToolExecutorFixture(t)
	ctx := context.Background()
	inv := createInvocation(t, client, tenant.ID, user.ID, "list_tickets", `{}`, "pending", "approved")

	client.ToolInvocation.UpdateOneID(inv.ID).
		SetApprovedAt(time.Now().Add(-time.Hour)).
		SaveX(ctx)

	spy := &executionCounter{}
	executor.tools = spy

	require.NoError(t, executor.ExecuteApprovedInvocation(ctx, inv.ID, tenant.ID))
	require.Equal(t, 1, spy.calls)
	require.Equal(t, "done", client.ToolInvocation.GetX(ctx, inv.ID).Status)
}
