package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// PluginRecord 插件记录存储（host.store）：按插件、分站隔离；上限与用量由 mods/plugin 维护。
type PluginRecord struct{ ent.Schema }

func (PluginRecord) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }
func (PluginRecord) Fields() []ent.Field {
	return []ent.Field{
		field.Uint64("id"), field.String("plugin_id").MaxLen(64),
		field.Uint64("subsite_id").Default(0).Comment("本切片恒为主站 0"),
		field.String("collection").MaxLen(32), field.String("record_key").MaxLen(64),
		field.String("ref").MaxLen(64).Default(""), field.Int64("seq").Default(0),
		field.Bytes("payload").Comment("JSON，≤16 KiB"),
		field.Time("expires_at").SchemaType(mysqlTime).Optional().Nillable(),
	}
}
func (PluginRecord) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("plugin_id", "subsite_id", "collection", "record_key").Unique(),
		index.Fields("plugin_id", "subsite_id", "collection", "ref", "seq"),
		index.Fields("expires_at"),
	}
}
