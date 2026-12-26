package schema

import (
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// CompositeModelRoute persists a public model rule within one group.
type CompositeModelRoute struct{ ent.Schema }

func (CompositeModelRoute) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "composite_model_routes"}}
}

func (CompositeModelRoute) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.TimeMixin{}, mixins.SoftDeleteMixin{}}
}

func (CompositeModelRoute) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("group_id"),
		field.String("public_model").MaxLen(200).NotEmpty(),
		field.Enum("match_type").Values("exact", "prefix").Default("exact"),
		field.String("target_platform").MaxLen(50).NotEmpty(),
		field.String("upstream_model").MaxLen(200).Default(""),
		field.Enum("endpoint").Values("any", "messages", "count_tokens", "responses", "chat_completions", "embeddings", "images", "gemini").Default("any"),
		field.Int32("priority").Default(100),
		field.Bool("enabled").Default(true),
		field.String("notes").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "text"}),
	}
}

func (CompositeModelRoute) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("group", Group.Type).
			Ref("composite_model_routes").
			Field("group_id").
			Unique().
			Required(),
	}
}

func (CompositeModelRoute) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("group_id", "endpoint", "match_type", "public_model").Unique().
			StorageKey("composite_model_routes_live_rule_idx").
			Annotations(entsql.IndexWhere("deleted_at IS NULL")),
		index.Fields("group_id", "enabled").
			StorageKey("composite_model_routes_group_enabled_idx").
			Annotations(entsql.IndexWhere("deleted_at IS NULL")),
		index.Fields("group_id", "priority", "id").
			StorageKey("composite_model_routes_group_priority_idx").
			Annotations(entsql.IndexWhere("deleted_at IS NULL")),
	}
}
