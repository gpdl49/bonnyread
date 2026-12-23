package tv

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Coverage is the standard season and episode set that a multi-episode
// release or a season pack names.
type Coverage struct {
	Season int
	// Episodes lists the named episodes in ascending, consecutive order.
	// It is nil for a full season.
	Episodes   []int
	FullSeason bool
}

var (
	// standardCoordinate finds a season coordinate preceded by the start of
	// the name or a delimiter. The caller checks the delimiter that must
	// follow, because RE2 has no lookahead and consuming that delimiter
	// would hide an adjacent second coordinate.
	standardCoordinate = regexp.MustCompile(`(?i)(?:^|[-._ \[(])(s([0-9]{1,4})(e[0-9]{1,4}(?:(?:e[0-9]{1,4})+|-e?[0-9]{1,4})?)?|season[-._ ]?([0-9]{1,4}))`)
	episodeNumber      = regexp.MustCompile(`(?i)e?([0-9]{1,4})`)
	// Partial season and disc markers in a pack suffix.
	packPart     = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:(?:part|pt|vol|volume)[-._ ]*[0-9ivx]+|(?:disc|disk|cd|d)[-._ ]*[0-9]+)(?:$|[^\p{L}\p{N}])`)
	packComplete = regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}])complete($|[^\p{L}\p{N}])`)
)

// MatchCoverage accepts an exact series title followed by exactly one
// delimited standard coordinate that names either several episodes of one
// season or a full season:
//
//   - SxxEaaEbb… with each episode one more than the previous one;
//   - SxxEaa-Ebb or SxxEaa-bb with bb greater than aa, an inclusive range;
//   - Sxx or Season xx alone, a full season pack.
//
// It returns the coverage and the byte offset of the coordinate. A single
// episode is not coverage: MatchesSingleEpisode owns that flow. It rejects
// specials (season 0), episode 0, gaps, descending or mixed episode forms,
// multi-season and partial-season packs, second coordinates, dates, extras
// and suffixes that could extend the coordinate.
func MatchCoverage(release, seriesTitle string) (Coverage, int, bool) {
	if len(release) > maxTitleBytes || len(seriesTitle) > maxTitleBytes ||
		!utf8.ValidString(release) || !utf8.ValidString(seriesTitle) || strings.ContainsAny(release, "/\\\x00") {
		return Coverage{}, 0, false
	}
	matches := standardCoordinate.FindAllStringSubmatchIndex(release, 2)
	if len(matches) != 1 || dateCoordinate.MatchString(release) {
		return Coverage{}, 0, false
	}
	match := matches[0]
	start, end := match[2], match[3]
	if next, _ := utf8.DecodeRuneInString(release[end:]); end < len(release) && !titleSeparator(next) && next != '[' && next != '(' {
		return Coverage{}, 0, false
	}
	prefix := release[:start]
	last, _ := utf8.DecodeLastRuneInString(prefix)
	title := normalizedTitle(seriesTitle)
	if !titleSeparator(last) || title == "" || !strings.EqualFold(normalizedTitle(prefix), title) {
		return Coverage{}, 0, false
	}

	var coverage Coverage
	var err error
	switch {
	case match[8] >= 0: // Season xx
		coverage.Season, err = strconv.Atoi(release[match[8]:match[9]])
		coverage.FullSeason = true
	case match[6] < 0: // Sxx
		coverage.Season, err = strconv.Atoi(release[match[4]:match[5]])
		coverage.FullSeason = true
	default:
		coverage.Season, err = strconv.Atoi(release[match[4]:match[5]])
		if err == nil {
			coverage.Episodes = episodes(release[match[6]:match[7]])
		}
	}
	if err != nil || coverage.Season <= 0 || !coverage.FullSeason && coverage.Episodes == nil {
		return Coverage{}, 0, false
	}
	if !packSuffix(release[end:], coverage.FullSeason) {
		return Coverage{}, 0, false
	}
	return coverage, start, true
}

// episodes expands the episode part of a coordinate (Eaa…). It returns nil
// for a single episode, a gap, a descent or episode 0.
func episodes(body string) []int {
	var numbers []int
	for _, m := range episodeNumber.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			return nil
		}
		numbers = append(numbers, n)
	}
	if len(numbers) < 2 {
		return nil
	}
	if strings.Contains(body, "-") {
		first, last := numbers[0], numbers[1]
		if len(numbers) != 2 || last <= first {
			return nil
		}
		numbers = numbers[:0]
		for n := first; n <= last; n++ {
			numbers = append(numbers, n)
		}
		return numbers
	}
	for i := 1; i < len(numbers); i++ {
		if numbers[i] != numbers[i-1]+1 {
			return nil
		}
	}
	return numbers
}

// packSuffix applies the single-episode suffix rules. A full season also
// tolerates the COMPLETE marker and rejects partial seasons, discs and
// extras.
func packSuffix(suffix string, full bool) bool {
	if !full {
		return unambiguousSuffix(suffix)
	}
	if packPart.MatchString(suffix) {
		return false
	}
	lower := strings.ToLower(suffix)
	for _, token := range strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		switch token {
		case "extra", "extras", "special", "specials", "featurette", "featurettes", "bonus", "partial":
			return false
		}
	}
	// Remove every COMPLETE marker, twice so adjacent markers share a delimiter.
	stripped := packComplete.ReplaceAllString(packComplete.ReplaceAllString(suffix, "$1$2"), "$1$2")
	if stripped != suffix && strings.IndexFunc(stripped, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
		return true
	}
	return unambiguousSuffix(stripped)
}
