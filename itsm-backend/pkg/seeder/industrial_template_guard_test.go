package seeder

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/database"
	"itsm-backend/database/rls"
	"itsm-backend/ent/migrate"
)

// TestIndustrialTemplateClientRegistersTenantWriteGuard 是 IND-002 的**装配点覆盖**回归。
//
// 缺口背景：database 包已用 9 个 sqlite 用例完整覆盖写守卫的**行为**
// （见 database/tenant_write_guard_test.go），但没有任何用例覆盖
// **「工业模板这条种子路径的客户端是否真的装了写守卫」**。
// P0 硬化把原先合并的 RegisterSecurityInterceptors(client, mode) 拆成
// RegisterTenantWriteGuard 与 RegisterSoftDeleteInterceptors 两个函数后，
// pkg/seeder 的装配点必须跟着改；漏改的后果是这条种子路径**无声地绕过
// tenant guard**——编译能过（只要别处还引用旧名）、行为测试全绿
// （守卫行为本身没问题）、但这条路径实际不设防。
//
// 为什么不复用 industrial_template_test.go：那个用例需要
// ITSM_INDUSTRIAL_TEST_DSN，未接进 CI 时一律 SKIP（「绿但未验证」）。
// 本用例走 sqlite 内存库，CI 必跑。
//
// 为什么不从 Apply 端观测：Apply 强制要求 tenantctx.IsSystemBypass(ctx)，
// 而写守卫对系统绕过上下文**按设计放行**（见 database/security.go 的
// RegisterTenantWriteGuard 注释：系统上下文是跨租户基础设施作业的合法通道）。
// 因此在 Apply 这条路径上运行时**永远观测不到守卫生效**，只能从
// 「守卫确实被装上了」这一装配事实侧断言。
//
// 断言方式：直接调用生产代码里的装配函数 industrialTemplateClient
// （而不是在自己的测试里复刻一份装配逻辑），再验证该客户端在 strict 模式下
// 确实会拒绝「无租户上下文的带 tenant_id 写入」。复刻式写法有两个假绿：
// ①复刻的那份与生产代码漂移后测试仍绿；②守卫被移除后测试仍绿
// （因为复刻的那份还带着守卫）。
//
// 反向验证（本用例可捕获的缺陷）：
//   - 把 industrialTemplateClient 里的
//     `database.RegisterTenantWriteGuard(client)` 改成
//     `_ = database.RegisterTenantWriteGuard`（保持可编译）→ 本用例必须红。
//   - 把 industrialTemplateClient 整个替换成裸 ent.NewClient → 本用例必须红。
func TestIndustrialTemplateClientRegistersTenantWriteGuard(t *testing.T) {
	// strict 开关必须在**注册之前**设置：RegisterTenantWriteGuard 在注册时
	// 就把 os.Getenv(TenantGuardStrictEnv) 读进闭包（registerTenantWriteGuard
	// 的 strict 参数），之后改环境变量不生效。先设后注册，顺序不能反。
	t.Setenv(database.TenantGuardStrictEnv, "1")

	dsn := "file:industrial_writeguard_" + time.Now().Format("150405.000000000") + "?mode=memory&cache=shared&_fk=1"
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	drv := entsql.OpenDB(dialect.SQLite, db)
	// 建表：与 enttest.Open 同源（ent/migrate.Tables），但走我们自己持有的
	// driver，这样后面才能把**同一个** driver 交给生产装配点。
	require.NoError(t, migrate.NewSchema(drv).Create(context.Background()))

	// 用生产装配点建客户端：包一层 RLS 驱动（mode=off 时为透传），
	// 与 Apply 里的组装顺序一致。
	secureDriver, err := rls.From(drv, "off", nil)
	require.NoError(t, err)
	guarded := industrialTemplateClient(secureDriver)
	require.NotNil(t, guarded)

	// 先建出租户根，让 tenant_id=1 有对应行——否则外键约束会在
	// schema 层先失败，观测不到写守卫本身（sqlite _fk=1 下 Tenant 行不存在
	// 会报 "FOREIGN KEY constraint failed" 而不是 "tenant guard"）。
	err = guarded.Tenant.Create().SetName("Guard Probe Tenant").SetCode("guard-probe").Exec(context.Background())
	require.NoError(t, err)

	// 无租户上下文 + strict + 带 tenant_id 的实体 = 必须被拒。
	// 注意必须显式 SetTenantID：写守卫挂的是 ent.Hook，执行序在 schema 校验**之后**，
	// 若留空则先被 "missing required field User.tenant_id" 拦下，观测不到守卫本身。
	// 用非 0 值让「缺上下文」成为唯一致命原因。
	err = guarded.User.Create().SetUsername("guardprobe").SetEmail("guardprobe@example.test").
		SetName("Guard Probe").SetPasswordHash("test").SetRole("admin").SetTenantID(1).
		Exec(context.Background())
	require.Error(t, err, "未注册写守卫时该写入会静默成功，说明 IND-002 的种子客户端绕过了 tenant guard")
	require.Contains(t, err.Error(), "tenant guard")
}
