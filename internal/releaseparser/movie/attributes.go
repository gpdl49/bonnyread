// SPDX-License-Identifier: GPL-3.0-only
//
// Adapted Arr attribute handling. See NOTICE.arr.md.
package movie

import (
	"slices"
	"strings"

	"github.com/dlclark/regexp2"
)

func (m *matcher) releaseGroup(input []rune, afterYear bool) (string, []rune) {
	// Walk the repost chain from the end. Matching a repeated suffix at
	// every dash would re-scan the same tags when the last tag is unknown.
	end := m.groupEnd(input)
	for start := end - 1; start >= 0 && !m.followed; start-- {
		if input[start] == '-' {
			if m.find(repost, input[start+1:end]) == nil {
				break
			}
			end = start
		}
	}
	groupInput := input[:end]
	for _, rule := range []*regexp2.Regexp{exceptionGroup, knownBracketGroup, codecDashGroup, bracketGroup, dashGroup} {
		var match *regexp2.Match
		switch rule {
		case exceptionGroup, knownBracketGroup:
			matches := m.all(rule, groupInput)
			if len(matches) == 0 {
				continue
			}
			match = matches[len(matches)-1]
		case dashGroup:
			match = m.findFrom(rule, groupInput, dashGroupStart(groupInput))
			if match == nil {
				continue
			}
		default:
			match = m.find(rule, groupInput)
			if match == nil {
				continue
			}
		}
		group := match.GroupByName("group")
		if rule == exceptionGroup {
			// Listed names are returned as written, including numeric ones.
			value := group.String()
			if strings.EqualFold(value, "Koten Gars") {
				value = strings.ReplaceAll(value, " ", "_")
			}
			return value, append(slices.Clone(input[:group.Index]), input[group.Index+group.Length:]...)
		}
		// Radarr accepts REPACK in the explicit bracketed group position.
		// The revision parser still reads the marker from the whole name.
		bracketRepack := rule == bracketGroup && strings.EqualFold(group.String(), "repack")
		if rule != codecDashGroup && rule != knownBracketGroup && !bracketRepack && (m.find(invalidGroup, group.Runes()) != nil ||
			m.find(qualityBoundary, group.Runes()) != nil || m.find(compactDiscQuality, group.Runes()) != nil) {
			if rule == bracketGroup {
				return "", input
			}
			continue
		}
		// Keep the metadata on either side of a recognized group, including
		// the original token boundaries.
		metadata := append(slices.Clone(input[:group.Index]), input[group.Index+group.Length:]...)
		return group.String(), metadata
	}
	boundaries := m.all(groupResolution, groupInput)
	if len(boundaries) == 0 {
		boundaries = m.all(qualityBoundary, groupInput)
	}
	if len(boundaries) > 0 || afterYear {
		offset := 0
		if len(boundaries) > 0 {
			last := boundaries[len(boundaries)-1]
			offset = last.Index + last.Length
		}
		if matches := m.all(inlineGroup, groupInput[offset:]); len(matches) > 0 {
			group := matches[len(matches)-1].GroupByName("group")
			if m.find(invalidGroup, group.Runes()) == nil && m.find(qualityBoundary, group.Runes()) == nil {
				start := offset + group.Index
				return group.String(), append(slices.Clone(input[:start]), input[start+group.Length:]...)
			}
		}
	}
	return "", input
}

// dashGroupStart returns the earliest index where dashGroup can match. The
// group is anchored at the end of the input and holds at most one dash, so a
// match can only start at the last or second-to-last dash. Scanning from
// there keeps the rule linear in the input length: a forward scan from the
// start retries the group and its lookbehind at every earlier dash, which
// took over 100 ms per match on long dash-separated names under the race
// detector. The skipped prefix stays visible to the lookbehind.
func dashGroupStart(input []rune) int {
	dashes := 0
	for index := len(input) - 1; index >= 0; index-- {
		if input[index] == '-' {
			if dashes++; dashes == 2 {
				return index
			}
		}
	}
	return 0
}

// groupEnd skips trailing decorations for group matching while keeping them
// available to the other attribute rules.
func (m *matcher) groupEnd(input []rune) int {
	end := len(input)
	for end > 0 && input[end-1] == ']' {
		start := end - 2
		for start >= 0 && input[start] != '[' && input[start] != ']' {
			start--
		}
		if start < 0 || input[start] != '[' || m.find(groupTrackerTag, input[start+1:end-1]) == nil {
			break
		}
		end = start
		for end > 0 && (input[end-1] == '.' || input[end-1] == ' ' || input[end-1] == '-') {
			end--
		}
	}
	const english = "English"
	if start := end - len(english); start > 0 && (input[start-1] == '.' || input[start-1] == ' ') &&
		strings.EqualFold(string(input[start:end]), english) {
		end = start - 1
		for end > 0 && (input[end-1] == '.' || input[end-1] == ' ') {
			end--
		}
	}
	return end
}

// attributes reads the quality from the whole original title, as Radarr's
// QualityParser does, and the remaining observations from the metadata suffix.
//
// Unlike Radarr, the release group is masked first so that a group name such
// as WEBDL cannot supply the quality. A group that names no quality by itself
// stays in place: in "SD-TV" the group parser reads TV, and only the whole
// token names the source, as Radarr's pinned other-source fixtures expect.
func (m *matcher) attributes(title string, input []rune, attrs *Attributes) {
	masked := title
	if m.parseQuality(attrs.Group) != qUnknown {
		masked = maskGroup(title, attrs.Group)
	}
	parsed := m.parseQuality(masked)
	attrs.Source, attrs.Resolution, attrs.Modifier = parsed.source, parsed.resolution, parsed.modifier
	// The resolution is inferred when the title names none, for example an
	// SDTV fallback or Radarr's 720p default for an unqualified Blu-ray.
	named := []rune(strings.ReplaceAll(title, "_", " "))
	attrs.ResolutionInferred = parsed.resolution != 0 &&
		m.qualityResolution(named) != parsed.resolution &&
		number(capture(m.find(compactResolution, named), "resolution")) != parsed.resolution
	if match := m.find(codecRule, input); match != nil {
		attrs.Codec = compact(match.String())
		switch attrs.Codec {
		case "x264", "avc":
			attrs.Codec = "h264"
		case "x265", "hevc":
			attrs.Codec = "h265"
		}
	}
	for _, match := range m.all(hdrRule, input) {
		tag := compact(match.String())
		switch tag {
		case "dv", "dovi", "dolbyvision":
			tag = "dolby_vision"
		case "hdr10+", "hdr10plus":
			tag = "hdr10plus"
		case "hdr":
			tag = "hdr10"
		}
		if !slices.Contains(attrs.HDR, tag) {
			attrs.HDR = append(attrs.HDR, tag)
		}
	}
	attrs.Multi = m.find(multi, input) != nil
	attrs.Languages = m.languages(input)
	for _, match := range m.all(hardcodedSubs, input) {
		code := languageCode(capture(match, "language"))
		if code == "" {
			code = "Unknown"
		}
		if !slices.Contains(attrs.HardcodedSubs, code) {
			attrs.HardcodedSubs = append(attrs.HardcodedSubs, code)
		}
	}
}

// revisionOf reads the revision as Radarr's ParseQualityModifiers does: an
// explicit version (v2, [v2], REPACK2), then PROPER or REPACK/RERIP bumping it
// by one (to 2 without a version), and REAL counted case-sensitively on the
// unnormalized text. Unlike the quality, the
// group is not masked: Radarr reads a REPACK or REAL tag wherever it appears.
func (m *matcher) revisionOf(text string) Revision {
	normalized := []rune(strings.TrimSpace(strings.ReplaceAll(text, "_", " ")))
	revision := Revision{Version: 1}
	bumped := 2
	if match := m.find(version, normalized); match != nil {
		explicit := number(capture(match, "version"))
		// A v0 tag would make Radarr report version 0, which the corpus
		// contract forbids, so the version stays at least 1.
		revision.Version, bumped = max(explicit, 1), max(explicit+1, 1)
	}
	if m.find(proper, normalized) != nil {
		revision.Version = bumped
	}
	if m.find(repack, normalized) != nil {
		revision.Version, revision.IsRepack = bumped, true
	}
	revision.Real = len(m.all(real, []rune(text)))
	return revision
}

func (m *matcher) languages(input []rune) []string {
	var languages []string
	for _, rule := range []*regexp2.Regexp{languageName, languageTag} {
		for _, match := range m.all(rule, input) {
			code := languageCode(match.String())
			if code != "" && !slices.Contains(languages, code) {
				languages = append(languages, code)
			}
		}
	}
	if len(languages) == 0 {
		return []string{"Unknown"}
	}
	if len(languages) == 1 && languages[0] == "de" && m.find(germanMulti, input) != nil {
		languages = append(languages, "en")
	}
	return languages
}

// maskGroup removes the last occurrence of the parsed group from the title.
// The parser reads underscores as spaces, so the search does too.
func maskGroup(title, group string) string {
	if group == "" {
		return title
	}
	index := strings.LastIndex(strings.ReplaceAll(title, "_", " "), strings.ReplaceAll(group, "_", " "))
	if index < 0 {
		return title
	}
	return title[:index] + title[index+len(group):]
}

var compactSeparators = strings.NewReplacer(".", "", " ", "", "-", "")

func compact(value string) string {
	return compactSeparators.Replace(strings.ToLower(value))
}

func languageCode(name string) string {
	if code := shortLanguages[name]; code != "" {
		return code
	}
	key := strings.ToLower(languageSeparators.Replace(name))
	if len(key) == 5 && key[0] >= '0' && key[0] <= '9' && key[1:] == "xukr" {
		key = "ukr" // a counted Ukrainian track, such as 2xUkr
	}
	if code := shortLanguages[key]; code != "" {
		return code
	}
	return isoCodes[key]
}

var languageSeparators = strings.NewReplacer("-", "", "_", "", ".", "", " ", "")

var shortLanguages = map[string]string{
	"eng": "en", "ing": "en", "truefrench": "fr", "fr": "fr", "vf": "fr", "vf2": "fr", "vfq": "fr", "vff": "fr", "vfi": "fr", "fre": "fr", "fra": "fr",
	"swissgerman": "de", "videomann": "de", "ger": "de", "español": "es", "castellano": "es", "esp": "es", "spa": "es",
	"ita": "it", "jpn": "ja", "jap": "ja", "rus": "ru", "ru": "ru", "mandarin": "zh", "cantonese": "zh",
	"por": "pt", "hun": "hu", "ukr": "uk", "tur": "tr", "hebdub": "he", "bgaudio": "bg",
	"tel": "te", "lat": "lv", "lav": "lv", "lv": "lv", "rumantsch": "rm", "romansch": "rm", "khalkha": "mn",
	"geo": "ka", "ka": "ka", "kat": "ka",
	"hebdubbed": "he", "rodubbed": "ro", "catala": "ca", "catalán": "ca", "català": "ca",
	"vie": "vi", "kor": "ko", "pldub": "pl", "dubpl": "pl", "lekpl": "pl", "pllek": "pl",
	"LT": "lt", "CZ": "cs", "PL": "pl", "BG": "bg", "SK": "sk", "DE": "de", "EN": "en", "ES": "es",
}

var isoCodes = map[string]string{
	"arabic": "ar", "bulgarian": "bg", "catalan": "ca", "chinese": "zh",
	"croatian": "hr", "czech": "cs", "danish": "da", "dutch": "nl",
	"english": "en", "estonian": "et", "finnish": "fi", "french": "fr",
	"german": "de", "greek": "el", "hebrew": "he", "hindi": "hi",
	"hungarian": "hu", "icelandic": "is", "indonesian": "id", "italian": "it",
	"japanese": "ja", "korean": "ko", "latvian": "lv", "lithuanian": "lt",
	"norwegian": "no", "persian": "fa", "polish": "pl", "portuguese": "pt",
	"romanian": "ro", "russian": "ru", "serbian": "sr", "slovak": "sk",
	"slovenian": "sl", "spanish": "es", "swedish": "sv", "tamil": "ta",
	"telugu": "te", "thai": "th", "turkish": "tr", "ukrainian": "uk",
	"vietnamese": "vi", "afrikaans": "af", "albanian": "sq", "bengali": "bn",
	"georgian": "ka", "kannada": "kn", "malayalam": "ml", "marathi": "mr",
	"mongolian": "mn", "romansh": "rm", "tagalog": "tl", "urdu": "ur",
	"unknown": "Unknown",
}
