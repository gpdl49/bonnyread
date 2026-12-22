package tv

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// A daily coordinate is yyyy MM dd with one repeated separator. Digits may
	// not touch it on either side.
	dailyCoordinate = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)[0-9]{2})([-._ ])([0-9]{2})([-._ ])([0-9]{2})(?:$|[^0-9])`)
	dailyPart       = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:part|pt)[-._ ]*[0-9ivx]+(?:$|[^\p{L}\p{N}])`)
)

// MatchDailyEpisode accepts an exact series title followed by one delimited
// yyyy.MM.dd coordinate equal to airDate (yyyy-MM-dd). airDate must be the
// episode's local calendar air date as the metadata source publishes it,
// never the UTC date of the broadcast instant. It returns the byte offset of
// the coordinate. It rejects season and episode coordinates, other dates,
// ranges, parts, packs and suffixes that could extend the date. Day-first and
// two-digit-year dates are not daily coordinates here.
func MatchDailyEpisode(release, seriesTitle, airDate string) (int, bool) {
	want, err := time.Parse(time.DateOnly, airDate)
	if err != nil || len(release) > maxTitleBytes || len(seriesTitle) > maxTitleBytes ||
		!utf8.ValidString(release) || !utf8.ValidString(seriesTitle) || strings.ContainsAny(release, "/\\\x00") {
		return 0, false
	}
	if episodeCoordinate.MatchString(release) {
		return 0, false
	}
	matches := dailyCoordinate.FindAllStringSubmatchIndex(release, 2)
	if len(matches) != 1 {
		return 0, false
	}
	match := matches[0]
	start, end := match[2], match[11]
	if release[match[4]:match[5]] != release[match[8]:match[9]] {
		return 0, false // Mixed separators, as in 2026-12.20.
	}
	date := release[match[2]:match[3]] + "-" + release[match[6]:match[7]] + "-" + release[match[10]:match[11]]
	got, err := time.Parse(time.DateOnly, date)
	if err != nil || !got.Equal(want) {
		return 0, false
	}
	prefix := release[:start]
	last, _ := utf8.DecodeLastRuneInString(prefix)
	title := normalizedTitle(seriesTitle)
	if !titleSeparator(last) || title == "" || !strings.EqualFold(normalizedTitle(prefix), title) {
		return 0, false
	}
	if suffix := release[end:]; dailyPart.MatchString(suffix) || !unambiguousSuffix(suffix) {
		return 0, false
	}
	return start, true
}
