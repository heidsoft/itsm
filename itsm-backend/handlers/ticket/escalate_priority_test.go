package ticket

import (
	"context"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	services "itsm-backend/internal/services"
	repoTicket "itsm-backend/repository/ticket"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// 升级动作的真实后果：POST /tickets/:id/escalate 的契约是「升级到更高优先级」，
// 只把状态翻成 in_progress 会让服务台以为已经升级、SLA 仍按原优先级计时。
func escalateFixture(t *testing.T, name, priority string) (*ent.Client, *Service, int, int, int) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:ticket-escalate-"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenant, err := client.Tenant.Create().SetName("T-" + name).SetCode("esc-" + name).Save(ctx)
	require.NoError(t, err)
	creator, err := client.User.Create().SetUsername("esc-" + name).SetEmail("esc-" + name + "@example.com").
		SetName("Esc").SetPasswordHash("h").SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	ticket, err := client.Ticket.Create().SetTitle("升级回归").SetTicketNumber("TK-ESC-" + name).
		SetStatus("open").SetPriority(priority).SetRequesterID(creator.ID).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	svc := NewService(
		NewEntRepository(repoTicket.NewEntRepository(client, logger), client),
		services.NewTicketServiceForTest(client, logger),
		nil, logger,
	)
	return client, svc, tenant.ID, ticket.ID, creator.ID
}

func TestEscalateTicket_RaisesPriority(t *testing.T) {
	cases := []struct{ name, before, want string }{
		{"low", "low", "medium"},
		{"medium", "medium", "high"},
		{"high", "high", "urgent"},
		{"urgent", "urgent", "critical"},
		{"critical-capped", "critical", "critical"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, svc, tenantID, ticketID, actorID := escalateFixture(t, tc.name, tc.before)
			ctx := context.Background()

			updated, err := svc.EscalateTicket(ctx, ticketID, "SLA 违约风险", tenantID, actorID, "super_admin")
			require.NoError(t, err)
			require.Equal(t, "in_progress", updated.Status)
			require.Equal(t, tc.want, updated.Priority, "优先级 %s 升级后应为 %s", tc.before, tc.want)

			reloaded, err := client.Ticket.Get(ctx, ticketID)
			require.NoError(t, err)
			require.Equal(t, tc.want, reloaded.Priority)
		})
	}
}

// 词表外的存量取值不得被升级改写成非法值。
func TestEscalateTicket_KeepsUnknownPriority(t *testing.T) {
	client, svc, tenantID, ticketID, actorID := escalateFixture(t, "unknown", "p0-legacy")
	ctx := context.Background()

	updated, err := svc.EscalateTicket(ctx, ticketID, "历史脏值", tenantID, actorID, "super_admin")
	require.NoError(t, err)
	require.Equal(t, "p0-legacy", updated.Priority)

	reloaded, err := client.Ticket.Get(ctx, ticketID)
	require.NoError(t, err)
	require.Equal(t, "p0-legacy", reloaded.Priority)
}

// 升级是租户内写操作：跨租户 ticketId 既不能改状态也不能改优先级。
func TestEscalateTicket_RejectsCrossTenantTicket(t *testing.T) {
	client, svc, tenantID, ticketID, actorID := escalateFixture(t, "cross-tenant", "high")
	ctx := context.Background()

	other, err := client.Tenant.Create().SetName("T2").SetCode("t2-esc").Save(ctx)
	require.NoError(t, err)

	_, err = svc.EscalateTicket(ctx, ticketID, "越权升级", other.ID, actorID, "super_admin")
	require.Error(t, err, "租户 B 不得升级到租户 A 的工单")

	reloaded, err := client.Ticket.Get(ctx, ticketID)
	require.NoError(t, err)
	require.Equal(t, "high", reloaded.Priority)
	require.Equal(t, "open", reloaded.Status)
	require.NotNil(t, tenantID)
}
