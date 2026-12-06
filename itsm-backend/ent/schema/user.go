package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"itsm-backend/migration/pii"
)

// User holds the schema definition for the User entity.
type User struct {
	ent.Schema
}

// Fields of the User.
func (User) Fields() []ent.Field {
	return []ent.Field{
		field.String("username").
			Comment("用户名").
			NotEmpty(),
		field.String("email").
			Comment("邮箱").
			// 唯一性只约束「未删除行」：软删（deleted_at）后邮箱应可被重新注册，
			// 但两个活跃账号仍不得共用邮箱。Ent v0.14.6 无法在 schema 中表达
			// partial unique，因此这里刻意不写 Unique()，由版本化迁移
			// migrations/20261206_users_email_active_unique.sql 建
			// users_email_active_unique ON users(email) WHERE deleted_at IS NULL。
			// 不要改回字段级 Unique()：那会让 ent 自动建表重新加回全局唯一键，
			// 使墓碑账号永久占住邮箱。
			NotEmpty().
			Annotations(pii.New(pii.StrategyEmail)),
		field.String("name").
			Comment("姓名").
			NotEmpty().
			Annotations(pii.New(pii.StrategyName)),
		field.Enum("role").
			Comment("主角色（词表单一源=domain/role；封闭词表，退役值不得再出现）").
			Values("super_admin", "admin", "sysadmin", "security_admin", "audit_admin", "it_admin", "manager", "agent", "technician", "end_user").
			Default("end_user"),
		field.String("department").
			Comment("部门").
			Optional(),
		field.Int("department_id").
			Comment("部门ID").
			Optional(),
		field.String("phone").
			Comment("电话").
			Optional().
			Annotations(pii.New(pii.StrategyPhone)),
		field.String("feishu_open_id").
			Comment("飞书用户OpenID").
			Optional().
			Unique(),
		field.String("password_hash").
			Comment("密码哈希").
			NotEmpty().
			Annotations(pii.New(pii.StrategyAPIKey)),
		field.Bool("active").
			Comment("是否激活").
			Default(true),
		// 软删标记：users 域「删除/停用语义分离」（2026-10-29）。此前
		// DeleteUser 与 ChangeUserStatus(false) 都只写 active=false，账号在管理
		// 列表里以「已停用」出现、且可被 toggle 重新启用——无法区分「管理员
		// 明确删除」与「临时停用」。加字段后：删除 = active=false + deleted_at
		// （读路径经 RegisterSoftDeleteInterceptors 屏蔽）；停用语义不变。
		// 存量 active=false 行一律不回填（分不清历史上是删除还是停用，
		// 继续按停用对待）。
		field.Time("deleted_at").
			Comment("删除时间").
			Optional().
			Nillable(),
		field.Int("tenant_id").
			Comment("租户ID").
			Positive(),
		field.Time("created_at").
			Comment("创建时间").
			Default(time.Now),
		field.Time("updated_at").
			Comment("更新时间").
			Default(time.Now).
			UpdateDefault(time.Now),
		field.Enum("msp_role").
			Comment("MSP角色: provider_admin=MSP管理员, provider_agent=MSP客服, customer_user=客户用户").
			Values("provider_admin", "provider_agent", "customer_user").
			Optional(),
		field.Int("assigned_by_msp_id").
			Comment("MSP分配人ID").
			Optional(),
		field.Bool("is_bootstrap_admin").
			Comment("是否通过bootstrap token创建").
			Default(false),
	}
}

// Edges of the User.
func (User) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("department_ref", Department.Type).
			Ref("users").
			Field("department_id").
			Unique(),
		edge.From("tenant", Tenant.Type).
			Ref("users").
			Field("tenant_id").
			Required().
			Unique(),
		edge.To("tickets", Ticket.Type).
			Comment("用户提交的工单"),
		edge.To("assigned_tickets", Ticket.Type).
			Comment("分配给用户的工单"),
		edge.To("ticket_comments", TicketComment.Type).
			Comment("工单评论"),
		edge.To("problem_comments", ProblemComment.Type).
			Comment("问题评论"),
		edge.To("ticket_attachments", TicketAttachment.Type).
			Comment("工单附件"),
		edge.To("ticket_notifications", TicketNotification.Type).
			Comment("工单通知"),
		edge.To("notification_preferences", NotificationPreference.Type).
			Comment("通知偏好"),
		edge.To("roles", Role.Type).
			Comment("用户角色"),
		edge.To("version_changelogs", ProcessVersionChangelog.Type).
			Comment("版本变更日志"),
		edge.To("groups", Group.Type).
			Comment("用户所属组"),
		edge.To("msp_allocations", MSPAllocation.Type).
			Comment("MSP用户分配"),
		edge.To("article_sessions", KnowledgeArticleSession.Type).
			Comment("文章协作会话"),
		edge.To("article_participations", KnowledgeArticleParticipant.Type).
			Comment("文章协作参与"),
		edge.To("pir_reviews", ChangePIR.Type).
			Comment("PIR审查记录"),
		edge.To("tool_invocations", ToolInvocation.Type).
			Comment("AI 工具调用记录"),
		edge.To("on_call_shifts", OnCallShift.Type).
			Comment("用户值班班次"),
	}
}

// Indexes 把用户名唯一性从全局放宽为「按租户组合唯一」。
// 管理员用户名在每个租户都要求叫 admin，全局唯一会让第二个租户永远开不出管理员；
// email 仍保持全局唯一，因为找回密码按 email 单独定位账号（见 handlers/auth）。
func (User) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "username").Unique(),
	}
}
