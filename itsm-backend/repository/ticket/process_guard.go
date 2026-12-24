package ticket

import (
	"context"
	"fmt"
	"strings"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/processinstance"
)

// LockTicketProcessTx 在**业务事务内**锁定工单关联的最新流程实例并校验可写性。
//
// 这是工单写路径与流程挂起/终止串行化的唯一收敛点：
//   - 挂起更新先提交时，业务写读到 suspended 并拒绝；
//   - 业务写先拿到实例行锁时，挂起更新等待业务事务结束，绝不出现
//     「挂起已生效但工单仍被推进」的窗口。
//
// 锁顺序恒为「流程实例行 → 工单行」：本函数必须在写 tickets 之前调用，
// 且调用方不得先持有 tickets 行锁再来锁实例，否则与 SuspendProcess /
// terminateTicketWorkflowTx 形成环。Postgres 下用 SELECT … FOR UPDATE；
// 其他方言退化成状态校验（本地 sqlite 测试不提供行锁，真实并发由 PG 守卫覆盖）。
//
// 语义边界（不新增状态机，判断依据全部来自现有 ProcessInstance 数据）：
//   - 查不到实例：工单从未绑定流程，放行，走原有业务规则；
//   - instance.Status == suspended：拒绝，要求先恢复流程；
//   - ProcessInstanceID 为空或状态不在已知闭集内：应有实例但引用异常，明确报错，
//     与「从未绑定」区分，避免静默按普通工单推进。
func LockTicketProcessTx(ctx context.Context, client *ent.Client, tenantID, ticketID int) error {
	instance, err := client.ProcessInstance.Query().Where(
		processinstance.TenantID(tenantID),
		processinstance.BusinessKey(fmt.Sprintf("ticket:%d", ticketID)),
		func(sel *entsql.Selector) {
			if sel.Dialect() == dialect.Postgres {
				sel.ForUpdate()
			}
		},
	).Order(ent.Desc(processinstance.FieldStartTime), ent.Desc(processinstance.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("锁定关联流程失败: %w", err)
	}
	if instance.Status == "suspended" {
		return common.NewBusinessError(common.ConflictCode, "关联流程已挂起，请先恢复流程再操作工单", "")
	}
	if instance.ProcessInstanceID == "" || normalizeBpmnStatus(instance.Status) == "not_started" {
		return common.NewBusinessError(common.ConflictCode, "关联流程实例异常，请联系流程管理员", "")
	}
	return nil
}

// normalizeBpmnStatus 把 DB 存储的 BPMN 状态归一到前端约定的闭集。
// 与 internal/services 的 normalizeBpmnStatus 同语义；放在这里是为了让
// 事务层守卫不反向依赖上层 service 包。
func normalizeBpmnStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running", "suspended", "completed", "terminated":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return "not_started"
	}
}
