package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// RequestQuota stores one configured override. A default subject is either
// "global" or a built-in role ID. User overrides use the user foreign key.
type RequestQuota struct{ ent.Schema }

func (RequestQuota) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("media_kind").Values("tv", "movie", "music", "book", "adult", "comic"),
		field.String("default_subject").Optional().Nillable().NotEmpty(),
		field.String("user_id").Optional().Nillable().NotEmpty(),
		field.Int("days").Positive(),
		field.Int64("unit_limit").NonNegative().Optional().Nillable(),
	}
}

func (RequestQuota) Edges() []ent.Edge {
	return []ent.Edge{edge.To("user", User.Type).Field("user_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade))}
}

func (RequestQuota) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("default_subject", "media_kind").Unique(),
		index.Fields("user_id", "media_kind").Unique(),
	}
}

func (RequestQuota) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"quota_subject": "((default_subject IS NULL) <> (user_id IS NULL))",
		"quota_window":  "days BETWEEN 1 AND 106751",
		"quota_limit":   "unit_limit IS NULL OR unit_limit >= 0",
		"quota_kind":    "media_kind IN ('tv','movie','music','book','adult','comic')",
		"quota_role":    "default_subject IS NULL OR default_subject IN ('global','owner','admin','manager','member','requester','viewer','service')",
	})}
}
