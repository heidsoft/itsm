package ticket

import (
	"context"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/ticket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// QA-0440：批量删除必须是「全有或全无」。
//
// 原缺陷：UPDATE 带 tenant_id / deleted_at IS NULL 谓词会静默跳过越权、不存在、
// 已软删的 ID，并把真正命中的行数返回给上层。上层据此报 409「整体失败」，
// 可那些合法行**已经在这条语句里提交**了——API 说失败，数据库说删了一半。
// 因此每条用例都要同时断言两件事：返回值如实，且拒绝时零业务副作用。

func mustNotBeDeleted(t *testing.T, ctx context.Context, client *ent.Client, id int) {
	t.Helper()
	row, err := client.Ticket.Query().Where(ticket.IDEQ(id)).Only(ctx)
	require.NoError(t, err, "软删行仍在表内，工单 %d 必须可被读回", id)
	assert.Nil(t, row.DeletedAt, "批量删除被拒绝后工单 %d 不得被软删", id)
}

func mustBeDeleted(t *testing.T, ctx context.Context, client *ent.Client, id int) {
	t.Helper()
	row, err := client.Ticket.Query().Where(ticket.IDEQ(id)).Only(ctx)
	require.NoError(t, err)
	assert.NotNil(t, row.DeletedAt, "合法批次必须真实软删工单 %d", id)
}

func (fx *repoFixture) make(t *testing.T, tenantID, requesterID int) int {
	t.Helper()
	row, err := fx.repo.Create(fx.ctx, &CreateParams{
		Title:       "QA0440",
		Description: "batch delete atomicity",
		Priority:    PriorityLow,
		Type:        TypeIncident,
		RequesterID: requesterID,
	}, tenantID)
	require.NoError(t, err)
	return row.ID
}

// 混合批次（合法 + 不存在 ID）：整体拒绝，且合法行一条都没被删。
func TestRepository_BatchDeleteWithCount_MissingIDRejectsWithZeroWrites(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	good := []int{fx.make(t, fx.tenant.ID, fx.user.ID), fx.make(t, fx.tenant.ID, fx.user.ID)}
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, append(good, 987654), fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted, "存在不可删除 ID 时必须报告零删除，而不是把部分删除算成成功")
	for _, id := range good {
		mustNotBeDeleted(t, fx.ctx, fx.client, id)
	}
}

// 混合批次（合法 + 跨租户 ID）：拒绝且零副作用，他租资源也不得被动到。
func TestRepository_BatchDeleteWithCount_CrossTenantRejectsWithZeroWrites(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	other, err := fx.client.Tenant.Create().
		SetName("Other").SetCode("other").SetDomain("other.com").SetStatus("active").
		Save(fx.ctx)
	require.NoError(t, err)
	otherUser, err := fx.client.User.Create().
		SetUsername("bob").SetEmail("bob@other.com").SetName("Bob").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).SetTenantID(other.ID).
		Save(fx.ctx)
	require.NoError(t, err)

	own := fx.make(t, fx.tenant.ID, fx.user.ID)
	theirs := fx.make(t, other.ID, otherUser.ID)
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, []int{own, theirs}, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted, "夹带他租 ID 的批次必须整体拒绝")
	mustNotBeDeleted(t, fx.ctx, fx.client, own)
	mustNotBeDeleted(t, fx.ctx, fx.client, theirs)
}

// 混合批次（合法 + 已软删 ID）：拒绝且新工单保持未删。
func TestRepository_BatchDeleteWithCount_AlreadyDeletedRejectsWithZeroWrites(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	pre := fx.make(t, fx.tenant.ID, fx.user.ID)
	fresh := []int{fx.make(t, fx.tenant.ID, fx.user.ID), fx.make(t, fx.tenant.ID, fx.user.ID)}
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, []int{pre}, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, deleted, "全合法批次必须成功（本用例的夹具前提）")

	deleted, err = repo.BatchDeleteWithCount(fx.ctx, append(fresh, pre), fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted, "已软删 ID 混入时必须整体拒绝")
	for _, id := range fresh {
		mustNotBeDeleted(t, fx.ctx, fx.client, id)
	}
}

// 重复 ID 属于调用方请求畸形：保持拒绝语义，不得把 1 行算成 2 行成功。
func TestRepository_BatchDeleteWithCount_DuplicateIDRejects(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	only := fx.make(t, fx.tenant.ID, fx.user.ID)
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, []int{only, only}, fx.tenant.ID)
	require.NoError(t, err)
	assert.NotEqual(t, len([]int{only, only}), deleted, "重复 ID 不得被算成两行删除成功")
	mustNotBeDeleted(t, fx.ctx, fx.client, only)
}

// 重试语义：整批成功后再发同一批次，必须报「零删除」而不是重复删除或假成功。
func TestRepository_BatchDeleteWithCount_RetryAfterSuccessReportsZero(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	ids := []int{fx.make(t, fx.tenant.ID, fx.user.ID), fx.make(t, fx.tenant.ID, fx.user.ID)}
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, ids, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, len(ids), deleted)

	deleted, err = repo.BatchDeleteWithCount(fx.ctx, ids, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted, "重试已删除批次必须如实报告零影响行数")
}

// 全合法批次保持原语义：返回真实行数并落库（防止把修复写成「永不删除」）。
func TestRepository_BatchDeleteWithCount_AllEligibleStillDeletes(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	ids := []int{
		fx.make(t, fx.tenant.ID, fx.user.ID),
		fx.make(t, fx.tenant.ID, fx.user.ID),
		fx.make(t, fx.tenant.ID, fx.user.ID),
	}
	repo := fx.repo.(*EntRepository)

	deleted, err := repo.BatchDeleteWithCount(fx.ctx, ids, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, len(ids), deleted)
	for _, id := range ids {
		mustBeDeleted(t, fx.ctx, fx.client, id)
	}
}

// 空列表保持幂等成功，不得被当成拒绝。
func TestRepository_BatchDeleteWithCount_EmptyStaysSuccess(t *testing.T) {
	fx := newRepoFixture(t)
	defer fx.client.Close()

	repo := fx.repo.(*EntRepository)
	deleted, err := repo.BatchDeleteWithCount(fx.ctx, []int{}, fx.tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted)
}
