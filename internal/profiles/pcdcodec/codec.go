// Package pcdcodec translates between PCD strings and bonnyread's canonical
// values (07-profiles §3.13, PRF-078). It runs only at the PCD boundary:
// when a pull decodes replayed tables and when publishing encodes them.
//
// Covered: languages (PCD names ↔ the ISO 639 codes of EVL-035), score
// domains (PCD arr_type ↔ domain, PRF-080) and video qualities (PCD names
// are the canonical quality ids). Source, resolution, modifier, release type
// and indexer flag values are the canonical values already (the condition
// engine reads PCD names), so they pass through unchanged.
package pcdcodec

import (
	"maps"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/profiles/merge"
)

// languages maps the lower-cased PCD language names of the upstream schema
// (ops/1.languages.sql) to canonical codes.
var languages = map[string]string{
	"original": "original", "any": "any", "unknown": "Unknown",
	"english": "en", "french": "fr", "spanish": "es", "german": "de", "italian": "it",
	"danish": "da", "dutch": "nl", "japanese": "ja", "icelandic": "is", "chinese": "zh",
	"russian": "ru", "polish": "pl", "vietnamese": "vi", "swedish": "sv", "norwegian": "no",
	"finnish": "fi", "turkish": "tr", "portuguese": "pt", "flemish": "nl-BE", "greek": "el",
	"korean": "ko", "hungarian": "hu", "hebrew": "he", "lithuanian": "lt", "czech": "cs",
	"hindi": "hi", "romanian": "ro", "thai": "th", "bulgarian": "bg", "portuguese (brazil)": "pt-BR",
	"arabic": "ar", "ukrainian": "uk", "persian": "fa", "bengali": "bn", "slovak": "sk",
	"latvian": "lv", "spanish (latino)": "es-419", "catalan": "ca", "croatian": "hr",
	"serbian": "sr", "bosnian": "bs", "estonian": "et", "tamil": "ta", "indonesian": "id",
	"telugu": "te", "macedonian": "mk", "slovenian": "sl", "malayalam": "ml", "kannada": "kn",
	"albanian": "sq", "afrikaans": "af", "marathi": "mr", "tagalog": "tl", "urdu": "ur",
	"romansh": "rm", "mongolian": "mn", "georgian": "ka", "azerbaijani": "az", "uzbek": "uz",
	"malay": "ms",
}

// languageNames is the encode direction, keyed by canonical code.
var languageNames = func() map[string]string {
	out := make(map[string]string, len(languages))
	for name, code := range languages {
		out[code] = name
	}
	return out
}()

// Language decodes a PCD language name. PCD compares names
// case-insensitively; the canonical code is case-sensitive.
func Language(name string) (string, bool) {
	code, ok := languages[strings.ToLower(strings.TrimSpace(name))]
	return code, ok
}

// LanguageName encodes a canonical code as the lower-cased PCD name.
func LanguageName(code string) (string, bool) {
	name, ok := languageNames[code]
	return name, ok
}

// Languages lists every canonical language code, sorted.
func Languages() []string { return slices.Sorted(maps.Keys(languageNames)) }

// Domain decodes a PCD arr_type into a score domain (PRF-080).
func Domain(arrType string) (merge.Domain, bool) {
	switch arrType {
	case "all":
		return merge.DomainAny, true
	case "radarr":
		return merge.DomainMovie, true
	case "sonarr":
		return merge.DomainTV, true
	case "lidarr":
		return merge.DomainMusic, true
	case "readarr":
		return merge.DomainBook, true
	case "whisparr":
		return merge.DomainAdult, true
	}
	return "", false
}

// ArrType encodes a score domain as a PCD arr_type. The audiobook and comic
// domains need the extension schema and have no upstream arr_type.
func ArrType(d merge.Domain) (string, bool) {
	switch d {
	case merge.DomainAny:
		return "all", true
	case merge.DomainMovie:
		return "radarr", true
	case merge.DomainTV:
		return "sonarr", true
	case merge.DomainMusic:
		return "lidarr", true
	case merge.DomainBook:
		return "readarr", true
	case merge.DomainAdult:
		return "whisparr", true
	}
	return "", false
}

// TestDomain decodes custom_format_tests.type.
func TestDomain(kind string) (merge.Domain, bool) {
	switch kind {
	case "movie":
		return merge.DomainMovie, true
	case "series":
		return merge.DomainTV, true
	}
	return "", false
}

// Quality reports whether a PCD quality name is a known canonical quality.
// PCD quality names are the canonical ids.
func Quality(name string) bool {
	_, ok := quality.Lookup(name)
	return ok
}

// kindless lists PCD seed qualities no media kind has (design/profiles.md
// §3.7.1: HDTV-480p maps to neither Radarr nor Sonarr). They are part of the
// 31-quality vocabulary (PRF-078), so a profile listing one has no problem;
// the materialiser leaves them out because no release can have them.
var kindless = map[string]bool{"HDTV-480p": true}

// KnownQuality reports whether name is in the PCD quality vocabulary: a
// canonical quality or a kindless seed quality.
func KnownQuality(name string) bool { return Quality(name) || kindless[name] }

// Kindless reports whether name is a PCD quality that no media kind has.
func Kindless(name string) bool { return kindless[name] }
