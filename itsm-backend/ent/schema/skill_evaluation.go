package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SkillEvaluation 是一次**基线 vs 候选**的独立评价结果。
//
// 为什么要独立成表而不是把分数塞进 SkillCandidate：同一候选需要在 train /
// val / test 三个 split 上分别评价，而门禁只认 val（选择）与 test（最终对比）。
// 把三份结果摊在同一行会丢掉「哪份 split 上提升了多少」这个关键区分，也会让
// 「测试集被反复用于调参」这种数据泄漏无法从数据里看出来。
//
// EvaluatorVersion 记录评价器版本：评价口径（例如分类 F1 的宏/微平均）变了，
// 旧分数就不再可比。没有这一列，跨版本对比会得出错误结论。
type SkillEvaluation struct {
	ent.Schema
}

// Fields of the SkillEvaluation.
func (SkillEvaluation) Fields() []ent.Field {
	return []ent.Field{
		field.Int("tenant_id").
			Comment("租户ID（必须 >0）").
			Positive(),
		field.Int("candidate_id").
			Comment("被评价的候选ID（同租户）").
			Positive(),
		field.Int("job_id").
			Comment("产出候选的训练任务ID（便于按任务汇总成本）").
			Positive(),
		field.String("split").
			Comment("评价集: train/val/test（门禁只认 val 与 test）").
			NotEmpty().
			MaxLen(16),
		field.Int("sample_count").
			Comment("本 split 的样本数").
			Default(0),
		field.Float("baseline_score").
			Comment("基线技能得分").
			Default(0),
		field.Float("candidate_score").
			Comment("候选技能得分").
			Default(0),
		field.Float("score_delta").
			Comment("candidate_score - baseline_score").
			Default(0),
		field.JSON("metrics", map[string]float64{}).
			Comment("细分指标（accuracy/macro_f1/per_class_f1 等）"),
		field.Bool("passed").
			Comment("本 split 是否通过（test split 的 passed 是发布前置条件）"),
		field.Int("token_cost").
			Comment("本次评价消耗的 Token（成本归集）"),
		field.Int("runtime_ms").
			Comment("本次评价耗时（毫秒）"),
		field.String("evaluator_version").
			Comment("评价器版本；口径变化时旧分数不可直接比较").
			Default("ticket-evaluator-v1").
			MaxLen(64),
		field.String("detail").
			Comment("评价结论/失败样本摘要（已净化）").
			Default("").
			MaxLen(2000),
		field.Time("created_at").
			Comment("创建时间").
			Default(time.Now),
	}
}

// Indexes of the SkillEvaluation.
func (SkillEvaluation) Indexes() []ent.Index {
	return []ent.Index{
		// 同一候选在同一 split 上只保留一条正式评价：重复上报以最后一次为准
		// 会掩盖「反复评测直到通过」的选择性偏差，因此结构上禁止重复。
		index.Fields("tenant_id", "candidate_id", "split").Unique(),
		index.Fields("tenant_id", "job_id"),
	}
}

// Edges of the SkillEvaluation.
func (SkillEvaluation) Edges() []ent.Edge { return nil }
