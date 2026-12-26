// Package schema 定义 Ent ORM 的数据库 schema。
package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/shopspring/decimal"
)

// UsageLog 定义使用日志实体的 schema。
//
// 使用日志记录每次 API 调用的详细信息，包括 token 使用量、成本计算等。
// 这是一个只追加的表，不支持更新和删除。
type UsageLog struct {
	ent.Schema
}

// Annotations 返回 schema 的注解配置。
func (UsageLog) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "usage_logs"},
	}
}

// Fields 定义使用日志实体的所有字段。
func (UsageLog) Fields() []ent.Field {
	return []ent.Field{
		// 关联字段
		field.Int64("user_id"),
		field.Int64("api_key_id"),
		field.Int64("account_id"),
		field.String("request_id").
			MaxLen(64).
			NotEmpty(),
		field.String("model").
			MaxLen(100).
			NotEmpty(),
		// RequestedModel stores the client-requested model name for stable display and analytics.
		// NULL means historical rows written before requested_model dual-write was introduced.
		field.String("requested_model").
			MaxLen(100).
			Optional().
			Nillable(),
		// UpstreamModel stores the actual upstream model name when model mapping
		// is applied. NULL means no mapping — the requested model was used as-is.
		field.String("upstream_model").
			MaxLen(100).
			Optional().
			Nillable(),
		field.Int64("channel_id").Optional().Nillable().Comment("渠道 ID"),
		field.String("model_mapping_chain").MaxLen(500).Optional().Nillable().Comment("模型映射链"),
		field.String("billing_tier").MaxLen(50).Optional().Nillable().Comment("计费层级标签"),
		field.String("billing_mode").MaxLen(20).Optional().Nillable().Comment("计费模式：token/per_request/image/per_second"),
		field.Int64("group_id").
			Optional().
			Nillable(),
		field.Int64("subscription_id").
			Optional().
			Nillable(),

		// Token 计数字段
		field.Int("input_tokens").
			Default(0),
		field.Int("output_tokens").
			Default(0),
		field.Int("cache_creation_tokens").
			Default(0),
		field.Int("cache_read_tokens").
			Default(0),
		field.Int("cache_creation_5m_tokens").
			Default(0),
		field.Int("cache_creation_1h_tokens").
			Default(0),
		// image_input_tokens: input_tokens 中图片部分的数量（V03-T14，迁移 226）。
		field.Int("image_input_tokens").
			Default(0),

		// 成本字段
		field.Float("input_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("output_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		// image_input_cost: 从 input_cost 中拆出的图片输入费用（V03-T14，迁移 226）。
		field.Float("image_input_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("cache_creation_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("cache_read_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("total_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("actual_cost").
			Default(0).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}),
		field.Float("rate_multiplier").
			Default(1).
			SchemaType(map[string]string{dialect.Postgres: "decimal(10,4)"}),

		// account_rate_multiplier: 账号计费倍率快照（NULL 表示按 1.0 处理）
		field.Float("account_rate_multiplier").
			Optional().
			Nillable().
			SchemaType(map[string]string{dialect.Postgres: "decimal(10,4)"}),
		// upstream_cost_multiplier: 请求选中账号时的不可变采购倍率快照。
		field.Float("upstream_cost_multiplier").
			GoType(decimal.Decimal{}).
			SchemaType(map[string]string{dialect.Postgres: "decimal(10,4)"}).
			Optional().
			Nillable(),
		field.Int64("upstream_multiplier_change_id").Optional().Nillable(),
		field.String("upstream_multiplier_source").MaxLen(30).Optional().Nillable(),
		field.Time("upstream_multiplier_effective_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Int64("account_finance_profile_id").Optional().Nillable(),
		// sales_model: 客户请求的销售模型，独立于上游映射结果。
		field.String("sales_model").
			MaxLen(100).
			Optional().
			Nillable(),
		// sales_pricing_effective_model: 本次客户扣费实际使用的价格模型。
		field.String("sales_pricing_effective_model").
			MaxLen(100).
			Optional().
			Nillable(),
		field.String("sales_pricing_legacy_source").
			MaxLen(20).
			Optional().
			Nillable(),
		field.String("sales_pricing_version").
			MaxLen(10).
			Optional().
			Nillable(),
		field.String("sales_pricing_source").
			MaxLen(30).
			Optional().
			Nillable(),
		field.String("sales_pricing_checksum").
			MaxLen(128).
			Optional().
			Nillable(),
		field.JSON("sales_pricing_snapshot", map[string]any{}).
			Optional().
			SchemaType(map[string]string{dialect.Postgres: "jsonb"}),
		field.JSON("sales_pricing_shadow_snapshot", map[string]any{}).
			Optional().
			SchemaType(map[string]string{dialect.Postgres: "jsonb"}),
		field.Float("sales_pricing_shadow_delta").
			GoType(decimal.Decimal{}).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}).
			Optional().
			Nillable(),
		field.Float("usage_list_value").
			GoType(decimal.Decimal{}).
			SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}).
			Optional().
			Nillable(),

		// 其他字段
		field.Int8("billing_type").
			Default(0),
		field.Bool("stream").
			Default(false),
		field.Int("duration_ms").
			Optional().
			Nillable(),
		field.Int("first_token_ms").
			Optional().
			Nillable(),
		field.String("user_agent").
			MaxLen(512).
			Optional().
			Nillable(),
		field.String("ip_address").
			MaxLen(45). // 支持 IPv6
			Optional().
			Nillable(),

		// 图片生成字段（仅 gemini-3-pro-image 等图片模型使用）
		field.Int("image_count").
			Default(0),
		field.String("image_size").
			MaxLen(10).
			Optional().
			Nillable(),
		field.String("image_input_size").
			MaxLen(32).
			Optional().
			Nillable(),
		field.String("image_output_size").
			MaxLen(32).
			Optional().
			Nillable(),
		field.String("image_size_source").
			MaxLen(16).
			Optional().
			Nillable(),
		field.JSON("image_size_breakdown", map[string]int{}).
			Optional().
			SchemaType(map[string]string{dialect.Postgres: "jsonb"}),
		// 视频生成字段（Seedace 等视频平台使用）
		field.Int("video_duration_seconds").
			Optional().
			Nillable().
			Comment("视频计费秒数"),
		field.Int("video_count").
			Default(0).
			Comment("视频生成数量"),
		field.String("video_resolution").
			MaxLen(10).
			Optional().
			Nillable().
			Comment("计费用视频分辨率"),
		field.String("video_task_id").
			MaxLen(128).
			Optional().
			Nillable().
			Comment("上游视频任务 ID"),
		// Cache TTL Override 标记（管理员强制替换了缓存 TTL 计费）
		field.Bool("cache_ttl_overridden").
			Default(false),
		// 长上下文阶梯计费是否生效（V10-R22，迁移 352）
		field.Bool("long_context_billing_applied").
			Default(false),

		// V03-R11 用量审计字段（迁移 230，只读审计，不参与计费）
		field.String("upstream_response_model").MaxLen(200).Optional().Nillable().Comment("上游响应声明的模型"),
		field.Bool("upstream_model_mismatch").Optional().Nillable().Comment("上游响应模型与发送模型是否不一致；NULL 表示未观测"),
		field.String("session_id").MaxLen(255).Optional().Nillable().Comment("客户端显式会话标识，不含粘性哈希"),
		field.String("requested_reasoning_effort").MaxLen(20).Optional().Nillable().Comment("映射前客户端请求的推理强度"),
		field.String("upstream_request_id").MaxLen(128).Optional().Nillable().Comment("直接上游响应头声明的请求 ID"),

		// 时间戳（只有 created_at，日志不可修改）
		field.Time("created_at").
			Default(time.Now).
			Immutable().
			SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
	}
}

// Edges 定义使用日志实体的关联关系。
func (UsageLog) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("usage_logs").
			Field("user_id").
			Required().
			Unique(),
		edge.From("api_key", APIKey.Type).
			Ref("usage_logs").
			Field("api_key_id").
			Required().
			Unique(),
		edge.From("account", Account.Type).
			Ref("usage_logs").
			Field("account_id").
			Required().
			Unique(),
		edge.From("group", Group.Type).
			Ref("usage_logs").
			Field("group_id").
			Unique(),
		edge.From("subscription", UserSubscription.Type).
			Ref("usage_logs").
			Field("subscription_id").
			Unique(),
	}
}

// Indexes 定义数据库索引，优化查询性能。
func (UsageLog) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("user_id"),
		index.Fields("api_key_id"),
		index.Fields("account_id"),
		index.Fields("group_id"),
		index.Fields("subscription_id"),
		index.Fields("created_at"),
		index.Fields("model"),
		index.Fields("requested_model"),
		index.Fields("request_id"),
		// 复合索引用于时间范围查询
		index.Fields("user_id", "created_at"),
		index.Fields("api_key_id", "created_at"),
		// 分组维度时间范围查询（线上由 SQL 迁移创建 group_id IS NOT NULL 的部分索引）
		index.Fields("group_id", "created_at"),
	}
}
