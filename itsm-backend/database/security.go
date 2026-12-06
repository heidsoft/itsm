package database

// security.go：全局数据安全拦截器
//
// 目标：从根上消除“写路径漏点”类缺陷，提供三层防护：
//
//  1. 软删除读透明（SoftDelete）：所有带 deleted_at 字段的实体，读路径
//     默认附加 DeletedAtIsNil()，避免软删除记录出现在列表/详情/关联查询/
//     计数中。实体清单在 database/softdelete.go 单点维护，覆盖全部
//     11 个带 deleted_at 的实体 + CI 的 scrapped 语义。
//
//  2. 写路径租户守卫（TenantWriteGuard）：Create/Update 变更若显式触碰
//     tenant_id 字段，则校验其与上下文租户一致——Create 缺失时自动注入，
//     不一致或试图清空/自增时 fail-closed 拒绝。覆盖“跨租户插入”和
//     “把本租户行改挂到别的租户”两类最高风险写路径漏点。
//
//     **边界（必须承认）**：ent.Mutation 接口不暴露 Where()，拦截器看不到
//     Update/Delete 的谓词，因此它无法判断“这次更新是否只作用于本租户行”。
//     拦截器只保证“不会显式把 tenant_id 写成别的租户”，真正的行级隔离仍
//     依赖业务层 TenantIDEQ 与数据库 RLS（enforce 仍默认关闭）。
//
//  3. RLS enforce 全路径接线见 database/rls/driver.go：Exec/Query 在 enforce
//     模式下包裹进带 SET LOCAL app.current_tenant 的事务，使非事务（autocommit）
//     查询也能被 RLS 策略正确隔离。
//
// 设计约束：
//   - 守卫仅对“上下文带租户且非系统绕过”的请求生效；SystemBypass / 无租户
//     上下文（迁移、种子、跨租户 MSP 作业）一律放行，避免误伤基础设施代码。
//   - 读路径不强制附加应用层租户过滤：当 RLS 处于 enforce 模式时由数据库
//     策略负责读隔离；当前默认 off，业务层手工 TenantIDEQ 仍是主机制。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/internal/datascope"
)

// TenantGuardStrictEnv 是 strict 模式开关的环境变量名。
//
// 默认关闭：仓库里仍有未显式设置 tenant ctx 的后台作业，直接开启会让它们
// 全部写入失败。开启前必须先盘点（见 docs/engineering/
// p0-tenant-isolation-hardening-plan.md P0-2）并确认每个 worker 要么用
// tenantctx.WithTenantID，要么显式 tenantctx.SystemContext。
const TenantGuardStrictEnv = "TENANT_GUARD_STRICT"

// tenantGuardStrictEnabled 解析 strict 开关。只接受明确的真值，其余一律关闭，
// 避免 "0" / "false" / 拼写错误被误判为开启。
func tenantGuardStrictEnabled(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RegisterTenantWriteGuard 注册写路径租户守卫（fail-closed）。
//
// 它只负责写路径：软删读过滤不在这里隐式注册。两者拆开的目的是让
// 「谁能读到墓碑」成为调用方的显式决定：
//   - web 运行时（internal/bootstrap/app.go）额外调用
//     database.RegisterSoftDeleteInterceptors；
//   - init / seed / provision_tenant / migrate 只装写守卫，保持全量可见。
//
// 历史缺陷：这两个语义曾合并在 RegisterSecurityInterceptors 里，而
// database/softdelete.go 又维护了第二份实体清单，导致 User/Change 只在其中
// 一份清单生效，web 入口还重复注册了一次。
//
// 调用方：database.go 的 InitDatabase / InitDatabaseWithRLS（写守卫），
// pkg/seeder 的初始化客户端（写守卫，不装读过滤）。
//
// 规则（仅当上下文携带租户且非系统绕过时生效）：
//   - Create：实体含 tenant_id 字段且未设置（0/NULL）→ 自动注入上下文租户，
//     杜绝 NULL tenant_id 插入；已设置但与上下文不符 → 拒绝。
//   - Update/UpdateOne：显式把 tenant_id 改成别的租户、清空 tenant_id、或
//     对 tenant_id 做增量（AddTenantID）→ 拒绝。
//   - Delete/DeleteOne：mutation 不携带字段，拦截器无从校验谓词；行级隔离
//     由业务层 TenantIDEQ 与 RLS 负责。
//   - 系统绕过 / 无租户上下文 → 放行（迁移、种子、MSP 跨租户作业）。
//     无租户上下文时，若 TENANT_GUARD_STRICT=1，则对带 tenant_id 字段的实体
//     拒绝写入，把“忘记设置租户上下文”从静默放行变成显式失败。
func RegisterTenantWriteGuard(client *ent.Client) {
	registerTenantWriteGuard(client, tenantGuardStrictEnabled(os.Getenv(TenantGuardStrictEnv)))
}

// registerTenantWriteGuard 是 strict 可注入的注册入口，供回归测试直接构造
// 两种模式；生产只通过 RegisterTenantWriteGuard 读取环境变量。
func registerTenantWriteGuard(client *ent.Client, strict bool) {
	client.Use(ent.Hook(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if tenantctx.IsSystemBypass(ctx) {
				return next.Mutate(ctx, m)
			}
			tid, ok := tenantctx.TenantID(ctx)
			if !ok {
				if strict && mutationHasTenantField(m) {
					return nil, fmt.Errorf(
						"tenant guard: %s %s blocked: no tenant context and %s=1 (strict mode); "+
							"use tenantctx.WithTenantID on request paths or tenantctx.SystemContext for cross-tenant jobs",
						m.Op(), m.Type(), TenantGuardStrictEnv,
					)
				}
				// 无租户上下文且非 strict：依赖调用方自行保证（如基础设施作业）。
				return next.Mutate(ctx, m)
			}

			switch {
			case m.Op().Is(ent.OpCreate):
				if err := guardCreateTenantField(m, tid); err != nil {
					return nil, err
				}
			case m.Op().Is(ent.OpUpdate), m.Op().Is(ent.OpUpdateOne):
				if err := guardUpdateTenantField(m, tid); err != nil {
					return nil, err
				}
			}
			return next.Mutate(ctx, m)
		})
	}))
}

// guardCreateTenantField 处理 Create 变更上的 tenant_id：
//   - 实体没有 tenant_id 字段 → 跳过；
//   - 实体有 tenant_id 但未设置 → 注入上下文租户（required 字段否则会直接
//     报 missing required field；optional 字段在租户上下文里也不该落成全局行）；
//   - 设置为 0 → 注入上下文租户；
//   - 与上下文不一致 → 拒绝。
func guardCreateTenantField(m ent.Mutation, tid int) error {
	v, hasField := m.Field("tenant_id")
	if !hasField {
		if !mutationHasTenantField(m) {
			return nil
		}
		if err := m.SetField("tenant_id", tid); err != nil {
			return fmt.Errorf("tenant guard: inject tenant_id: %w", err)
		}
		return nil
	}
	tv, ok := tenantIDValue(v)
	if !ok {
		// 旧实现只识别 int/int64，其他类型会静默放行；这里改为 fail-closed。
		return fmt.Errorf("tenant guard: create %s with unsupported tenant_id type %T", m.Type(), v)
	}
	if tv == 0 {
		if err := m.SetField("tenant_id", tid); err != nil {
			return fmt.Errorf("tenant guard: inject tenant_id: %w", err)
		}
		return nil
	}
	if tv != tid {
		return fmt.Errorf(
			"tenant guard: create %s with tenant_id=%d but request tenant=%d (cross-tenant insert blocked)",
			m.Type(), tv, tid,
		)
	}
	return nil
}

// guardUpdateTenantField 拒绝“把本租户行改挂到别的租户”的三类写法：
// 显式设置成别的租户、清空 tenant_id、对 tenant_id 做增量。
//
// 注意：它不校验 WHERE 谓词（ent.Mutation 不暴露），只校验 mutation 自身
// 显式触碰的 tenant_id。
func guardUpdateTenantField(m ent.Mutation, tid int) error {
	if m.FieldCleared("tenant_id") {
		return fmt.Errorf(
			"tenant guard: update %s clears tenant_id in tenant=%d context (cross-tenant/global move blocked)",
			m.Type(), tid,
		)
	}
	if v, hasField := m.Field("tenant_id"); hasField {
		tv, ok := tenantIDValue(v)
		if !ok {
			return fmt.Errorf("tenant guard: update %s with unsupported tenant_id type %T", m.Type(), v)
		}
		if tv != tid {
			return fmt.Errorf(
				"tenant guard: update %s sets tenant_id=%d but request tenant=%d (cross-tenant update blocked)",
				m.Type(), tv, tid,
			)
		}
	}
	if d, hasAdd := m.AddedField("tenant_id"); hasAdd {
		dv, ok := tenantIDValue(d)
		if !ok {
			return fmt.Errorf("tenant guard: update %s with unsupported tenant_id delta type %T", m.Type(), d)
		}
		if dv != 0 {
			return fmt.Errorf(
				"tenant guard: update %s increments tenant_id by %d in tenant=%d context (tenant_id must be immutable)",
				m.Type(), dv, tid,
			)
		}
	}
	return nil
}

// tenantIDValue 归一化 ent.Value 中的租户 ID。
//
// ent 的 SetField 会按字段类型做严格断言，当前 schema 的 tenant_id 只有
// int 一种；这里仍覆盖 int32/int64/uint*/json.Number/字符串，是为了让任何
// 未来新增的整型宽度或自定义字段不会因为“类型不在白名单”被静默放行。
func tenantIDValue(v ent.Value) (int, bool) {
	switch tv := v.(type) {
	case int:
		return tv, true
	case int32:
		return int(tv), true
	case int64:
		return int(tv), true
	case uint:
		return int(tv), true
	case uint32:
		return int(tv), true
	case uint64:
		return int(tv), true
	case json.Number:
		n, err := strconv.ParseInt(tv.String(), 10, 64)
		if err != nil {
			return 0, false
		}
		return int(n), true
	case string:
		n, err := strconv.ParseInt(tv, 10, 64)
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// mutationHasTenantField 报告 concrete mutation 是否对应带 tenant_id 的 schema。
//
// ent.Mutation 接口没有 schema 内省能力，但生成代码为每个 tenant_id 字段
// 都生成了 “TenantID() (r int, exists bool)“ 方法；非租户实体（Tenant /
// Message / PromptTemplate 等）没有该方法。database/security_test.go 用
// entc 加载 schema 校验这条映射与 132 个带 tenant_id 的 schema 一致。
//
// 结果按 concrete 类型缓存：reflect 只在每个类型第一次出现时执行。
func mutationHasTenantField(m ent.Mutation) bool {
	t := reflect.TypeOf(m)
	if t == nil {
		return false
	}
	if cached, ok := tenantFieldPresence.Load(t); ok {
		return cached.(bool)
	}
	_, has := t.MethodByName("TenantID")
	tenantFieldPresence.Store(t, has)
	return has
}

var tenantFieldPresence sync.Map

// ciReadScopeKey distinguishes explicit business reads from trusted internal reads.
type ciReadScopeKey struct{}

// WithCIReadScope opts an authenticated business read into CI row filtering.
// Merely carrying an actor (e.g. in a background job) does not enable it.
func WithCIReadScope(ctx context.Context, actor datascope.Actor) context.Context {
	return context.WithValue(ctx, ciReadScopeKey{}, actor)
}

// CIReadScopeFromContext returns only an explicitly configured CI read scope.
func CIReadScopeFromContext(ctx context.Context) (datascope.Actor, bool) {
	actor, ok := ctx.Value(ciReadScopeKey{}).(datascope.Actor)
	return actor, ok
}
