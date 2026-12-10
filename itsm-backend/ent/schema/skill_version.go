package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SkillVersion 是一条**不可变**的技能版本记录（Agent Learning Plane 批次 A）。
//
// 为什么需要它：skill_definitions 表保存的是「当前生效的元数据」（按
// (tenant_id, code) 唯一，checksum 变化即覆盖）。学习闭环需要的是相反的语义——
// 基线技能与候选技能必须能**同时存在**并可比较、可回滚，所以版本一旦写入
// 就不得修改 content / checksum。
//
// 不可变性由三层保证（缺一层都会让「可回滚」变成口号）：
//  1. 服务层不存在更新 content/checksum 的用例；repository 不暴露对应写口。
//  2. 本表唯一键 (tenant_id, skill_code, version) 让同一版本无法被二次定义。
//  3. checksum 是 content 的 SHA-256，读取时校验；不匹配即视为数据损坏。
//
// 发布（published）不是本表的写操作：发布只改变**引用关系**（LearningJob /
// SkillCandidate 的状态与审批字段），并另行写入 skill_definitions。这样历史
// 版本永远保留，回滚 = 把旧版本重新发布，而不是「改回去」。
type SkillVersion struct {
	ent.Schema
}

// Fields of the SkillVersion.
func (SkillVersion) Fields() []ent.Field {
	return []ent.Field{
		field.Int("tenant_id").
			Comment("租户ID（学习闭环不跨租户，必须 >0）").
			Positive(),
		field.String("skill_code").
			Comment("技能编码，与 skill_definitions.code 同一命名空间").
			NotEmpty().
			MaxLen(100),
		field.String("version").
			Comment("版本号，同一 (租户, 技能) 内唯一且不可复用").
			NotEmpty().
			MaxLen(64),
		field.Text("content").
			Comment("技能正文（Markdown，即 SkillOpt 的 best_skill.md）").
			NotEmpty(),
		field.String("checksum").
			Comment("content 的 SHA-256 十六进制摘要；读取时校验，防篡改").
			NotEmpty().
			MaxLen(64),
		field.String("status").
			Comment("状态: draft/candidate/approved/published/retired（仅影响引用，不改正文）").
			Default("draft").
			MaxLen(20),
		field.Int("parent_version_id").
			Comment("父版本ID（血缘；0 表示无父版本）").
			Default(0),
		field.Int("source_job_id").
			Comment("产生该版本的学习任务ID（0 表示人工创建）").
			Default(0),
		field.String("created_by").
			Comment("创建人标识（来自认证上下文，不接受请求体自报）").
			Default("").
			MaxLen(100),
		field.Time("created_at").
			Comment("创建时间").
			Default(time.Now),
	}
}

// Indexes of the SkillVersion.
func (SkillVersion) Indexes() []ent.Index {
	return []ent.Index{
		// 同一租户下同一技能的版本号不可复用——这是「版本不可变」的结构性保证。
		index.Fields("tenant_id", "skill_code", "version").Unique(),
		// 按技能查版本血缘。
		index.Fields("tenant_id", "skill_code"),
		// 按内容摘要反查（去重与审计）。
		index.Fields("checksum"),
	}
}

// Edges of the SkillVersion.
func (SkillVersion) Edges() []ent.Edge { return nil }
