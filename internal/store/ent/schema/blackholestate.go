package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/downloads/blackhole"
)

// BlackholeState exists only after an explicit submit intent. Local filesystem
// identities are meaningful exclusively within the pinned worker namespace.
type BlackholeState struct{ ent.Schema }

func (BlackholeState) Fields() []ent.Field {
	return []ent.Field{
		field.String("download_id").Unique().Immutable(),
		field.UUID("namespace_id", uuid.UUID{}).Immutable(),
		field.JSON("roots", blackhole.RootIDs{}).Immutable(),
		field.Bytes("torrent_digest").Immutable(),
		field.Int64("settle_ns").Positive().Immutable(),
		field.Enum("phase").Values("intent", "published", "indeterminate"),
		field.JSON("baseline", blackhole.Baseline{}),
		field.Int64("revision").Positive().Default(1),
	}
}

func (BlackholeState) Edges() []ent.Edge {
	return []ent.Edge{edge.To("download", Download.Type).Field("download_id").Required().Unique().Immutable().Annotations(entsql.OnDelete(entsql.Restrict))}
}

func (BlackholeState) Indexes() []ent.Index {
	return []ent.Index{index.Fields("download_id").Unique()}
}
