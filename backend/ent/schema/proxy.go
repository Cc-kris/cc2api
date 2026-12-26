package schema

import (
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Proxy holds the schema definition for the Proxy entity.
type Proxy struct {
	ent.Schema
}

func (Proxy) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "proxies"},
	}
}

func (Proxy) Mixin() []ent.Mixin {
	return []ent.Mixin{
		mixins.TimeMixin{},
		mixins.SoftDeleteMixin{},
	}
}

func (Proxy) Fields() []ent.Field {
	return []ent.Field{
		field.String("name").
			MaxLen(100).
			NotEmpty(),
		field.String("protocol").
			MaxLen(20).
			NotEmpty(),
		field.String("host").
			MaxLen(255).
			NotEmpty(),
		field.Int("port"),
		field.Time("expires_at").Optional().Nillable(),
		field.Enum("fallback_mode").Values("none", "proxy", "direct").Default("none"),
		field.Int64("backup_proxy_id").Optional().Nillable(),
		field.Int("expiry_warn_days").Default(7),
		field.String("username").
			MaxLen(100).
			Optional().
			Nillable(),
		field.String("password").
			MaxLen(100).
			Optional().
			Nillable(),
		field.String("status").
			MaxLen(20).
			Default("active"),
	}
}

// Edges 定义代理实体的关联关系。
func (Proxy) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("backup_proxy", Proxy.Type).
			Field("backup_proxy_id").
			Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.From("dependent_proxies", Proxy.Type).
			Ref("backup_proxy"),
		// accounts: 使用此代理的账户（反向边）
		edge.From("accounts", Account.Type).
			Ref("proxy"),
	}
}

func (Proxy) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("expires_at").StorageKey("proxies_expires_at_idx"),
		index.Fields("backup_proxy_id").StorageKey("proxies_backup_proxy_id_idx"),
		index.Fields("status"),
		index.Fields("deleted_at"),
	}
}
