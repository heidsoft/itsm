package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LearningJob 是一次 SkillOpt 训练任务的**控制面记录**（算法在 Python Worker 执行）。
//
// 设计要点（每一条都对应一类线上事故）：
//
//   - 幂等：同一 (tenant_id, idempotency_key) 只允许一条。重复提交（前端重试、
//     Webhook 重放）返回既有任务，而不是再烧一遍预算。
//   - 预算：token / 运行时长 / 金额三重上限。Worker 每步上报消耗，服务层在
//     超限时把任务判为 failed（而不是让 Worker 自己「差不多就停」）。
//   - 租约：Worker 用 lease_owner + lease_expires_at 抢占任务。没有租约的
//     claim 会让两个 Worker 同时跑同一任务，重复产出候选并双倍烧钱。
//   - 可取消：cancel_requested 是**协作式**取消位。服务层置位，Worker 在步边界
//     检查并退出——服务层不会去杀进程，跨机器也没有「杀进程」这回事。
//   - 可恢复：attempts/max_attempts 允许租约过期后重新入队；超过上限进入终态
//     failed，错误分类写入 error_class，供 operator 决定是否重放。
//
// 状态机（唯一所有者是本域 service）：
//
//	pending ──claim──> running ──complete──> succeeded
//	   ^                  │  └──fail──────> failed
//	   │                  └──cancel─────> cancelled
//	   └──lease expired / retry (attempts < max)──┘
type LearningJob struct {
	ent.Schema
}

// Fields of the LearningJob.
func (LearningJob) Fields() []ent.Field {
	return []ent.Field{
		field.Int("tenant_id").
			Comment("租户ID（必须 >0）").
			Positive(),
		field.Int("dataset_id").
			Comment("使用的数据集ID（同租户）").
			Positive(),
		field.Int("base_skill_version_id").
			Comment("基线技能版本ID（不可变版本的引用）").
			Positive(),
		field.String("skill_code").
			Comment("目标技能编码（冗余存一份，便于按技能检索与审计）").
			NotEmpty().
			MaxLen(100),
		field.String("status").
			Comment("状态: pending/running/succeeded/failed/cancelled").
			Default("pending").
			MaxLen(20),
		field.String("idempotency_key").
			Comment("幂等键：同一租户内唯一，重复提交返回既有任务").
			NotEmpty().
			MaxLen(128),
		field.Int("budget_max_tokens").
			Comment("Token 预算上限（0 表示使用策略默认值）").
			Default(0),
		field.Int("budget_max_runtime_seconds").
			Comment("运行时长预算上限（秒）").
			Default(0),
		field.Int("budget_max_cost_micros").
			Comment("金额预算上限（微美元，避免浮点误差）").
			Default(0),
		field.Int("consumed_tokens").
			Comment("已消耗 Token（Worker 上报累计值）").
			Default(0),
		field.Int("consumed_runtime_seconds").
			Comment("已消耗运行时长（秒）").
			Default(0),
		field.Int("consumed_cost_micros").
			Comment("已消耗金额（微美元）").
			Default(0),
		field.Int("attempts").
			Comment("已尝试次数（租约过期重入队时 +1）").
			Default(0),
		field.Int("max_attempts").
			Comment("最大尝试次数；超过即进入 failed 终态").
			Default(3),
		field.String("lease_owner").
			Comment("持有租约的 Worker 标识（空 = 无人持有）").
			Default("").
			MaxLen(200),
		field.Time("lease_expires_at").
			Comment("租约到期时间；过期后允许其他 Worker 抢占").
			Optional().
			Nillable(),
		field.JSON("config", map[string]interface{}{}).
			Comment("SkillOpt 运行参数快照（epochs/batch_size/lr/seed 等）").
			Default(map[string]interface{}{}),
		field.String("error_class").
			Comment("稳定错误分类（budget_exceeded/timeout/provider_error/...），不存原始错误全文").
			Default("").
			MaxLen(64),
		field.String("error_message").
			Comment("已净化的错误摘要（不含密钥/完整工单正文）").
			Default("").
			MaxLen(1000),
		field.Bool("cancel_requested").
			Comment("协作式取消位；Worker 在步边界检查后自行退出").
			Default(false),
		field.Time("started_at").
			Comment("首次被 claim 的时间").
			Optional().
			Nillable(),
		field.Time("finished_at").
			Comment("进入终态的时间").
			Optional().
			Nillable(),
		field.String("created_by").
			Comment("创建人标识（认证上下文）").
			Default("").
			MaxLen(100),
		field.Time("created_at").
			Comment("创建时间").
			Default(time.Now),
		field.Time("updated_at").
			Comment("更新时间").
			Default(time.Now).
			UpdateDefault(time.Now),
	}
}

// Indexes of the LearningJob.
func (LearningJob) Indexes() []ent.Index {
	return []ent.Index{
		// 幂等：重复提交不得产生第二个任务。
		index.Fields("tenant_id", "idempotency_key").Unique(),
		index.Fields("tenant_id", "status"),
		index.Fields("tenant_id", "skill_code"),
		// Worker 抢占扫描：status + lease_expires_at。
		index.Fields("status", "lease_expires_at"),
	}
}

// Edges of the LearningJob.
func (LearningJob) Edges() []ent.Edge { return nil }
