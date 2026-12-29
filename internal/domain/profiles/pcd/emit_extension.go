package pcd

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// Announce conditions and delay settings the upstream schema cannot express
// are written to the extension schema's bx_ tables, and only when the target
// declares it
// (PRF-068, PRF-069, PRF-071). Statements are emitted only for values the
// docs hold, so an op never names a table it has no use for.

func needsExtension(what string) error {
	return fmt.Errorf("%w: %s needs the extension schema", ErrNotPublishable, what)
}

// NeedsExtension reports whether publishing changes needs the extension
// schema.
func NeedsExtension(changes []EmitChange) bool {
	return slices.ContainsFunc(changes, func(c EmitChange) bool {
		switch c.Kind {
		case merge.AggregateCustomFormat:
			for key, v := range keyed(c.After, "conditions") {
				if c.Before["conditions["+key+"]"] != v && pcdcodec.Announce(conditionType(v)) != pcdcodec.NotAnnounce {
					return true
				}
			}
			return false
		case merge.AggregateQualityProfile:
			return decodeValue(c.After["delay_profile"]) != nil
		case merge.AggregateDelayProfile:
			return decodeValue(c.After["delay_seconds"]) != nil || len(keyed(c.After, "tags")) > 0 || len(keyed(c.After, "slots")) > 0
		}
		return false
	})
}

func conditionType(v merge.Value) string {
	c, _ := decodeValue(v).(map[string]any)
	typ, _ := c["type"].(string)
	return typ
}

var announceTables = map[pcdcodec.ConditionShape]string{
	pcdcodec.AnnouncePattern: "bx_condition_patterns",
	pcdcodec.AnnounceRange:   "bx_condition_ranges",
	pcdcodec.AnnounceValues:  "bx_condition_values",
}

// announcePayload writes the bx_ rows of one announce condition. Its
// custom_format_conditions row is already written.
func (e *emitter) announcePayload(format, name, typ string, c map[string]any) ([]string, error) {
	if !e.extension {
		return nil, needsExtension("a " + typ + " condition")
	}
	shape := pcdcodec.Announce(typ)
	insert := func(columns string, values ...string) string {
		return fmt.Sprintf("INSERT INTO %s (custom_format_name, condition_name, %s) VALUES (%s, %s, %s);",
			announceTables[shape], columns, lit(format), lit(name), strings.Join(values, ", "))
	}
	switch shape {
	case pcdcodec.AnnouncePattern:
		regex, err := e.ref(c["regex"], "condition "+name)
		if err != nil {
			return nil, err
		}
		return []string{insert("regular_expression_name", lit(regex))}, nil
	case pcdcodec.AnnounceRange:
		return []string{insert("min_value, max_value", lit(c["min"]), lit(c["max"]))}, nil
	case pcdcodec.AnnounceValues:
		values, _ := c["values"].([]any)
		var out []string
		for _, v := range values {
			value, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%w: condition %q has a value that is not text", ErrNotPublishable, name)
			}
			out = append(out, insert("value", lit(value)))
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("%w: condition %q has no value", ErrNotPublishable, name)
		}
		return out, nil
	}
	return nil, nil
}

// dropPayload deletes the bx_ rows of a removed or replaced condition,
// whatever the delete action of the extension schema's foreign keys.
func (e *emitter) dropPayload(format, name string, v merge.Value) []string {
	table := announceTables[pcdcodec.Announce(conditionType(v))]
	if !e.extension || table == "" {
		return nil
	}
	return []string{fmt.Sprintf("DELETE FROM %s WHERE custom_format_name = %s AND condition_name = %s;", table, lit(format), lit(name))}
}

// delayLink writes a change of a quality profile's delay_profile.
func (e *emitter) delayLink(profile string, before, after merge.Value) ([]string, error) {
	old, next := decodeValue(before), decodeValue(after)
	if old == nil && next == nil {
		return nil, nil
	}
	if !e.extension {
		return nil, needsExtension("a profile's delay profile")
	}
	where := "quality_profile_name = " + lit(profile)
	// The old name guards the change; a delay profile this publish deletes
	// has none left.
	if old != nil {
		if name, err := e.ref(old, "delay_profile"); err == nil {
			where += " AND delay_profile_name = " + lit(name)
		}
	}
	if next == nil {
		return []string{fmt.Sprintf("DELETE FROM bx_quality_profile_delay_profiles WHERE %s;", where)}, nil
	}
	name, err := e.ref(next, "delay_profile")
	if err != nil {
		return nil, err
	}
	if old == nil {
		return []string{fmt.Sprintf("INSERT INTO bx_quality_profile_delay_profiles (quality_profile_name, delay_profile_name) VALUES (%s, %s);",
			lit(profile), lit(name))}, nil
	}
	return []string{fmt.Sprintf("UPDATE bx_quality_profile_delay_profiles SET delay_profile_name = %s WHERE %s;", lit(name), where)}, nil
}

var secondsColumns = []string{"usenet_delay_s", "torrent_delay_s", "ddl_delay_s"}

func secondsLits(v any) []string {
	m, _ := v.(map[string]any)
	ddl := m["ddl"]
	if ddl == nil {
		ddl = 0
	}
	return []string{lit(m["usenet"]), lit(m["torrent"]), lit(ddl)}
}

// delayExtension writes a change of a delay profile's slots and seconds;
// its tags go through tag.
func (e *emitter) delayExtension(name string, before, after map[string]merge.Value) ([]string, error) {
	var out []string
	b, a := keyed(before, "slots"), keyed(after, "slots")
	for _, slot := range unionKeys(b, a) {
		if b[slot].IsAbsent() == a[slot].IsAbsent() {
			continue
		}
		if !e.extension {
			return nil, needsExtension("a delay profile's slots")
		}
		if a[slot].IsAbsent() {
			out = append(out, fmt.Sprintf("DELETE FROM bx_delay_profile_slots WHERE delay_profile_name = %s AND slot = %s;", lit(name), lit(slot)))
		} else {
			out = append(out, fmt.Sprintf("INSERT OR IGNORE INTO bx_delay_profile_slots (delay_profile_name, slot) VALUES (%s, %s);", lit(name), lit(slot)))
		}
	}
	old, next := decodeValue(before["delay_seconds"]), decodeValue(after["delay_seconds"])
	if before["delay_seconds"] == after["delay_seconds"] || old == nil && next == nil {
		return out, nil
	}
	if !e.extension {
		return nil, needsExtension("delays in seconds")
	}
	if old == nil {
		return append(out, fmt.Sprintf("INSERT INTO bx_delay_profile_seconds (delay_profile_name, %s) VALUES (%s, %s);",
			strings.Join(secondsColumns, ", "), lit(name), strings.Join(secondsLits(next), ", "))), nil
	}
	guard := []string{"delay_profile_name = " + lit(name)}
	for i, value := range secondsLits(old) {
		guard = append(guard, secondsColumns[i]+" IS "+value)
	}
	if next == nil {
		return append(out, fmt.Sprintf("DELETE FROM bx_delay_profile_seconds WHERE %s;", strings.Join(guard, " AND "))), nil
	}
	var set []string
	for i, value := range secondsLits(next) {
		set = append(set, secondsColumns[i]+" = "+value)
	}
	return append(out, fmt.Sprintf("UPDATE bx_delay_profile_seconds SET %s WHERE %s;", strings.Join(set, ", "), strings.Join(guard, " AND "))), nil
}

// dropExtension deletes the extension rows of a deleted aggregate, whatever
// the delete action of the extension schema's foreign keys.
func (e *emitter) dropExtension(kind merge.Aggregate, before map[string]merge.Value) []string {
	if !e.extension {
		return nil
	}
	var out []string
	drop := func(table, column string) {
		out = append(out, fmt.Sprintf("DELETE FROM %s WHERE %s = %s;", table, column, lit(docText(before, nil, "name"))))
	}
	switch kind {
	case merge.AggregateCustomFormat:
		conditions := keyed(before, "conditions")
		for _, key := range slices.Sorted(maps.Keys(conditions)) {
			out = append(out, e.dropPayload(docText(before, nil, "name"), key, conditions[key])...)
		}
	case merge.AggregateQualityProfile:
		if decodeValue(before["delay_profile"]) != nil {
			drop("bx_quality_profile_delay_profiles", "quality_profile_name")
		}
	case merge.AggregateDelayProfile:
		members := map[string]string{"tags": "bx_delay_profile_tags", "slots": "bx_delay_profile_slots"}
		for _, field := range slices.Sorted(maps.Keys(members)) {
			if len(keyed(before, field)) > 0 {
				drop(members[field], "delay_profile_name")
			}
		}
		if decodeValue(before["delay_seconds"]) != nil {
			drop("bx_delay_profile_seconds", "delay_profile_name")
		}
	}
	return out
}
