package escalation_matrix

import (
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/require"
)

// TestProcessSLAEscalations_MultiLevelAdvancesInOneScan 锁定"多级连续升级"语义：
// 单条告警已跨多个升级级别（critical 默认矩阵 15/30/60 分钟）时，一次扫描必须
// 逐级推进到最高应触发级别，而不是停在第一级。
//
// 缺陷机理：escalateToLevelByMatrix 的 claim-once CAS 用 alert.EscalationLevel
// 作为期望值，但循环从不更新这个内存快照；L1 成功落库为 1 后，L2 的 CAS 仍以 0
// 为期望值 → 0 行命中 → ErrEscalationLevelClaimed → break，升级永久停在 L1。
func TestProcessSLAEscalations_MultiLevelAdvancesInOneScan(t *testing.T) {
	client, svc, ctx := setupEscalationTest(t)
	defer client.Close()

	tenant, err := createEscalationTestTenant(ctx, client, "multilvl")
	require.NoError(t, err)
	requester, err := createEscalationTestUser(ctx, client, tenant.ID, "mlreq")
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("Multi Level Ticket").
		SetDescription("escalation multi-level regression").
		SetPriority("critical").
		SetType("incident").
		SetStatus("open").
		SetTicketNumber("TKT-ML-001").
		SetTenantID(tenant.ID).
		SetRequesterID(requester.ID).
		Save(ctx)
	require.NoError(t, err)

	slaDef, err := client.SLADefinition.Create().
		SetName("SLA ML").
		SetPriority("critical").
		SetResponseTime(15).
		SetResolutionTime(60).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	rule, err := client.SLAAlertRule.Create().
		SetName("ML Rule").
		SetSLADefinitionID(slaDef.ID).
		SetAlertLevel("warning").
		SetThresholdPercentage(70).
		SetIsActive(true).
		SetEscalationEnabled(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 告警创建于 70 分钟前 → elapsedMinutes≈70，跨 critical 的 L1(15)/L2(30)/L3(60)。
	alert, err := client.SLAAlertHistory.Create().
		SetTicketID(tk.ID).
		SetTicketNumber(tk.TicketNumber).
		SetTicketTitle(tk.Title).
		SetAlertRuleID(rule.ID).
		SetAlertRuleName(rule.Name).
		SetTenantID(tenant.ID).
		SetEscalationLevel(0).
		SetCreatedAt(time.Now().Add(-70 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, svc.processSLAEscalations(ctx, tenant.ID))

	stored, err := client.SLAAlertHistory.Get(ctx, alert.ID)
	require.NoError(t, err)
	require.Equal(t, 3, stored.EscalationLevel,
		"一次扫描应逐级推进到 L3；停在 L1/L2 说明 claim-once CAS 用了未推进的旧快照")
}

// TestProcessSLAEscalations_MultiLevelIsIdempotent 确认推进快照后第二次扫描不会
// 重复升级：FindNextEscalationLevel 以已落库的最高级别为 currentMax，跨级后不再触发。
func TestProcessSLAEscalations_MultiLevelIsIdempotent(t *testing.T) {
	client, svc, ctx := setupEscalationTest(t)
	defer client.Close()

	tenant, err := createEscalationTestTenant(ctx, client, "mlidem")
	require.NoError(t, err)
	requester, err := createEscalationTestUser(ctx, client, tenant.ID, "mlireq")
	require.NoError(t, err)

	tk, err := client.Ticket.Create().
		SetTitle("Multi Level Idem Ticket").
		SetDescription("escalation multi-level idempotency").
		SetPriority("critical").
		SetType("incident").
		SetStatus("open").
		SetTicketNumber("TKT-MLI-001").
		SetTenantID(tenant.ID).
		SetRequesterID(requester.ID).
		Save(ctx)
	require.NoError(t, err)

	slaDef, err := client.SLADefinition.Create().
		SetName("SLA MLI").
		SetPriority("critical").
		SetResponseTime(15).
		SetResolutionTime(60).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	rule, err := client.SLAAlertRule.Create().
		SetName("MLI Rule").
		SetSLADefinitionID(slaDef.ID).
		SetAlertLevel("warning").
		SetThresholdPercentage(70).
		SetIsActive(true).
		SetEscalationEnabled(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	alert, err := client.SLAAlertHistory.Create().
		SetTicketID(tk.ID).
		SetTicketNumber(tk.TicketNumber).
		SetTicketTitle(tk.Title).
		SetAlertRuleID(rule.ID).
		SetAlertRuleName(rule.Name).
		SetTenantID(tenant.ID).
		SetEscalationLevel(0).
		SetCreatedAt(time.Now().Add(-70 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, svc.processSLAEscalations(ctx, tenant.ID))
	require.NoError(t, svc.processSLAEscalations(ctx, tenant.ID))

	stored, err := client.SLAAlertHistory.Get(ctx, alert.ID)
	require.NoError(t, err)
	require.Equal(t, 3, stored.EscalationLevel, "重复扫描不得把级别推过 L3")
}
