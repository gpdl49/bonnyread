package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Issue is one user-reported problem with a library Title (DOM-112 to
// DOM-116). Removing the Title deletes it; a purged season or item only
// clears the narrower reference.
type Issue struct{ ent.Schema }

func (Issue) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("title_id").Immutable(),
		field.Int64("entity_id").Optional().Nillable(),
		field.Int64("item_id").Optional().Nillable(),
		field.String("slot_definition_id").Optional().Nillable(),
		field.Enum("kind").Values("video", "audio", "subtitles", "other").Immutable(),
		// 1–4000 characters, checked by the service in runes.
		field.Text("message").NotEmpty().Immutable(),
		field.Enum("status").Values("open", "resolved").Default("open"),
		field.String("reported_by").Optional().Nillable(),
		field.String("resolved_by").Optional().Nillable(),
		field.Time("resolved_at").Optional().Nillable(),
	)
}

func (Issue) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("title", Title.Type).Field("title_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("item", Item.Type).Field("item_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("reporter", User.Type).Field("reported_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("resolver", User.Type).Field("resolved_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.From("comments", IssueComment.Type).Ref("issue"),
	}
}

func (Issue) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("status", "created_at"),
		index.Fields("title_id"),
		index.Fields("reported_by", "created_at"),
	}
}

func (Issue) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"issue_resolved": "((status = 'resolved') = (resolved_at IS NOT NULL))",
	})}
}

// IssueComment is one append-only comment on an Issue (DOM-114).
type IssueComment struct{ ent.Schema }

func (IssueComment) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Int64("issue_id").Immutable(),
		field.String("author_id").Optional().Nillable(),
		// 1–4000 characters, checked by the service in runes.
		field.Text("message").NotEmpty().Immutable(),
	}
}

func (IssueComment) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("issue", Issue.Type).Field("issue_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("author", User.Type).Field("author_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (IssueComment) Indexes() []ent.Index {
	return []ent.Index{index.Fields("issue_id", "created_at")}
}
