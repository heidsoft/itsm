package service

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/slastate"
	tenantent "itsm-backend/ent/tenant"
	"itsm-backend/ent/ticket"
	"itsm-backend/service/sla"
)

// 工单 /tickets/workflow/resolve 路径 SLA 收口守卫（真实 PostgreSQL）。
//
// 缺陷形态：TicketWorkflowService.ResolveTicket（详情页解决工单的入口）在事务内
// 更新工单状态为 resolved、写流转记录、推进 BPMN 待办，但全程没有任何
// sla_states 收口调用。同一租户另一入口 handlers/ticket 的 /tickets/:id/resolve
// 经 slaResolutionHook -> RecordResolutionInTx 把「工单已解决」与「SLA 权威状态
// 已收口」绑定在同一事务。两条入口水位不齐：走详情页解决的工单，sla_states
// 永远停留在 active，BreachCheck 扫描器会把它继续判为违约候选，解决率/违约
// 统计全部失真。
//
// 正确行为：workflow 路径解决成功后，已绑定 SLA 的工单其 sla_states 应写入
// resolved_at 且 status 离开 active；未绑定 SLA 的工单解决不应失败（降级语义
// 与 handlers/ticket 路径一致：RecordResolutionInTx 对 NotFound 返回 nil）。
//
// DSN 未设置时跳过，避免无真实 PG 的环境假绿（与 incident/bpmn 守卫同一模式）。
func ticketWorkflowSLADSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_TICKET_WF_SLA_DSN")
	if dsn == "" {
		t.Skip("ITSM_TICKET_WF_SLA_DSN not set, skipping real-PostgreSQL workflow-resolve SLA test")
	}
	return dsn
}

func newTicketWorkflowSLAClient(t *testing.T, dsn string) *ent.Client {
	t.Helper()
	enttest.Open(t, "postgres", dsn) // 建表（默认池）
	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// seedWFTenant 种租户满足 users_tenants 外键，返回实际租户 ID（幂等）。
func seedWFTenant(t *testing.T, ctx context.Context, client *ent.Client, want int) int {
	t.Helper()
	code := fmt.Sprintf("wf-sla-%d", want)
	if tn, err := client.Tenant.Query().Where(tenantent.CodeEQ(code)).Only(ctx); err == nil {
		return tn.ID
	}
	tn, err := client.Tenant.Create().
		SetName(fmt.Sprintf("WF SLA Tenant %d", want)).
		SetCode(code).
		SetStatus("active").
		SetType("internal").
		SetBillingEnabled(false).
		Save(ctx)
	require.NoError(t, err)
	return tn.ID
}

// seedWFUser 种一个用户满足 tickets.requester 外键，返回其 ID（幂等）。
func seedWFUser(t *testing.T, ctx context.Context, client *ent.Client, tenantID int) int {
	t.Helper()
	u, err := client.User.Create().
		SetUsername(fmt.Sprintf("wf-sla-user-%d-%d", tenantID, time.Now().UnixNano())).
		SetName("WF SLA Guard").
		SetEmail(fmt.Sprintf("wf-sla-%d-%d@example.test", tenantID, time.Now().UnixNano())).
		SetPasswordHash("x").
		SetRole("admin").
		SetTenantID(tenantID).
		SetActive(true).
		Save(ctx)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return u.ID
}

// seedSLATicket 建一张处于处理中状态、已绑定 sla_states（active）的工单，返回工单 ID。
func seedSLATicket(t *testing.T, ctx context.Context, client *ent.Client, tenantID, requesterID int) int {
	t.Helper()
	now := time.Now()
	tk, err := client.Ticket.Create().
		SetTicketNumber(fmt.Sprintf("WF-SLA-%d-%d", tenantID, now.UnixNano())).
		SetTitle("workflow resolve sla guard ticket").
		SetStatus("in_progress").
		SetType("incident").
		SetPriority("high").
		SetRequesterID(requesterID).
		SetTenantID(tenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		SetVersion(1).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.SLAState.Create().
		SetTenantID(tenantID).
		SetAggregateType("ticket").
		SetAggregateID(tk.ID).
		SetStatus("active").
		SetResponseDeadline(now.Add(2 * time.Hour)).
		SetResolutionDeadline(now.Add(8 * time.Hour)).
		SetCreatedAt(now).
		Save(ctx)
	require.NoError(t, err)
	return tk.ID
}

// TestTicketWorkflowResolveRecordsSLA 验证 workflow 路径解决工单后 SLA 同步收口。
func TestTicketWorkflowResolveRecordsSLA(t *testing.T) {
	dsn := ticketWorkflowSLADSN(t)
	ctx := context.Background()
	client := newTicketWorkflowSLAClient(t, dsn)

	tenantID := seedWFTenant(t, ctx, client, 902001)
	requesterID := seedWFUser(t, ctx, client, tenantID)
	ticketID := seedSLATicket(t, ctx, client, tenantID, requesterID)

	logger := zap.NewNop().Sugar()
	svc := NewTicketWorkflowService(client, logger)
	// 对齐生产装配：SLAMonitorService + sla.Store 经适配器注入 workflow 路径
	monitor := NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	svc.SetSLARecorder(NewTicketWorkflowServiceSLARecorder(monitor))
	req := &dto.ResolveTicketRequest{
		TicketID:           ticketID,
		Resolution:         "fixed via workflow resolve",
		ResolutionCategory: "permanent",
	}

	err := svc.ResolveTicket(ctx, req, 1, tenantID)
	require.NoError(t, err, "workflow resolve 应成功")

	// 工单侧必须已解决
	tk, err := client.Ticket.Query().
		Where(ticket.TenantIDEQ(tenantID), ticket.IDEQ(ticketID)).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "resolved", tk.Status)

	// SLA 侧必须已收口：resolved_at 写入、status 离开 active
	state, err := client.SLAState.Query().
		Where(
			slastate.TenantIDEQ(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.AggregateIDEQ(ticketID),
		).
		Only(ctx)
	require.NoError(t, err, "sla_state 必须可查（种子已绑定）")
	require.False(t, state.ResolvedAt.IsZero(),
		"workflow 路径解决后 sla_states.resolved_at 必须写入；缺陷形态：永久停留 active")
	require.NotEqual(t, "active", state.Status,
		"收口后 status 必须离开 active（met/breached）")
}

// TestTicketWorkflowResolveWithoutSLA 未绑定 SLA 的工单经 workflow 路径解决不得失败。
func TestTicketWorkflowResolveWithoutSLA(t *testing.T) {
	dsn := ticketWorkflowSLADSN(t)
	ctx := context.Background()
	client := newTicketWorkflowSLAClient(t, dsn)

	tenantID := seedWFTenant(t, ctx, client, 902002)
	requesterID := seedWFUser(t, ctx, client, tenantID)
	now := time.Now()
	tk, err := client.Ticket.Create().
		SetTicketNumber(fmt.Sprintf("WF-NOSLA-%d", now.UnixNano())).
		SetTitle("workflow resolve without sla").
		SetStatus("in_progress").
		SetType("incident").
		SetPriority("low").
		SetRequesterID(requesterID).
		SetTenantID(tenantID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		SetVersion(1).
		Save(ctx)
	require.NoError(t, err)
	ticketID := tk.ID

	logger := zap.NewNop().Sugar()
	svc := NewTicketWorkflowService(client, logger)
	monitor := NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	svc.SetSLARecorder(NewTicketWorkflowServiceSLARecorder(monitor))
	req := &dto.ResolveTicketRequest{
		TicketID:           ticketID,
		Resolution:         "no sla bound",
		ResolutionCategory: "workaround",
	}

	err = svc.ResolveTicket(ctx, req, 1, tenantID)
	require.NoError(t, err, "未绑定 SLA 的工单解决不应失败（与 handlers/ticket 路径同降级语义）")
}
