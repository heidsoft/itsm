package ai

import (
	"context"
	"testing"

	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestWithToolVersionSnapshot 覆盖 AI 写工具发起侧的乐观锁基线补齐（V4.0 r29）。
//
// 工具层已要求 update_ticket 必须携带 version（缺省即拒绝），避免审批与执行之间
// 工单被他人推进后被批准的变更仍被强加上去。但模型不会稳定主动带 version，
// 发起侧必须按「发起时刻」补一份工单版本快照写进 arguments——审批人能看到批准的是
// 哪个版本，执行时该版本即 CAS 基线。
func TestWithToolVersionSnapshot(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ai_tool_version_snapshot?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("snap-tenant").SetCode("snap-tenant").SetDomain("snap.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	requester, err := client.User.Create().
		SetUsername("snap-requester").SetName("snap-requester").SetEmail("requester@snap.test").
		SetPasswordHash("x").SetRole("end_user").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("snapshot ticket").SetTicketNumber("TKT-SNAP-0001").SetStatus("open").
		SetRequesterID(requester.ID).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	svc := NewService(nil, zap.NewNop().Sugar(), nil, nil, nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)

	t.Run("fills the current version when absent", func(t *testing.T) {
		out := svc.withToolVersionSnapshot(ctx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId": float64(tk.ID),
			"status":   "in_progress",
		})
		require.NotNil(t, out)
		assert.Equal(t, tk.Version, out["version"], "must fill the ticket version snapshot")
		assert.Equal(t, float64(tk.ID), out["ticketId"], "other args must be preserved")
		assert.Equal(t, "in_progress", out["status"])
	})

	t.Run("never overwrites a caller supplied version", func(t *testing.T) {
		out := svc.withToolVersionSnapshot(ctx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId": float64(tk.ID),
			"status":   "in_progress",
			"version":  float64(999),
		})
		assert.Equal(t, float64(999), out["version"], "an explicit version is the caller's own baseline")
	})

	t.Run("leaves other tools untouched", func(t *testing.T) {
		in := map[string]interface{}{"ticketId": float64(tk.ID)}
		out := svc.withToolVersionSnapshot(ctx, tenant.ID, "create_ticket", in)
		_, hasVersion := out["version"]
		assert.False(t, hasVersion, "tools without an optimistic-lock baseline must not be touched")
	})

	t.Run("does not invent a version for an unknown ticket", func(t *testing.T) {
		out := svc.withToolVersionSnapshot(ctx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId": float64(tk.ID + 9999),
			"status":   "in_progress",
		})
		_, hasVersion := out["version"]
		assert.False(t, hasVersion, "an unreadable target must not get a fabricated version")
	})

	// 租户隔离：异租户工单即便 ID 已知也必须查不到——否则别家工单的版本号会被
	// 写进本租户的审批记录（审批人看到的是一个不存在的基线，执行时必然错乱）。
	//
	// 这条判据曾一度是假绿：去掉 tenant 谓词后本用例仍全绿，说明当时的用例集
	// 没有覆盖跨租户场景。租户谓词必须双条件（ID 且 TenantID），缺一不可。
	t.Run("never snapshots a ticket from another tenant", func(t *testing.T) {
		otherTenant, err := client.Tenant.Create().
			SetName("other").SetCode("other").SetDomain("other.test").SetStatus("active").Save(ctx)
		require.NoError(t, err)

		otherUser, err := client.User.Create().
			SetUsername("other-user").SetName("other-user").SetEmail("other@other.test").
			SetPasswordHash("x").SetRole("end_user").SetTenantID(otherTenant.ID).Save(ctx)
		require.NoError(t, err)

		otherTicket, err := client.Ticket.Create().
			SetTitle("other tenant ticket").SetTicketNumber("TKT-OTHER-0001").SetStatus("open").
			SetRequesterID(otherUser.ID).SetTenantID(otherTenant.ID).Save(ctx)
		require.NoError(t, err)

		out := svc.withToolVersionSnapshot(ctx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId": float64(otherTicket.ID),
			"status":   "in_progress",
		})
		_, hasVersion := out["version"]
		assert.False(t, hasVersion,
			"a ticket from another tenant must never contribute a version snapshot")
	})
}
