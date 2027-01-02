package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type ServiceRequest struct{ ent.Schema }

func (ServiceRequest) Fields() []ent.Field {
	return []ent.Field{
		// 基础信息
		field.Int("tenant_id").Comment("租户ID").Positive(),
		field.Int("catalog_id").Comment("服务目录ID").Positive(),
		field.Int("ci_id").Comment("关联CI ID").Optional(),
		field.Int("requester_id").Comment("申请人ID").Positive(),
		// 提交幂等键：客户端在提交时生成，同一 (tenant, requester, request_key) 只落一行。
		// Optional+Nillable 让存量行保持 NULL；SQL UNIQUE 索引下 NULL 互不相等，
		// 因此加索引不撞历史数据，也不需要回填 migration。空串由 handler 归一为 nil。
		field.String("request_key").Comment("提交幂等键").Optional().Nillable().MaxLen(128),
		field.String("status").Comment("状态: submitted|approved|rejected|in_progress|completed|cancelled").Default("submitted"),
		field.String("title").Comment("请求标题").Optional(),
		field.Text("reason").Comment("申请原因").Optional(),

		// 表单数据
		field.JSON("form_data", map[string]any{}).Comment("表单数据").Optional(),
		field.String("cost_center").Comment("成本中心").Optional(),
		field.String("data_classification").Comment("数据分级：public|internal|confidential").Default("internal"),
		// 审批求值上下文用的可信优先级。取值口径与工单一致：
		// low | medium | high | critical | urgent。审批链步骤的 ConditionPriorities
		// 是跨聚合通用语义，服务请求若不持久化优先级，带优先级条件的必需层
		// 会被永久按「不匹配」跳过（等于绕过该层审批）。
		// 取 NOT NULL + 默认值：存量行由迁移回填为 medium，无需 nullable 语义。
		field.String("priority").
			Comment("优先级：low|medium|high|critical|urgent").
			Default("medium"),
		field.Bool("needs_public_ip").Comment("是否需要公网访问").Default(false),
		field.JSON("source_ip_whitelist", []string{}).Comment("源IP白名单").Optional(),
		field.Time("expire_at").Comment("到期时间").Optional(),
		field.Bool("compliance_ack").Comment("合规条款确认").Default(false),

		// 审批进度
		field.Int("current_level").Comment("当前审批级别").Default(1),
		field.Int("total_levels").Comment("总审批级别数").Default(1),
		field.String("current_approver").Comment("当前审批人").Optional(),
		field.Time("approved_at").Comment("审批完成时间").Optional(),
		field.String("approver_comment").Comment("审批意见").Optional(),

		// 审批历史
		field.JSON("approval_history", []map[string]interface{}{}).Comment("审批历史").Optional(),

		// 实施信息
		field.Int("processor_id").Comment("处理人ID").Optional(),
		field.Time("started_at").Comment("开始处理时间").Optional(),
		field.Time("completed_at").Comment("完成时间").Optional(),
		field.Text("completion_note").Comment("完成备注").Optional(),

		// 错误信息
		field.Text("last_error").Comment("最近一次错误信息").Optional(),
		field.Int("version").Comment("乐观锁版本").Default(1).Positive(),

		// 时间戳
		field.Time("created_at").Comment("创建时间").Default(time.Now),
		field.Time("updated_at").Comment("更新时间").Default(time.Now).UpdateDefault(time.Now),
		field.Time("deleted_at").Comment("软删除时间").Optional().Nillable(),
	}
}
func (ServiceRequest) Edges() []ent.Edge { return nil }

func (ServiceRequest) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "created_at"),
		// 提交幂等唯一键：含 tenant_id + requester_id 保证跨租户/跨申请人隔离。
		index.Fields("tenant_id", "requester_id", "request_key").Unique(),
		index.Fields("tenant_id", "requester_id", "created_at"),
		index.Fields("tenant_id", "status", "created_at"),
		index.Fields("tenant_id", "ci_id"),
		index.Fields("tenant_id", "current_level"),
	}
}
