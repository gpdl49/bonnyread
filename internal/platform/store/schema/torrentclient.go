package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type TorrentClient struct{ ent.Schema }

func (TorrentClient) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("url").NotEmpty(),
		field.Enum("mode").Values("cookie", "bearer", "qui", "transmission", "deluge", "rtorrent", "blackhole"),
		field.String("username").Sensitive().Default(""),
		field.String("secret").Sensitive().Default(""),
		// Seeding and failure settings (DLD-058, DLD-059, DLD-098, DLD-099).
		// removal is what happens to a torrent after its seed goal.
		field.Enum("removal").Values("remove", "remove_data").Default("remove"),
		// remove_linked_data allows deleting payload data that a library
		// file still shares by hardlink (DLD-100 demotes it otherwise).
		field.Bool("remove_linked_data").Default(false),
		// Default obligation when the indexer advertises none.
		field.Enum("seed_mode").Values("ratio_or_time", "ratio_and_time", "time_only").Default("ratio_or_time"),
		field.Float("seed_ratio").Default(1),
		field.Int64("seed_seconds").Default(259200),
		// No-progress thresholds (DLD-059); unknown privacy uses the private one.
		field.Int64("stall_public_seconds").Default(21600),
		field.Int64("stall_private_seconds").Default(86400),
		// How often the seeding manager evaluates a seeding torrent (DLD-105).
		field.Int64("seed_poll_seconds").Default(300),
		// The torrent blackhole configuration (DLD-030), set only in blackhole mode.
		field.JSON("blackhole", &model.BlackholeClient{}).Optional(),
	}
}
