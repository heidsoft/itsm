package ticket

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticket"
	repoTicket "itsm-backend/repository/ticket"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// QA-0322: POST /api/v1/tickets/batch-delete 的 deletedCount 曾直接取
// len(req.TicketIDs)，而仓储的 UPDATE 带 TenantID/DeletedAtIsNil 谓词会把
// 跨租户、不存在、已删除的 ID 静默跳过（Save 返回的 affected rows 被丢弃）。
// 于是 super_admin 夹带他租户工单也能得到 200 + 「批量删除成功, deletedCount=N」，
// 属于「API 成功但数据库状态不正确」。本用例从 Service 层证明：只要实际删除行数
// 与请求行数不一致就必须报错，且对端租户数据不被触碰。
type batchDeleteFixture struct {
	svc       *Service
	client    *ent.Client
	ctx       context.Context
	tenantA   int
	own1      int
	own2      int
	foreign   int
	tenantBID int
}

func newBatchDeleteHonestyFixture(t *testing.T) *batchDeleteFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:batch_delete_honesty_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenantA := client.Tenant.Create().SetName("Batch A").SetCode("batch-a").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("Batch B").SetCode("batch-b").SetStatus("active").SaveX(ctx)
	actorA := client.User.Create().SetUsername("batch-a-admin").SetEmail("batch-a@example.com").SetName("Batch Admin A").
		SetPasswordHash("h").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	actorB := client.User.Create().SetUsername("batch-b-admin").SetEmail("batch-b@example.com").SetName("Batch Admin B").
		SetPasswordHash("h").SetRole("super_admin").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	mkTicket := func(tenantID, requesterID int, number string) int {
		return client.Ticket.Create().SetTitle(number).SetTicketNumber(number).SetType("incident").
			SetPriority("medium").SetStatus("open").SetRequesterID(requesterID).
			SetTenantID(tenantID).SaveX(ctx).ID
	}
	shared := repoTicket.NewEntRepository(client, logger)
	svc := NewService(NewEntRepository(shared, client), nil, nil, logger)
	return &batchDeleteFixture{
		svc: svc, client: client, ctx: ctx, tenantA: tenantA.ID, tenantBID: tenantB.ID,
		own1:    mkTicket(tenantA.ID, actorA.ID, "TKT-BATCH-A-1"),
		own2:    mkTicket(tenantA.ID, actorA.ID, "TKT-BATCH-A-2"),
		foreign: mkTicket(tenantB.ID, actorB.ID, "TKT-BATCH-B-1"),
	}
}

func TestBatchDelete_RejectsSilentCrossTenantNoop(t *testing.T) {
	fx := newBatchDeleteHonestyFixture(t)

	// 夹带：两张本租户工单 + 一张他租户工单 + 一个 nowhere ID。
	// 修复前：UPDATE 只命中 2 行但返回 nil，Service 与 Handler 都谎报成功。
	err := fx.svc.BatchDelete(fx.ctx, []int{fx.own1, fx.own2, fx.foreign, 99999999}, fx.tenantA, 1, "super_admin")
	require.Error(t, err, "实际删除行数少于请求行数时必须报错，禁止把静默跳过伪装成删除成功")
	require.Contains(t, err.Error(), "批量删除未完成")

	// 他租户工单必须仍在；本租户两张也必须一条都没被删（QA-0440）。
	stillThere, getErr := fx.client.Ticket.Query().Where(ticket.ID(fx.foreign), ticket.TenantID(fx.tenantBID)).Only(fx.ctx)
	require.NoError(t, getErr, "跨租户工单不得被删除")
	require.Equal(t, fx.foreign, stillThere.ID)
	require.Nil(t, stillThere.DeletedAt)

	for _, id := range []int{fx.own1, fx.own2} {
		deleted, qErr := fx.client.Ticket.Query().Where(ticket.ID(id)).Only(fx.ctx)
		require.NoError(t, qErr)
		require.Nil(t, deleted.DeletedAt,
			"整批拒绝必须是零业务副作用：QA-0440 之前这里会被部分软删，API 却报失败")
	}
}

func TestBatchDelete_AllOwnedIdsStillSucceed(t *testing.T) {
	fx := newBatchDeleteHonestyFixture(t)

	require.NoError(t, fx.svc.BatchDelete(fx.ctx, []int{fx.own1, fx.own2}, fx.tenantA, 1, "super_admin"),
		"全部属于本租户时批量删除应照常成功")
	for _, id := range []int{fx.own1, fx.own2} {
		deleted, err := fx.client.Ticket.Query().Where(ticket.ID(id)).Only(fx.ctx)
		require.NoError(t, err)
		require.NotNil(t, deleted.DeletedAt, "成功路径下本租户工单必须真的被软删")
	}
}

func TestRepository_BatchDeleteWithCount_OnlyCountsRowsItDeleted(t *testing.T) {
	fx := newBatchDeleteHonestyFixture(t)

	counter, ok := interface{}(repoTicket.NewEntRepository(fx.client, zap.NewNop().Sugar())).(interface {
		BatchDeleteWithCount(context.Context, []int, int) (int, error)
	})
	require.True(t, ok, "shared repository must expose the affected-row counter")
	n, err := counter.BatchDeleteWithCount(fx.ctx, []int{fx.own1, fx.own2, fx.foreign, 99999999}, fx.tenantA)
	require.NoError(t, err)
	// QA-0440 后返回值只有两种真相：0（整批拒绝，零写入）或 len(ids)（全部删除）。
	// 计数与落库必须一致——既不能把没删的行算成删了，也不能删一半再报失败。
	require.Equal(t, 0, n, "含不可删 ID 的批次必须整批拒绝并报告零删除")

	// 未命中的他租户行不得被触碰。
	other, err := fx.client.Ticket.Query().Where(ticket.ID(fx.foreign)).Only(fx.ctx)
	require.NoError(t, err)
	require.Nil(t, other.DeletedAt, "未命中的他租户行不得被软删")
	for _, id := range []int{fx.own1, fx.own2} {
		own, qErr := fx.client.Ticket.Query().Where(ticket.ID(id)).Only(fx.ctx)
		require.NoError(t, qErr)
		require.Nil(t, own.DeletedAt, "拒绝批次里的本租户行必须保持未删")
	}
}
