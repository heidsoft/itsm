package bpmn

import (
	"context"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
)

// QA-0381: BPMN candidateGroups 展开是「谁可以审批」的运行时单一判据。
// 组本身按 tenantID 过滤，但 WithMembers() 无租户谓词；group_members 只是
// M2M 关系，不保证成员与组同租。历史跨租脏成员会让租户 A 的 userTask 把
// 租户 B 的用户写进 candidate_users —— 待办归属与 API 鉴权不一致（P0-01），
// 且泄漏他租用户名/邮箱（P0-04）。
func groupTenantTestClient(t *testing.T) (*ent.Client, context.Context, int, int) {
	t.Helper()
	dsn := "file:qa0381-" + strings.ReplaceAll(t.Name(), "/", "-") + "?mode=memory&cache=shared&_fk=1"
	client := enttest.Open(t, dialect.SQLite, dsn)
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	// user.tenant_id 是指向 tenants 的必填 FK，必须先落两租实体行。
	tenants := make([]int, 0, 2)
	for _, name := range []string{"qa0381-a", "qa0381-b"} {
		row, err := client.Tenant.Create().
			SetName(name).SetCode(name).SetDomain(name + ".example.com").SetStatus("active").Save(ctx)
		require.NoError(t, err)
		tenants = append(tenants, row.ID)
	}
	return client, ctx, tenants[0], tenants[1]
}

func groupTenantTestUser(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, label string) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername("qa0381-" + label).
		SetEmail(label + "@qa0381.example.com").
		SetName(label).
		SetPasswordHash("h").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

func TestExpandGroupsToUsersTenantScope(t *testing.T) {
	client, ctx, tenantA, tenantB := groupTenantTestClient(t)

	local := groupTenantTestUser(t, ctx, client, tenantA, "LOCAL-A")
	stranger := groupTenantTestUser(t, ctx, client, tenantB, "STRANGER-B")

	_, err := client.Group.Create().
		SetName("approvers-qa0381").
		SetTenantID(tenantA).
		AddMemberIDs(local.ID, stranger.ID).
		Save(ctx)
	require.NoError(t, err)

	ids, names, err := NewGroupResolver(client).ExpandGroupsToUsers(ctx, tenantA, "approvers-qa0381")
	require.NoError(t, err)

	assert.Contains(t, ids, local.ID, "正控制：本租活跃成员必须是候选审批人")
	assert.NotContains(t, ids, stranger.ID, "他租成员不得成为本租工作流候选审批人")
	assert.NotContains(t, strings.Join(names, ","), "STRANGER-B", "不得回显他租用户名/邮箱")
}
