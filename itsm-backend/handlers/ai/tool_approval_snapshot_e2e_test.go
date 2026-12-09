package ai_test

import (
	"context"
	"fmt"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/ai"
	"itsm-backend/internal/authz"
	"itsm-backend/internal/datascope"
	"itsm-backend/internal/invocationid"
	service "itsm-backend/internal/services"
	ticketrepo "itsm-backend/repository/ticket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestExecuteToolRecordsApprovalSnapshotVersion 是「审批快照」语义的端到端判据
// （V4.0 r29）。
//
// 缺陷背景：AI 写工具 update_ticket 过去在参数缺 version 时自动读工单当前版本再
// CAS，等于用「执行瞬间」的状态基线去写。对审批流而言：审批人批准的是「把工单 X
// 改为状态 S」，而审批与执行之间工单可能已被他人推进；用执行瞬间的版本做 CAS，
// 冲突永远不会暴露，被批准的变更会被强加在已经变化的资源上。
//
// 修复口径：发起侧按发起时刻补一份 version 快照写进 arguments（审批人可见），
// 执行侧强制以该 version 做 CAS，缺 version 即拒绝。
//
// 这组用例走真实链路（ent + 真实仓储 + 真实 Service.ExecuteTool + 真实工具注册表），验证：
//
//	① 落库的 invocation.arguments 里含发起时刻的 version 快照；
//	② 快照是「发起时刻」的：工单在此之后被他人推进，快照不随之改变；
//	③ 用该快照执行时，目标漂移必须暴露为版本冲突，而不是静默覆盖。
func TestExecuteToolRecordsApprovalSnapshotVersion(t *testing.T) {
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", "exec_tool_snapshot"))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()

	tenant := client.Tenant.Create().
		SetName("Snap").SetCode("SNAP_EXEC").SetDomain("snap-exec.test").SetStatus("active").
		SaveX(ctx)
	user := client.User.Create().
		SetUsername("snap-agent").SetEmail("snap-agent@example.com").SetName("Snap Agent").
		SetPasswordHash("hash").SetActive(true).SetRole("admin").SetTenantID(tenant.ID).
		SaveX(ctx)

	seedPermission(t, client, tenant.ID, "ticket", "write", true)

	// catalog 必须登记 update_ticket（写工具 → 需审批 → 走 pending invocation 分支）。
	catalog := newCountingToolCatalog()
	catalog.defs["update_ticket"] = dto.ToolDefinition{
		Name:        "update_ticket",
		Description: "更新工单（需审批）",
		ReadOnly:    false,
		Resource:    "ticket",
		Action:      "write",
	}
	svc := ai.NewService(ai.NewEntRepository(client), zap.NewNop().Sugar(), nil,
		catalog, nil, nil, nil, nil, nil, nil)
	svc.SetEntClient(client)
	svc.SetPermissionCatalog(authz.NewRegistry(client))

	tk := client.Ticket.Create().
		SetTitle("snapshot target").SetTicketNumber("TKT-SNAP-E2E-0001").SetStatus("open").
		SetRequesterID(user.ID).SetTenantID(tenant.ID).SaveX(ctx)

	// 发起一次写工具调用（update_ticket 需审批 → 走 pending invocation 分支）。
	callCtx := authz.WithPrincipal(ctx, authz.PrincipalHuman)
	_, invID, err := svc.ExecuteTool(callCtx, user.ID, tenant.ID, "admin", "update_ticket",
		map[string]interface{}{
			"ticketId":   float64(tk.ID),
			"status":     "in_progress",
			"resolution": "approved change",
		})
	require.NoError(t, err)
	require.NotZero(t, invID, "a write tool call must create a pending invocation")

	inv, err := client.ToolInvocation.Get(ctx, invID)
	require.NoError(t, err)
	require.Equal(t, "pending", inv.ApprovalState)

	// ① 落库的 arguments 必须含发起时刻的 version 快照。
	decoded, err := invocationid.Decode(inv.Arguments, inv.PolicyVersion, inv.UserID)
	require.NoError(t, err, "stored arguments must decode")
	snapshotVersion, ok := decoded.Args["version"]
	require.True(t, ok, "the stored arguments must carry the approval snapshot version, got %v", decoded.Args)

	current, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, float64(current.Version), snapshotVersion,
		"the snapshot must be the version observed at request time")

	// ② 快照是「发起时刻」的：工单随后被他人推进，快照不随之改变。
	_, err = client.Ticket.UpdateOneID(tk.ID).
		SetStatus("pending").SetVersion(current.Version + 1).Save(ctx)
	require.NoError(t, err)

	afterDrift, err := client.ToolInvocation.Get(ctx, invID)
	require.NoError(t, err)
	decodedAfter, err := invocationid.Decode(afterDrift.Arguments, afterDrift.PolicyVersion, afterDrift.UserID)
	require.NoError(t, err)
	assert.Equal(t, snapshotVersion, decodedAfter.Args["version"],
		"the recorded snapshot must not drift with the target")

	// ③ 用快照执行时，目标漂移必须暴露为版本冲突而不是静默覆盖。
	// 走真实工具注册表（与 Worker 放行后的执行路径同一实现）。
	logger := zap.NewNop().Sugar()
	ticketSvc := service.NewTicketService(&service.TicketServiceConfig{
		Repository: ticketrepo.NewEntRepository(client, logger),
		Client:     client,
		Logger:     logger,
	})
	reg := service.NewToolRegistry(nil, nil, nil, client)
	reg.SetTicketService(ticketSvc)

	actorCtx := datascope.WithActor(ctx, datascope.Actor{
		UserID: user.ID, Role: "admin", TenantID: tenant.ID,
	})
	_, execErr := reg.Execute(actorCtx, tenant.ID, "update_ticket", map[string]interface{}{
		"ticketId":   float64(tk.ID),
		"status":     "in_progress",
		"resolution": "approved change",
		"version":    snapshotVersion,
	})
	require.Error(t, execErr, "a drifted target must not accept the approved change")
	assert.Contains(t, execErr.Error(), "版本冲突")

	after, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", string(after.Status), "the stale approval must not mutate the ticket")
}
