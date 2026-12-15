package naming

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func seriesTitle(name string, transform func(Series) string) TokenDef {
	return TokenDef{
		Name: "Series " + name, Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate,
		Truncatable: true, Required: true, Identity: true,
		value: func(ctx Context, _ tokenArgs) string { return transform(ctx.TV.Series) },
	}
}

func seriesNumber(name string, get func(Series) int, includeZero bool) TokenDef {
	return TokenDef{Name: name, Scope: ScopeContainer, Kind: KindNumber, Args: ArgPad,
		value: func(ctx Context, _ tokenArgs) string {
			n := get(ctx.TV.Series)
			if includeZero {
				return strconv.Itoa(n)
			}
			return positive(n)
		}}
}

var tvTokens = []TokenDef{
	seriesTitle("Title", func(s Series) string { return s.Title }),
	seriesTitle("CleanTitle", func(s Series) string { return cleanTitle(s.Title) }),
	seriesTitle("TitleThe", func(s Series) string { return titleThe(s.Title) }),
	seriesTitle("CleanTitleThe", func(s Series) string { return cleanTitleThe(s.Title) }),
	seriesTitle("TitleYear", func(s Series) string { return withSeriesYear(s.Title, s.Year) }),
	seriesTitle("CleanTitleYear", func(s Series) string { return cleanTitle(withSeriesYear(s.Title, s.Year)) }),
	seriesTitle("TitleTheYear", func(s Series) string { return withSeriesYear(titleThe(s.Title), s.Year) }),
	seriesTitle("CleanTitleTheYear", func(s Series) string {
		if year := seriesYear.FindString(s.Title); s.Year > 0 && year != "" {
			return cleanTitleThe(strings.TrimSuffix(s.Title, year)) + " " + year[1:5]
		}
		if s.Year > 0 {
			return cleanTitleThe(s.Title) + " " + strconv.Itoa(s.Year)
		}
		return cleanTitleThe(s.Title)
	}),
	seriesTitle("TitleWithoutYear", func(s Series) string { return withoutSeriesYear(s.Title) }),
	seriesTitle("CleanTitleWithoutYear", func(s Series) string { return cleanTitle(withoutSeriesYear(s.Title)) }),
	seriesTitle("TitleTheWithoutYear", func(s Series) string { return withoutSeriesYear(titleThe(s.Title)) }),
	seriesTitle("CleanTitleTheWithoutYear", func(s Series) string { return cleanTitleThe(withoutSeriesYear(s.Title)) }),
	{Name: "Series TitleFirstCharacter", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate,
		value: func(ctx Context, _ tokenArgs) string { return firstCharacter(titleThe(ctx.TV.Series.Title)) }},
	seriesNumber("Series Year", func(s Series) int { return s.Year }, true),
	seriesNumber("TvdbId", func(s Series) int { return s.TVDBID }, false),
	seriesNumber("TvmazeId", func(s Series) int { return s.TVMazeID }, false),
	{Name: "Season", Scope: ScopeSeason, Kind: KindNumber, Args: ArgPad,
		value: func(ctx Context, _ tokenArgs) string {
			if len(ctx.TV.Episodes) == 0 {
				return ""
			}
			return strconv.Itoa(ctx.TV.Episodes[0].Season)
		}},
	{Name: "Episode", Scope: ScopeFile, Kind: KindNumber, Args: ArgPad,
		value: func(ctx Context, args tokenArgs) string {
			episodes := ctx.TV.Episodes
			if len(episodes) == 0 {
				return ""
			}
			first := number(episodes[0].Number, args.pad)
			if len(episodes) == 1 {
				return first
			}
			return first + "-" + number(episodes[len(episodes)-1].Number, args.pad)
		}},
	{Name: "Absolute", Scope: ScopeFile, Kind: KindNumber, Args: ArgPad,
		value: func(ctx Context, args tokenArgs) string {
			if ctx.TV.hasAbsoluteNumbers() {
				return number(*ctx.TV.Episodes[0].Absolute, args.pad)
			}
			return ""
		}},
	{Name: "Air Date", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(ctx Context, _ tokenArgs) string {
			if len(ctx.TV.Episodes) > 0 {
				if date, err := time.Parse(time.DateOnly, ctx.TV.Episodes[0].AirDate); err == nil {
					return date.Format("2006 01 02")
				}
			}
			return "Unknown"
		}},
	episodeTitleToken("Episode Title", false),
	episodeTitleToken("Episode CleanTitle", true),
	fileText("Release Hash", ArgNone, fileValue(func(f EpisodeFile) string { return f.ReleaseHash })),
}

var seriesYear = regexp.MustCompile(`\([0-9]{4}\)$`)

func withoutSeriesYear(title string) string {
	return seriesYear.ReplaceAllString(title, "")
}

func withSeriesYear(title string, year int) string {
	if year <= 0 || seriesYear.MatchString(title) {
		return title
	}
	return title + " (" + strconv.Itoa(year) + ")"
}

// episodePart follows Sonarr's multipart title cleanup with the trailing part
// forms listed in IMP-100. See NOTICE.arr.md.
var episodePart = regexp.MustCompile(`(?i)\s*:?\s*(\([0-9]+\)|(?:\bpart|\bpt\.?) *[0-9]+)\s*$`)

func episodeTitles(episodes []Episode) []string {
	if len(episodes) == 1 {
		return []string{strings.TrimRight(episodes[0].Title, " .?")}
	}
	var original, trimmed []string
	for _, episode := range episodes {
		title := strings.TrimSpace(strings.TrimRight(episode.Title, " .?"))
		if title != "" && !slices.Contains(original, title) {
			original = append(original, title)
		}
		part := strings.TrimSpace(episodePart.ReplaceAllString(title, ""))
		if part != "" && !slices.Contains(trimmed, part) {
			trimmed = append(trimmed, part)
		}
	}
	if len(trimmed) == 0 {
		return original
	}
	return trimmed
}

func episodeTitleToken(name string, clean bool) TokenDef {
	return TokenDef{Name: name, Scope: ScopeFile, Kind: KindList, Args: ArgTruncate, Truncatable: true,
		episodeTitle: func(episodes []Episode) ([]string, string) {
			titles := episodeTitles(episodes)
			if clean {
				for i, title := range titles {
					titles[i] = cleanTitle(title)
				}
				return titles, " and "
			}
			return titles, " + "
		}}
}

// shortenEpisodeTitle keeps the ends of the list when they fit, then keeps
// just the first title. The ellipsis consumes three units in either budget.
func shortenEpisodeTitle(first, last string, limit int, bytes bool) string {
	if limit < 3 {
		if bytes {
			return ""
		}
		return ellipsis
	}
	measure := utf8.RuneCountInString
	if bytes {
		measure = func(s string) int { return len(s) }
	}
	first = strings.TrimRight(first, " .")
	if last != "" && measure(first)+3+measure(last) <= limit {
		return first + ellipsis + last
	}
	if measure(first)+3 > limit {
		if bytes {
			first = cutBytes(first, limit-3)
		} else {
			first = string([]rune(first)[:limit-3])
		}
	}
	return strings.TrimRight(first, " .") + ellipsis
}

func number(n, pad int) string {
	return applyArgs(strconv.Itoa(n), tokenArgs{pad: pad})
}
