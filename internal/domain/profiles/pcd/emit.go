package pcd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// Emitting publishes drafts as one op file (07-profiles PRF-058). For each
// touched aggregate it writes statements from diff(before, after): INSERTs
// for a created aggregate, a DELETE for a removed one, and for a changed
// one a rename (one UPDATE … SET name, relying on ON UPDATE CASCADE) and
// value-guarded statements per changed path. Scalars are guarded by their
// old value (WHERE col IS old), so an op replayed on a tree where upstream
// already changed the value is a no-op rather than an overwrite. Whole
// members (a condition, a test, the item list, the language gate) are
// deleted and re-inserted. Names are resolved from ids at emit time and
// enum values go through the codec's encode direction. The publisher then
// checks the result by round-trip replay (PRF-059), so a statement the
// encoder gets wrong is caught before anything is committed.

// ErrNotPublishable reports a value the upstream schema cannot express, for
// example a score domain that needs the extension schema (PRF-071).
var ErrNotPublishable = errors.New("not publishable to the upstream schema")

// EmitChange is one aggregate to publish. Before is its upstream doc (nil
// for a create) and After its intended doc (nil for a delete), both holding
// references as entity ids.
type EmitChange struct {
	Kind          merge.Aggregate
	Before, After map[string]merge.Value
}

// EmitNames returns the name an entity id has once the publish applies.
type EmitNames func(id int64) (string, bool)

// kindOrder is the order creates and updates are written in; deletes go in
// reverse, so references always resolve.
var kindOrder = []merge.Aggregate{merge.AggregateRegex, merge.AggregateCustomFormat, merge.AggregateDelayProfile, merge.AggregateQualityProfile,
	merge.AggregateNaming, merge.AggregateMediaSettings, merge.AggregateQualitySize}

// EmitTarget describes the database an op file is for.
type EmitTarget struct {
	// Extension reports that its manifest declares the extension schema.
	// Only then are bx_ statements written (PRF-068).
	Extension bool
}

// EmitOps returns the op file for changes. title is recorded in the header.
func EmitOps(title string, changes []EmitChange, names EmitNames, target EmitTarget) ([]byte, error) {
	e := &emitter{names: names, extension: target.Extension}
	var renames, creates, updates, deletes [][]string
	order := func(kind merge.Aggregate) int { return slices.Index(kindOrder, kind) }
	sorted := slices.Clone(changes)
	slices.SortStableFunc(sorted, func(a, b EmitChange) int {
		if d := order(a.Kind) - order(b.Kind); d != 0 {
			return d
		}
		return strings.Compare(docText(a.After, a.Before, "name"), docText(b.After, b.Before, "name"))
	})
	for _, c := range sorted {
		if order(c.Kind) < 0 {
			return nil, fmt.Errorf("%w: %s aggregates are not published yet", ErrNotPublishable, c.Kind)
		}
		if isPreset(c.Kind) && (c.Before != nil || c.After != nil) {
			stmts, err := e.preset(c)
			if err != nil {
				return nil, err
			}
			switch {
			case c.Before == nil:
				creates = append(creates, stmts)
			case c.After == nil:
				deletes = append([][]string{stmts}, deletes...)
			case len(stmts) > 0:
				updates = append(updates, stmts)
			}
			continue
		}
		table := tableOf(c.Kind)
		switch {
		case c.Before == nil && c.After == nil:
			continue
		case c.Before == nil:
			stmts, err := e.create(c.Kind, c.After)
			if err != nil {
				return nil, err
			}
			creates = append(creates, stmts)
		case c.After == nil:
			stmts := append(e.dropExtension(c.Kind, c.Before), fmt.Sprintf("DELETE FROM %s WHERE name = %s;", table, lit(docText(c.Before, nil, "name"))))
			deletes = append([][]string{stmts}, deletes...)
		default:
			oldName, newName := docText(c.Before, nil, "name"), docText(c.After, nil, "name")
			if oldName != newName {
				renames = append(renames, []string{fmt.Sprintf("UPDATE %s SET name = %s WHERE name = %s;", table, lit(newName), lit(oldName))})
			}
			stmts, err := e.update(c.Kind, newName, c.Before, c.After)
			if err != nil {
				return nil, err
			}
			if len(stmts) > 0 {
				updates = append(updates, stmts)
			}
		}
	}
	var b bytes.Buffer
	b.WriteString("-- @operation: export\n")
	b.WriteString("-- @generator: bonnyread\n")
	if title != "" {
		b.WriteString("-- @description: " + strings.ReplaceAll(strings.ReplaceAll(title, "\n", " "), "\r", " ") + "\n")
	}
	n := 0
	for _, group := range slices.Concat(renames, creates, updates, deletes) {
		n++
		fmt.Fprintf(&b, "\n-- BEGIN op %d\n", n)
		for _, s := range group {
			b.WriteString(s + "\n")
		}
		fmt.Fprintf(&b, "-- END op %d\n", n)
	}
	if n == 0 {
		return nil, errors.New("nothing to publish")
	}
	return b.Bytes(), nil
}

// NextOpPath returns ops/<max+1>.<slug>.sql for a tree (PRF-058).
func NextOpPath(files map[string][]byte, title string) string {
	next := 0
	for path := range files {
		name, ok := strings.CutPrefix(path, "ops/")
		if !ok || strings.Contains(name, "/") {
			continue
		}
		prefix, _, _ := strings.Cut(name, ".")
		if n, err := strconv.Atoi(prefix); err == nil && n+1 > next {
			next = n + 1
		}
	}
	slug := strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	if slug == "" {
		slug = "bonnyread"
	}
	return fmt.Sprintf("ops/%d.%s.sql", next, slug)
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

func tableOf(kind merge.Aggregate) string {
	switch kind {
	case merge.AggregateRegex:
		return "regular_expressions"
	case merge.AggregateCustomFormat:
		return "custom_formats"
	case merge.AggregateQualityProfile:
		return "quality_profiles"
	case merge.AggregateDelayProfile:
		return "delay_profiles"
	}
	return ""
}

func tagTable(kind merge.Aggregate) (table, column string) {
	switch kind {
	case merge.AggregateRegex:
		return "regular_expression_tags", "regular_expression_name"
	case merge.AggregateCustomFormat:
		return "custom_format_tags", "custom_format_name"
	case merge.AggregateQualityProfile:
		return "quality_profile_tags", "quality_profile_name"
	}
	return "", ""
}

type emitter struct {
	names     EmitNames
	extension bool
}

// ---- values ----

func decodeValue(v merge.Value) any {
	if v.IsAbsent() {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(v.JSON()))
	d.UseNumber()
	var out any
	_ = d.Decode(&out)
	return out
}

func docText(doc, fallback map[string]merge.Value, path string) string {
	if doc == nil {
		doc = fallback
	}
	s, _ := decodeValue(doc[path]).(string)
	return s
}

// lit renders a SQL literal: NULL, 0/1, an integer or a quoted string.
func lit(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case bool:
		if x {
			return "1"
		}
		return "0"
	case json.Number:
		return x.String()
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	}
	return "NULL"
}

func valueLit(v merge.Value) string { return lit(decodeValue(v)) }

func languageLit(code string) (string, error) {
	name, ok := pcdcodec.LanguageName(code)
	if !ok {
		return "", fmt.Errorf("%w: language %q has no PCD name", ErrNotPublishable, code)
	}
	return fmt.Sprintf("(SELECT name FROM languages WHERE lower(name) = %s)", lit(name)), nil
}

func (e *emitter) ref(v any, what string) (string, error) {
	n, ok := v.(json.Number)
	if !ok {
		return "", fmt.Errorf("%w: %s has no reference", ErrNotPublishable, what)
	}
	id, err := n.Int64()
	if err != nil {
		return "", err
	}
	name, ok := e.names(id)
	if !ok {
		return "", fmt.Errorf("%w: %s references entity %d, which is not in this database", ErrNotPublishable, what, id)
	}
	return name, nil
}

// keyed returns the members of a field[key] family with their values.
func keyed(doc map[string]merge.Value, field string) map[string]merge.Value {
	out := map[string]merge.Value{}
	for path, v := range doc {
		if key, ok := strings.CutPrefix(path, field+"["); ok && strings.HasSuffix(key, "]") {
			out[strings.TrimSuffix(key, "]")] = v
		}
	}
	return out
}

func unionKeys(a, b map[string]merge.Value) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	return slices.Sorted(maps.Keys(keys))
}

// ---- create ----

func (e *emitter) create(kind merge.Aggregate, doc map[string]merge.Value) ([]string, error) {
	name := docText(doc, nil, "name")
	var out []string
	switch kind {
	case merge.AggregateRegex:
		out = append(out, fmt.Sprintf("INSERT INTO regular_expressions (name, pattern, regex101_id, description) VALUES (%s, %s, %s, %s);",
			lit(name), valueLit(doc["pattern"]), valueLit(doc["regex101_id"]), valueLit(doc["description"])))
	case merge.AggregateCustomFormat:
		out = append(out, fmt.Sprintf("INSERT INTO custom_formats (name, description, include_in_rename) VALUES (%s, %s, %s);",
			lit(name), valueLit(doc["description"]), lit(decodeValue(doc["include_in_rename"]) == true)))
		for _, key := range slices.Sorted(maps.Keys(keyed(doc, "conditions"))) {
			stmts, err := e.condition(name, key, doc["conditions["+key+"]"])
			if err != nil {
				return nil, err
			}
			out = append(out, stmts...)
		}
		for _, key := range slices.Sorted(maps.Keys(keyed(doc, "tests"))) {
			stmt, err := e.test(name, key, doc["tests["+key+"]"])
			if err != nil {
				return nil, err
			}
			out = append(out, stmt)
		}
	case merge.AggregateQualityProfile:
		increment := decodeValue(doc["upgrade_score_increment"])
		if increment == nil {
			increment = json.Number("1")
		}
		out = append(out, fmt.Sprintf("INSERT INTO quality_profiles (name, description, upgrades_allowed, minimum_custom_format_score, upgrade_until_score, upgrade_score_increment) VALUES (%s, %s, %s, %s, %s, %s);",
			lit(name), valueLit(doc["description"]), lit(decodeValue(doc["upgrades_allowed"]) != false), numberOr(doc["min_cf_score"]),
			numberOr(doc["upgrade_until_score"]), lit(increment)))
		items, err := e.items(name, doc["items"])
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		language, err := e.language(name, doc["language"])
		if err != nil {
			return nil, err
		}
		out = append(out, language...)
		for _, key := range slices.Sorted(maps.Keys(keyed(doc, "scores"))) {
			stmt, err := e.score(name, key, merge.Absent, doc["scores["+key+"]"])
			if err != nil {
				return nil, err
			}
			out = append(out, stmt...)
		}
		link, err := e.delayLink(name, merge.Absent, doc["delay_profile"])
		if err != nil {
			return nil, err
		}
		out = append(out, link...)
	case merge.AggregateDelayProfile:
		cols, err := delayColumns(doc)
		if err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("INSERT INTO delay_profiles (name, preferred_protocol, usenet_delay, torrent_delay, bypass_if_highest_quality, bypass_if_above_custom_format_score, minimum_custom_format_score) VALUES (%s, %s);",
			lit(name), strings.Join(cols, ", ")))
		ext, err := e.delayExtension(name, nil, doc)
		if err != nil {
			return nil, err
		}
		out = append(out, ext...)
	}
	for _, tag := range slices.Sorted(maps.Keys(keyed(doc, "tags"))) {
		stmts, err := e.tag(kind, name, tag, true)
		if err != nil {
			return nil, err
		}
		out = append(out, stmts...)
	}
	return out, nil
}

func numberOr(v merge.Value) string {
	if x := decodeValue(v); x != nil {
		return lit(x)
	}
	return "0"
}

func (e *emitter) tag(kind merge.Aggregate, owner, tag string, add bool) ([]string, error) {
	table, column := tagTable(kind)
	if kind == merge.AggregateDelayProfile {
		if !e.extension {
			return nil, needsExtension("a delay profile's tags")
		}
		table, column = "bx_delay_profile_tags", "delay_profile_name"
	}
	if table == "" {
		return nil, nil
	}
	if !add {
		return []string{fmt.Sprintf("DELETE FROM %s WHERE %s = %s AND tag_name = %s;", table, column, lit(owner), lit(tag))}, nil
	}
	return []string{
		fmt.Sprintf("INSERT OR IGNORE INTO tags (name) VALUES (%s);", lit(tag)),
		fmt.Sprintf("INSERT OR IGNORE INTO %s (%s, tag_name) VALUES (%s, %s);", table, column, lit(owner), lit(tag)),
	}, nil
}

var enumConditions = map[string][2]string{
	"source":           {"condition_sources", "source"},
	"resolution":       {"condition_resolutions", "resolution"},
	"quality_modifier": {"condition_quality_modifiers", "quality_modifier"},
	"release_type":     {"condition_release_types", "release_type"},
	"indexer_flag":     {"condition_indexer_flags", "flag"},
}

func (e *emitter) condition(format, name string, v merge.Value) ([]string, error) {
	c, _ := decodeValue(v).(map[string]any)
	if c == nil {
		return nil, fmt.Errorf("%w: condition %q is not an object", ErrNotPublishable, name)
	}
	typ, _ := c["type"].(string)
	domain, _ := c["domain"].(string)
	arr, ok := pcdcodec.ArrType(merge.Domain(domain))
	if !ok {
		return nil, fmt.Errorf("%w: condition %q has domain %v", ErrNotPublishable, name, c["domain"])
	}
	out := []string{fmt.Sprintf("INSERT INTO custom_format_conditions (custom_format_name, name, type, arr_type, negate, required) VALUES (%s, %s, %s, %s, %s, %s);",
		lit(format), lit(name), lit(typ), lit(arr), lit(c["negate"] == true), lit(c["required"] == true))}
	switch typ {
	case "release_title", "release_group", "edition":
		regex, err := e.ref(c["regex"], "condition "+name)
		if err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("INSERT INTO condition_patterns (custom_format_name, condition_name, regular_expression_name) VALUES (%s, %s, %s);",
			lit(format), lit(name), lit(regex)))
	case "language":
		code, _ := c["value"].(string)
		language, err := languageLit(code)
		if err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("INSERT INTO condition_languages (custom_format_name, condition_name, language_name, except_language) VALUES (%s, %s, %s, %s);",
			lit(format), lit(name), language, lit(c["except"] == true)))
	case "size":
		out = append(out, fmt.Sprintf("INSERT INTO condition_sizes (custom_format_name, condition_name, min_bytes, max_bytes) VALUES (%s, %s, %s, %s);",
			lit(format), lit(name), lit(c["min"]), lit(c["max"])))
	case "year":
		out = append(out, fmt.Sprintf("INSERT INTO condition_years (custom_format_name, condition_name, min_year, max_year) VALUES (%s, %s, %s, %s);",
			lit(format), lit(name), lit(c["min"]), lit(c["max"])))
	default:
		if pcdcodec.Announce(typ) != pcdcodec.NotAnnounce {
			stmts, err := e.announcePayload(format, name, typ, c)
			return append(out, stmts...), err
		}
		table, ok := enumConditions[typ]
		if !ok {
			return nil, fmt.Errorf("%w: condition %q has type %q", ErrNotPublishable, name, typ)
		}
		value, ok := c["value"].(string)
		if !ok {
			return nil, fmt.Errorf("%w: condition %q has no value", ErrNotPublishable, name)
		}
		out = append(out, fmt.Sprintf("INSERT INTO %s (custom_format_name, condition_name, %s) VALUES (%s, %s, %s);",
			table[0], table[1], lit(format), lit(name), lit(value)))
	}
	return out, nil
}

func testKey(key string) (title, kind string, err error) {
	i := strings.LastIndex(key, "|")
	if i < 0 {
		return "", "", fmt.Errorf("%w: test key %q has no domain", ErrNotPublishable, key)
	}
	switch merge.Domain(key[i+1:]) {
	case merge.DomainMovie:
		kind = "movie"
	case merge.DomainTV:
		kind = "series"
	default:
		return "", "", fmt.Errorf("%w: tests in domain %q need the extension schema", ErrNotPublishable, key[i+1:])
	}
	return key[:i], kind, nil
}

func (e *emitter) test(format, key string, v merge.Value) (string, error) {
	title, kind, err := testKey(key)
	if err != nil {
		return "", err
	}
	t, _ := decodeValue(v).(map[string]any)
	return fmt.Sprintf("INSERT INTO custom_format_tests (custom_format_name, title, type, should_match, description) VALUES (%s, %s, %s, %s, %s);",
		lit(format), lit(title), lit(kind), lit(t["should_match"] == true), lit(t["description"])), nil
}

func (e *emitter) items(profile string, v merge.Value) ([]string, error) {
	list, _ := decodeValue(v).([]any)
	var out []string
	for position, raw := range list {
		item, _ := raw.(map[string]any)
		enabled, cutoff := lit(item["enabled"] == true), lit(item["cutoff"] == true)
		if q, ok := item["quality"].(string); ok {
			out = append(out, fmt.Sprintf("INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES (%s, %s, %d, %s, %s);",
				lit(profile), lit(q), position, enabled, cutoff))
			continue
		}
		group, _ := item["group"].(map[string]any)
		name, _ := group["name"].(string)
		if name == "" {
			return nil, fmt.Errorf("%w: item %d is neither a quality nor a group", ErrNotPublishable, position)
		}
		out = append(out, fmt.Sprintf("INSERT INTO quality_groups (quality_profile_name, name) VALUES (%s, %s);", lit(profile), lit(name)))
		members, _ := group["members"].([]any)
		for i, m := range members {
			out = append(out, fmt.Sprintf("INSERT INTO quality_group_members (quality_profile_name, quality_group_name, quality_name, position) VALUES (%s, %s, %s, %d);",
				lit(profile), lit(name), lit(m), i))
		}
		out = append(out, fmt.Sprintf("INSERT INTO quality_profile_qualities (quality_profile_name, quality_group_name, position, enabled, upgrade_until) VALUES (%s, %s, %d, %s, %s);",
			lit(profile), lit(name), position, enabled, cutoff))
	}
	return out, nil
}

func (e *emitter) language(profile string, v merge.Value) ([]string, error) {
	code, ok := decodeValue(v).(string)
	if !ok {
		return nil, nil
	}
	language, err := languageLit(code)
	if err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("INSERT INTO quality_profile_languages (quality_profile_name, language_name, type) VALUES (%s, %s, 'simple');", lit(profile), language)}, nil
}

func (e *emitter) score(profile, key string, before, after merge.Value) ([]string, error) {
	i := strings.LastIndex(key, "][")
	if i < 0 {
		return nil, fmt.Errorf("%w: score key %q", ErrNotPublishable, key)
	}
	id, err := strconv.ParseInt(key[:i], 10, 64)
	if err != nil {
		return nil, err
	}
	format, ok := e.names(id)
	if !ok {
		return nil, fmt.Errorf("%w: a score references entity %d, which is not in this database", ErrNotPublishable, id)
	}
	arr, ok := pcdcodec.ArrType(merge.Domain(key[i+2:]))
	if !ok {
		return nil, fmt.Errorf("%w: score domain %q needs the extension schema", ErrNotPublishable, key[i+2:])
	}
	where := fmt.Sprintf("quality_profile_name = %s AND custom_format_name = %s AND arr_type = %s", lit(profile), lit(format), lit(arr))
	switch {
	case before.IsAbsent() && after.IsAbsent():
		return nil, nil
	case before.IsAbsent():
		return []string{fmt.Sprintf("INSERT INTO quality_profile_custom_formats (quality_profile_name, custom_format_name, arr_type, score) VALUES (%s, %s, %s, %s);",
			lit(profile), lit(format), lit(arr), valueLit(after))}, nil
	case after.IsAbsent():
		return []string{fmt.Sprintf("DELETE FROM quality_profile_custom_formats WHERE %s AND score = %s;", where, valueLit(before))}, nil
	}
	return []string{fmt.Sprintf("UPDATE quality_profile_custom_formats SET score = %s WHERE %s AND score = %s;", valueLit(after), where, valueLit(before))}, nil
}

func delayColumns(doc map[string]merge.Value) ([]string, error) {
	protocol, _ := decodeValue(doc["protocol"]).(map[string]any)
	preferred, _ := protocol["preferred_protocol"].(string)
	if preferred == "" {
		return nil, fmt.Errorf("%w: the delay profile has no protocol", ErrNotPublishable)
	}
	bypass, _ := decodeValue(doc["bypass"]).(map[string]any)
	return []string{lit(preferred), valueLit(doc["usenet_delay"]), valueLit(doc["torrent_delay"]),
		lit(bypass["bypass_if_highest_quality"] == true), lit(bypass["bypass_if_above_custom_format_score"] == true),
		lit(bypass["minimum_custom_format_score"])}, nil
}

// ---- update ----

var scalarColumns = map[merge.Aggregate]map[string]string{
	merge.AggregateRegex:          {"pattern": "pattern", "regex101_id": "regex101_id", "description": "description"},
	merge.AggregateCustomFormat:   {"description": "description", "include_in_rename": "include_in_rename"},
	merge.AggregateQualityProfile: {"description": "description", "upgrades_allowed": "upgrades_allowed", "min_cf_score": "minimum_custom_format_score", "upgrade_until_score": "upgrade_until_score", "upgrade_score_increment": "upgrade_score_increment"},
}

func (e *emitter) update(kind merge.Aggregate, name string, before, after map[string]merge.Value) ([]string, error) {
	table := tableOf(kind)
	var out []string
	if kind == merge.AggregateDelayProfile {
		changed := false
		for _, p := range []string{"protocol", "usenet_delay", "torrent_delay", "bypass"} {
			changed = changed || before[p] != after[p]
		}
		if changed {
			old, err := delayColumns(before)
			if err != nil {
				return nil, err
			}
			next, err := delayColumns(after)
			if err != nil {
				return nil, err
			}
			cols := []string{"preferred_protocol", "usenet_delay", "torrent_delay", "bypass_if_highest_quality", "bypass_if_above_custom_format_score", "minimum_custom_format_score"}
			var set, guard []string
			for i, c := range cols {
				set = append(set, c+" = "+next[i])
				guard = append(guard, c+" IS "+old[i])
			}
			out = append(out, fmt.Sprintf("UPDATE delay_profiles SET %s WHERE name = %s AND %s;", strings.Join(set, ", "), lit(name), strings.Join(guard, " AND ")))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(scalarColumns[kind])) {
		if before[path] == after[path] {
			continue
		}
		col := scalarColumns[kind][path]
		out = append(out, fmt.Sprintf("UPDATE %s SET %s = %s WHERE name = %s AND %s IS %s;", table, col, valueLit(after[path]), lit(name), col, valueLit(before[path])))
	}
	switch kind {
	case merge.AggregateCustomFormat:
		b, a := keyed(before, "conditions"), keyed(after, "conditions")
		for _, key := range unionKeys(b, a) {
			if b[key] == a[key] {
				continue
			}
			if !b[key].IsAbsent() {
				out = append(out, e.dropPayload(name, key, b[key])...)
				out = append(out, fmt.Sprintf("DELETE FROM custom_format_conditions WHERE custom_format_name = %s AND name = %s;", lit(name), lit(key)))
			}
			if !a[key].IsAbsent() {
				stmts, err := e.condition(name, key, a[key])
				if err != nil {
					return nil, err
				}
				out = append(out, stmts...)
			}
		}
		b, a = keyed(before, "tests"), keyed(after, "tests")
		for _, key := range unionKeys(b, a) {
			if b[key] == a[key] {
				continue
			}
			title, typ, err := testKey(key)
			if err != nil {
				return nil, err
			}
			if !b[key].IsAbsent() {
				out = append(out, fmt.Sprintf("DELETE FROM custom_format_tests WHERE custom_format_name = %s AND title = %s AND type = %s;", lit(name), lit(title), lit(typ)))
			}
			if !a[key].IsAbsent() {
				stmt, err := e.test(name, key, a[key])
				if err != nil {
					return nil, err
				}
				out = append(out, stmt)
			}
		}
	case merge.AggregateDelayProfile:
		ext, err := e.delayExtension(name, before, after)
		if err != nil {
			return nil, err
		}
		out = append(out, ext...)
	case merge.AggregateQualityProfile:
		if before["delay_profile"] != after["delay_profile"] {
			link, err := e.delayLink(name, before["delay_profile"], after["delay_profile"])
			if err != nil {
				return nil, err
			}
			out = append(out, link...)
		}
		if before["items"] != after["items"] {
			out = append(out, fmt.Sprintf("DELETE FROM quality_profile_qualities WHERE quality_profile_name = %s;", lit(name)),
				fmt.Sprintf("DELETE FROM quality_groups WHERE quality_profile_name = %s;", lit(name)))
			items, err := e.items(name, after["items"])
			if err != nil {
				return nil, err
			}
			out = append(out, items...)
		}
		if before["language"] != after["language"] {
			out = append(out, fmt.Sprintf("DELETE FROM quality_profile_languages WHERE quality_profile_name = %s;", lit(name)))
			language, err := e.language(name, after["language"])
			if err != nil {
				return nil, err
			}
			out = append(out, language...)
		}
		b, a := keyed(before, "scores"), keyed(after, "scores")
		for _, key := range unionKeys(b, a) {
			if b[key] == a[key] {
				continue
			}
			stmts, err := e.score(name, key, b[key], a[key])
			if err != nil {
				return nil, err
			}
			out = append(out, stmts...)
		}
	}
	b, a := keyed(before, "tags"), keyed(after, "tags")
	for _, tag := range unionKeys(b, a) {
		if b[tag].IsAbsent() != a[tag].IsAbsent() {
			stmts, err := e.tag(kind, name, tag, !a[tag].IsAbsent())
			if err != nil {
				return nil, err
			}
			out = append(out, stmts...)
		}
	}
	return out, nil
}

// ErrReplayMismatch reports an emitted op whose replay does not yield the
// intended docs (PRF-059).
var ErrReplayMismatch = errors.New("the emitted op does not replay to the intended docs")

// VerifyReplay checks a prepared tree that includes an emitted op
// (PRF-059): every doc in want must decode to exactly its doc, ids is the
// name-to-id mapping once the publish applies, and no other doc may exist.
// For a created entity (in created) the decoder may add defaults, so its
// doc need only contain the intended fields.
func VerifyReplay(p *Prepared, ids map[Key]int64, want map[int64]map[string]merge.Value, created map[int64]bool) error {
	resolve := func(kind merge.Aggregate, name string) (int64, bool) {
		id, ok := ids[Key{kind, name}]
		return id, ok
	}
	var diffs []string
	seen := map[int64]bool{}
	for _, d := range p.Docs {
		id, ok := ids[Key{d.Kind, d.Name}]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("%s %q appears", d.Kind, d.Name))
			continue
		}
		seen[id] = true
		doc, _, err := d.Encode(resolve)
		if err != nil {
			return err
		}
		expected, ok := want[id]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("%s %q appears", d.Kind, d.Name))
			continue
		}
		for _, path := range unionKeys(expected, doc) {
			if expected[path] == doc[path] || created[id] && expected[path].IsAbsent() || unset(path, expected[path], doc[path]) {
				continue
			}
			diffs = append(diffs, fmt.Sprintf("%s %q %s: replay %s, intended %s", d.Kind, d.Name, path, doc[path], expected[path]))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if !seen[id] {
			diffs = append(diffs, fmt.Sprintf("entity %d is missing after replay", id))
		}
	}
	if len(diffs) > 0 {
		if len(diffs) > 20 {
			diffs = append(diffs[:20], fmt.Sprintf("and %d more", len(diffs)-20))
		}
		return fmt.Errorf("%w: %s", ErrReplayMismatch, strings.Join(diffs, "; "))
	}
	return nil
}

// unset reports that a removed delay setting, kept as null in the intended
// doc, replays as no row at all.
func unset(path string, expected, replayed merge.Value) bool {
	return (path == "delay_profile" || path == "delay_seconds") && replayed.IsAbsent() && decodeValue(expected) == nil
}

// PublishSchemaSpec is the schema dependency a first publish declares
// (PRF-063): the upstream schema bonnyread targets.
const PublishSchemaSpec = "^1.1.0"

// PublishExtensionSpec is the extension schema dependency a first publish
// declares when something it publishes needs it (PRF-063, PRF-071).
const PublishExtensionSpec = "^0.1.0"

// InitialFiles is the tree of a first publish (PRF-063): pcd.json with the
// schema dependency, ops/0.initial.sql and README.md. schemaURL is the
// upstream schema repository; tests pass a local one. extensionURL is the
// extension schema repository, or empty to stay Profilarr-compatible.
func InitialFiles(name, schemaURL, extensionURL string, op []byte) (map[string][]byte, error) {
	dependencies := map[string]string{schemaURL: PublishSchemaSpec}
	if extensionURL != "" {
		dependencies[extensionURL] = PublishExtensionSpec
	}
	manifest, err := json.MarshalIndent(map[string]any{
		"name": name, "version": "1.0.0",
		"description":  "Profiles published by bonnyread.",
		"dependencies": dependencies,
		"profilarr":    map[string]string{"minimum_version": "2.0.0"},
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	readme := "# " + name + "\n\nA profile database in the Profilarr Compliant Database (PCD) format, published by bonnyread.\n" +
		"Its ops replay on top of the schema named in pcd.json.\n"
	return map[string][]byte{"pcd.json": append(manifest, '\n'), "ops/0.initial.sql": op, "README.md": []byte(readme)}, nil
}
