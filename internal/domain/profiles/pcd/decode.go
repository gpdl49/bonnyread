package pcd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Decoding turns the replayed tables into one canonical upstream doc per
// aggregate (PRF-021). A doc maps each path of 07-profiles PRF-033 to its
// value. References to other aggregates are kept as names (Ref) until the
// store resolves them to entity ids inside the apply transaction, because
// an added entity has no id before then.
//
// Decoded aggregates: regexes, custom formats (conditions and tests),
// quality profiles (items, scores, language, tags), delay profiles and the
// naming, media-settings and quality-size presets (decode_presets.go). The
// extension schema's delay settings are added by decode_extension.go.
// Test entities are counted but not decoded yet. Decoded presets change no
// naming or size setting of bonnyread's own (IMP-064, EVL-063).
//
// Doc conventions, shared with the materialiser:
//   - items are best first, as PCD positions are: each is
//     {"quality": name} or {"group": {"name", "members"}}, with "enabled"
//     and "cutoff" (PCD upgrade_until);
//   - a condition is {"type", "domain", "negate", "required"} plus, by type,
//     "regex" (pattern types, a regex entity id), "value" (one canonical
//     value; {"unknown": raw} when the codec cannot map it, PRF-005),
//     "except" (language) or "min"/"max" (size in bytes, year);
//   - the announce-metadata conditions of the extension schema (PRF-069)
//     hold, by type: uploader "regex"; freeleech_percent (0-100), seeders,
//     leechers and age (minutes) "min"/"max", inclusive, an absent bound is
//     unbounded; announce_type, origin, protocol, indexer, category and
//     tracker_tags "values", a sorted list of distinct strings (indexer
//     values are "tag:<tag>" or "definition:<id>"); scene nothing;
//   - delays are PCD minutes; the materialiser converts them to seconds.

// Ref names another aggregate of the same database (PRF-052).
type Ref struct {
	Kind merge.Aggregate
	Name string
}

// Score is one profile score row before its custom format is resolved.
type Score struct {
	CustomFormat string
	Domain       merge.Domain
	Score        int64
}

// Doc is one decoded aggregate.
type Doc struct {
	Kind merge.Aggregate
	Name string
	// Fields maps paths to JSON-encodable values; Ref values, at any depth
	// of an object, become entity ids on Encode.
	Fields   map[string]any
	Scores   []Score
	Problems []model.PcdProblem
}

// Resolver maps a reference to an entity id in the pulled database.
type Resolver = func(kind merge.Aggregate, name string) (int64, bool)

// Encode resolves references and returns the canonical doc. A reference
// that does not resolve becomes null and a problem: the condition is inert
// (PRF-025).
func (d Doc) Encode(resolve Resolver) (map[string]merge.Value, []model.PcdProblem, error) {
	out := make(map[string]merge.Value, len(d.Fields)+len(d.Scores))
	problems := slices.Clone(d.Problems)
	var walk func(path string, v any) any
	walk = func(path string, v any) any {
		switch x := v.(type) {
		case Ref:
			id, ok := resolve(x.Kind, x.Name)
			if !ok {
				problems = append(problems, model.PcdProblem{Code: "reference_missing", Path: path,
					Detail: fmt.Sprintf("%s %q is not in this database", x.Kind, x.Name)})
				return nil
			}
			return id
		case map[string]any:
			m := make(map[string]any, len(x))
			for k, inner := range x {
				m[k] = walk(path, inner)
			}
			return m
		}
		return v
	}
	for _, path := range slices.Sorted(maps.Keys(d.Fields)) {
		v, err := merge.ValueOf(walk(path, d.Fields[path]))
		if err != nil {
			return nil, nil, fmt.Errorf("%s %q path %s: %w", d.Kind, d.Name, path, err)
		}
		out[path] = v
	}
	for _, s := range d.Scores {
		id, ok := resolve(merge.AggregateCustomFormat, s.CustomFormat)
		if !ok {
			problems = append(problems, model.PcdProblem{Code: "reference_missing", Path: "scores",
				Detail: fmt.Sprintf("custom format %q is not in this database", s.CustomFormat)})
			continue
		}
		v, _ := merge.ValueOf(s.Score)
		out[merge.ScorePath(id, s.Domain).String()] = v
	}
	return out, problems, nil
}

// Key identifies a doc within its database.
type Key struct {
	Kind merge.Aggregate
	Name string
}

// Decoded is the result of decoding one scratch database.
type Decoded struct {
	Docs []Doc
	// Notices are non-fatal findings for the pull record and health.
	Notices []string
}

func (d *Decoded) add(doc *Doc) { d.Docs = append(d.Docs, *doc) }

// Decode reads every supported aggregate from a replayed scratch database.
func Decode(ctx context.Context, s *Scratch) (*Decoded, error) {
	out := &Decoded{}
	for _, table := range s.Unknown {
		out.Notices = append(out.Notices, fmt.Sprintf("table %s is not known to this schema version and was ignored", table))
	}
	tags, err := tagsByOwner(ctx, s)
	if err != nil {
		return nil, err
	}
	steps := []func(context.Context, *Scratch, map[string]map[string][]string, *Decoded) error{
		decodeRegexes, decodeCustomFormats, decodeQualityProfiles, decodeDelayProfiles,
		decodeExtension,
		decodeNaming, decodeMediaSettings, decodeQualitySizes, countUndecoded,
	}
	for _, step := range steps {
		if err := step(ctx, s, tags, out); err != nil {
			return nil, err
		}
	}
	foldCollisions(out)
	return out, nil
}

func scan(ctx context.Context, s *Scratch, query string, row func(*sql.Rows) error) error {
	rows, err := s.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// tagsByOwner returns tag names per owner name for each tag table.
func tagsByOwner(ctx context.Context, s *Scratch) (map[string]map[string][]string, error) {
	out := map[string]map[string][]string{}
	for table, column := range map[string]string{
		"regular_expression_tags": "regular_expression_name",
		"custom_format_tags":      "custom_format_name",
		"quality_profile_tags":    "quality_profile_name",
	} {
		out[table] = map[string][]string{}
		err := scan(ctx, s, fmt.Sprintf("SELECT %s, tag_name FROM %s ORDER BY 1, 2", column, table), func(r *sql.Rows) error {
			var owner, tag string
			if err := r.Scan(&owner, &tag); err != nil {
				return err
			}
			out[table][owner] = append(out[table][owner], tag)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func setTags(doc *Doc, tags []string) {
	for _, tag := range tags {
		doc.Fields["tags["+tag+"]"] = true
	}
}

func newDoc(kind merge.Aggregate, name string) *Doc {
	return &Doc{Kind: kind, Name: name, Fields: map[string]any{"name": name}}
}

func (d *Doc) problem(code, path, format string, args ...any) {
	d.Problems = append(d.Problems, model.PcdProblem{Code: code, Path: path, Detail: fmt.Sprintf(format, args...)})
}

func decodeRegexes(ctx context.Context, s *Scratch, tags map[string]map[string][]string, out *Decoded) error {
	return scan(ctx, s, "SELECT name, pattern, regex101_id, description FROM regular_expressions ORDER BY name", func(r *sql.Rows) error {
		var name, pattern string
		var regex101, description sql.NullString
		if err := r.Scan(&name, &pattern, &regex101, &description); err != nil {
			return err
		}
		doc := newDoc(merge.AggregateRegex, name)
		doc.Fields["pattern"] = pattern
		if regex101.Valid {
			doc.Fields["regex101_id"] = regex101.String
		}
		if description.Valid {
			doc.Fields["description"] = description.String
		}
		setTags(doc, tags["regular_expression_tags"][name])
		// PRF-101: compile on pull; a failure is a problem, not an error.
		if _, err := dotnetregex.Compile(pattern); err != nil {
			if errors.Is(err, dotnetregex.ErrUnknownBlock) {
				err = &dotnetregex.CompileError{Err: dotnetregex.ErrUnknownBlock}
			}
			doc.problem("pattern_compile", "pattern", "%v", err)
		}
		out.add(doc)
		return nil
	})
}

func decodeCustomFormats(ctx context.Context, s *Scratch, tags map[string]map[string][]string, out *Decoded) error {
	docs := map[string]*Doc{}
	var order []string
	err := scan(ctx, s, "SELECT name, description, include_in_rename FROM custom_formats ORDER BY name", func(r *sql.Rows) error {
		var name string
		var description sql.NullString
		var rename int64
		if err := r.Scan(&name, &description, &rename); err != nil {
			return err
		}
		doc := newDoc(merge.AggregateCustomFormat, name)
		if description.Valid {
			doc.Fields["description"] = description.String
		}
		doc.Fields["include_in_rename"] = rename != 0
		setTags(doc, tags["custom_format_tags"][name])
		docs[name] = doc
		order = append(order, name)
		return nil
	})
	if err != nil {
		return err
	}
	err = scan(ctx, s, `
		SELECT c.custom_format_name, c.name, c.type, c.arr_type, c.negate, c.required,
		       p.regular_expression_name,
		       COALESCE(src.source, res.resolution, q.quality_modifier, rt.release_type, l.language_name, f.flag),
		       l.except_language,
		       COALESCE(sz.min_bytes, y.min_year), COALESCE(sz.max_bytes, y.max_year)
		FROM custom_format_conditions c
		LEFT JOIN condition_patterns p ON p.custom_format_name = c.custom_format_name AND p.condition_name = c.name
		LEFT JOIN condition_sources src ON src.custom_format_name = c.custom_format_name AND src.condition_name = c.name
		LEFT JOIN condition_resolutions res ON res.custom_format_name = c.custom_format_name AND res.condition_name = c.name
		LEFT JOIN condition_quality_modifiers q ON q.custom_format_name = c.custom_format_name AND q.condition_name = c.name
		LEFT JOIN condition_release_types rt ON rt.custom_format_name = c.custom_format_name AND rt.condition_name = c.name
		LEFT JOIN condition_languages l ON l.custom_format_name = c.custom_format_name AND l.condition_name = c.name
		LEFT JOIN condition_indexer_flags f ON f.custom_format_name = c.custom_format_name AND f.condition_name = c.name
		LEFT JOIN condition_sizes sz ON sz.custom_format_name = c.custom_format_name AND sz.condition_name = c.name
		LEFT JOIN condition_years y ON y.custom_format_name = c.custom_format_name AND y.condition_name = c.name
		ORDER BY c.custom_format_name, c.name`, func(r *sql.Rows) error {
		var format, name, typ, arrType string
		var negate, required int64
		var regex, value sql.NullString
		var except sql.NullInt64
		var lo, hi sql.NullInt64
		if err := r.Scan(&format, &name, &typ, &arrType, &negate, &required, &regex, &value, &except, &lo, &hi); err != nil {
			return err
		}
		doc := docs[format]
		path := "conditions[" + name + "]"
		condition := map[string]any{"type": typ, "negate": negate != 0, "required": required != 0}
		domain, ok := pcdcodec.Domain(arrType)
		if !ok {
			doc.problem("unknown_value", path, "unknown arr_type %q", arrType)
			condition["domain"] = map[string]any{"unknown": arrType}
		} else {
			condition["domain"] = string(domain)
		}
		switch typ {
		case "release_title", "release_group", "edition":
			if regex.Valid {
				condition["regex"] = Ref{merge.AggregateRegex, regex.String}
			} else {
				doc.problem("condition_incomplete", path, "the pattern condition has no regular expression")
			}
		case "language":
			if code, ok := pcdcodec.Language(value.String); ok {
				condition["value"] = code
			} else {
				doc.problem("unknown_value", path, "unknown language %q", value.String)
				condition["value"] = map[string]any{"unknown": value.String}
			}
			condition["except"] = except.Valid && except.Int64 != 0
		case "source", "resolution", "quality_modifier", "release_type", "indexer_flag":
			if value.Valid {
				condition["value"] = value.String
			} else {
				doc.problem("condition_incomplete", path, "the %s condition has no value", typ)
			}
		case "size", "year":
			if lo.Valid {
				condition["min"] = lo.Int64
			}
			if hi.Valid {
				condition["max"] = hi.Int64
			}
		default:
			// decodeExtension adds the parameters of announce conditions.
			if pcdcodec.Announce(typ) == pcdcodec.NotAnnounce {
				doc.problem("unknown_value", path, "unknown condition type %q", typ)
			}
		}
		doc.Fields[path] = condition
		return nil
	})
	if err != nil {
		return err
	}
	err = scan(ctx, s, "SELECT custom_format_name, title, type, should_match, description FROM custom_format_tests ORDER BY id", func(r *sql.Rows) error {
		var format, title, kind string
		var should int64
		var description sql.NullString
		if err := r.Scan(&format, &title, &kind, &should, &description); err != nil {
			return err
		}
		doc := docs[format]
		domain, ok := pcdcodec.TestDomain(kind)
		if !ok {
			doc.problem("unknown_value", "tests", "unknown test type %q", kind)
			return nil
		}
		test := map[string]any{"should_match": should != 0}
		if description.Valid {
			test["description"] = description.String
		}
		doc.Fields[merge.Path{Field: "tests", Key: title, Domain: domain}.String()] = test
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range order {
		out.add(docs[name])
	}
	return nil
}

func decodeQualityProfiles(ctx context.Context, s *Scratch, tags map[string]map[string][]string, out *Decoded) error {
	docs := map[string]*Doc{}
	var order []string
	err := scan(ctx, s, `SELECT name, description, upgrades_allowed, minimum_custom_format_score, upgrade_until_score,
		upgrade_score_increment FROM quality_profiles ORDER BY name`, func(r *sql.Rows) error {
		var name string
		var description sql.NullString
		var upgrades, minScore, untilScore, increment int64
		if err := r.Scan(&name, &description, &upgrades, &minScore, &untilScore, &increment); err != nil {
			return err
		}
		doc := newDoc(merge.AggregateQualityProfile, name)
		if description.Valid {
			doc.Fields["description"] = description.String
		}
		doc.Fields["upgrades_allowed"] = upgrades != 0
		doc.Fields["min_cf_score"] = minScore
		doc.Fields["upgrade_until_score"] = untilScore
		doc.Fields["upgrade_score_increment"] = increment
		setTags(doc, tags["quality_profile_tags"][name])
		docs[name] = doc
		order = append(order, name)
		return nil
	})
	if err != nil {
		return err
	}
	// Group members, in member position order where the schema has it.
	memberOrder := "quality_name"
	if ok, err := s.HasColumn(ctx, "quality_group_members", "position"); err != nil {
		return err
	} else if ok {
		memberOrder = "position, quality_name"
	}
	members := map[[2]string][]string{}
	err = scan(ctx, s, "SELECT quality_profile_name, quality_group_name, quality_name FROM quality_group_members ORDER BY quality_profile_name, quality_group_name, "+memberOrder, func(r *sql.Rows) error {
		var profile, group, quality string
		if err := r.Scan(&profile, &group, &quality); err != nil {
			return err
		}
		if doc := docs[profile]; doc != nil && !pcdcodec.KnownQuality(quality) {
			doc.problem("unknown_value", "items", "unknown quality %q", quality)
		}
		key := [2]string{profile, group}
		members[key] = append(members[key], quality)
		return nil
	})
	if err != nil {
		return err
	}
	items := map[string][]any{}
	err = scan(ctx, s, `SELECT quality_profile_name, quality_name, quality_group_name, enabled, upgrade_until
		FROM quality_profile_qualities ORDER BY quality_profile_name, position, id`, func(r *sql.Rows) error {
		var profile string
		var quality, group sql.NullString
		var enabled, cutoff int64
		if err := r.Scan(&profile, &quality, &group, &enabled, &cutoff); err != nil {
			return err
		}
		item := map[string]any{"enabled": enabled != 0, "cutoff": cutoff != 0}
		if quality.Valid {
			item["quality"] = quality.String
			if doc := docs[profile]; doc != nil && !pcdcodec.KnownQuality(quality.String) {
				doc.problem("unknown_value", "items", "unknown quality %q", quality.String)
			}
		} else {
			list := members[[2]string{profile, group.String}]
			if list == nil {
				list = []string{}
			}
			item["group"] = map[string]any{"name": group.String, "members": list}
		}
		items[profile] = append(items[profile], item)
		return nil
	})
	if err != nil {
		return err
	}
	languages := map[string][][2]string{}
	err = scan(ctx, s, "SELECT quality_profile_name, language_name, type FROM quality_profile_languages ORDER BY 1, 2", func(r *sql.Rows) error {
		var profile, language, kind string
		if err := r.Scan(&profile, &language, &kind); err != nil {
			return err
		}
		languages[profile] = append(languages[profile], [2]string{language, kind})
		return nil
	})
	if err != nil {
		return err
	}
	err = scan(ctx, s, "SELECT quality_profile_name, custom_format_name, arr_type, score FROM quality_profile_custom_formats ORDER BY 1, 2, 3", func(r *sql.Rows) error {
		var profile, format, arrType string
		var score int64
		if err := r.Scan(&profile, &format, &arrType, &score); err != nil {
			return err
		}
		doc := docs[profile]
		domain, ok := pcdcodec.Domain(arrType)
		if !ok {
			doc.problem("unknown_value", "scores", "unknown arr_type %q", arrType)
			return nil
		}
		doc.Scores = append(doc.Scores, Score{CustomFormat: format, Domain: domain, Score: score})
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range order {
		doc := docs[name]
		list := items[name]
		if list == nil {
			list = []any{}
		}
		doc.Fields["items"] = list
		decodeLanguage(doc, languages[name])
		out.add(doc)
	}
	return nil
}

// decodeLanguage maps quality_profile_languages to the single language gate
// of EVL-054. One must, only or simple row is the gate; anything else is
// kept as a problem and the first row's language is used.
func decodeLanguage(doc *Doc, rows [][2]string) {
	if len(rows) == 0 {
		return
	}
	language, kind := rows[0][0], rows[0][1]
	if len(rows) > 1 {
		doc.problem("unsupported_value", "language", "the profile lists %d languages; only the first is used", len(rows))
	}
	switch kind {
	case "must", "only", "simple":
	default:
		doc.problem("unsupported_value", "language", "language type %q is not supported; it is read as must", kind)
	}
	code, ok := pcdcodec.Language(language)
	if !ok {
		doc.problem("unknown_value", "language", "unknown language %q", language)
		return
	}
	doc.Fields["language"] = code
}

func decodeDelayProfiles(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	return scan(ctx, s, `SELECT name, preferred_protocol, usenet_delay, torrent_delay, bypass_if_highest_quality,
		bypass_if_above_custom_format_score, minimum_custom_format_score FROM delay_profiles ORDER BY name`, func(r *sql.Rows) error {
		var name, protocol string
		var usenet, torrent, minScore sql.NullInt64
		var highest, above int64
		if err := r.Scan(&name, &protocol, &usenet, &torrent, &highest, &above, &minScore); err != nil {
			return err
		}
		doc := newDoc(merge.AggregateDelayProfile, name)
		doc.Fields["protocol"] = map[string]any{"preferred_protocol": protocol}
		if usenet.Valid {
			doc.Fields["usenet_delay"] = usenet.Int64
		}
		if torrent.Valid {
			doc.Fields["torrent_delay"] = torrent.Int64
		}
		bypass := map[string]any{"bypass_if_highest_quality": highest != 0, "bypass_if_above_custom_format_score": above != 0}
		if minScore.Valid {
			bypass["minimum_custom_format_score"] = minScore.Int64
		}
		doc.Fields["bypass"] = bypass
		out.add(doc)
		return nil
	})
}

// countUndecoded records the tables whose aggregates are not decoded yet.
func countUndecoded(ctx context.Context, s *Scratch, _ map[string]map[string][]string, out *Decoded) error {
	for _, table := range []string{"test_entities"} {
		var n int64
		err := scan(ctx, s, "SELECT count(*) FROM "+table, func(r *sql.Rows) error { return r.Scan(&n) })
		if err != nil {
			return err
		}
		if n > 0 {
			out.Notices = append(out.Notices, fmt.Sprintf("%s has %s rows that bonnyread does not decode yet", table, strconv.FormatInt(n, 10)))
		}
	}
	return nil
}

// foldCollisions records case-insensitive name collisions within one kind
// as problems on every colliding doc (PRF-025, PRF-053).
func foldCollisions(out *Decoded) {
	seen := map[Key][]int{}
	for i, d := range out.Docs {
		key := Key{d.Kind, foldName(d.Name)}
		seen[key] = append(seen[key], i)
	}
	for _, indexes := range seen {
		if len(indexes) < 2 {
			continue
		}
		for _, i := range indexes {
			out.Docs[i].problem("name_collision", "name", "%d %s entities share this name case-insensitively", len(indexes), out.Docs[i].Kind)
		}
	}
}

func foldName(name string) string { return validate.FoldName(name) }
