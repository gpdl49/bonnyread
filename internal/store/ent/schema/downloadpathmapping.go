package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// DownloadPathMapping maps a download client's remote path prefix to the
// local prefix every node sees (05-downloads DLD-024). Mappings are per
// client, never per node; the longest prefix wins. The id is
// "<client>/<position>", and saving a client's mappings replaces them all.
type DownloadPathMapping struct{ ent.Schema }

func (DownloadPathMapping) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// torrent is the movie torrent client; nzbfast is the Usenet client.
		field.Enum("client").Values("torrent", "nzbfast").Immutable(),
		field.Int("position").NonNegative().Immutable(),
		field.String("remote_prefix").NotEmpty().MaxLen(2048),
		field.String("local_prefix").NotEmpty().MaxLen(2048),
	}
}

func (DownloadPathMapping) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("client", "position").Unique(),
		index.Fields("client", "remote_prefix").Unique(),
		index.Fields("client", "local_prefix").Unique(),
	}
}
