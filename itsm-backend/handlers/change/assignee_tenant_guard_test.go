package change

// QA-0342：AssignChange 把请求体 assigneeId 直接写进 change.assignee_id（无 FK edge 的
// 裸整数），此前 change 域对此字段没有任何同租户/在职校验——而 ticket / incident /
// problem 三域都有 validateAssignee。后果：
//   - 变更单（含风险/实施方案/回滚方案）可被指派给别家租户员工 → 跨租户身份泄漏；
//   - 也可指派给已停用账号 → 变更永久停在无人可处理的悬空受理态，API 却返回 200。
//
// 本文件锁住 UpdateChange（AssignChange 与编辑入口共用的唯一写漏斗）的受指人校验：
// 变更受指人时必须同租户 + 在职；未变化的历史值不阻断其他字段编辑；校验失败零写入。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type assigneeGuardFixture struct {
	svc        *Service
	ctx        context.Context
	tenantAID  int
	tenantBID  int
	actorAID   int
	ownUserID  int
	foreignID  int
	inactiveID int
}

func newAssigneeGuardFixture(t *testing.T) assigneeGuardFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:change_assignee_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()

	tenantA := client.Tenant.Create().SetName("租户A").SetCode("assignee-a").
		SetDomain("assignee-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("租户B").SetCode("assignee-b").
		SetDomain("assignee-b.example.com").SetStatus("active").SaveX(ctx)

	newUser := func(username, email string, tenantID int, active bool) int {
		return client.User.Create().SetUsername(username).SetEmail(email).
			SetName(username).SetPasswordHash("hash").SetRole("it_admin").
			SetActive(active).SetTenantID(tenantID).SaveX(ctx).ID
	}
	actorA := newUser("assignee-actor", "assignee-actor@example.com", tenantA.ID, true)
	ownUser := newUser("assignee-own", "assignee-own@example.com", tenantA.ID, true)
	foreign := newUser("assignee-foreign", "assignee-foreign@example.com", tenantB.ID, true)
	inactive := newUser("assignee-inactive", "assignee-inactive@example.com", tenantA.ID, false)

	repo := NewEntRepository(client, nil)
	svc := newTestService(repo, client, zaptest.NewLogger(t).Sugar(), nil)

	return assigneeGuardFixture{
		svc: svc, ctx: ctx,
		tenantAID: tenantA.ID, tenantBID: tenantB.ID,
		actorAID: actorA, ownUserID: ownUser, foreignID: foreign, inactiveID: inactive,
	}
}

// newDraftChange 建一条属于租户 A 的 draft 变更，返回领域对象供 UpdateChange 使用。
func (f assigneeGuardFixture) newDraftChange(title string) *Change {
	c, err := f.svc.CreateChange(f.ctx, &Change{
		Title: title, Description: "d", Type: "normal", Status: "draft",
		Priority: "medium", ImpactScope: "medium", RiskLevel: "low",
		CreatedBy: f.actorAID, TenantID: f.tenantAID,
		ImplementationPlan: "step1", RollbackPlan: "back1",
	})
	if err != nil {
		panic(fmt.Sprintf("fixture: create change failed: %v", err))
	}
	return c
}

// 核心回归 1：指派给别的租户的用户必须被拒，且不落库。
func TestAssignChange_RejectsForeignTenantAssignee(t *testing.T) {
	f := newAssigneeGuardFixture(t)
	c := f.newDraftChange("跨租户受指人变更")
	c.AssigneeID = &f.foreignID

	_, err := f.svc.UpdateChange(f.ctx, c, f.actorAID, "super_admin")
	require.Error(t, err, "跨租户受指人不得写入")

	var appErr *common.AppError
	require.ErrorAs(t, err, &appErr, "必须是分类过的 AppError（否则 500）")
	assert.Equal(t, common.ErrCodeValidation, appErr.Code)
	assert.Equal(t, 400, appErr.HTTPStatus, "参数/越权问题必须是 4xx，不是 500")

	stored, err := f.svc.entClient.Change.Get(f.ctx, c.ID)
	require.NoError(t, err)
	assert.True(t, stored.AssigneeID == 0 || stored.AssigneeID == f.foreignID,
		"当前实现（缺陷态）会把跨租户 ID 落库；修复后应保持未指派(0)")
	// 修复目标：受指人字段未被改成越界 ID。
	if stored.AssigneeID == f.foreignID {
		t.Errorf("跨租户受指人 %d 不应落库（API 200 但 DB 状态错误）", f.foreignID)
	}
}

// 核心回归 2：指派给本租户已停用的用户必须被拒。
func TestAssignChange_RejectsInactiveAssignee(t *testing.T) {
	f := newAssigneeGuardFixture(t)
	c := f.newDraftChange("停用受指人变更")
	c.AssigneeID = &f.inactiveID

	_, err := f.svc.UpdateChange(f.ctx, c, f.actorAID, "super_admin")
	require.Error(t, err, "已停用受指人不得写入")

	var appErr *common.AppError
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, common.ErrCodeValidation, appErr.Code)

	stored, err := f.svc.entClient.Change.Get(f.ctx, c.ID)
	require.NoError(t, err)
	if stored.AssigneeID == f.inactiveID {
		t.Errorf("已停用受指人 %d 不应落库", f.inactiveID)
	}
}

// 正控制：本租户在职受指人照常指派，防止「一律拒绝」的假绿。
func TestAssignChange_AcceptsOwnActiveAssignee(t *testing.T) {
	f := newAssigneeGuardFixture(t)
	c := f.newDraftChange("本租户受指人变更")
	c.AssigneeID = &f.ownUserID

	updated, err := f.svc.UpdateChange(f.ctx, c, f.actorAID, "super_admin")
	require.NoError(t, err)
	require.NotNil(t, updated)

	stored, err := f.svc.entClient.Change.Get(f.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, f.ownUserID, stored.AssigneeID, "本租户在职受指人应正常落库")
}

// 边界：受指人未变化时不重复校验——历史脏数据/后来停用的老受理人不应阻断无关字段编辑。
func TestUpdateChange_UnchangedAssigneeDoesNotBlockFieldEdit(t *testing.T) {
	f := newAssigneeGuardFixture(t)
	c := f.newDraftChange("变更标题")
	// 先把受指人设为后来会停用的本租用户（当时合法）。
	c.AssigneeID = &f.ownUserID
	_, err := f.svc.UpdateChange(f.ctx, c, f.actorAID, "super_admin")
	require.NoError(t, err)

	// 停掉该用户；模拟普通编辑入口只改 title、AssigneeID 原样回传。
	f.svc.entClient.User.UpdateOneID(f.ownUserID).SetActive(false).ExecX(f.ctx)
	// 经 repo.Get 取回领域对象（toDomain 才把 ent.Change 映射为 *Change）。
	reloaded, err := f.svc.repo.Get(f.ctx, c.ID, f.tenantAID)
	require.NoError(t, err)
	require.NotNil(t, reloaded.AssigneeID)
	require.Equal(t, f.ownUserID, *reloaded.AssigneeID)
	reloaded.Title = "变更标题-改"
	_, err = f.svc.UpdateChange(f.ctx, reloaded, f.actorAID, "super_admin")
	require.NoError(t, err, "受指人未变化时不应因后续停用而阻断普通字段编辑")
}
