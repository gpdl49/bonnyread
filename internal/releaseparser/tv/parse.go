// SPDX-License-Identifier: GPL-3.0-or-later
//
// Adapted from Sonarr's Parser.ParseTitle and ParseMatchCollection. See
// NOTICE.arr.md.

package tv

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

var (
	ErrInvalidTitle = errors.New("release title exceeds the size limit or is invalid UTF-8")
	ErrMatchTimeout = errors.New("tv release pattern match timed out")
	// ErrNotParsed reports a title that no TV rule recognises.
	ErrNotParsed = errors.New("release title has no recognisable TV numbering")
)

// Release is the TV structure of a release name. Seasons, Episodes and
// AbsoluteNumbers are ascending. Season 0 accompanies absolute-only and
// daily numbering, as in Sonarr.
type Release struct {
	// Title is the series title as written in the name, with dots and
	// underscores read as spaces. It is empty when the name has no title.
	Title           string
	AllTitles       []string
	Year            int
	Seasons         []int
	Episodes        []int
	AbsoluteNumbers []int
	// SpecialAbsoluteNumber is a fractional absolute number such as 12.5.
	SpecialAbsoluteNumber string
	// AirDate is yyyy-MM-dd for daily numbering.
	AirDate       string
	AirDatePart   int
	FullSeason    bool
	PartialSeason bool
	SeasonPart    int
	SeasonExtra   bool
	SplitEpisode  bool
	MiniSeries    bool
	Special       bool
	SubGroup      string
	Hash          string
	// Tokens is the part of the name after the numbering.
	Tokens string
	// Name is the release name the structure was read from: the input, or
	// the input with a reversed name turned around. Sonarr reads quality,
	// group and languages from this name.
	Name string
}

// MultiSeason reports a release covering several seasons.
func (r Release) MultiSeason() bool { return len(r.Seasons) > 1 }

// PossibleSpecial reports Sonarr's IsPossibleSpecialEpisode heuristic.
func (r Release) PossibleSpecial() bool {
	return r.AirDate == "" && r.Title == "" && (len(r.Episodes) == 0 || len(r.Seasons) > 0 && r.Seasons[0] == 0) ||
		r.Title != "" && r.Special ||
		len(r.Episodes) == 1 && r.Episodes[0] == 0
}

var mediaExtensions = map[string]bool{}

func init() {
	for _, extension := range strings.Fields(".webm .m4v .3gp .nsv .ty .strm .rm .rmvb .m3u .ifo .mov .qt .divx .xvid .bivx .nrg .pva .wmv .asf .asx .ogm .ogv .m2v .avi .bin .dat .mpg .mpeg .mp4 .avc .vp3 .svq3 .nuv .viv .dv .fli .flv .wpl .img .iso .vob .mkv .ts .wtv .m2ts .par2 .nzb") {
		mediaExtensions[extension] = true
	}
}

var shortMonths = map[string]time.Month{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var numberWords = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}

// errInvalidDate stops the cascade, like Sonarr's InvalidDateException.
var errInvalidDate = errors.New("invalid air date")

// now is the clock for the future air date check.
var now = time.Now

// Parse runs the ordered Sonarr title cascade over a release name.
func Parse(title string) (Release, error) {
	if len(title) > maxTitleBytes || !utf8.ValidString(title) {
		return Release{}, ErrInvalidTitle
	}
	m := &matcher{}
	if !m.validate(title) {
		if m.err != nil {
			return Release{}, m.err
		}
		return Release{}, ErrNotParsed
	}
	if m.find(reversedTitle, title) != nil {
		stem := removeExtension(m, title)
		runes := []rune(stem)
		slices.Reverse(runes)
		title = string(runes) + title[len(stem):]
	}
	releaseTitle := removeExtension(m, title)
	releaseTitle = strings.NewReplacer("【", "[", "】", "]").Replace(releaseTitle)
	for _, substitution := range preSubstitutions {
		releaseTitle = m.replace(substitution.rule, releaseTitle, substitution.with)
	}

	simple := m.replace(simpleTitle, releaseTitle, "")
	simple = m.replace(websitePrefix, simple, "")
	simple = m.replace(websitePostfix, simple, "")
	simple = m.replace(torrentSuffix, simple, "")
	if bracket := m.find(qualityBrackets, simple); bracket != nil && namesQuality(bracket.String()) {
		simple = string([]rune(simple)[:bracket.Index])
	}
	if date := m.find(sixDigitAirDate, simple); date != nil {
		month, day := value(date, "airmonth"), value(date, "airday")
		if month != "00" || day != "00" {
			fixed := fmt.Sprintf("20%s.%s.%s", value(date, "airyear"), month, day)
			simple = strings.Replace(simple, value(date, "airdate"), fixed, -1)
		}
	}

	for _, r := range reportTitleRules {
		matches := m.all(r, simple)
		if m.err != nil {
			return Release{}, m.err
		}
		if len(matches) == 0 {
			continue
		}
		result, ok, err := project(matches, releaseTitle)
		if errors.Is(err, errInvalidDate) {
			break
		}
		if err != nil {
			return Release{}, ErrNotParsed
		}
		if !ok {
			continue
		}
		if result.FullSeason && strings.Contains(strings.ToLower(result.Tokens), "special") {
			result.FullSeason = false
			result.Special = true
		}
		result.SubGroup = value(matches[0], "subgroup")
		result.Name = title
		if hash := strings.Trim(value(matches[0], "hash"), "[]()"); hash != "1280x720" {
			result.Hash = hash
		}
		return result, nil
	}
	if m.err != nil {
		return Release{}, m.err
	}
	return Release{}, ErrNotParsed
}

func (m *matcher) validate(title string) bool {
	lower := strings.ToLower(title)
	if strings.Contains(lower, "password") && strings.Contains(lower, "yenc") {
		return false
	}
	if strings.IndexFunc(title, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
		return false
	}
	stem := removeExtension(m, title)
	for _, r := range rejectHashed {
		if m.find(r, stem) != nil {
			return false
		}
	}
	return m.find(seasonFolder, stem) == nil && m.err == nil
}

func removeExtension(m *matcher, title string) string {
	if match := m.find(fileExtension, title); match != nil && mediaExtensions[strings.ToLower(match.String())] {
		return string([]rune(title)[:match.Index])
	}
	return title
}

// namesQuality reports whether a trailing bracket names a quality, the
// condition under which Sonarr drops it before matching.
func namesQuality(bracket string) bool {
	lower := strings.ToLower(bracket)
	for _, token := range []string{"480p", "576p", "720p", "1080p", "2160p", "hdtv", "sdtv", "web", "bluray", "blu-ray", "dvd", "bdrip", "brrip", "remux", "pdtv", "dsr", "x264", "h264", "xvid"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func project(matches []*regexp2.Match, releaseTitle string) (Release, bool, error) {
	first := matches[0]
	seriesName := strings.NewReplacer(".", " ", "_", " ").Replace(value(first, "title"))
	seriesName = strings.Trim(requestInfoPrefix(seriesName), " ")
	airYear, _ := strconv.Atoi(value(first, "airyear"))
	last := end(group(first, "title"))

	var result Release
	if airYear < 1900 {
		for _, match := range matches {
			episodes := captures(match, "episode")
			absolute := captures(match, "absoluteepisode")
			if len(episodes) > 0 {
				low, err := parseNumber(episodes[0].String())
				if err != nil {
					return Release{}, false, err
				}
				high, err := parseNumber(episodes[len(episodes)-1].String())
				if err != nil {
					return Release{}, false, err
				}
				if low > high {
					return Release{}, false, nil
				}
				result.Episodes = numberRange(low, high)
				last = max(last, episodes[len(episodes)-1].Index+episodes[len(episodes)-1].Length)
				if group(match, "special") != nil {
					result.Special = true
				}
				if group(match, "splitepisode") != nil {
					result.SplitEpisode = true
				}
			}
			if len(absolute) > 0 {
				low, lowWhole, err := parseDecimal(absolute[0].String())
				if err != nil {
					return Release{}, false, err
				}
				high, highWhole, err := parseDecimal(absolute[len(absolute)-1].String())
				if err != nil {
					return Release{}, false, err
				}
				if low > high {
					return Release{}, false, nil
				}
				if !lowWhole || !highWhole {
					if len(absolute) != 1 {
						return Release{}, false, nil
					}
					result.SpecialAbsoluteNumber = absolute[0].String()
					result.Special = true
					last = max(last, absolute[0].Index+absolute[0].Length)
				} else {
					result.AbsoluteNumbers = numberRange(int(low), int(high))
					if group(match, "special") != nil {
						result.Special = true
					}
					last = max(last, absolute[len(absolute)-1].Index+absolute[len(absolute)-1].Length)
				}
			}
			if len(episodes) == 0 && len(absolute) == 0 {
				if value(first, "extras") != "" {
					result.SeasonExtra = true
				}
				if part := value(first, "seasonpart"); part != "" {
					result.SeasonPart, _ = strconv.Atoi(part)
					result.PartialSeason = true
				} else if group(first, "special") != nil {
					result.Special = true
				} else {
					result.FullSeason = true
				}
			}
			if len(episodes) == 2 && group(first, "episodecount") != nil && episodes[1].String() == value(first, "episodecount") {
				result.Episodes = nil
				result.FullSeason = true
			}
		}
		var seasons []int
		for _, capture := range captures(first, "season") {
			if season, err := strconv.Atoi(capture.String()); err == nil {
				seasons = append(seasons, season)
				last = max(last, capture.Index+capture.Length)
			}
		}
		slices.Sort(seasons)
		seasons = slices.Compact(seasons)
		switch {
		case len(seasons) == 2:
			if seasons[1]-seasons[0] > 1000 {
				return Release{}, false, nil
			}
			result.Seasons = numberRange(seasons[0], seasons[1])
		case len(seasons) > 0:
			result.Seasons = seasons
		case len(result.AbsoluteNumbers) == 0 && len(result.Episodes) > 0:
			result.Seasons = []int{1}
			result.MiniSeries = true
		default:
			// Sonarr's SeasonNumber stays 0 for absolute-only numbering.
			result.Seasons = []int{0}
		}
	} else {
		date, err := airDate(first, airYear)
		if err != nil {
			return Release{}, false, err
		}
		for _, name := range []string{"airyear", "airmonth", "airday"} {
			last = max(last, end(group(first, name)))
		}
		result = Release{AirDate: date, Seasons: []int{0}}
		if part := value(first, "part"); part != "" {
			result.AirDatePart, _ = strconv.Atoi(part)
		}
	}

	runes := []rune(releaseTitle)
	if last < len(runes) {
		result.Tokens = string(runes[last:])
	} else {
		result.Tokens = releaseTitle
	}
	result.Title = seriesName
	result.Year, result.AllTitles = titleInfo(seriesName, first)
	if result.Episodes == nil {
		result.Episodes = []int{}
	}
	if result.AbsoluteNumbers == nil {
		result.AbsoluteNumbers = []int{}
	}
	return result, true, nil
}

func requestInfoPrefix(name string) string {
	var m matcher
	return m.replace(requestInfo, name, "")
}

func titleInfo(title string, first *regexp2.Match) (int, []string) {
	var m matcher
	withoutYear := title
	year := 0
	if match := m.find(yearInTitle, title); match != nil {
		withoutYear = value(match, "title")
		year, _ = strconv.Atoi(value(match, "year"))
	}
	if components := m.find(titleComponents, withoutYear); components != nil {
		var titles []string
		for _, capture := range captures(components, "title") {
			titles = append(titles, capture.String())
		}
		return year, titles
	}
	if titles := captures(first, "title"); len(titles) > 1 {
		var all []string
		for _, capture := range titles {
			all = append(all, strings.NewReplacer(".", " ", "_", " ").Replace(capture.String()))
		}
		return year, all
	}
	return year, nil
}

func airDate(match *regexp2.Match, year int) (string, error) {
	var month, day int
	switch {
	case group(match, "ambiguousairmonth") != nil && group(match, "ambiguousairday") != nil:
		month, _ = strconv.Atoi(value(match, "ambiguousairmonth"))
		day, _ = strconv.Atoi(value(match, "ambiguousairday"))
		if day <= 12 && month <= 12 {
			return "", errInvalidDate
		}
	case group(match, "shortairmonth") != nil:
		shortMonth, ok := shortMonths[strings.ToLower(value(match, "shortairmonth"))]
		if !ok {
			return "", errInvalidDate
		}
		month = int(shortMonth)
		day, _ = strconv.Atoi(value(match, "airday"))
	default:
		month, _ = strconv.Atoi(value(match, "airmonth"))
		day, _ = strconv.Atoi(value(match, "airday"))
	}
	if month > 12 {
		month, day = day, month
	}
	date := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if month < 1 || month > 12 || day < 1 || date.Day() != day || date.Month() != time.Month(month) {
		return "", errInvalidDate
	}
	today := now()
	if date.After(time.Date(today.Year(), today.Month(), today.Day()+1, 0, 0, 0, 0, time.UTC)) {
		return "", errInvalidDate
	}
	if date.Before(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)) && value(match, "titleyear") == "" {
		return "", errInvalidDate
	}
	return date.Format(time.DateOnly), nil
}

func captures(match *regexp2.Match, name string) []regexp2.Capture {
	if g := group(match, name); g != nil {
		return g.Captures
	}
	return nil
}

func end(g *regexp2.Group) int {
	if g == nil {
		return 0
	}
	return g.Index + g.Length
}

func numberRange(low, high int) []int {
	numbers := make([]int, 0, high-low+1)
	for n := low; n <= high; n++ {
		numbers = append(numbers, n)
	}
	return numbers
}

// numerals converts every Unicode decimal digit to ASCII after NFKC.
func numerals(text string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf || !unicode.IsDigit(r) {
			return r
		}
		start := r
		for unicode.IsDigit(start - 1) {
			start--
		}
		return '0' + (r-start)%10
	}, norm.NFKC.String(text))
}

func parseNumber(text string) (int, error) {
	if n, err := strconv.Atoi(numerals(text)); err == nil {
		return n, nil
	}
	if n := slices.Index(numberWords, strings.ToLower(text)); n >= 0 {
		return n, nil
	}
	return 0, fmt.Errorf("%q is not a number", text)
}

// parseDecimal returns the value and whether it is whole.
func parseDecimal(text string) (float64, bool, error) {
	n, err := strconv.ParseFloat(numerals(text), 64)
	if err != nil {
		return 0, false, err
	}
	return n, n == float64(int(n)), nil
}
