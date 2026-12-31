package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Intent records why a catalog node is in the library for one slot (DOM-065
// to DOM-072). Every add path writes one, and every Title has at least one
// (DOM-052).
//
// Requests are Intents with origin user_request (IAM glossary "Request"). They
// leave title_id empty: a request names its target, and removing a Title
// withdraws its requests instead of deleting them (DOM-055).
type Intent struct{ ent.Schema }

func (Intent) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("origin").Values("manual", "user_request", "import_list", "watchlist", "follow", "disk_import").Immutable(),
		field.Enum("status").Values("pending", "approved", "declined", "withdrawn"),
		// "e:<entity id>" or "i:<item id>", for uniqueness across both targets.
		field.String("target_key").NotEmpty().Immutable(),
		field.Int64("entity_id").Optional().Nillable().Immutable(),
		field.Int64("item_id").Optional().Nillable().Immutable(),
		field.String("slot_definition_id").Immutable(),
		field.Enum("preset").Values("all", "future", "missing", "existing", "first_group", "last_group",
			"pilot", "recent", "none", "skip").Optional().Nillable(),
		field.Bool("include_specials").Default(false),
		field.JSON("overrides", model.IntentOverrides{}).Optional(),
		field.Bool("search_on_fulfil").Default(false),
		field.Bool("ignore_quota").Default(false),
		field.Bool("is_auto").Default(false),
		field.Int("quota_units").NonNegative().Default(0),
		// provider:namespace:value as the list reported it (DOM-069, DOM-094).
		field.String("list_entry_ref").Optional().Nillable(),
		field.String("decline_reason").Optional().Nillable(),
		field.String("withdrawal_reason").Optional().Nillable(),
		field.Time("decided_at").Optional().Nillable(),
		field.Time("withdrawn_at").Optional().Nillable(),
		field.Time("fulfilled_at").Optional().Nillable(),
		// Null identifies requests from before availability notices. The
		// first start records whether they were already complete.
		field.Bool("availability_notified").Optional().Nillable(),
		field.Int64("title_id").Optional().Nillable(),
		field.String("requested_by").Optional().Nillable(),
		field.String("decided_by").Optional().Nillable(),
		// Who withdrew the intent; a list retraction leaves it empty.
		field.String("withdrawn_by").Optional().Nillable(),
		// The root folder that approval chose for a request whose fulfilment
		// waits for the durable job (DOM-068).
		field.String("fulfilment_root_id").Optional().Nillable(),
		field.Int64("import_list_id").Optional().Nillable(),
		field.Int64("follow_id").Optional().Nillable(),
	)
}

func (Intent) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("target_entity", Entity.Type).Field("entity_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("target_item", Item.Type).Field("item_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		// Removing a Title deletes its non-request intents (DOM-055).
		edge.To("title", Title.Type).Field("title_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("requester", User.Type).Field("requested_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("decider", User.Type).Field("decided_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("withdrawer", User.Type).Field("withdrawn_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("import_list", ImportList.Type).Field("import_list_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("follow", Follow.Type).Field("follow_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.From("scope", IntentScope.Type).Ref("intent"),
	}
}

func (Intent) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("target_key", "slot_definition_id", "status"),
		index.Fields("title_id", "status"),
		index.Fields("requested_by", "origin", "created_at"),
		index.Fields("import_list_id", "target_key", "slot_definition_id").Unique().
			Annotations(entsql.IndexWhere("import_list_id IS NOT NULL")),
	}
}

func (Intent) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"intent_target":       exactlyOneCatalogOwner,
		"intent_list_entry":   "(origin NOT IN ('import_list','watchlist') OR list_entry_ref IS NOT NULL)",
		"intent_fulfilled":    "(fulfilled_at IS NULL OR status IN ('approved','withdrawn'))",
		"intent_decline":      "(decline_reason IS NULL OR status = 'declined')",
		"intent_quota_units":  "quota_units >= 0",
		"intent_withdrawn_at": "((status = 'withdrawn') = (withdrawn_at IS NOT NULL))",
	})}
}

// IntentScope is one requested child entity of an intent, such as a season.
// No rows means the whole target (DOM-066).
type IntentScope struct{ ent.Schema }

func (IntentScope) Fields() []ent.Field {
	return []ent.Field{field.Int64("id"), field.Int64("intent_id").Immutable(), field.Int64("entity_id").Immutable()}
}

func (IntentScope) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("intent", Intent.Type).Field("intent_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (IntentScope) Indexes() []ent.Index {
	return []ent.Index{index.Fields("intent_id", "entity_id").Unique()}
}

func (IntentScope) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Annotation{Table: "intent_scope_entities"}}
}
