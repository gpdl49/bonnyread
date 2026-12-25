package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Plugin is one installed plug-in version (PLT-144). An upgrade is a new row
// that stays held with pending grants while the approved version keeps
// running (PLT-146).
type Plugin struct{ ent.Schema }

func (Plugin) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("plugin_id").NotEmpty().Immutable(),
		field.String("version").NotEmpty().Immutable(),
		field.Int("abi").Positive().Immutable(),
		field.Enum("kind").Values("subtitle_provider", "indexer", "ddl_host", "notification_target", "announce_parser").Immutable(),
		field.Bytes("manifest").NotEmpty().Immutable(),
		field.String("sha256").NotEmpty().Immutable(),
		field.Bytes("wasm").NotEmpty().Immutable(),
		field.Bytes("signature").Optional().Nillable().Immutable(),
		field.String("signer_key_id").Optional().Nillable(),
		field.Enum("source").Values("builtin", "installed").Immutable(),
		// granted is the approved grant snapshot; null until approved.
		field.Bytes("granted").Optional().Nillable(),
		// pending_grants lists the changes awaiting approval.
		field.Bytes("pending_grants").Optional().Nillable(),
		field.Bool("enabled").Default(false),
		// disabled_reason is "auto" after PLT-151 auto-disable.
		field.String("disabled_reason").Optional().Nillable(),
		field.Time("disabled_at").Optional().Nillable(),
		field.String("installed_by").Default(""),
		field.Time("installed_at").Default(domainNow).Immutable(),
		field.Int("revision").Positive().Default(1),
	}
}

func (Plugin) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("signer", PluginTrustKey.Type).Field("signer_key_id").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (Plugin) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("plugin_id", "version").Unique(),
		// The registry keeps at most one enabled version per plug-in id
		// (PLT-152) inside its write transaction; expand-only migrations do
		// not allow a partial unique index.
		index.Fields("plugin_id", "enabled"),
		index.Fields("signer_key_id"),
	}
}

// PluginTrustKey is an admin-managed minisign public key (PLT-145, OPN-066).
type PluginTrustKey struct{ ent.Schema }

func (PluginTrustKey) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty(),
		// key_id is the minisign key id in hex, unique across keys.
		field.String("key_id").NotEmpty().Unique().Immutable(),
		field.String("public_key").NotEmpty().Immutable(),
		field.String("added_by").Default(""),
		field.Time("added_at").Default(domainNow).Immutable(),
	}
}

// PluginKV is the per-configuration store behind kv_* (PLT-147).
type PluginKV struct{ ent.Schema }

func (PluginKV) Fields() []ent.Field {
	return []ent.Field{
		field.String("owner_type").NotEmpty().Immutable(),
		field.String("owner_id").NotEmpty().Immutable(),
		field.String("key").NotEmpty().Immutable(),
		field.Bytes("value"),
		field.Int64("expires_at_ms").Default(0),
	}
}

func (PluginKV) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("owner_type", "owner_id", "key").Unique(),
		index.Fields("expires_at_ms"),
	}
}
