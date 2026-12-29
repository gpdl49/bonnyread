// Package validate checks a whole profile aggregate before a user write or a
// conflict resolution is stored (PRF-035, PRF-042, PRF-101). It performs no
// I/O: the caller passes the effective entities of the entity's database.
//
// The checks are:
//   - the schema's CHECK rules re-expressed in Go: exactly one cutoff item,
//     upgrade_score_increment > 0, the delay-profile protocol and delay
//     pairing, and the bypass and minimum-score pairing;
//   - references (score custom formats, condition regexes, delay profiles,
//     autograb profiles) resolve to an entity of the right kind in the same
//     database (PRF-052);
//   - regex patterns are at most 4 KiB and compile through the production
//     normalise-and-compile path (PRF-098 to PRF-101);
//   - names are present and unique, case-insensitively, within the database
//     and kind (PRF-053).
//
// Upstream content may already break these rules: a pull records such
// problems without failing (PRF-025). A write is therefore rejected only for
// problems it introduces (see Introduced): an unrelated edit of an entity
// that carries an upstream problem still succeeds, but replacing an invalid
// value with another invalid value is rejected.
package validate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// MaxPatternBytes bounds a locally written regex pattern (PRF-101).
const MaxPatternBytes = 4 << 10

// ErrInvalidAggregate reports a candidate aggregate that breaks a rule.
var ErrInvalidAggregate = errors.New("invalid profile aggregate")

// Code identifies the rule a Problem breaks.
type Code string

const (
	CodeValueType        Code = "value_type"
	CodeRequired         Code = "required"
	CodeNameDuplicate    Code = "name_duplicate"
	CodeReferenceMissing Code = "reference_missing"
	CodeReferenceKind    Code = "reference_kind"
	CodePatternTooLong   Code = "pattern_too_long"
	CodePatternCompile   Code = "pattern_compile"
	CodeCutoff           Code = "cutoff"
	CodeItems            Code = "items"
	CodeScoreIncrement   Code = "upgrade_score_increment"
	CodeDelayProtocol    Code = "delay_protocol"
	CodeDelayBypass      Code = "delay_bypass"
	CodeDomain           Code = "domain"
)

// Problem is one broken rule at one path of the aggregate.
//
// Messages never contain the values of the aggregate, such as names or
// patterns, so they can be logged and returned next to an entity id.
type Problem struct {
	Code    Code
	Path    string
	Message string
	// sources lists, NUL-separated, the paths whose values decide the
	// problem. Introduced compares their values.
	sources string
}

func (p Problem) String() string { return fmt.Sprintf("%s: %s (%s)", p.Path, p.Message, p.Code) }

// Error lists the problems that reject a write. It matches
// ErrInvalidAggregate with errors.Is.
type Error struct{ Problems []Problem }

func (e *Error) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.String()
	}
	return ErrInvalidAggregate.Error() + ": " + strings.Join(parts, "; ")
}

func (e *Error) Is(target error) bool { return target == ErrInvalidAggregate }

// Entity is the identity of one effective entity of the database.
type Entity struct {
	ID   int64
	Kind merge.Aggregate
	Name string
}

// Database is the set of effective entities of one profile database. The
// entity being validated may be included; it is recognised by ID.
type Database struct {
	byID   map[int64]Entity
	byName map[nameKey][]int64
}

type nameKey struct {
	kind merge.Aggregate
	fold string
}

var folder = cases.Fold()

// FoldName is the case-insensitive key of an entity name (PcdEntity.name_fold).
func FoldName(name string) string { return folder.String(name) }

// NewDatabase indexes the entities of one database. Duplicate IDs are an
// error. Existing name collisions are allowed: upstream may hold them
// (PRF-025).
func NewDatabase(entities []Entity) (*Database, error) {
	db := &Database{byID: make(map[int64]Entity, len(entities)), byName: map[nameKey][]int64{}}
	for _, e := range entities {
		if e.ID <= 0 {
			return nil, fmt.Errorf("profile entity %q has no id", e.Name)
		}
		if _, dup := db.byID[e.ID]; dup {
			return nil, fmt.Errorf("profile entity id %d is listed twice", e.ID)
		}
		db.byID[e.ID] = e
		key := nameKey{e.Kind, FoldName(e.Name)}
		db.byName[key] = append(db.byName[key], e.ID)
	}
	return db, nil
}

// Validate returns every problem of the aggregate doc of kind a, whose
// entity id is self (0 for a new entity). doc maps each present path to its
// value, as merge.Edit takes a candidate and merge.Merge returns an
// effective state. Problems are sorted by path, then code, then message.
func Validate(db *Database, self int64, a merge.Aggregate, doc map[string]merge.Value) []Problem {
	if db == nil {
		db = &Database{}
	}
	v := validator{db: db, self: self, a: a}
	fields := map[string]map[string]merge.Value{}
	for path, value := range doc {
		if value.IsAbsent() {
			continue
		}
		parsed, err := merge.ParsePath(a, path)
		if err != nil {
			v.add(CodeValueType, path, "%v", err)
			continue
		}
		if fields[parsed.Field] == nil {
			fields[parsed.Field] = map[string]merge.Value{}
		}
		fields[parsed.Field][path] = value
	}
	v.fields = fields
	v.name()
	switch a {
	case merge.AggregateRegex:
		v.regex()
	case merge.AggregateCustomFormat:
		v.customFormat()
	case merge.AggregateQualityProfile:
		v.qualityProfile()
	case merge.AggregateDelayProfile:
		v.delayProfile()
	case merge.AggregateNaming:
		v.naming()
	case merge.AggregateMediaSettings:
		v.mediaSettings()
	case merge.AggregateQualitySize:
		v.qualitySize()
	case merge.AggregateAutograbRule:
		v.reference("profile", merge.AggregateQualityProfile)
		v.reference("delay_profile", merge.AggregateDelayProfile)
	}
	slices.SortFunc(v.problems, func(x, y Problem) int {
		return strings.Compare(x.Path+"\x00"+string(x.Code)+"\x00"+x.Message, y.Path+"\x00"+string(y.Code)+"\x00"+y.Message)
	})
	return slices.Compact(v.problems)
}

// Introduced returns the problems of the after doc that the before doc does
// not already have. A problem is already present only when before has a
// problem with the same code and path and every path that decides it holds
// the same value in both docs. Replacing an invalid value with another
// invalid value is therefore introduced, while an unrelated edit keeps an
// upstream problem without introducing it. beforeProblems and afterProblems
// are the results of Validate on beforeDoc and afterDoc.
func Introduced(beforeProblems []Problem, beforeDoc map[string]merge.Value, afterProblems []Problem, afterDoc map[string]merge.Value) []Problem {
	old := map[[2]string]bool{}
	for _, p := range beforeProblems {
		old[[2]string{string(p.Code), p.Path}] = true
	}
	var out []Problem
	for _, p := range afterProblems {
		if !old[[2]string{string(p.Code), p.Path}] || !unchanged(p, beforeDoc, afterDoc) {
			out = append(out, p)
		}
	}
	return out
}

func unchanged(p Problem, before, after map[string]merge.Value) bool {
	for _, path := range strings.Split(p.sources, "\x00") {
		if before[path] != after[path] {
			return false
		}
	}
	return true
}

// CheckWrite rejects a candidate that introduces a problem absent from the
// current effective state. current is nil for a new entity.
func CheckWrite(db *Database, self int64, a merge.Aggregate, current, candidate map[string]merge.Value) error {
	var before []Problem
	if current != nil {
		before = Validate(db, self, a, current)
	}
	return reject(Introduced(before, current, Validate(db, self, a, candidate), candidate))
}

func reject(problems []Problem) error {
	if len(problems) == 0 {
		return nil
	}
	return &Error{Problems: problems}
}

type validator struct {
	db       *Database
	self     int64
	a        merge.Aggregate
	fields   map[string]map[string]merge.Value
	problems []Problem
}

func (v *validator) add(code Code, path, format string, args ...any) {
	v.addFrom([]string{path}, code, path, format, args...)
}

// addFrom records a problem decided by the values at sources.
func (v *validator) addFrom(sources []string, code Code, path, format string, args ...any) {
	v.problems = append(v.problems, Problem{Code: code, Path: path, Message: fmt.Sprintf(format, args...), sources: strings.Join(sources, "\x00")})
}

// scalar returns the value of a scalar field.
func (v *validator) scalar(field string) (merge.Value, bool) {
	value, ok := v.fields[field][field]
	return value, ok
}

func (v *validator) members(field string) []string {
	return slices.Sorted(maps.Keys(v.fields[field]))
}

func decode(value merge.Value, out any) error {
	d := json.NewDecoder(bytes.NewReader(value.JSON()))
	d.UseNumber()
	return d.Decode(out)
}

func isNull(value merge.Value) bool { return value.String() == "null" }

func (v *validator) name() {
	value, ok := v.scalar("name")
	var name string
	if !ok || decode(value, &name) != nil || strings.TrimSpace(name) == "" {
		v.add(CodeRequired, "name", "the name must be a non-empty string")
		return
	}
	for _, id := range v.db.byName[nameKey{v.a, FoldName(name)}] {
		if id != v.self {
			v.add(CodeNameDuplicate, "name", "the name is already used by %s %d in this database", v.a, id)
			return
		}
	}
}

// resolve checks that id names an entity of kind want in the database.
func (v *validator) resolve(path string, id int64, want merge.Aggregate) {
	target, ok := v.db.byID[id]
	switch {
	case !ok:
		v.add(CodeReferenceMissing, path, "%s %d does not exist in this database", want, id)
	case target.Kind != want:
		v.add(CodeReferenceKind, path, "entity %d is a %s, not a %s", id, target.Kind, want)
	}
}

// reference checks an optional reference field; null means unset.
func (v *validator) reference(field string, want merge.Aggregate) {
	value, ok := v.scalar(field)
	if !ok || isNull(value) {
		return
	}
	id, err := strconv.ParseInt(value.String(), 10, 64)
	if err != nil || id <= 0 {
		v.add(CodeValueType, field, "the reference must be an entity id")
		return
	}
	v.resolve(field, id, want)
}

func (v *validator) regex() {
	value, ok := v.scalar("pattern")
	var pattern string
	if !ok || decode(value, &pattern) != nil || pattern == "" {
		v.add(CodeRequired, "pattern", "the pattern must be a non-empty string")
		return
	}
	if len(pattern) > MaxPatternBytes {
		// Not compiled: the bound also limits compile cost.
		v.add(CodePatternTooLong, "pattern", "the pattern is %d bytes; the limit is %d", len(pattern), MaxPatternBytes)
		return
	}
	if _, err := dotnetregex.Compile(pattern); err != nil {
		// regexp2 errors omit the pattern, but the normaliser's error
		// names the block taken from it.
		if errors.Is(err, dotnetregex.ErrUnknownBlock) {
			err = &dotnetregex.CompileError{Err: dotnetregex.ErrUnknownBlock}
		}
		v.add(CodePatternCompile, "pattern", "%v", err)
	}
}

func validDomain(d merge.Domain) bool {
	switch d {
	case merge.DomainAny, merge.DomainMovie, merge.DomainTV, merge.DomainMusic, merge.DomainBook,
		merge.DomainAudiobook, merge.DomainComic:
		return true
	}
	return false
}

func (v *validator) customFormat() {
	for _, path := range v.members("conditions") {
		var condition map[string]json.RawMessage
		if err := decode(v.fields["conditions"][path], &condition); err != nil {
			v.add(CodeValueType, path, "the condition must be an object")
			continue
		}
		v.announceCondition(path, condition)
		if raw, ok := condition["domain"]; ok {
			var domain string
			if json.Unmarshal(raw, &domain) != nil || !validDomain(merge.Domain(domain)) {
				v.add(CodeDomain, path, "unknown condition domain")
			}
		}
		raw, ok := condition["regex"]
		if !ok || string(raw) == "null" {
			continue
		}
		id, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || id <= 0 {
			v.add(CodeValueType, path, "the condition regex must be an entity id")
			continue
		}
		v.resolve(path, id, merge.AggregateRegex)
	}
}

// announceCondition checks the parameters of an announce-metadata condition
// of the extension schema (PRF-069, PRF-070). The values must be in the
// canonical form, or publishing could not reproduce them.
func (v *validator) announceCondition(path string, condition map[string]json.RawMessage) {
	var typ string
	if json.Unmarshal(condition["type"], &typ) != nil {
		return
	}
	switch pcdcodec.Announce(typ) {
	case pcdcodec.AnnounceRange:
		var bounds []int64
		for _, name := range []string{"min", "max"} {
			raw, ok := condition[name]
			if !ok {
				continue
			}
			n, err := strconv.ParseInt(string(raw), 10, 64)
			if err != nil || n < 0 || typ == "freeleech_percent" && n > 100 {
				v.add(CodeValueType, path, "a %s bound is out of range", typ)
				return
			}
			bounds = append(bounds, n)
		}
		if len(bounds) == 0 {
			v.add(CodeRequired, path, "a %s condition needs min or max", typ)
		} else if len(bounds) == 2 && bounds[0] > bounds[1] {
			v.add(CodeValueType, path, "min is above max")
		}
	case pcdcodec.AnnounceValues:
		var values []string
		if json.Unmarshal(condition["values"], &values) != nil || len(values) == 0 {
			v.add(CodeRequired, path, "a %s condition needs a list of values", typ)
			return
		}
		for i, value := range values {
			if !pcdcodec.AnnounceValueKnown(typ, value) || utf8.RuneCountInString(value) > pcdcodec.MaxConditionValue {
				v.add(CodeValueType, path, "value %d is not a %s value", i, typ)
			}
			if i > 0 && values[i-1] >= value {
				v.add(CodeValueType, path, "the values must be sorted and distinct")
			}
		}
	}
}

// item is one entry of a profile's ordered items (07-profiles §4).
type item struct {
	Quality *string `json:"quality"`
	Group   *struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
	} `json:"group"`
	Enabled bool `json:"enabled"`
	Cutoff  bool `json:"cutoff"`
}

func (v *validator) qualityProfile() {
	if value, ok := v.scalar("upgrade_score_increment"); !ok {
		v.add(CodeScoreIncrement, "upgrade_score_increment", "upgrade_score_increment is required")
	} else if n, err := strconv.ParseInt(value.String(), 10, 64); err != nil || n <= 0 {
		v.add(CodeScoreIncrement, "upgrade_score_increment", "upgrade_score_increment must be greater than 0")
	}
	v.reference("delay_profile", merge.AggregateDelayProfile)
	for _, path := range v.members("scores") {
		parsed, _ := merge.ParsePath(v.a, path)
		id, _ := strconv.ParseInt(parsed.Key, 10, 64)
		v.resolve(path, id, merge.AggregateCustomFormat)
	}
	v.items()
}

func (v *validator) items() {
	const path = "items"
	value, ok := v.scalar(path)
	if !ok {
		v.add(CodeItems, path, "the profile has no items")
		return
	}
	var items []item
	if err := decode(value, &items); err != nil {
		v.add(CodeValueType, path, "items must be a list of quality or group objects")
		return
	}
	cutoffs, enabled := 0, 0
	qualities, groups := map[string]bool{}, map[string]bool{}
	quality := func(i int, q string) {
		switch {
		case q == "":
			v.add(CodeItems, path, "item %d has an empty quality", i)
		case qualities[q]:
			v.add(CodeItems, path, "item %d repeats a quality", i)
		}
		qualities[q] = true
	}
	for i, it := range items {
		switch {
		case (it.Quality == nil) == (it.Group == nil):
			v.add(CodeItems, path, "item %d must have exactly one of quality and group", i)
			continue
		case it.Quality != nil:
			quality(i, *it.Quality)
		default:
			name := FoldName(it.Group.Name)
			switch {
			case strings.TrimSpace(it.Group.Name) == "":
				v.add(CodeItems, path, "group item %d has no name", i)
			case groups[name]:
				v.add(CodeItems, path, "group item %d repeats a group name", i)
			}
			groups[name] = true
			if len(it.Group.Members) == 0 {
				v.add(CodeItems, path, "group item %d has no members", i)
			}
			for _, q := range it.Group.Members {
				quality(i, q)
			}
		}
		if it.Enabled {
			enabled++
		}
		if it.Cutoff {
			cutoffs++
			if !it.Enabled {
				v.add(CodeCutoff, path, "the cutoff item %d is not enabled", i)
			}
		}
	}
	if enabled == 0 {
		v.add(CodeItems, path, "the profile has no enabled item")
	}
	if cutoffs != 1 {
		v.add(CodeCutoff, path, "the profile has %d cutoff items; it needs exactly one", cutoffs)
	}
}

// Preferred protocols of the PCD delay_profiles schema.
const (
	PreferUsenet  = "prefer_usenet"
	PreferTorrent = "prefer_torrent"
	OnlyUsenet    = "only_usenet"
	OnlyTorrent   = "only_torrent"
)

func (v *validator) delay(field string) (present bool) {
	value, ok := v.scalar(field)
	if !ok {
		return false
	}
	if n, err := strconv.ParseInt(value.String(), 10, 64); err != nil || n < 0 {
		v.add(CodeDelayProtocol, field, "%s must not be negative", field)
	}
	return true
}

// delayProfile re-expresses the PCD delay_profiles CHECK constraints: an
// only-protocol has no delay for the other protocol, a preferred protocol has
// both, and the minimum score is set exactly when the score bypass is on.
// The protocol object holds preferred_protocol; the bypass object holds
// bypass_if_highest_quality, bypass_if_above_custom_format_score and
// minimum_custom_format_score, as the PCD columns are named.
func (v *validator) delayProfile() {
	v.delayExtension()
	usenet, torrent := v.delay("usenet_delay"), v.delay("torrent_delay")
	pairing := []string{"protocol", "usenet_delay", "torrent_delay"}
	value, ok := v.scalar("protocol")
	var protocol struct {
		Preferred string `json:"preferred_protocol"`
	}
	if !ok || decode(value, &protocol) != nil {
		v.add(CodeRequired, "protocol", "the protocol must be an object with preferred_protocol")
	} else {
		switch protocol.Preferred {
		case PreferUsenet, PreferTorrent:
			if !usenet || !torrent {
				v.addFrom(pairing, CodeDelayProtocol, "protocol", "%s needs both usenet_delay and torrent_delay", protocol.Preferred)
			}
		case OnlyUsenet:
			if !usenet || torrent {
				v.addFrom(pairing, CodeDelayProtocol, "protocol", "only_usenet needs usenet_delay and no torrent_delay")
			}
		case OnlyTorrent:
			if !torrent || usenet {
				v.addFrom(pairing, CodeDelayProtocol, "protocol", "only_torrent needs torrent_delay and no usenet_delay")
			}
		default:
			v.add(CodeDelayProtocol, "protocol", "unknown preferred_protocol")
		}
	}
	value, ok = v.scalar("bypass")
	if !ok {
		return
	}
	var bypass struct {
		HighestQuality *bool       `json:"bypass_if_highest_quality"`
		AboveScore     *bool       `json:"bypass_if_above_custom_format_score"`
		MinScore       json.Number `json:"minimum_custom_format_score"`
	}
	if err := decode(value, &bypass); err != nil {
		v.add(CodeValueType, "bypass", "the bypass must be an object of flags and minimum_custom_format_score")
		return
	}
	if bypass.HighestQuality == nil || bypass.AboveScore == nil {
		v.add(CodeDelayBypass, "bypass", "both bypass flags are required")
		return
	}
	hasMin := bypass.MinScore != ""
	if hasMin {
		if _, err := bypass.MinScore.Int64(); err != nil {
			v.add(CodeDelayBypass, "bypass", "minimum_custom_format_score must be an integer")
		}
	}
	if *bypass.AboveScore != hasMin {
		v.add(CodeDelayBypass, "bypass", "minimum_custom_format_score is set exactly when bypass_if_above_custom_format_score is on")
	}
}

// maxSlotLength is the width of bx_delay_profile_slots.slot.
const maxSlotLength = 50

// delayExtension checks the extension-schema fields: slot names fit their
// column, and delay_seconds states all three protocols, usenet and torrent
// null or not negative and ddl not negative.
func (v *validator) delayExtension() {
	for _, path := range v.members("slots") {
		parsed, _ := merge.ParsePath(v.a, path)
		if strings.TrimSpace(parsed.Key) == "" || utf8.RuneCountInString(parsed.Key) > maxSlotLength {
			v.add(CodeValueType, path, "a slot name has 1 to %d characters", maxSlotLength)
		}
	}
	value, ok := v.scalar("delay_seconds")
	if !ok || isNull(value) {
		return
	}
	var seconds map[string]*json.Number
	if decode(value, &seconds) != nil || len(seconds) != 3 {
		v.add(CodeValueType, "delay_seconds", "delay_seconds must hold usenet, torrent and ddl")
		return
	}
	for _, protocol := range []string{"usenet", "torrent", "ddl"} {
		n, ok := seconds[protocol]
		if !ok || n == nil && protocol == "ddl" {
			v.add(CodeValueType, "delay_seconds", "delay_seconds must hold usenet, torrent and ddl")
			return
		}
		if n == nil {
			continue
		}
		if x, err := n.Int64(); err != nil || x < 0 {
			v.add(CodeDelayProtocol, "delay_seconds", "%s delay seconds must not be negative", protocol)
		}
	}
}
