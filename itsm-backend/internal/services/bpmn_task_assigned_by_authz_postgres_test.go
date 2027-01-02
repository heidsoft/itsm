package service

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processauditlog"
	"itsm-backend/ent/user"
)

// QA-0528：历史操作人 assigned_by 被当作当前写权限凭据（授权滞留）。
//
// 缺陷形态：authorizeTaskAccessWithClient 把 task_variables.assigned_by 当作
// 「属于任务相关人」的凭据，并在 requireActor=true（写操作）路径上直接放行。
// assigned_by 在每次 AssignTask / ReassignTask 时被覆写为当时的操作人（
// bpmn_task_service.go:566 / :639），因此它记录的是**历史**派发事实：
//
//   - 甲把任务改派给乙后，甲的 ID 留在 assigned_by 里；
//   - 只要任务还在流转（状态未终态），甲**永久**保留对该任务的写权限，
//     即使他既不是当前处理人也不是候选人 — 真实环境已复现（K1.7 §5 I3）。
//
// 同一函数对 delegated_from（委托来源人）已经只给读权限（
// bpmn_review_fixes_test.go TestTaskObjectAuthorization_DelegatedActorCanReadButNotWrite），
// assigned_by 却没有同等边界，属同类字段的口径不一致。
//
// 授权契约（本轮明确，不做大范围重构）：
//   - 当前处理人 assignee：读写；
//   - 候选人 / 候选组：读 + 认领后写（由 authorizeTaskActor 收口）；
//   - task:admin 角色：读写（既有短路，不放宽）；
//   - 历史操作人（assigned_by / delegated_from）：**仅读**，用于追溯与查看
//     自己派发过的任务；写操作必须重新经过当前归属判定。
//
// 本守卫只锁定最后一条边界，同时保留「历史操作人仍可读」与「当前处理人
// 仍可改派」两条相邻语义，防止把根因修成「一律拒绝」。

// taskAssignedByAuthzContract 是 SQLite 与真实 PostgreSQL 共用的契约体。
func taskAssignedByAuthzContract(t *testing.T, client *ent.Client) {
	ctx := context.Background()

	reassignedFacts := func(f *taskAuthScopeFixture) int {
		return client.ProcessAuditLog.Query().Where(
			processauditlog.ActionEQ(AuditActionTaskReassigned),
			processauditlog.TenantID(f.tenantA.ID),
		).CountX(ctx)
	}

	t.Run("历史操作人改派他人后不得再改派", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)
		ts := f.engine.TaskService()

		// 甲（agentA，当前处理人）把任务改派给乙（otherA）。
		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, f.otherA.ID, "原处理人休假交接"))

		afterFirst := client.ProcessTask.GetX(ctx, f.taskA.ID)
		require.Equal(t, strconv.Itoa(f.otherA.ID), afterFirst.Assignee)
		require.Equal(t, strconv.Itoa(f.agentA.ID), afterFirst.TaskVariables["assigned_by"],
			"assigned_by 记录的是历史派发人，正是本次授权滞留的来源")
		require.Equal(t, 1, reassignedFacts(f))

		// 甲此时既不是处理人也不是候选人，只剩 assigned_by 一个身份。
		// 写操作必须被拒绝，且不得留下任何业务副作用。
		err := ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, f.adminA.ID, "历史操作人越权改派")
		requireForbidden(t, err, "历史操作人（assigned_by）不得再改写任务归属")

		require.Equal(t, 1, reassignedFacts(f), "被拒绝的越权改派不得产生审计事实")
		unchanged := client.ProcessTask.GetX(ctx, f.taskA.ID)
		require.Equal(t, strconv.Itoa(f.otherA.ID), unchanged.Assignee, "当前处理人必须零变化")
		require.Equal(t, common.ProcessTaskStatusAssigned, unchanged.Status)

		// 同一漏洞在取消路径上同样成立，一并锁死（同一授权函数）。
		err = ts.CancelTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, "历史操作人越权取消")
		requireForbidden(t, err, "历史操作人不得取消已在他人名下的任务")
		require.Equal(t, common.ProcessTaskStatusAssigned,
			client.ProcessTask.GetX(ctx, f.taskA.ID).Status, "取消必须零生效")
	})

	t.Run("历史操作人仍可读取自己派发过的任务", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)
		ts := f.engine.TaskService()

		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, f.otherA.ID, "交接给乙"))

		// 只读保留：历史派发人要能查到自己派出去的任务（追溯用）。
		require.NoError(t, ts.AuthorizeTaskAccess(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)), f.taskA, false),
			"历史操作人的只读权限必须保留，不得把根因修成一律拒绝")
	})

	t.Run("当前处理人仍可改派", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)
		ts := f.engine.TaskService()

		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, f.otherA.ID, "交接给乙"))
		// 乙是当前处理人：改派权限必须保留，否则恢复路径再次不可用。
		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.otherA.ID, string(user.RoleAgent)),
			f.taskA.TaskID, f.agentA.ID, "乙再交回甲"))
		require.Equal(t, strconv.Itoa(f.agentA.ID),
			client.ProcessTask.GetX(ctx, f.taskA.ID).Assignee)
	})

	t.Run("本租户管理员仍可改派", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)
		ts := f.engine.TaskService()

		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)),
			f.taskA.TaskID, f.otherA.ID, "管理员统一派单"))
		// 管理员派单后自己成为 assigned_by，但不应依赖该字段：task:admin 短路仍生效。
		require.NoError(t, ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.adminA.ID, string(user.RoleAdmin)),
			f.taskA.TaskID, f.agentA.ID, "管理员再次调度"))
	})

	t.Run("跨租户任务不得被历史操作人改写", func(t *testing.T) {
		f := seedTaskAuthScopeFixture(t, client)
		ts := f.engine.TaskService()

		// 甲在 B 租户的任务上伪造 assigned_by=甲，任务本身属于租户 B。
		_, err := client.ProcessTask.UpdateOneID(f.taskB.ID).
			SetTaskVariables(map[string]interface{}{"assigned_by": strconv.Itoa(f.agentA.ID)}).
			Save(ctx)
		require.NoError(t, err)

		err = ts.ReassignTask(
			f.actorCtx(f.tenantA.ID, f.agentA.ID, string(user.RoleAgent)),
			f.taskB.TaskID, f.adminA.ID, "跨租户越权改派")
		// 租户过滤在授权之前就把任务判成「不存在」，此处只锁定「拒绝 + 零副作用」。
		// 该路径的错误是裸 fmt.Errorf（ReassignTask 未做错误分类），与 QA-0524
		// 的错误码议题同源，不在本轮扩大修复范围。
		require.Error(t, err, "跨租户任务必须按不存在处理")
		unchangedB := client.ProcessTask.GetX(ctx, f.taskB.ID)
		require.Equal(t, f.taskB.Assignee, unchangedB.Assignee, "跨租户任务归属必须零变化")
		require.Equal(t, 0, client.ProcessAuditLog.Query().Where(
			processauditlog.ActionEQ(AuditActionTaskReassigned),
			processauditlog.TenantID(f.tenantB.ID),
		).CountX(ctx), "跨租户改派不得写入任何租户的审计事实")
	})
}

func TestTaskAssignedByAuthz_SQLite(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bpmn_task_assigned_by_authz?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	taskAssignedByAuthzContract(t, client)
}

// TestTaskAssignedByAuthz_Postgres 复用既有真实 PostgreSQL 守卫的 DSN 与库名护栏
// （ITSM_BPMN_TASK_AUTH_DSN / itsm_init_test_bpmn_task_auth 前缀）。
func TestTaskAssignedByAuthz_Postgres(t *testing.T) {
	taskAssignedByAuthzContract(t, openTaskAuthScopePGClient(t))
}
