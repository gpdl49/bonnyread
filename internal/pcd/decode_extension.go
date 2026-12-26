package pcd

import (
	"context"
	"database/sql"

	"github.com/gpdl49/bonnyread/internal/profiles/merge"
)

// decodeExtension adds the extension schema's delay settings (PRF-069,
// PRF-073) to the upstream docs: a quality profile's delay_profile, and a
// delay profile's tags, slots and delays in seconds. Each table is read only
// when it exists, so a database without the extension dependency, or with an
// older extension schema, decodes as before.
func decodeExtension(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	tables, err := s.tables(ctx)
	if err != nil {
		return err
	}
	docs := map[Key]*Doc{}
	for i := range out.Docs {
		docs[Key{out.Docs[i].Kind, out.Docs[i].Name}] = &out.Docs[i]
	}
	read := func(table, query string, row func(*sql.Rows) error) error {
		if !tables[table] {
			return nil
		}
		return scan(ctx, s, query, row)
	}
	// member sets one member of a delay profile; the foreign keys keep every
	// owner in the scratch database.
	member := func(field string) func(*sql.Rows) error {
		return func(r *sql.Rows) error {
			var owner, key string
			if err := r.Scan(&owner, &key); err != nil {
				return err
			}
			if doc := docs[Key{merge.AggregateDelayProfile, owner}]; doc != nil {
				doc.Fields[field+"["+key+"]"] = true
			}
			return nil
		}
	}
	err = read("bx_quality_profile_delay_profiles", "SELECT quality_profile_name, delay_profile_name FROM bx_quality_profile_delay_profiles ORDER BY 1", func(r *sql.Rows) error {
		var profile, delay string
		if err := r.Scan(&profile, &delay); err != nil {
			return err
		}
		if doc := docs[Key{merge.AggregateQualityProfile, profile}]; doc != nil {
			doc.Fields["delay_profile"] = Ref{merge.AggregateDelayProfile, delay}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := read("bx_delay_profile_tags", "SELECT delay_profile_name, tag_name FROM bx_delay_profile_tags ORDER BY 1, 2", member("tags")); err != nil {
		return err
	}
	if err := read("bx_delay_profile_slots", "SELECT delay_profile_name, slot FROM bx_delay_profile_slots ORDER BY 1, 2", member("slots")); err != nil {
		return err
	}
	return read("bx_delay_profile_seconds", "SELECT delay_profile_name, usenet_delay_s, torrent_delay_s, ddl_delay_s FROM bx_delay_profile_seconds ORDER BY 1", func(r *sql.Rows) error {
		var name string
		var usenet, torrent sql.NullInt64
		var ddl int64
		if err := r.Scan(&name, &usenet, &torrent, &ddl); err != nil {
			return err
		}
		if doc := docs[Key{merge.AggregateDelayProfile, name}]; doc != nil {
			seconds := map[string]any{"usenet": nil, "torrent": nil, "ddl": ddl}
			if usenet.Valid {
				seconds["usenet"] = usenet.Int64
			}
			if torrent.Valid {
				seconds["torrent"] = torrent.Int64
			}
			doc.Fields["delay_seconds"] = seconds
		}
		return nil
	})
}
