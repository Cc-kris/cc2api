package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
)

// AdminDuplicateOperation retains a committed duplicate result for idempotent recovery.
// It deliberately has no mixins, target foreign key, or TTL.
type AdminDuplicateOperation struct{ ent.Schema }

func (AdminDuplicateOperation) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "admin_duplicate_operations"}}
}

func (AdminDuplicateOperation) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").StorageKey("operation_id").MaxLen(64).Immutable(),
		field.String("resource_kind").MaxLen(40).Immutable(),
		field.String("fingerprint").MaxLen(64).Immutable(),
		field.Int64("target_id").Immutable(),
		field.Time("created_at").Default(time.Now).Immutable().
			SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
	}
}
