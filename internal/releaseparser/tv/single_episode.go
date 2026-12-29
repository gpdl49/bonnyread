// Package tv matches standard TV release names: single episodes, daily
// episodes, and multi-episode and full season coverage.
package tv

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxTitleBytes = 4096

var (
	episodeCoordinate = regexp.MustCompile(`[Ss]([0-9]+)[Ee]([0-9]+)`)
	otherCoordinate   = regexp.MustCompile(`^(?:s\p{Nd}+|e\p{Nd}+|ep\p{Nd}+|episode\p{Nd}+|season\p{Nd}+|\p{Nd}+x\p{Nd}+)(?:v[0-9]+)?$`)
	dateCoordinate    = regexp.MustCompile(`(?:^|[^0-9])[0-9]{4}[-._ ][0-9]{2}[-._ ][0-9]{2}(?:$|[^0-9])`)
	numericRange      = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])\p{Nd}+[ \t]*[-+&][ \t]*\p{Nd}+(?:$|[^\p{L}\p{N}])`)
	videoResolution   = regexp.MustCompile(`^(?:[0-9]{3,4}[ip]|[48]k)$`)
)

// MatchesSingleEpisode accepts an exact series title followed by one delimited
// SxxEyy coordinate in standard season order. It tolerates case, common title
// separators and conventional release metadata. It rejects specials, packs,
// ranges, alternative coordinates, and suffixes that could extend the episode
// number. Daily and anime absolute numbers need a different matcher.
func MatchesSingleEpisode(release, seriesTitle string, season, episode int) bool {
	if season <= 0 || episode <= 0 || len(release) > maxTitleBytes || len(seriesTitle) > maxTitleBytes ||
		!utf8.ValidString(release) || !utf8.ValidString(seriesTitle) || strings.ContainsAny(release, "/\\\x00") {
		return false
	}
	matches := episodeCoordinate.FindAllStringSubmatchIndex(release, 2)
	if len(matches) != 1 {
		return false
	}
	match := matches[0]
	prefix := release[:match[0]]
	last, _ := utf8.DecodeLastRuneInString(prefix)
	title := normalizedTitle(seriesTitle)
	if !titleSeparator(last) || title == "" || !matchesSeriesPrefix(prefix, title) {
		return false
	}
	actualSeason, seasonErr := strconv.Atoi(release[match[2]:match[3]])
	actualEpisode, episodeErr := strconv.Atoi(release[match[4]:match[5]])
	if seasonErr != nil || episodeErr != nil || actualSeason != season || actualEpisode != episode {
		return false
	}
	return unambiguousSuffix(release[match[1]:])
}

// matchesSeriesPrefix accepts a leading anime subgroup before an otherwise
// exact series name. Numbering and suffix validation still apply.
func matchesSeriesPrefix(prefix, title string) bool {
	if strings.EqualFold(normalizedTitle(prefix), title) {
		return true
	}
	if !strings.HasPrefix(prefix, "[") {
		return false
	}
	end := strings.IndexByte(prefix, ']')
	if end <= 1 {
		return false
	}
	group := prefix[1:end]
	return strings.TrimSpace(group) == group && !strings.ContainsRune(group, '[') &&
		strings.EqualFold(normalizedTitle(prefix[end+1:]), title)
}

func normalizedTitle(title string) string {
	return norm.NFC.String(strings.Join(strings.FieldsFunc(title, titleSeparator), " "))
}

func titleSeparator(r rune) bool {
	return r == '.' || r == '_' || r == '-' || unicode.IsSpace(r)
}

func unambiguousSuffix(suffix string) bool {
	if suffix == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(suffix)
	if (!titleSeparator(first) && first != '[' && first != '(') || dateCoordinate.MatchString(suffix) || numericRange.MatchString(suffix) {
		return false
	}
	tokens := strings.FieldsFunc(strings.ToLower(suffix), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	if len(tokens) == 0 {
		return false
	}
	leading, _ := utf8.DecodeRuneInString(tokens[0])
	if unicode.IsNumber(leading) && !videoResolution.MatchString(tokens[0]) {
		return false
	}
	for i, token := range tokens {
		if otherCoordinate.MatchString(token) {
			return false
		}
		switch token {
		case "batch", "collection", "complete", "episodes", "pack", "sample", "trailer":
			return false
		case "and", "e", "ep", "episode", "s", "season", "through", "to":
			if i+1 < len(tokens) && decimal(tokens[i+1]) {
				return false
			}
		}
	}
	return true
}

func decimal(token string) bool {
	return token != "" && strings.IndexFunc(token, func(r rune) bool { return !unicode.IsNumber(r) }) < 0
}
