package bootstrap

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAuthEmailServiceIsInjectedInNewApplication 锁定「密码找回邮件服务」的生产装配链。
//
// 为什么需要这条守卫：前端已完整实现 /forgot-password 与 /reset-password 页面，
// 后端 auth.Service 也有 ForgotPassword + SetEmailService 注入点，但 NewApplication
// 若漏掉 SetEmailService，生产上 s.emailService==nil，ForgotPassword 恒返 503
// 「密码重置功能未启用」。路由级/服务级测试自己注入了 mock，所以全绿却掩盖生产缺口——
// 与 SSO 的 SetSSOService、SLA 的 SetMatrixService 是同一个「测试注入 ≠ 生产装配」盲区。
//
// 锁定三点，缺任一即生产密码找回静默不可用：
//   - 按 cfg.SMTP.Enabled 作为开关（未启用保持 nil 降级，符合现有 fail-closed 语义）；
//   - 用 services.NewEmailService 构造生产实现（而非测试夹具冒充）；
//   - 调用 authService.SetEmailService 完成注入。
func TestAuthEmailServiceIsInjectedIntoAuthService(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	assembly := functionSource(t, source, "NewApplication")

	for _, required := range []string{
		"cfg.SMTP.Enabled",
		"service.NewEmailService(",
		"authService.SetEmailService(",
		"passwordResetEmailConfig(cfg.SMTP)",
	} {
		require.Truef(t, strings.Contains(assembly, required),
			"NewApplication 缺少密码找回邮件装配项 %q；缺任一即生产 forgot-password 恒返 503"+
				"（前端页面可达但后端能力未启用，测试因自注入 mock 而全绿）", required)
	}
}

// TestAuthEmailWiringMapsAllRequiredConfigFields 锁定 SMTPConfig → EmailConfig 的字段映射。
// ValidateConfig 要求 Host/Port/Username/From 四个字段非空，漏映射任一会让注入后的
// ValidateConfig 失败，ForgotPassword 仍在查询用户之前返回 503（且同样无账号枚举通道）。
func TestAuthEmailWiringMapsAllRequiredConfigFields(t *testing.T) {
	source, err := os.ReadFile("auth_email_wiring.go")
	require.NoError(t, err)

	for _, required := range []string{
		"Host:",
		"Port:",
		"Username:",
		"Password:",
		"From:",
		"FromName:",
	} {
		require.Truef(t, strings.Contains(string(source), required),
			"auth_email_wiring.go 缺少 EmailConfig 字段映射 %q；漏映射会让 ValidateConfig 失败、生产密码找回仍 503", required)
	}
}

// TestAuthPasswordResetBaseURLIsInjectedInNewApplication 锁定重置链接源站的生产装配链。
//
// QA-0338 修好了「邮件服务注入」，但如果 auth.Service.baseURL 仍是 NewService 里
// 硬编码的 http://localhost:3000，用户收到的重置邮件链接会指向本机——功能「发得出去」
// 却「点不开」。配置已由 PUBLIC_BASE_URL 提供（config_test.go 锁定），本守卫确保
// NewApplication 真正把配置值接到 authService 上，避免再次出现「配置齐全、组合根漏接」。
func TestAuthPasswordResetBaseURLIsInjectedInNewApplication(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	assembly := functionSource(t, source, "NewApplication")

	require.Truef(t, strings.Contains(assembly, "authService.SetBaseURL(cfg.PublicBaseURL)"),
		"NewApplication 缺少 authService.SetBaseURL(cfg.PublicBaseURL)：生产重置邮件链接将硬编码 localhost，"+
			"用户点开指向本机（QA-0339）；与 SetEmailService 同属「测试注入 ≠ 生产装配」盲区")
}
