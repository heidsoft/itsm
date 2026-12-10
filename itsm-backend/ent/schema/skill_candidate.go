package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SkillCandidate 是 SkillOpt 产出的一条**候选技能**（带 Diff 与门禁结论）。
//
// 与 SkillVersion 的分工：候选是「待审的提案」，SkillVersion 是「已定版的
// 不可变快照」。候选只有经过评价门禁 + 人工审批后才会固化为新版本并被发布。
// 这样候选被拒绝时不会污染版本历史，版本历史也不会被候选的反复迭代搅乱。
//
// 发布门禁（缺一不可，全部在 service 层判定）：
//  1. GatePassed=true：候选在**留出验证集**上严格优于基线；
//  2. 存在 test split 的 SkillEvaluation 且 passed=true；
//  3. 审批人持有 ai:approve 权限；
//  4. 审批人 ≠ 候选创建人（两人原则，防止自产自批）；
//  5. status 必须为 accepted（rejected/proposed 不可发布）。
type SkillCandidate struct {
	ent.Schema
}

// Fields of the SkillCandidate.
func (SkillCandidate) Fields() []ent.Field {
	return []ent.Field{
		field.Int("tenant_id").
			Comment("租户ID（必须 >0）").
			Positive(),
		field.Int("job_id").
			Comment("产出该候选的训练任务ID（同租户）").
			Positive(),
		field.Int("base_version_id").
			Comment("基线技能版本ID").
			Positive(),
		field.String("skill_code").
			Comment("技能编码").
			NotEmpty().
			MaxLen(100),
		field.Text("content").
			Comment("候选技能正文（SkillOpt best_skill.md）").
			NotEmpty(),
		field.String("checksum").
			Comment("content 的 SHA-256；发布时据此校验未被篡改").
			NotEmpty().
			MaxLen(64),
		field.Text("diff").
			Comment("相对基线版本的 unified diff，供人工审阅").
			Default(""),
		field.String("status").
			Comment("状态: proposed/evaluating/accepted/rejected/published").
			Default("proposed").
			MaxLen(20),
		field.Float("baseline_score").
			Comment("基线技能在验证/测试集上的得分").
			Default(0),
		field.Float("candidate_score").
			Comment("候选技能在同一集合上的得分").
			Default(0),
		field.Float("score_delta").
			Comment("candidate_score - baseline_score").
			Default(0),
		field.Bool("gate_passed").
			Comment("是否通过留出集门禁（严格提升）").
			Default(false),
		field.String("gate_reason").
			Comment("门禁结论说明（未通过时记录原因，便于复盘）").
			Default("").
			MaxLen(1000),
		field.String("rejection_reason").
			Comment("人工/门禁拒绝原因").
			Default("").
			MaxLen(1000),
		field.String("approved_by").
			Comment("审批人标识（必须 ≠ created_by；空表示未审批）").
			Default("").
			MaxLen(100),
		field.Time("approved_at").
			Comment("审批时间").
			Optional().
			Nillable(),
		field.String("approval_note").
			Comment("审批意见").
			Default("").
			MaxLen(1000),
		field.Int("published_version_id").
			Comment("发布后固化的 SkillVersion ID（0 = 未发布）").
			Default(0),
		field.Time("published_at").
			Comment("发布时间").
			Optional().
			Nillable(),
		field.String("created_by").
			Comment("候选创建人标识").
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

// Indexes of the SkillCandidate.
func (SkillCandidate) Indexes() []ent.Index {
	return []ent.Index{
		// 同一任务对同一基线只产出一条候选：防止 Worker 重放导致候选重复。
		index.Fields("tenant_id", "job_id", "base_version_id").Unique(),
		index.Fields("tenant_id", "skill_code", "status"),
		index.Fields("tenant_id", "checksum"),
	}
}

// Edges of the SkillCandidate.
func (SkillCandidate) Edges() []ent.Edge { return nil }
