package merge

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Aggregate is the kind of entity a path belongs to (07-profiles §4
// PcdEntity.kind).
type Aggregate string

const (
	AggregateRegex          Aggregate = "regex"
	AggregateCustomFormat   Aggregate = "custom_format"
	AggregateQualityProfile Aggregate = "quality_profile"
	AggregateDelayProfile   Aggregate = "delay_profile"
	AggregateNaming         Aggregate = "naming"
	AggregateMediaSettings  Aggregate = "media_settings"
	AggregateQualitySize    Aggregate = "quality_size"
	AggregateTestEntity     Aggregate = "test_entity"
	AggregateAutograbRule   Aggregate = "autograb_rule"
)

// Domain is a score domain (PRF-080).
type Domain string

const (
	DomainAny       Domain = "*"
	DomainMovie     Domain = "movie"
	DomainTV        Domain = "tv"
	DomainMusic     Domain = "music"
	DomainBook      Domain = "book"
	DomainAudiobook Domain = "audiobook"
	DomainAdult     Domain = "adult"
	DomainComic     Domain = "comic"
)

func (d Domain) valid() bool {
	switch d {
	case DomainAny, DomainMovie, DomainTV, DomainMusic, DomainBook, DomainAudiobook, DomainAdult, DomainComic:
		return true
	}
	return false
}

// Path addresses one value inside an entity (PRF-033). Its text form is
//
//	field                    upgrades_allowed
//	field[key]               conditions[HDR], tags[hd]
//	tests[title|domain]      tests[Movie.2020.1080p|movie]
//	scores[cf id][domain]    scores[7][*]
//
// Keys are stored exactly, without escaping. The text form is still
// unambiguous: a key ends at the final bracket, and a test domain, which
// never contains "|", follows the last "|". Paths are comparable with ==.
type Path struct {
	Field string
	// Key is the stable member key: a name, a tag, a test title, or the
	// decimal custom format id of a score.
	Key    string
	Domain Domain
}

// ScorePath addresses a profile's score for a custom format in one domain.
func ScorePath(customFormatID int64, domain Domain) Path {
	return Path{Field: "scores", Key: strconv.FormatInt(customFormatID, 10), Domain: domain}
}

// String returns the text form stored in Patch.Path.
func (p Path) String() string {
	switch {
	case p.Field == "scores":
		return p.Field + "[" + p.Key + "][" + string(p.Domain) + "]"
	case p.Domain != "":
		return p.Field + "[" + p.Key + "|" + string(p.Domain) + "]"
	case p.Key != "":
		return p.Field + "[" + p.Key + "]"
	default:
		return p.Field
	}
}

type fieldKind int

const (
	kindScalar fieldKind = iota
	kindEntity           // the create and delete pseudo-paths
	kindTag
	kindMember
	kindTest
	kindScore
)

type fieldSpec struct {
	kind  fieldKind
	value func(Value) bool
	want  string
	// optional scalars accept null, which means unset.
	optional bool
	// localOnly fields are never published (PRF-070).
	localOnly bool
}

func scalar(value func(Value) bool, want string) fieldSpec {
	return fieldSpec{value: value, want: want}
}

func optional(spec fieldSpec) fieldSpec {
	spec.optional = true
	return spec
}

func member(kind fieldKind, spec fieldSpec) fieldSpec {
	spec.kind = kind
	return spec
}

var (
	text      = scalar(func(v Value) bool { return strings.HasPrefix(v.canonical, `"`) }, "a string")
	boolean   = scalar(func(v Value) bool { return v.canonical == "true" || v.canonical == "false" }, "a boolean")
	integer   = scalar(func(v Value) bool { _, err := strconv.ParseInt(v.canonical, 10, 64); return err == nil }, "an integer")
	reference = scalar(func(v Value) bool { return validID(v.canonical) }, "an entity id")
	object    = scalar(func(v Value) bool { return strings.HasPrefix(v.canonical, "{") }, "an object")
	list      = scalar(func(v Value) bool { return strings.HasPrefix(v.canonical, "[") }, "a list")
	present   = scalar(func(v Value) bool { return v.canonical == "true" }, "true")
)

// commonFields apply to every aggregate.
var commonFields = map[string]fieldSpec{
	"name":        text,
	"description": text,
	"tags":        member(kindTag, present),
	"create":      member(kindEntity, object),
	"delete":      member(kindEntity, object),
}

// aggregateFields is the path table of PRF-033. A naming preset holds the
// fields of its media kind, so each is optional.
var aggregateFields = map[Aggregate]map[string]fieldSpec{
	AggregateRegex: {
		"pattern":     text,
		"regex101_id": optional(text),
	},
	AggregateCustomFormat: {
		"include_in_rename": boolean,
		"conditions":        member(kindMember, object),
		"tests":             member(kindTest, object),
	},
	AggregateQualityProfile: {
		"upgrades_allowed":        boolean,
		"min_cf_score":            integer,
		"upgrade_until_score":     integer,
		"upgrade_score_increment": integer,
		"language":                optional(text),
		"delay_profile":           optional(reference),
		"items":                   list,
		"scores":                  member(kindScore, integer),
	},
	AggregateDelayProfile: {
		// Objects, because each is paired with the values it constrains.
		"protocol":      object,
		"bypass":        object,
		"usenet_delay":  integer,
		"torrent_delay": integer,
		// Extension schema (PRF-069): the video version slots the profile
		// is limited to, and delays in seconds that replace the minutes.
		"slots":         member(kindTag, present),
		"delay_seconds": optional(object),
	},
	AggregateNaming: {
		"rename":                          boolean,
		"replace_illegal_characters":      boolean,
		"colon_replacement_format":        text,
		"custom_colon_replacement_format": optional(text),
		"movie_format":                    text,
		"movie_folder_format":             text,
		"standard_episode_format":         text,
		"daily_episode_format":            text,
		"anime_episode_format":            text,
		"series_folder_format":            text,
		"season_folder_format":            text,
		"multi_episode_style":             text,
	},
	AggregateMediaSettings: {
		"propers_repacks":   text,
		"enable_media_info": boolean,
	},
	AggregateQualitySize: {"rows": member(kindMember, object)},
	AggregateTestEntity:  {},
	AggregateAutograbRule: {
		"scope":         object,
		"profile":       optional(reference),
		"identity":      text,
		"upgrade":       text,
		"delay_profile": optional(reference),
		"priority":      integer,
		"action_ref":    {value: func(Value) bool { return true }, optional: true, localOnly: true},
		"conditions":    member(kindMember, object),
		"limits":        member(kindMember, fieldSpec{value: func(v Value) bool { return v.canonical != "null" }, want: "a value"}),
	},
}

// Fields lists the path fields of an aggregate in order, or nil when the
// aggregate is unknown.
func (a Aggregate) Fields() []string {
	own, ok := aggregateFields[a]
	if !ok {
		return nil
	}
	return slices.Sorted(func(yield func(string) bool) {
		for _, fields := range []map[string]fieldSpec{commonFields, own} {
			for field := range maps.Keys(fields) {
				if !yield(field) {
					return
				}
			}
		}
	})
}

func (a Aggregate) spec(field string) (fieldSpec, error) {
	own, ok := aggregateFields[a]
	if !ok {
		return fieldSpec{}, invalid("unknown aggregate %q", a)
	}
	if spec, ok := own[field]; ok {
		return spec, nil
	}
	if spec, ok := commonFields[field]; ok {
		return spec, nil
	}
	return fieldSpec{}, invalid("%s has no path field %q", a, field)
}

// ParsePath parses and checks the text form of a path of one aggregate.
// Every accepted text is canonical: ParsePath(a, s).String() == s.
func ParsePath(a Aggregate, s string) (Path, error) {
	field, rest, bracketed := strings.Cut(s, "[")
	path := Path{Field: field}
	spec, err := a.spec(field)
	if err != nil {
		return Path{}, err
	}
	if bracketed {
		key, closed := strings.CutSuffix(rest, "]")
		if !closed {
			return Path{}, invalid("path %q has no closing bracket", s)
		}
		if key == "" {
			return Path{}, invalid("path %q has an empty key", s)
		}
		path.Key = key
		separator := ""
		switch spec.kind {
		case kindTest:
			separator = "|"
		case kindScore:
			separator = "]["
		}
		if separator != "" {
			i := strings.LastIndex(key, separator)
			if i < 0 {
				return Path{}, invalid("path %q has no domain", s)
			}
			path.Key, path.Domain = key[:i], Domain(key[i+len(separator):])
		}
	}
	if err := a.CheckPath(path); err != nil {
		return Path{}, err
	}
	return path, nil
}

// CheckPath checks that a path addresses a value of the aggregate.
func (a Aggregate) CheckPath(p Path) error {
	spec, err := a.spec(p.Field)
	if err != nil {
		return err
	}
	if spec.kind == kindScalar || spec.kind == kindEntity {
		if p.Key != "" || p.Domain != "" {
			return invalid("path field %q takes no key", p.Field)
		}
		return nil
	}
	if p.Key == "" {
		return invalid("path field %q needs a key", p.Field)
	}
	if !utf8.ValidString(p.Key) || strings.ContainsRune(p.Key, 0) {
		return invalid("the key of path field %q is not valid text", p.Field)
	}
	switch spec.kind {
	case kindScore:
		if !validID(p.Key) {
			return invalid("score key %q is not a custom format id", p.Key)
		}
		if !p.Domain.valid() {
			return invalid("unknown score domain %q", p.Domain)
		}
	case kindTest:
		// A test title is parsed for one kind, so "*" is not a test domain
		// (PRF-090).
		if !p.Domain.valid() || p.Domain == DomainAny {
			return invalid("unknown test domain %q", p.Domain)
		}
	default:
		if p.Domain != "" {
			return invalid("path field %q takes no domain", p.Field)
		}
	}
	return nil
}

// ValidatePatch checks a patch against the path table of its aggregate: the
// path, the operation the path allows, and the JSON type of the value. It
// also accepts entity-level create and delete patches, which Merge rejects.
// Value ranges, object members and references belong to the validation of the
// whole aggregate (PRF-035).
func ValidatePatch(a Aggregate, p Patch) error {
	if err := validateHeader(p); err != nil {
		return err
	}
	path, err := ParsePath(a, p.Path)
	if err != nil {
		return err
	}
	spec, err := a.spec(path.Field)
	if err != nil {
		return err
	}
	allowed := false
	switch spec.kind {
	case kindScalar:
		allowed = p.Op == OpSet
	case kindEntity:
		allowed = string(p.Op) == path.Field
	case kindTag:
		allowed = p.Op == OpAdd || p.Op == OpRemove
	default:
		allowed = p.Op == OpSet || p.Op == OpAdd || p.Op == OpRemove
	}
	if !allowed {
		return invalid("operation %q is not allowed on path %q", p.Op, p.Path)
	}
	if spec.localOnly && p.Layer != LayerLocal {
		return invalid("path %q is local only", p.Path)
	}
	if p.Op == OpCreate && !p.Base.IsAbsent() {
		return invalid("create has a base value")
	}
	// Any other tag base could conflict, and tags never do (PRF-034).
	if spec.kind == kindTag && !p.Base.IsAbsent() && !spec.value(p.Base) {
		return invalid("the base of path %q must be absent or %s", p.Path, spec.want)
	}
	if p.Op == OpRemove || p.Op == OpDelete {
		if !p.Value.IsAbsent() {
			return invalid("%s on path %q has a value", p.Op, p.Path)
		}
		return nil
	}
	if p.Value.IsAbsent() {
		return invalid("%s on path %q has no value", p.Op, p.Path)
	}
	if spec.optional && p.Value.canonical == "null" {
		return nil
	}
	if !spec.value(p.Value) {
		return invalid("path %q needs %s", p.Path, spec.want)
	}
	return nil
}

// validID accepts only the canonical decimal form, so that one entity has one
// key.
func validID(s string) bool {
	id, err := strconv.ParseInt(s, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == s
}
