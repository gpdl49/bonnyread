// SPDX-License-Identifier: GPL-3.0-only
//
// Adapted Arr attribute handling. See NOTICE.arr.md.
package movie

import (
	"slices"
	"strings"

	"github.com/dlclark/regexp2"
)

func (m *matcher) releaseGroup(input []rune) (string, []rune) {
	// Walk the repost chain from the end. Matching a repeated suffix at
	// every dash would re-scan the same tags when the last tag is unknown.
	end := m.groupEnd(input)
	for start := end - 1; start >= 0; start-- {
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
		if rule != codecDashGroup && (m.find(invalidGroup, group.Runes()) != nil ||
			m.find(qualityBoundary, group.Runes()) != nil || m.find(compactDiscQuality, group.Runes()) != nil) {
			continue
		}
		// Keep the metadata on either side of a recognized group, including
		// the original token boundaries.
		metadata := append(slices.Clone(input[:group.Index]), input[group.Index+group.Length:]...)
		return group.String(), metadata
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

func (m *matcher) attributes(input []rune, attrs *Attributes) {
	attrs.Source, attrs.Modifier = m.source(input)
	attrs.Resolution = m.resolution(input)
	switch {
	case attrs.Source != "webdl" && attrs.Source != "webrip" && m.find(brdisk, input) != nil:
		attrs.Source, attrs.Modifier = "bluray", "brdisk"
	case m.find(rawHD, input) != nil:
		attrs.Source, attrs.Modifier = "hdtv", "rawhd"
	case m.find(remux, input) != nil && attrs.Source != "webdl" && attrs.Source != "webrip" && attrs.Source != "dvd":
		// Radarr's QualityParser returns DVD for a DVD source before any
		// remux handling, so "DVD REMUX" stays DVD (QualityParser.cs).
		attrs.Source, attrs.Modifier = "bluray", "remux"
	}
	if attrs.Resolution == 0 {
		switch attrs.Source {
		case "bluray":
			attrs.Resolution, attrs.ResolutionInferred = 720, true
		case "webdl", "webrip", "dvd", "hdtv":
			attrs.Resolution, attrs.ResolutionInferred = 480, true
		}
	} else if attrs.Source == "" {
		attrs.Source = "hdtv"
	}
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
	attrs.Revision.Version = max(1, number(capture(m.find(version, input), "version")))
	attrs.Revision.IsRepack = m.find(repack, input) != nil
	if attrs.Revision.IsRepack || m.find(proper, input) != nil {
		attrs.Revision.Version++
	}
	attrs.Revision.Real = len(m.all(real, input))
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

func (m *matcher) source(input []rune) (string, string) {
	if match := m.find(sourceRule, input); match != nil {
		for _, source := range []string{"bluray", "webdl", "webrip", "hdtv", "bdrip", "dvd", "screener", "telesync", "telecine", "cam", "workprint", "regional"} {
			if capture(match, source) == "" {
				continue
			}
			switch source {
			case "bdrip":
				return "bluray", "none"
			case "screener", "regional":
				return "dvd", source
			default:
				return source, "none"
			}
		}
	}
	switch {
	case m.find(animeWeb, input) != nil:
		return "webdl", "none"
	case m.find(animeBluray, input) != nil:
		return "bluray", "none"
	default:
		return "", "none"
	}
}

func (m *matcher) resolution(input []rune) int {
	if match := m.find(compactResolution, input); match != nil {
		return number(capture(match, "resolution"))
	}
	if match := m.find(resolutionRule, input); match != nil {
		for _, resolution := range []string{"360", "480", "540", "576", "720", "1080", "2160", "4320"} {
			if capture(match, "r"+resolution) != "" {
				return number(resolution)
			}
		}
	}
	if m.find(uhdRule, input) != nil {
		return 2160
	}
	return 0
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

var compactSeparators = strings.NewReplacer(".", "", " ", "", "-", "")

func compact(value string) string {
	return compactSeparators.Replace(strings.ToLower(value))
}

func languageCode(name string) string {
	if code := shortLanguages[name]; code != "" {
		return code
	}
	key := strings.ToLower(name)
	if code := shortLanguages[key]; code != "" {
		return code
	}
	return isoCodes[key]
}

var shortLanguages = map[string]string{
	"eng": "en", "ing": "en", "truefrench": "fr", "fr": "fr", "vf": "fr", "vf2": "fr", "vfq": "fr", "vff": "fr", "vfi": "fr", "fre": "fr", "fra": "fr",
	"swissgerman": "de", "videomann": "de", "ger": "de", "español": "es", "castellano": "es", "esp": "es", "spa": "es",
	"ita": "it", "jpn": "ja", "jap": "ja", "rus": "ru", "ru": "ru", "mandarin": "zh", "cantonese": "zh",
	"por": "pt", "hun": "hu", "ukr": "uk", "tur": "tr", "hebdub": "he", "bgaudio": "bg",
	"LT": "lt", "CZ": "cs", "PL": "pl", "BG": "bg", "SK": "sk", "DE": "de",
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
	"vietnamese": "vi", "unknown": "Unknown",
}
