package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type SLAViolation struct{ ent.Schema }

func (SLAViolation) Fields() []ent.Field {
	return []ent.Field{
		field.Int("created_by").Comment("创建人ID").Default(0),
		field.Int("sla_definition_id").Comment("SLA定义ID").Positive(),
		field.String("ticket_type").Comment("工单类型").Default("ticket"),
		field.String("sla_name").Comment("SLA名称").Default("Default SLA"),
		field.Int("ticket_id").Comment("工单ID").Positive(),
		field.String("violation_type").Comment("违规类型").NotEmpty(),
		field.Time("violation_time").Comment("违规时间").Default(time.Now),
		field.Time("violation_occurred_at").Comment("违规发生时间").Default(time.Now),
		field.Int("expected_time").Comment("期望时间(时间戳)").Optional(),
		field.Int("actual_time").Comment("实际时间(时间戳)").Optional(),
		field.Int("overdue_minutes").Comment("超时分钟数").Default(0),
		field.String("status").Comment("状态").Default("open"),
		field.Text("description").Comment("违规描述").Optional(),
		field.String("severity").Comment("严重程度").Default("medium"),
		field.Bool("is_resolved").Comment("是否已解决").Default(false),
		field.Time("resolved_at").Comment("解决时间").Optional(),
		field.Text("resolution_notes").Comment("解决说明").Optional(),
		field.Int("tenant_id").Comment("租户ID").Positive(),
		field.Time("created_at").Comment("创建时间").Default(time.Now),
		field.Time("updated_at").Comment("更新时间").Default(time.Now).UpdateDefault(time.Now),
	}
}

// SLAViolation 是 ticket / incident / problem 三域共用的多态违约事实表：
// ticket_type + ticket_id 定位聚合根（ticket_type 缺省 "ticket"）。
//
// ticket_id 故意不声明指向 tickets(id) 的 edge/外键：它是多态聚合根 ID，
// 事件与问题违约写入的是 incidents(id) / problems(id)，挂在 tickets(id) 上的
// 必填外键会让事件/问题违约写入在 PostgreSQL 上直接违反外键约束（旧实现又把
// 约束错误当重复跳过吞掉，违约记录永不落库）。引用完整性由写入侧
// （SLAMonitorService 只写已存在且同租户的聚合根）+ ticket_type 词表保证，
// 数据库侧只保留 (tenant_id, ticket_type, ticket_id, violation_type) 未解决
// 部分唯一索引作为跨实例竞态防线（见 database.EnsureOperationalIndexes 与
// migrations/20270101_sla_violations_polymorphic_identity.sql）。
func (SLAViolation) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("sla_definition", SLADefinition.Type).
			Ref("violations").
			Field("sla_definition_id").
			Unique().
			Required().
			Comment("SLA定义"),
	}
}
