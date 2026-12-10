package database

import (
	"context"
	"reflect"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/application"
	"itsm-backend/ent/change"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/department"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/knowledgearticle"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/systemconfig"
	"itsm-backend/ent/team"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/user"
)

// softDeleteFilters 是软删读过滤的唯一实体清单。
//
// key 为 ent 生成的具体 Query 指针类型；值负责给该 Query 追加默认过滤。
// 新增带 deleted_at 字段的实体时必须在这里登记，
// database/softdelete_test.go 会对照 ent/schema 强制校验；漏登记会让读路径
// 静默返回墓碑行，正是本次收敛要根除的缺陷类型。
//
// CI 没有 deleted_at 列，退役语义是 lifecycle_status = scrapped，因此单独
// 处理，并支持 WithIncludeRetiredCIs 显式放开（仅内部治理查询使用）。
//
// 说明：这里只做 Query 端「读透明」，不把 Delete 语义从物理删改成软删。
// 需要读取墓碑的场景（回收站、管理员巡检）必须使用未注册本拦截器的 client
// 或原生 SQL；在已注册的 client 上追加 DeletedAtNotNil() 会与默认的
// DeletedAtIsNil() 冲突，得到空集，并不是「覆盖」。
var softDeleteFilters = map[reflect.Type]func(context.Context, ent.Query){
	reflect.TypeOf((*ent.TicketQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.TicketQuery).Where(ticket.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.IncidentQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.IncidentQuery).Where(incident.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.ProblemQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.ProblemQuery).Where(problem.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.ServiceRequestQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.ServiceRequestQuery).Where(servicerequest.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.ChangeQuery)(nil)): func(_ context.Context, q ent.Query) {
		// change 是最后一个补齐软删字段的业务实体：此前物理删会让 PIR /
		// 评审成员 / 回滚步骤 / 审批链成为孤儿，且已用编号可被复用。
		q.(*ent.ChangeQuery).Where(change.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.UserQuery)(nil)): func(_ context.Context, q ent.Query) {
		// users 软删（2026-10-29）：DELETE /api/v1/users/:id 写 deleted_at，
		// 与「停用」（active=false，仍可见可启用）语义分离。登录查询同样
		// 经此过滤——被删用户以任何凭据都查不到，不只是登不进。
		q.(*ent.UserQuery).Where(user.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.ApplicationQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.ApplicationQuery).Where(application.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.DepartmentQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.DepartmentQuery).Where(department.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.KnowledgeArticleQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.KnowledgeArticleQuery).Where(knowledgearticle.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.SystemConfigQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.SystemConfigQuery).Where(systemconfig.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.TeamQuery)(nil)): func(_ context.Context, q ent.Query) {
		q.(*ent.TeamQuery).Where(team.DeletedAtIsNil())
	},
	reflect.TypeOf((*ent.ConfigurationItemQuery)(nil)): func(ctx context.Context, q ent.Query) {
		// CI 无 deleted_at 列，退役语义为 lifecycle_status = scrapped。
		if include, _ := ctx.Value(includeRetiredCIsKey{}).(bool); include {
			return
		}
		q.(*ent.ConfigurationItemQuery).Where(
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		)
	},
}

// registerSoftDeleteFilter 为登记过的实体附加读透明过滤。
//
// 所有 Query（List / Get / First / Only）与 Count 都会经过这里，因此
// 列表、详情、WithXxx 关联查询和分页总数使用同一套墓碑过滤口径。
func registerSoftDeleteFilter(client *ent.Client) {
	client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			if apply, ok := softDeleteFilters[reflect.TypeOf(query)]; ok {
				apply(ctx, query)
			}
			return next.Query(ctx, query)
		})
	}))
}

// RegisterSoftDeleteInterceptors 只注册软删读过滤（不含租户写守卫）。
//
// web 运行时由 internal/bootstrap/app.go 显式调用一次；写守卫由
// database.RegisterTenantWriteGuard 在连接层安装。不要把它塞回连接层，
// 否则 init/seed/provision_tenant 会看不到自己写过的墓碑行。
func RegisterSoftDeleteInterceptors(client *ent.Client) {
	registerSoftDeleteFilter(client)
}

type includeRetiredCIsKey struct{}

// WithIncludeRetiredCIs is an internal governance query opt-in. It only skips
// the CI retirement filter; tenant predicates and database RLS remain active.
// No HTTP header, query parameter or body is mapped to this private typed key.
func WithIncludeRetiredCIs(ctx context.Context) context.Context {
	return context.WithValue(ctx, includeRetiredCIsKey{}, true)
}
