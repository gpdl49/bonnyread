package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// IrcNetwork is one IRC connection (03-acquisition §14, §18). It is held
// under the platform lease irc:<id> (ACQ-138). Secret fields are never
// returned by the API.
type IrcNetwork struct{ ent.Schema }

func (IrcNetwork) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty(),
		field.String("server").NotEmpty(),
		field.Int("port").Min(1).Max(65535).Default(6697),
		field.Bool("tls").Default(true),
		// tls_pin is an optional SPKI SHA-256; verification is never
		// disabled (ARC-068).
		field.String("tls_pin").Default(""),
		field.String("pass").Sensitive().Default(""),
		field.String("nick").NotEmpty(),
		field.Enum("auth_mechanism").Values("none", "sasl", "nickserv").Default("none"),
		field.String("auth_account").Default(""),
		field.String("auth_password").Sensitive().Default(""),
		// invite_command usually carries the user's IRC key.
		field.String("invite_command").Sensitive().Default(""),
		field.String("bouncer_addr").Default(""),
		field.Bool("bot_mode").Default(false),
		field.Bool("enabled").Default(true),
		field.String("proxy_id").Optional().Nillable(),
		field.Int("version").Positive().Default(1),
		// Runtime state, written by the lease holder only (ACQ-139). It
		// does not change version.
		field.String("holder_node").Default(""),
		field.String("state").Default(""),
		field.String("state_error").Default(""),
		field.Int64("state_since_ms").Default(0),
		field.JSON("channel_states", map[string]string{}).Optional(),
	}
}

func (IrcNetwork) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("channels", IrcChannel.Type).Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

// IrcChannel binds one channel of a network to an indexer (ACQ-137).
type IrcChannel struct{ ent.Schema }

func (IrcChannel) Fields() []ent.Field {
	return []ent.Field{
		field.String("network_id").Immutable(),
		field.String("name").NotEmpty(),
		field.String("key").Sensitive().Default(""),
		field.String("indexer_id"),
		field.JSON("announcers", []string{}).Optional(),
		field.Bool("enabled").Default(true),
	}
}

func (IrcChannel) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("network", IrcNetwork.Type).Ref("channels").Field("network_id").Unique().Required().Immutable(),
		edge.From("indexer", Indexer.Type).Ref("irc_channels").Field("indexer_id").Unique().Required(),
	}
}

func (IrcChannel) Indexes() []ent.Index {
	return []ent.Index{index.Fields("network_id", "name", "indexer_id").Unique(), index.Fields("indexer_id")}
}
