package pcd

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// Naming, media-settings and quality-definition tables decode into presets,
// one per table row (quality definitions: per name). A radarr row is a movie
// preset and a sonarr row a TV preset; see pcdcodec.PresetName.

func presetDoc(aggregate merge.Aggregate, kind, name string) *Doc {
	return newDoc(aggregate, pcdcodec.PresetName(kind, name))
}

// setEnum stores a decoded enum value, or records the unknown raw value and
// leaves the field unset.
func (d *Doc) setEnum(path, value string, ok bool, raw any) {
	if !ok {
		d.problem("unknown_value", path, "unknown %s %v", path, raw)
		return
	}
	d.Fields[path] = value
}

func decodeNaming(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	err := scan(ctx, s, `SELECT name, rename, movie_format, movie_folder_format, replace_illegal_characters,
		colon_replacement_format FROM radarr_naming ORDER BY name`, func(r *sql.Rows) error {
		var name, format, folder, colon string
		var rename, replace int64
		if err := r.Scan(&name, &rename, &format, &folder, &replace, &colon); err != nil {
			return err
		}
		doc := presetDoc(merge.AggregateNaming, pcdcodec.KindMovie, name)
		doc.Fields["rename"] = rename != 0
		doc.Fields["replace_illegal_characters"] = replace != 0
		doc.Fields["movie_format"] = format
		doc.Fields["movie_folder_format"] = folder
		mode, ok := pcdcodec.RadarrColon(colon)
		doc.setEnum("colon_replacement_format", mode, ok, colon)
		out.add(doc)
		return nil
	})
	if err != nil {
		return err
	}
	return scan(ctx, s, `SELECT name, rename, standard_episode_format, daily_episode_format, anime_episode_format,
		series_folder_format, season_folder_format, replace_illegal_characters, colon_replacement_format,
		custom_colon_replacement_format, multi_episode_style FROM sonarr_naming ORDER BY name`, func(r *sql.Rows) error {
		var name, standard, daily, anime, series, season string
		var rename, replace, colon, multi int64
		var custom sql.NullString
		if err := r.Scan(&name, &rename, &standard, &daily, &anime, &series, &season, &replace, &colon, &custom, &multi); err != nil {
			return err
		}
		doc := presetDoc(merge.AggregateNaming, pcdcodec.KindTV, name)
		doc.Fields["rename"] = rename != 0
		doc.Fields["replace_illegal_characters"] = replace != 0
		doc.Fields["standard_episode_format"] = standard
		doc.Fields["daily_episode_format"] = daily
		doc.Fields["anime_episode_format"] = anime
		doc.Fields["series_folder_format"] = series
		doc.Fields["season_folder_format"] = season
		mode, ok := pcdcodec.SonarrColon(colon)
		doc.setEnum("colon_replacement_format", mode, ok, colon)
		if custom.Valid {
			doc.Fields["custom_colon_replacement_format"] = custom.String
		}
		style, ok := pcdcodec.MultiStyle(multi)
		doc.setEnum("multi_episode_style", style, ok, multi)
		out.add(doc)
		return nil
	})
}

// presetKinds lists the preset media kinds with the arr of their tables.
var presetKinds = []struct{ kind, arr string }{{pcdcodec.KindMovie, "radarr"}, {pcdcodec.KindTV, "sonarr"}}

func decodeMediaSettings(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	for _, k := range presetKinds {
		query := fmt.Sprintf("SELECT name, propers_repacks, enable_media_info FROM %s_media_settings ORDER BY name", k.arr)
		err := scan(ctx, s, query, func(r *sql.Rows) error {
			var name, propers string
			var info int64
			if err := r.Scan(&name, &propers, &info); err != nil {
				return err
			}
			doc := presetDoc(merge.AggregateMediaSettings, k.kind, name)
			policy, ok := pcdcodec.Propers(propers)
			doc.setEnum("propers_repacks", policy, ok, propers)
			doc.Fields["enable_media_info"] = info != 0
			out.add(doc)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func decodeQualitySizes(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	for _, k := range presetKinds {
		var doc *Doc
		current := ""
		query := fmt.Sprintf("SELECT name, quality_name, min_size, max_size, preferred_size FROM %s_quality_definitions ORDER BY name, quality_name", k.arr)
		err := scan(ctx, s, query, func(r *sql.Rows) error {
			var name, quality string
			// Upstream declares INTEGER, but sizes may be fractions.
			var lo, hi, preferred float64
			if err := r.Scan(&name, &quality, &lo, &hi, &preferred); err != nil {
				return err
			}
			if doc == nil || name != current {
				if doc != nil {
					out.add(doc)
				}
				doc, current = presetDoc(merge.AggregateQualitySize, k.kind, name), name
			}
			path := merge.Path{Field: "rows", Key: quality}.String()
			if !pcdcodec.KnownQuality(quality) {
				doc.problem("unknown_value", path, "unknown quality %q", quality)
			}
			doc.Fields[path] = map[string]any{"min": lo, "max": hi, "preferred": preferred}
			return nil
		})
		if err != nil {
			return err
		}
		if doc != nil {
			out.add(doc)
		}
	}
	return nil
}
