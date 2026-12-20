package feishu

// QA-0375（P1，P0-04 租户隔离 / 出站身份泄漏）：工单同步到飞书时，
// ticketToFeishuTask 用裸 User.Get(ctx, ticket.AssigneeID) 解析被指派人的飞书
// OpenID。ticket.assignee_id 是无租户约束的裸整数（历史脏引用或跨租写入可指向
// 他租用户），于是租户 A 的工单会把租户 B 用户的 OpenID 写进飞书任务负责人，
// 向外部系统泄漏他租身份并错误指派。本测试用真实 ent/SQLite 夹具复现：
//   - 负向：跨租被指派人 → 飞书任务不得带他租 OpenID（修复前精确红）
//   - 正向：本租被指派人 → OpenID 正常带入（防「一律清空」的假修复）
//
// 测的是生产方法 ticketToFeishuTask（SyncTicketToFeishu 真实调用的载荷构造器），
// 不是复制出的逻辑；实体按外键依赖顺序落库，符合既有 feishu 测试范式。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func newAssigneeTenantFixture(t *testing.T, name string) (*ent.Client, *FeishuSyncService) {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:feishu_assignee_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })
	return client, NewFeishuSyncService(client, zap.NewNop().Sugar())
}

func seedAssigneeTenant(t *testing.T, client *ent.Client, code string) int {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName("assignee-tenant-" + code).
		SetCode(code).
		SetStatus("active").
		Save(context.Background())
	require.NoError(t, err)
	return tenant.ID
}

func seedAssigneeUser(t *testing.T, client *ent.Client, tenantID int, openID string) int {
	t.Helper()
	u, err := client.User.Create().
		SetTenantID(tenantID).
		SetUsername(fmt.Sprintf("assignee-user-%d-%s", tenantID, openID)).
		SetEmail(fmt.Sprintf("assignee-%d-%s@example.com", tenantID, openID)).
		SetName("Assignee User").
		SetPasswordHash("hash").
		SetActive(true).
		SetFeishuOpenID(openID).
		Save(context.Background())
	require.NoError(t, err)
	return u.ID
}

func seedAssigneeTicket(t *testing.T, client *ent.Client, tenantID, requesterID, assigneeID int, number string) *ent.Ticket {
	t.Helper()
	tk, err := client.Ticket.Create().
		SetTenantID(tenantID).
		SetTitle("飞书同步租户隔离回归").
		SetDescription("cross-tenant assignee fixture").
		SetType("incident").
		SetTicketNumber(number).
		SetStatus("open").
		SetPriority("normal").
		SetRequesterID(requesterID).
		SetAssigneeID(assigneeID).
		Save(context.Background())
	require.NoError(t, err)
	return tk
}

// TestTicketToFeishuTask_CrossTenantAssigneeNotLeaked 锁定出站身份边界：
// 租户 A 的工单即便 assignee_id 指向租户 B 的用户，飞书任务负责人也不得带 B 的 OpenID。
func TestTicketToFeishuTask_CrossTenantAssigneeNotLeaked(t *testing.T) {
	ctx := context.Background()
	client, svc := newAssigneeTenantFixture(t, "cross")
	tenantA := seedAssigneeTenant(t, client, "asg-tenant-a")
	tenantB := seedAssigneeTenant(t, client, "asg-tenant-b")

	requesterA := seedAssigneeUser(t, client, tenantA, "ou-requester-a")
	const foreignOpenID = "ou-STRANGER-B-QA0375"
	foreignUserB := seedAssigneeUser(t, client, tenantB, foreignOpenID)

	// 历史脏引用：租户 A 工单的 assignee_id 指向租户 B 用户（裸整数，无 FK edge 约束）。
	ticket := seedAssigneeTicket(t, client, tenantA, requesterA, foreignUserB, "TKT-ASG-CROSS-0375")

	task := svc.ticketToFeishuTask(ctx, ticket)
	for _, assignee := range task.Assignees {
		require.NotEqual(t, foreignOpenID, assignee,
			"跨租户被指派人 OpenID 不得进入飞书任务负责人（出站身份泄漏）")
	}
	require.Empty(t, task.Assignees,
		"跨租户被指派人解析不到本租用户时负责人应留空，不得回退裸主键查询")
}

// TestTicketToFeishuTask_SameTenantAssigneeStillResolved 正向对照：
// 本租被指派人的 OpenID 必须正常带入，防止「一律清空」式假修复破坏真实业务。
func TestTicketToFeishuTask_SameTenantAssigneeStillResolved(t *testing.T) {
	ctx := context.Background()
	client, svc := newAssigneeTenantFixture(t, "same")
	tenantA := seedAssigneeTenant(t, client, "asg-tenant-a2")

	requesterA := seedAssigneeUser(t, client, tenantA, "ou-requester-a2")
	const ownOpenID = "ou-OWN-A-QA0375"
	ownUserA := seedAssigneeUser(t, client, tenantA, ownOpenID)

	ticket := seedAssigneeTicket(t, client, tenantA, requesterA, ownUserA, "TKT-ASG-SAME-0375")

	task := svc.ticketToFeishuTask(ctx, ticket)
	require.Contains(t, task.Assignees, ownOpenID,
		"本租被指派人的 OpenID 必须正常带入飞书任务负责人")
}
