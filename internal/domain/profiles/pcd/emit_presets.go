package pcd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// Emitting presets. The media kind in the entity name selects the radarr or
// sonarr table; the upstream tables have no description and no tags.

func isPreset(kind merge.Aggregate) bool {
	return kind == merge.AggregateNaming || kind == merge.AggregateMediaSettings || kind == merge.AggregateQualitySize
}

type presetTarget struct{ kind, table, name string }

func targetOf(aggregate merge.Aggregate, doc map[string]merge.Value) (presetTarget, error) {
	for path := range doc {
		if path == "description" || strings.HasPrefix(path, "tags[") {
			return presetTarget{}, fmt.Errorf("%w: %s presets have no %s upstream", ErrNotPublishable, aggregate, path)
		}
	}
	entity := docText(doc, nil, "name")
	kind, name, ok := pcdcodec.SplitPresetName(entity)
	if !ok {
		return presetTarget{}, fmt.Errorf("%w: preset name %q is not movie/<name> or tv/<name>", ErrNotPublishable, entity)
	}
	arr, _ := pcdcodec.PresetArr(kind)
	suffix := map[merge.Aggregate]string{merge.AggregateNaming: "naming", merge.AggregateMediaSettings: "media_settings",
		merge.AggregateQualitySize: "quality_definitions"}[aggregate]
	return presetTarget{kind: kind, table: arr + "_" + suffix, name: name}, nil
}

type column struct{ name, literal string }

// presetColumns encodes the scalar columns of a naming or media-settings
// preset.
func presetColumns(aggregate merge.Aggregate, kind string, doc map[string]merge.Value) ([]column, error) {
	var out []column
	var failed error
	add := func(name, literal string) { out = append(out, column{name, literal}) }
	need := func(path string) any {
		v := decodeValue(doc[path])
		if v == nil && failed == nil {
			failed = fmt.Errorf("%w: the preset has no %s", ErrNotPublishable, path)
		}
		return v
	}
	enum := func(name, path string, encode func(string) (any, bool)) {
		s, _ := need(path).(string)
		v, ok := encode(s)
		if !ok && failed == nil {
			failed = fmt.Errorf("%w: %s %q has no %s value", ErrNotPublishable, path, s, kind)
		}
		add(name, lit(v))
	}
	plain := func(names ...string) {
		for _, name := range names {
			add(name, lit(need(name)))
		}
	}
	switch {
	case aggregate == merge.AggregateMediaSettings:
		enum("propers_repacks", "propers_repacks", func(s string) (any, bool) { return anyOf(pcdcodec.PropersValue(s)) })
		plain("enable_media_info")
	case kind == pcdcodec.KindMovie:
		plain("rename", "movie_format", "movie_folder_format", "replace_illegal_characters")
		enum("colon_replacement_format", "colon_replacement_format", func(s string) (any, bool) { return anyOf(pcdcodec.RadarrColonValue(s)) })
	default:
		plain("rename", "standard_episode_format", "daily_episode_format", "anime_episode_format", "series_folder_format",
			"season_folder_format", "replace_illegal_characters")
		enum("colon_replacement_format", "colon_replacement_format", func(s string) (any, bool) { return anyOf(pcdcodec.SonarrColonValue(s)) })
		add("custom_colon_replacement_format", valueLit(doc["custom_colon_replacement_format"]))
		enum("multi_episode_style", "multi_episode_style", func(s string) (any, bool) { return anyOf(pcdcodec.MultiStyleValue(s)) })
	}
	return out, failed
}

func anyOf[T any](v T, ok bool) (any, bool) { return v, ok }

// sizeRow encodes the min, max and preferred literals of one quality.
func sizeRow(quality string, v merge.Value) ([]string, error) {
	row, _ := decodeValue(v).(map[string]any)
	if row["min"] == nil || row["max"] == nil || row["preferred"] == nil {
		return nil, fmt.Errorf("%w: quality %q needs min, max and preferred", ErrNotPublishable, quality)
	}
	return []string{lit(row["min"]), lit(row["max"]), lit(row["preferred"])}, nil
}

var sizeColumns = []string{"min_size", "max_size", "preferred_size"}

func insertSize(t presetTarget, quality string, v merge.Value) (string, error) {
	values, err := sizeRow(quality, v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("INSERT INTO %s (name, quality_name, min_size, max_size, preferred_size) VALUES (%s, %s, %s);",
		t.table, lit(t.name), lit(quality), strings.Join(values, ", ")), nil
}

func (e *emitter) preset(c EmitChange) ([]string, error) {
	doc := c.After
	if doc == nil {
		doc = c.Before
	}
	t, err := targetOf(c.Kind, doc)
	if err != nil {
		return nil, err
	}
	switch {
	case c.After == nil:
		return []string{fmt.Sprintf("DELETE FROM %s WHERE name = %s;", t.table, lit(t.name))}, nil
	case c.Before == nil:
		return createPreset(c.Kind, t, c.After)
	}
	old, err := targetOf(c.Kind, c.Before)
	if err != nil {
		return nil, err
	}
	if old.table != t.table {
		return nil, fmt.Errorf("%w: a preset cannot change its media kind", ErrNotPublishable)
	}
	var out []string
	if old.name != t.name {
		out = append(out, fmt.Sprintf("UPDATE %s SET name = %s WHERE name = %s;", t.table, lit(t.name), lit(old.name)))
	}
	if c.Kind == merge.AggregateQualitySize {
		return updateSizes(out, t, c.Before, c.After)
	}
	after, err := presetColumns(c.Kind, t.kind, c.After)
	if err != nil {
		return nil, err
	}
	// An upstream doc may lack an unknown enum value; its guard is skipped.
	before, _ := presetColumns(c.Kind, t.kind, c.Before)
	for _, col := range after {
		i := slices.IndexFunc(before, func(b column) bool { return b.name == col.name })
		switch {
		case before[i].literal == col.literal:
		case before[i].literal == "NULL" && col.name != "custom_colon_replacement_format":
			out = append(out, fmt.Sprintf("UPDATE %s SET %s = %s WHERE name = %s;", t.table, col.name, col.literal, lit(t.name)))
		default:
			out = append(out, fmt.Sprintf("UPDATE %s SET %s = %s WHERE name = %s AND %s IS %s;",
				t.table, col.name, col.literal, lit(t.name), col.name, before[i].literal))
		}
	}
	return out, nil
}

func createPreset(aggregate merge.Aggregate, t presetTarget, doc map[string]merge.Value) ([]string, error) {
	if aggregate == merge.AggregateQualitySize {
		rows := keyed(doc, "rows")
		if len(rows) == 0 {
			return nil, fmt.Errorf("%w: preset %q has no quality", ErrNotPublishable, t.name)
		}
		var out []string
		for _, quality := range unionKeys(rows, nil) {
			stmt, err := insertSize(t, quality, rows[quality])
			if err != nil {
				return nil, err
			}
			out = append(out, stmt)
		}
		return out, nil
	}
	columns, err := presetColumns(aggregate, t.kind, doc)
	if err != nil {
		return nil, err
	}
	names, values := []string{"name"}, []string{lit(t.name)}
	for _, col := range columns {
		names, values = append(names, col.name), append(values, col.literal)
	}
	return []string{fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);", t.table, strings.Join(names, ", "), strings.Join(values, ", "))}, nil
}

func updateSizes(out []string, t presetTarget, before, after map[string]merge.Value) ([]string, error) {
	b, a := keyed(before, "rows"), keyed(after, "rows")
	if len(a) == 0 {
		return nil, fmt.Errorf("%w: preset %q has no quality", ErrNotPublishable, t.name)
	}
	for _, quality := range unionKeys(b, a) {
		if b[quality] == a[quality] {
			continue
		}
		if b[quality].IsAbsent() {
			stmt, err := insertSize(t, quality, a[quality])
			if err != nil {
				return nil, err
			}
			out = append(out, stmt)
			continue
		}
		old, err := sizeRow(quality, b[quality])
		if err != nil {
			return nil, err
		}
		where := []string{"name = " + lit(t.name), "quality_name = " + lit(quality)}
		for i, col := range sizeColumns {
			where = append(where, col+" IS "+old[i])
		}
		if a[quality].IsAbsent() {
			out = append(out, fmt.Sprintf("DELETE FROM %s WHERE %s;", t.table, strings.Join(where, " AND ")))
			continue
		}
		next, err := sizeRow(quality, a[quality])
		if err != nil {
			return nil, err
		}
		set := make([]string, len(sizeColumns))
		for i, col := range sizeColumns {
			set[i] = col + " = " + next[i]
		}
		out = append(out, fmt.Sprintf("UPDATE %s SET %s WHERE %s;", t.table, strings.Join(set, ", "), strings.Join(where, " AND ")))
	}
	return out, nil
}
