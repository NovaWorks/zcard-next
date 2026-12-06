package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// PluginRecordUsage 插件记录用量计数行：与记录写入在同一事务内锁定、比较并更新。
type PluginRecordUsage struct{ ent.Schema }

func (PluginRecordUsage) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }
func (PluginRecordUsage) Fields() []ent.Field {
	return []ent.Field{
		field.Uint64("id"), field.String("plugin_id").MaxLen(64),
		field.Uint64("subsite_id").Default(0),
		field.Int64("records").Default(0).NonNegative(),
		field.Int64("bytes").Default(0).NonNegative(),
	}
}
func (PluginRecordUsage) Indexes() []ent.Index {
	return []ent.Index{index.Fields("plugin_id", "subsite_id").Unique()}
}
