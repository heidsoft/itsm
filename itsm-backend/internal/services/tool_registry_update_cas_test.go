package service

import (
	"context"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/datascope"
	ticketrepo "itsm-backend/repository/ticket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestUpdateTicketToolHonoursApprovalSnapshotVersion 覆盖 AI/MCP update_ticket 写路径的
// 乐观锁一致性。
//
// 背景（V4.0 r29）：工具过去在调用方未带 version 时自动读工单当前 version 再 CAS，
// 这条路径与 TicketService.UpdateTicket 明令禁止的「禁止回退到 current.Version 绕过
// 乐观锁」直接冲突。对 AI 审批流而言后果更严重：审批人批准的是「把工单 X 改为状态 S」，
// 但审批与执行之间工单可能已被他人推进；执行时用「执行瞬间」的 version 做 CAS，
// 冲突永远不会暴露，被批准的变更会被强加在已经变化的资源上。
//
// 修复口径：update_ticket 必须携带 version（= 审批时快照），执行时以该版本做 CAS；
// 目标资源版本漂移即 fail-closed 并暴露冲突；不带 version 直接拒绝，不静默取当前值。
func TestUpdateTicketToolHonoursApprovalSnapshotVersion(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:update_ticket_cas?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("cas-tenant").SetCode("cas-tenant").SetDomain("cas.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	alice, err := client.User.Create().
		SetUsername("alice").SetName("alice").SetEmail("alice@cas.test").
		SetPasswordHash("x").SetRole("end_user").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	logger := zaptest.NewLogger(t).Sugar()
	ticketSvc := NewTicketService(&TicketServiceConfig{
		Repository: ticketrepo.NewEntRepository(client, logger),
		Client:     client,
		Logger:     logger,
	})
	reg := NewToolRegistry(nil, nil, nil, client)
	reg.SetTicketService(ticketSvc)

	actorCtx := datascope.WithActor(ctx, datascope.Actor{
		UserID: alice.ID, Role: "end_user", TenantID: tenant.ID,
	})

	created, err := reg.Execute(actorCtx, tenant.ID, "create_ticket", map[string]interface{}{
		"title":       "cas ticket",
		"requesterId": float64(alice.ID),
		"assigneeId":  float64(alice.ID),
	})
	require.NoError(t, err)
	resp, ok := created.(*dto.TicketResponse)
	require.True(t, ok, "create_ticket must return *dto.TicketResponse, got %T", created)

	ticketID := resp.ID
	statusOf := func() string {
		t.Helper()
		row, err := client.Ticket.Get(ctx, ticketID)
		require.NoError(t, err)
		return string(row.Status)
	}
	versionOf := func() int {
		t.Helper()
		row, err := client.Ticket.Get(ctx, ticketID)
		require.NoError(t, err)
		return row.Version
	}

	// 审批快照版本：发起 AI 调用时看到的工单版本。
	snapshotVersion := versionOf()

	t.Run("carrying the approval snapshot version succeeds", func(t *testing.T) {
		res, err := reg.Execute(actorCtx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId":   float64(ticketID),
			"status":     "in_progress",
			"resolution": "snapshot ok",
			"version":    float64(snapshotVersion),
		})
		require.NoError(t, err)
		out, ok := res.(*dto.TicketResponse)
		require.True(t, ok)
		assert.Equal(t, "in_progress", out.Status)
		assert.Equal(t, "in_progress", statusOf())
	})

	// 快照之后的又一次变更：模拟审批挂起期间工单被他人推进。
	t.Run("target drifted after approval fails closed without mutating", func(t *testing.T) {
		staleVersion := versionOf()
		// 他人推进工单（version 递增）。
		_, err := reg.Execute(actorCtx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId":   float64(ticketID),
			"status":     "pending",
			"resolution": "someone else moved it",
			"version":    float64(staleVersion),
		})
		require.NoError(t, err)
		require.Greater(t, versionOf(), staleVersion, "precondition: version must have advanced")

		// 审批人批准的仍是 staleVersion —— 执行必须因版本漂移而拒绝。
		_, err = reg.Execute(actorCtx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId":   float64(ticketID),
			"status":     "resolved",
			"resolution": "stale approval must not win",
			"version":    float64(staleVersion),
		})
		require.Error(t, err, "a drifted target must not accept the approved change")
		assert.Contains(t, err.Error(), "版本冲突")
		assert.NotEqual(t, "resolved", statusOf(), "a stale approval must not mutate the ticket")
	})

	t.Run("missing version is rejected instead of silently reading current", func(t *testing.T) {
		before := versionOf()
		beforeStatus := statusOf()
		_, err := reg.Execute(actorCtx, tenant.ID, "update_ticket", map[string]interface{}{
			"ticketId":   float64(ticketID),
			"status":     "in_progress",
			"resolution": "no version supplied",
		})
		require.Error(t, err, "update_ticket must not silently fall back to the current version")
		assert.Contains(t, err.Error(), "version")
		assert.Equal(t, beforeStatus, statusOf(), "rejected call must not mutate the ticket")
		assert.Equal(t, before, versionOf(), "rejected call must not bump the version")
	})
}

// TestUpdateTicketToolSchemaDeclaresVersion 锁定参数契约：审批人看到的参数里必须能看到
// version，否则「批准的是哪个版本」无从判断，审批形同虚设。
func TestUpdateTicketToolSchemaDeclaresVersion(t *testing.T) {
	reg := NewToolRegistry(nil, nil, nil, nil)
	var td ToolDefinition
	for _, d := range reg.ListTools() {
		if d.Name == "update_ticket" {
			td = d
			break
		}
	}
	require.NotEmpty(t, td.Name, "update_ticket must be registered")

	props, ok := td.ArgsSchema["properties"].(map[string]interface{})
	require.True(t, ok, "update_ticket must declare an object property schema")
	ver, ok := props["version"]
	require.True(t, ok, "update_ticket must declare a version property so approvers can see the snapshot")
	_, isInt := ver.(map[string]interface{})["type"].(string)
	require.True(t, isInt)
}
