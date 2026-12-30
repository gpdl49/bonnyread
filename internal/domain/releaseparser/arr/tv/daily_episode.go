package tv

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var dailyPart = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:part|pt)[-._ ]*[0-9ivx]+(?:$|[^\p{L}\p{N}])`)

// MatchDailyEpisode matches a Sonarr air-date coordinate against the local
// calendar date. The TV catalogue must resolve the part and check uniqueness.
func MatchDailyEpisode(release, seriesTitle, airDate string, seriesYear ...int) (int, bool) {
	if airDate == "" || strings.ContainsAny(release, "/\\\x00") || episodeCoordinate.MatchString(release) {
		return 0, false
	}
	parsed, err := Parse(release)
	if err != nil || parsed.AirDate != airDate || parsed.AirDateOffset <= 0 || parsed.AirDateOffset > len(release) {
		return 0, false
	}
	last, _ := utf8.DecodeLastRuneInString(release[:parsed.AirDateOffset])
	if !titleSeparator(last) {
		return 0, false
	}
	if !matchesSeriesPrefix(parsed.Title, seriesTitle, seriesYear) {
		return 0, false
	}
	suffix := strings.TrimRight(parsed.AirDateSuffix, " ._-")
	if dailyPart.MatchString(suffix) || !unambiguousSuffix(suffix) {
		return 0, false
	}
	return parsed.AirDateOffset, true
}
