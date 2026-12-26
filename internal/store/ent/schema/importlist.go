package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// ImportList is an external list whose entries become import_list or
// watchlist intents (DOM-094 to DOM-096). Provider is validated against the
// compiled-in provider registry (DOM-006), not a database enum.
type ImportList struct{ ent.Schema }

func (ImportList) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().MaxLen(128).Unique(),
		field.String("provider").NotEmpty().Immutable(),
		field.Enum("media_kind").Values("tv", "movie", "music", "book", "adult", "comic").Immutable(),
		// Non-secret provider settings. Secrets belong in the credential store (D16).
		field.JSON("settings", map[string]any{}).Optional(),
		field.Bool("enabled").Default(true),
		field.Int("sync_interval_s").Positive().Default(86400),
		field.JSON("slot_templates", []model.ImportListSlotTemplate{}),
		field.Enum("preset").Values("all", "future", "missing", "existing", "first_group", "last_group",
			"pilot", "recent", "none", "skip").Default("all"),
		field.Bool("search_on_fulfil").Default(false),
		field.JSON("follow_policy", model.ImportListFollowPolicy{}).Optional(),
		field.Enum("approval").Values("auto", "manual").Default("auto"),
		field.Enum("retraction").Values("none", "log", "unmonitor", "remove_keep_files", "remove_delete_files").Default("none"),
		field.JSON("tags", []string{}).Optional(),
		field.Time("last_fetch_at").Optional().Nillable(),
		field.Bool("last_fetch_ok").Default(false),
		field.String("last_fetch_error").Optional().Nillable(),
		field.Int("last_fetch_entries").NonNegative().Default(0),
		// The owner of a per-user watchlist; its intents are origin watchlist.
		field.String("owner_id").Optional().Nillable(),
	)
}

func (ImportList) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("owner", User.Type).Field("owner_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (ImportList) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"import_list_interval": "sync_interval_s > 0",
	})}
}
