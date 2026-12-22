package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// UserRequest stores only Intents whose origin is user_request. Catalog IDs
// are independent of the legacy movies table and of library Title IDs.
type UserRequest struct{ ent.Schema }

func (UserRequest) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("requested_by").Immutable(),
		field.String("slot_id").Immutable(),
		field.Int64("entity_id").Optional().Nillable().Immutable(),
		field.Int64("item_id").Optional().Nillable().Immutable(),
		field.Bool("include_specials").Immutable(),
		field.Int64("quota_units").NonNegative().Immutable(),
		// An authorized quota bypass (IAM-083). Its units are stored but not counted.
		field.Bool("ignore_quota").Default(false),
		// Fulfilment choices made at creation (DOM-066). NULL means that the row
		// predates them, and a season or series request then cannot be fulfilled.
		field.Enum("preset").Values("all").Optional().Nillable().Immutable(),
		field.Bool("search_on_fulfil").Optional().Nillable().Immutable(),
		field.Enum("status").Values("pending", "approved", "declined", "withdrawn"),
		field.String("decided_by").Optional().Nillable(),
		field.Time("decided_at").Optional().Nillable(),
		// Set only with a decline. Tx.DeclineUserRequest trims and validates it.
		field.String("decline_reason").Optional().Nillable(),
		field.String("withdrawn_by").Optional().Nillable(),
		field.Time("withdrawn_at").Optional().Nillable(),
		field.Time("fulfilled_at").Optional().Nillable(),
		// Set once, only when an approval has to wait to be fulfilled (DOM-068).
		// The approver was authorized for this root folder, so the fulfilment job
		// may use no other. It is an ID without a foreign key.
		field.String("fulfilment_root_id").Optional().Nillable(),
	)
}

func (UserRequest) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("requester", User.Type).Field("requested_by").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("slot", SlotDefinition.Type).Field("slot_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("item", Item.Type).Field("item_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("decider", User.Type).Field("decided_by").Unique().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("withdrawer", User.Type).Field("withdrawn_by").Unique().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.From("scope", RequestChild.Type).Ref("request"),
	}
}

func (UserRequest) Indexes() []ent.Index {
	return []ent.Index{index.Fields("requested_by", "created_at")}
}

func (UserRequest) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"request_target":      exactlyOneCatalogOwner,
		"request_units":       "quota_units >= 0",
		"request_attribution": "((decided_by IS NULL) = (decided_at IS NULL) AND (withdrawn_by IS NULL) = (withdrawn_at IS NULL) AND ((status = 'pending' AND decided_by IS NULL AND withdrawn_by IS NULL) OR (status IN ('approved','declined') AND decided_by IS NOT NULL AND withdrawn_by IS NULL) OR (status = 'withdrawn' AND withdrawn_by IS NOT NULL)))",
	})}
}

// RequestChild records the optional subset of child catalog entities.
type RequestChild struct{ ent.Schema }

func (RequestChild) Fields() []ent.Field {
	return []ent.Field{field.Int64("id"), field.Int64("request_id").Immutable(), field.Int64("entity_id").Immutable()}
}

func (RequestChild) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("request", UserRequest.Type).Field("request_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (RequestChild) Indexes() []ent.Index {
	return []ent.Index{index.Fields("request_id", "entity_id").Unique()}
}

func (RequestChild) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Annotation{Table: "request_children"}}
}
