package database

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/entc/load"
	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// newTenantGuardTestClient 建一个 sqlite 内存库并只注册写守卫（不装软删读
// 过滤），让断言聚焦在写路径上。
func newTenantGuardTestClient(t *testing.T, name string, strict bool) *ent.Client {
	t.Helper()
	dsn := fmt.Sprintf("file:tenant_guard_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	registerTenantWriteGuard(client, strict)
	return client
}

func tenantCtx(tenantID int) context.Context {
	return tenantctx.WithTenantID(context.Background(), tenantID)
}

func seedDepartment(t *testing.T, client *ent.Client, tenantID int, code string) *ent.Department {
	t.Helper()
	dept, err := client.Department.Create().
		SetName("部门-" + code).
		SetCode(code).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return dept
}

// TestTenantWriteGuardInjectsTenantOnCreate 锁定 Create 的自动注入：
// 不设置或显式设置 0 都必须落成上下文租户，避免 NULL/0 tenant_id 插入。
func TestTenantWriteGuardInjectsTenantOnCreate(t *testing.T) {
	client := newTenantGuardTestClient(t, "inject", false)
	ctx := tenantCtx(7)

	unset, err := client.Department.Create().SetName("未设置").SetCode("INJECT-UNSET").Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 7, unset.TenantID, "未设置 tenant_id 时必须注入上下文租户")

	explicitZero, err := client.Department.Create().
		SetName("显式零值").
		SetCode("INJECT-ZERO").
		SetTenantID(0).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 7, explicitZero.TenantID, "显式 0 必须被注入而不是落库为 0")
}

// TestTenantWriteGuardRejectsCrossTenantCreate 锁定防线的核心：跨租户插入。
func TestTenantWriteGuardRejectsCrossTenantCreate(t *testing.T) {
	client := newTenantGuardTestClient(t, "create-cross", false)

	_, err := client.Department.Create().
		SetName("越界").
		SetCode("CROSS-CREATE").
		SetTenantID(8).
		Save(tenantCtx(7))
	require.ErrorContains(t, err, "cross-tenant insert blocked")

	count, err := client.Department.Query().Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, count, "被拒绝的跨租户插入不得落库")
}

// TestTenantWriteGuardRejectsCrossTenantUpdate 锁定“把本租户行改挂到别的
// 租户”的写路径：拦截器看不到 WHERE，但必须拦住 mutation 里显式的
// tenant_id 改写。
func TestTenantWriteGuardRejectsCrossTenantUpdate(t *testing.T) {
	client := newTenantGuardTestClient(t, "update-cross", false)
	dept := seedDepartment(t, client, 7, "CROSS-UPDATE")

	_, err := client.Department.UpdateOneID(dept.ID).
		SetTenantID(8).
		SetName("被改挂").
		Save(tenantCtx(7))
	require.ErrorContains(t, err, "cross-tenant update blocked")

	got, err := client.Department.Get(context.Background(), dept.ID)
	require.NoError(t, err)
	require.Equal(t, 7, got.TenantID, "被拒绝的更新不得改变 tenant_id")
	require.Equal(t, "部门-CROSS-UPDATE", got.Name, "被拒绝的更新不得应用其他字段")

	// 同租户显式写 tenant_id 仍然允许（不是过度拦截）。
	_, err = client.Department.UpdateOneID(dept.ID).
		SetTenantID(7).
		SetName("正常改名").
		Save(tenantCtx(7))
	require.NoError(t, err)
}

// TestTenantWriteGuardRejectsTenantIDIncrement 覆盖 AddTenantID 这种“看起来
// 不是设置、实际却会改租户”的写法。
func TestTenantWriteGuardRejectsTenantIDIncrement(t *testing.T) {
	client := newTenantGuardTestClient(t, "update-add", false)
	dept := seedDepartment(t, client, 7, "ADD-TENANT")

	_, err := client.Department.UpdateOneID(dept.ID).AddTenantID(1).Save(tenantCtx(7))
	require.ErrorContains(t, err, "increments tenant_id")

	got, err := client.Department.Get(context.Background(), dept.ID)
	require.NoError(t, err)
	require.Equal(t, 7, got.TenantID)
}

// TestTenantWriteGuardRejectsClearingTenantID 覆盖 optional tenant_id 的
// “清空即变成全局行”写法。SystemConfig 的 tenant_id 是 Optional，正好能
// 生成 ClearTenantID。
func TestTenantWriteGuardRejectsClearingTenantID(t *testing.T) {
	client := newTenantGuardTestClient(t, "update-clear", false)
	cfg, err := client.SystemConfig.Create().
		SetKey("guard.clear.test").
		SetValue("v").
		SetTenantID(7).
		Save(context.Background())
	require.NoError(t, err)

	_, err = client.SystemConfig.UpdateOneID(cfg.ID).ClearTenantID().Save(tenantCtx(7))
	require.ErrorContains(t, err, "clears tenant_id")

	got, err := client.SystemConfig.Get(context.Background(), cfg.ID)
	require.NoError(t, err)
	require.Equal(t, 7, got.TenantID, "被拒绝的清空不得改变 tenant_id")
}

// TestTenantWriteGuardAllowsSystemBypass 锁定基础设施路径：显式 system bypass
// 时跨租户写入必须放行，否则迁移/种子/MSP 作业全部失效。
func TestTenantWriteGuardAllowsSystemBypass(t *testing.T) {
	client := newTenantGuardTestClient(t, "bypass", false)
	bypass := tenantctx.SystemContext(context.Background(), "tenant_write_guard_test", "unit test")

	dept, err := client.Department.Create().
		SetName("跨租户作业").
		SetCode("BYPASS-CREATE").
		SetTenantID(8).
		Save(bypass)
	require.NoError(t, err)
	require.Equal(t, 8, dept.TenantID)

	_, err = client.Department.UpdateOneID(dept.ID).SetTenantID(9).Save(bypass)
	require.NoError(t, err, "system bypass 下跨租户更新必须放行")
}

// TestTenantWriteGuardStrictModeBlocksTenantScopedWritesWithoutContext 锁定
// strict 模式：无 tenant ctx 时，带 tenant_id 的实体拒绝写入，避免
// “忘记设置上下文”继续静默通过。
func TestTenantWriteGuardStrictModeBlocksTenantScopedWritesWithoutContext(t *testing.T) {
	client := newTenantGuardTestClient(t, "strict", true)

	_, err := client.Department.Create().
		SetName("无上下文").
		SetCode("STRICT-NOCTX").
		SetTenantID(7).
		Save(context.Background())
	require.ErrorContains(t, err, "no tenant context")
	require.ErrorContains(t, err, TenantGuardStrictEnv)

	count, err := client.Department.Query().Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, count)

	// 非租户实体（tenants 表本身）不受影响，否则建租户的引导流程会被打死。
	tenant, err := client.Tenant.Create().
		SetName("引导租户").
		SetCode("STRICT-TENANT").
		SetStatus("active").
		Save(context.Background())
	require.NoError(t, err)
	require.NotZero(t, tenant.ID)

	// 显式 system bypass 仍然放行。
	bypass := tenantctx.SystemContext(context.Background(), "tenant_write_guard_test", "strict bypass")
	_, err = client.Department.Create().
		SetName("绕过").
		SetCode("STRICT-BYPASS").
		SetTenantID(7).
		Save(bypass)
	require.NoError(t, err)
}

// TestTenantWriteGuardStrictModeIsOffByDefault 锁定默认关闭：无 ctx 的后台
// 作业在未显式开启 strict 前不会被误伤（这也是 strict 必须先盘点后开启的
// 原因）。
func TestTenantWriteGuardStrictModeIsOffByDefault(t *testing.T) {
	client := newTenantGuardTestClient(t, "nonstrict", false)

	dept, err := client.Department.Create().
		SetName("后台作业").
		SetCode("NONSTRICT").
		SetTenantID(7).
		Save(context.Background())
	require.NoError(t, err)
	require.Equal(t, 7, dept.TenantID)
}

// TestTenantWriteGuardChecksEveryBulkCreateRow 锁定 CreateBulk：每一行都走
// 守卫，任一行越界必须整体失败且不落库。
func TestTenantWriteGuardChecksEveryBulkCreateRow(t *testing.T) {
	client := newTenantGuardTestClient(t, "bulk", false)
	ctx := tenantCtx(7)

	err := client.Department.CreateBulk(
		client.Department.Create().SetName("A").SetCode("BULK-A").SetTenantID(7),
		client.Department.Create().SetName("B").SetCode("BULK-B").SetTenantID(8),
	).Exec(ctx)
	require.ErrorContains(t, err, "cross-tenant insert blocked")

	count, err := client.Department.Query().Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, count, "批量插入中任一行越界时不得留下部分行")

	err = client.Department.CreateBulk(
		client.Department.Create().SetName("C").SetCode("BULK-C").SetTenantID(7),
		client.Department.Create().SetName("D").SetCode("BULK-D"),
	).Exec(ctx)
	require.NoError(t, err)

	count, err = client.Department.Query().Count(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

// TestTenantGuardStrictEnabledParsing 锁定开关解析：只接受明确真值，拼写错误
// 或 "0" 不得被当成开启。
func TestTenantGuardStrictEnabledParsing(t *testing.T) {
	cases := map[string]bool{
		"1": true, "true": true, "TRUE": true, " yes ": true, "on": true,
		"": false, "0": false, "false": false, "off": false, "ture": false,
	}
	for raw, want := range cases {
		require.Equalf(t, want, tenantGuardStrictEnabled(raw), "tenantGuardStrictEnabled(%q)", raw)
	}
}

// TestMutationTenantFieldDetectionMatchesSchema 是反射判定的漂移守卫。
//
// 拦截器靠 “mutation.TenantID()“ 方法判断 schema 是否带 tenant_id 字段。
// 一旦 ent 生成代码改变方法形态（或未来 schema 用别的字段名表达租户），这个
// 判定会静默失效，strict 模式就会对某些租户实体放行。这里用 entc 加载
// schema，把“带 tenant_id 的 schema 数量”钉到生成代码里的方法数量，并对
// 正反两类 concrete mutation 做行为断言。
func TestMutationTenantFieldDetectionMatchesSchema(t *testing.T) {
	spec, err := (&load.Config{Path: "../ent/schema"}).Load()
	require.NoError(t, err)
	require.NotEmpty(t, spec.Schemas, "schema load returned nothing; check ../ent/schema path")

	var withTenant []string
	for _, s := range spec.Schemas {
		for _, f := range s.Fields {
			if f.Name == "tenant_id" {
				withTenant = append(withTenant, s.Name)
				break
			}
		}
	}
	require.NotEmpty(t, withTenant, "no schema declares tenant_id; the probe would pass vacuously")

	body, err := os.ReadFile("../ent/mutation.go")
	require.NoError(t, err)
	generated := strings.Count(string(body), ") TenantID() (")
	require.Equalf(t, len(withTenant), generated,
		"schema 中有 %d 个 tenant_id 字段，但生成代码里有 %d 个 TenantID() mutation 方法；"+
			"反射判定会漂移，strict 模式可能漏拦截", len(withTenant), generated)

	client := newTenantGuardTestClient(t, "detect", false)
	require.True(t, mutationHasTenantField(client.Department.Create().Mutation()),
		"Department 声明了 tenant_id，判定必须为 true")
	require.True(t, mutationHasTenantField(client.SystemConfig.Create().Mutation()),
		"SystemConfig 的 tenant_id 是 Optional，也必须判定为 true")
	require.False(t, mutationHasTenantField(client.Tenant.Create().Mutation()),
		"Tenant 没有 tenant_id 字段，判定必须为 false")
	require.False(t, mutationHasTenantField(client.Message.Create().Mutation()),
		"Message 没有 tenant_id 字段，判定必须为 false")
}
