package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LearningDataset 是一个**租户隔离、版本化、已做泄漏校验**的训练数据集。
//
// 为什么不在运行时直接读文件：SkillOpt 的 train/val/test 三份切分必须可复现、
// 可审计。把切分指纹（每份的 item 摘要）落在库里，才能回答「这次训练用的是
// 哪批数据、三份有没有重叠」——只靠文件系统无法证明，也无法在事后追溯。
//
// 泄漏校验不是可选项：Train/Val/Test 只要有交集，验证集就不再是留出集，
// 候选技能的「提升」就是记忆而非泛化。因此 SplitManifest 保存的是
// split -> item 指纹列表，LeakageChecked 只有在校验通过后才为 true，
// 服务层拒绝为未通过校验的数据集创建训练任务。
type LearningDataset struct {
	ent.Schema
}

// Fields of the LearningDataset.
func (LearningDataset) Fields() []ent.Field {
	return []ent.Field{
		field.Int("tenant_id").
			Comment("租户ID（必须 >0；学习数据不得跨租户共享）").
			Positive(),
		field.String("name").
			Comment("数据集名称").
			NotEmpty().
			MaxLen(200),
		field.String("version").
			Comment("数据集版本（同名不同版本可共存）").
			NotEmpty().
			MaxLen(64),
		field.String("task_type").
			Comment("任务类型: ticket_classification / email_intake / ...").
			Default("ticket_classification").
			MaxLen(64),
		field.String("source").
			Comment("来源: cloudmesh_ticket / upload / synthetic").
			Default("cloudmesh_ticket").
			MaxLen(64),
		field.Int("train_count").
			Comment("训练集条数").
			Default(0),
		field.Int("val_count").
			Comment("验证集条数（留出，用于 gate）").
			Default(0),
		field.Int("test_count").
			Comment("测试集条数（留出，只在最终对比使用）").
			Default(0),
		field.JSON("split_manifest", map[string][]string{}).
			Comment("split -> item 指纹列表，用于复现与泄漏审计").
			Default(map[string][]string{}),
		field.String("content_checksum").
			Comment("全量 item 指纹排序后的 SHA-256，标识数据集内容").
			NotEmpty().
			MaxLen(64),
		field.Bool("leakage_checked").
			Comment("是否通过 train/val/test 互斥校验；false 时禁止创建训练任务").
			Default(false),
		field.String("leakage_report").
			Comment("泄漏校验结论（通过/交集明细），供审计与排障").
			Default("").
			MaxLen(1000),
		field.String("status").
			Comment("状态: draft/ready/archived").
			Default("draft").
			MaxLen(20),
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

// Indexes of the LearningDataset.
func (LearningDataset) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "name", "version").Unique(),
		index.Fields("tenant_id", "status"),
	}
}

// Edges of the LearningDataset.
func (LearningDataset) Edges() []ent.Edge { return nil }
