package bootstrap

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAutomationRuleServicesAreInjectedInNewApplication 锁定工单自动化规则的
// 两个副作用依赖在组合根 NewApplication 的生产装配链。
//
// 为什么需要这条守卫：前端 admin/tickets/automation-rules 页面把「智能分配」
// （auto_assign）与「发送通知」（send_notification）作为可选动作暴露给运营，
// 后端 TicketAutomationRuleService.executeActions 里对应分支也都有实现，但都在
// nil 检查之后执行：
//
//	case "auto_assign":    if s.assignmentService != nil { ... }
//	case "send_notification": if s.notificationService != nil { ... }
//
// 而 NewTicketAutomationRuleService 构造函数只设置 client/logger，NewApplication
// 若漏调 SetAssignmentService / SetNotificationService，生产上这两个字段恒为 nil，
// 两条规则静默 no-op：规则保存成功、页面显示已启用，却既不分配也不通知，且无任何
// 日志或报错。服务级测试自己注入 mock，因此全绿却掩盖生产缺口——与 r97 的
// SetEmailService、SSO 的 SetSSOService 是同一个「测试注入 ≠ 生产装配」盲区。
//
// 这两个实例在 NewApplication 中均已在更早处构造（ticketNotificationService /
// ticketAssignmentService），本守卫确保组合根真正把它们接到自动化规则服务上。
func TestAutomationRuleServicesAreInjectedInNewApplication(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	assembly := functionSource(t, source, "NewApplication")

	for _, required := range []string{
		"ticketAutomationRuleService.SetAssignmentService(ticketAssignmentService)",
		"ticketAutomationRuleService.SetNotificationService(ticketNotificationService)",
	} {
		require.Truef(t, strings.Contains(assembly, required),
			"NewApplication 缺少自动化规则装配项 %q；缺任一即生产环境中「智能分配」/「发送通知」规则静默 no-op"+
				"（规则保存成功但无副作用，服务级测试因自注入 mock 而全绿）", required)
	}
}
