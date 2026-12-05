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
//  2. 写路径租户守卫（TenantWriteGuard）：每次 Create 变更，若实体带
//     tenant_id 字段则校验并强制与上下文租户一致——缺失时自动注入，不一致
//     时 fail-closed 拒绝。覆盖“跨租户插入”这一最高风险写路径漏点。
//     Update/DeleteOne 的租户校验由业务层 TenantIDEQ 兜底。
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
	"fmt"

	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/internal/datascope"
)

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
//   - Create 变更：实体含 tenant_id 字段时，
//   - 未设置（0）→ 自动注入上下文租户，杜绝 NULL tenant_id 插入；
//   - 已设置但与上下文租户不符 → 拒绝，杜绝跨租户写入。
//   - 系统绕过 / 无租户上下文 → 放行（迁移、种子、MSP 跨租户作业）。
func RegisterTenantWriteGuard(client *ent.Client) {
	client.Use(ent.Hook(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if tenantctx.IsSystemBypass(ctx) {
				return next.Mutate(ctx, m)
			}
			tid, ok := tenantctx.TenantID(ctx)
			if !ok {
				// 无租户上下文：依赖调用方自行保证（如基础设施作业）。
				return next.Mutate(ctx, m)
			}

			if m.Op().Is(ent.OpCreate) {
				v, hasField := m.Field("tenant_id")
				if !hasField {
					// 该实体无 tenant_id 字段，跳过。
					return next.Mutate(ctx, m)
				}
				switch tv := v.(type) {
				case int:
					if tv != 0 && tv != tid {
						return nil, fmt.Errorf(
							"tenant guard: create %s with tenant_id=%d but request tenant=%d (cross-tenant insert blocked)",
							m.Type(), tv, tid,
						)
					}
					if tv == 0 {
						if err := m.SetField("tenant_id", tid); err != nil {
							return nil, fmt.Errorf("tenant guard: inject tenant_id: %w", err)
						}
					}
				case int64:
					if tv != 0 && int(tv) != tid {
						return nil, fmt.Errorf(
							"tenant guard: create %s with tenant_id=%d but request tenant=%d (cross-tenant insert blocked)",
							m.Type(), tv, tid,
						)
					}
					if tv == 0 {
						if err := m.SetField("tenant_id", tid); err != nil {
							return nil, fmt.Errorf("tenant guard: inject tenant_id: %w", err)
						}
					}
				}
			}
			return next.Mutate(ctx, m)
		})
	}))
}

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
