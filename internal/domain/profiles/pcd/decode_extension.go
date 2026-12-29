package pcd

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// decodeExtension adds the extension schema's data (PRF-069) to the upstream
// docs: the parameters of announce-metadata conditions, a quality profile's
// delay_profile, and a delay profile's tags, slots and delays in seconds
// (PRF-073). Each table is read only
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
	if err := decodeAnnounceConditions(docs, read); err != nil {
		return err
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

// decodeAnnounceConditions adds the bx_condition_ parameters to the announce
// conditions of the custom format docs. A row whose condition has another
// type is ignored.
func decodeAnnounceConditions(docs map[Key]*Doc, read func(table, query string, row func(*sql.Rows) error) error) error {
	condition := func(format, name string, shape pcdcodec.ConditionShape) (map[string]any, *Doc) {
		doc := docs[Key{merge.AggregateCustomFormat, format}]
		if doc == nil {
			return nil, nil
		}
		c, _ := doc.Fields["conditions["+name+"]"].(map[string]any)
		if typ, _ := c["type"].(string); pcdcodec.Announce(typ) != shape {
			return nil, nil
		}
		return c, doc
	}
	err := read("bx_condition_patterns", "SELECT custom_format_name, condition_name, regular_expression_name FROM bx_condition_patterns ORDER BY 1, 2", func(r *sql.Rows) error {
		var format, name, regex string
		if err := r.Scan(&format, &name, &regex); err != nil {
			return err
		}
		if c, _ := condition(format, name, pcdcodec.AnnouncePattern); c != nil {
			c["regex"] = Ref{merge.AggregateRegex, regex}
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = read("bx_condition_ranges", "SELECT custom_format_name, condition_name, min_value, max_value FROM bx_condition_ranges ORDER BY 1, 2", func(r *sql.Rows) error {
		var format, name string
		var lo, hi sql.NullInt64
		if err := r.Scan(&format, &name, &lo, &hi); err != nil {
			return err
		}
		c, _ := condition(format, name, pcdcodec.AnnounceRange)
		if c == nil {
			return nil
		}
		if lo.Valid {
			c["min"] = lo.Int64
		}
		if hi.Valid {
			c["max"] = hi.Int64
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = read("bx_condition_values", "SELECT custom_format_name, condition_name, value FROM bx_condition_values ORDER BY 1, 2, 3", func(r *sql.Rows) error {
		var format, name, value string
		if err := r.Scan(&format, &name, &value); err != nil {
			return err
		}
		c, doc := condition(format, name, pcdcodec.AnnounceValues)
		if c == nil {
			return nil
		}
		typ := c["type"].(string)
		if !pcdcodec.AnnounceValueKnown(typ, value) {
			doc.problem("unknown_value", "conditions["+name+"]", "unknown %s value %q", typ, value)
		}
		values, _ := c["values"].([]string)
		values = append(values, value)
		slices.Sort(values)
		c["values"] = values
		return nil
	})
	if err != nil {
		return err
	}
	// Every announce condition but scene needs its parameter.
	for key, doc := range docs {
		if key.Kind != merge.AggregateCustomFormat {
			continue
		}
		for _, path := range slices.Sorted(maps.Keys(doc.Fields)) {
			c, ok := doc.Fields[path].(map[string]any)
			if !ok || !strings.HasPrefix(path, "conditions[") {
				continue
			}
			typ, _ := c["type"].(string)
			missing := false
			switch pcdcodec.Announce(typ) {
			case pcdcodec.AnnouncePattern:
				missing = c["regex"] == nil
			case pcdcodec.AnnounceRange:
				missing = c["min"] == nil && c["max"] == nil
			case pcdcodec.AnnounceValues:
				missing = c["values"] == nil
			}
			if missing {
				doc.problem("condition_incomplete", path, "the %s condition has no parameter in the extension schema", typ)
			}
		}
	}
	return nil
}
