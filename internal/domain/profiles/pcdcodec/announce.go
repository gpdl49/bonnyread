package pcdcodec

import "slices"

// ConditionShape is the parameter shape of an announce-metadata condition of
// the extension schema (PRF-069).
type ConditionShape uint8

const (
	// NotAnnounce is every condition type of the upstream schema and unknown
	// types.
	NotAnnounce ConditionShape = iota
	// AnnouncePattern holds "regex" (bx_condition_patterns).
	AnnouncePattern
	// AnnounceRange holds "min" and/or "max", inclusive integers
	// (bx_condition_ranges).
	AnnounceRange
	// AnnounceValues holds "values", a sorted list of distinct strings
	// (bx_condition_values).
	AnnounceValues
	// AnnounceFlag holds no parameter.
	AnnounceFlag
)

// MaxConditionValue is the width of bx_condition_values.value.
const MaxConditionValue = 200

// Prefixes of the portable indexer scope (PRF-070).
const (
	IndexerTagPrefix        = "tag:"
	IndexerDefinitionPrefix = "definition:"
)

// Announce returns the parameter shape of a condition type.
func Announce(typ string) ConditionShape {
	switch typ {
	case "uploader":
		return AnnouncePattern
	case "freeleech_percent", "seeders", "leechers", "age":
		return AnnounceRange
	case "announce_type", "origin", "protocol", "indexer", "category", "tracker_tags":
		return AnnounceValues
	case "scene":
		return AnnounceFlag
	}
	return NotAnnounce
}

var announceEnums = map[string][]string{
	"announce_type": {"new", "checked", "promo", "resurrected"},
	"origin":        {"scene", "p2p", "internal", "user"},
	"protocol":      {"usenet", "torrent", "ddl"},
}

// AnnounceValueKnown reports whether value is allowed for a values type.
// Category and tracker tags are free text; an indexer is scoped by tag or
// definition id, never by a local id.
func AnnounceValueKnown(typ, value string) bool {
	if value == "" {
		return false
	}
	if enum, ok := announceEnums[typ]; ok {
		return slices.Contains(enum, value)
	}
	if typ == "indexer" {
		for _, prefix := range []string{IndexerTagPrefix, IndexerDefinitionPrefix} {
			if len(value) > len(prefix) && value[:len(prefix)] == prefix {
				return true
			}
		}
		return false
	}
	return true
}
