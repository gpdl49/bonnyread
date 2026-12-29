package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/moistari/rls"
)

func (c cascade) parse(title string, hints releaseparser.Hints) (releaseparser.Facts, error) {
	m := cascadeMatch{patterns: c.patterns}
	input := m.prepare(title)
	structure, suffix := m.structure(input, hints)
	attributes := m.quality(input, suffix)
	attributes["language"] = observation(m.languages(suffix))
	attributes["group"] = observation(textOrNil(m.group(input)))
	attributes["hash"] = observation(textOrNil(strings.ToUpper(capture(m.find("group.hash", input), "hash"))))
	return releaseparser.Facts{Structure: structure, Attributes: attributes}, m.err
}

func (c cascade) parseHybrid(title string, hints releaseparser.Hints) (releaseparser.Facts, error) {
	parsed := rls.ParseString(title)
	facts := projectRLS(parsed)
	m := cascadeMatch{patterns: c.patterns}
	structure, _ := m.structure(m.prepare(title), hints)
	for axis, value := range structure {
		switch axis {
		case "title":
			if parsed.Title != "" {
				continue
			}
		case "year":
			if parsed.Year != 0 && string(value) == "null" {
				continue
			}
		case "editions":
			if len(parsed.Edition)+len(parsed.Cut) > 0 {
				continue
			}
		}
		facts.Structure[axis] = value
	}
	if len(parsed.Edition)+len(parsed.Cut) > 0 {
		editions := append(slices.Clone(parsed.Edition), parsed.Cut...)
		facts.Structure["editions"] = observation(editions)
	}
	return facts, m.err
}

func (m *cascadeMatch) prepare(title string) string {
	input := strings.TrimSpace(title)
	if extension := m.find("preprocess.extension", input); extension != nil {
		input = before(input, extension.Index)
	}
	if prefix := m.find("preprocess.tracker_prefix", input); prefix != nil {
		input = after(input, prefix.Length)
	}
	return input
}

func (m *cascadeMatch) structure(input string, hints releaseparser.Hints) (releaseparser.Axes, string) {
	titleInput := input
	if anime := m.find("group.anime", input); anime != nil {
		titleInput = after(input, anime.Length)
	}

	searchKind := hints.SearchKind
	if searchKind == "" && len(hints.KindHints) == 1 {
		searchKind = hints.KindHints[0]
	}
	if searchKind != "movie" {
		if tv, suffix := m.tv(titleInput); tv != nil {
			return tv, suffix
		}
	}
	if searchKind == "tv" {
		return nil, titleInput
	}

	// Frozen D8 movie fallback. Only unhinted TV corpus entries without TV
	// numbering reach it, so the frozen TV comparison keeps its results.
	// The evaluator scores movie corpora with the runtime parser instead.
	// Do not maintain these rules; change internal/domain/releaseparser/arr/movie.

	for _, id := range []string{"structure.parenthesized_year", "acquisition.structure"} {
		if match := m.find(id, titleInput); match != nil {
			title := cleanTitle(capture(match, "title"))
			if title != "" {
				return m.movie(title, atoi(capture(match, "year")), capture(match, "quality"), titleInput)
			}
		}
	}
	return m.movie(cleanTitle(titleInput), 0, titleInput, titleInput)
}

func (m *cascadeMatch) movie(title string, year int, suffix, input string) (releaseparser.Axes, string) {
	var editions = []string{}
	for _, match := range m.all("structure.edition", suffix) {
		edition := cleanTitle(match.String())
		if !slices.Contains(editions, edition) {
			editions = append(editions, edition)
		}
	}
	return releaseparser.Axes{
		"title":    observation(textOrNil(title)),
		"year":     nullableNumber(year),
		"editions": observation(editions),
		"imdb_id":  observation(textOrNil(strings.ToLower(capture(m.find("structure.imdb", input), "id")))),
		"tmdb_id":  nullableNumber(atoi(capture(m.find("structure.tmdb", input), "id"))),
	}, suffix
}

func (m *cascadeMatch) tv(input string) (releaseparser.Axes, string) {
	for _, id := range []string{
		"structure.tv_episode", "structure.tv_x_episode", "structure.tv_daily", "structure.tv_season", "structure.tv_absolute",
	} {
		match := m.find(id, input)
		if match == nil {
			continue
		}
		title := cleanTitle(before(input, match.Index))
		if title == "" {
			continue
		}
		suffix := after(input, match.Index+match.Length)
		structure := releaseparser.Axes{
			"title":            observation(title),
			"seasons":          observation([]int{}),
			"episodes":         observation([]int{}),
			"absolute_numbers": observation([]int{}),
			"air_date":         observation(nil),
			"full_season":      observation(false),
			"multi_season":     observation(false),
		}
		if datedTitle := m.find("acquisition.structure", title); datedTitle != nil && capture(datedTitle, "quality") == "" {
			structure["title"] = observation(cleanTitle(capture(datedTitle, "title")))
			structure["year"] = observation(atoi(capture(datedTitle, "year")))
		}
		switch id {
		case "structure.tv_episode", "structure.tv_x_episode":
			season, episode := atoi(capture(match, "season")), atoi(capture(match, "episode"))
			episodes := []int{episode}
			if last := m.find("structure.digits", capture(match, "range")); last != nil {
				episodes = boundedRange(episode, atoi(last.String()))
			}
			for _, next := range m.all("structure.digits", capture(match, "more")) {
				number := atoi(next.String())
				if !slices.Contains(episodes, number) {
					episodes = append(episodes, number)
				}
			}
			structure["seasons"], structure["episodes"] = observation([]int{season}), observation(episodes)
		case "structure.tv_daily":
			date := capture(match, "year") + "-" + capture(match, "month") + "-" + capture(match, "day")
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				continue
			}
			structure["air_date"] = observation(date)
		case "structure.tv_season":
			season := atoi(capture(match, "season"))
			seasons := boundedRange(season, atoi(capture(match, "last")))
			structure["seasons"] = observation(seasons)
			structure["full_season"] = observation(len(seasons) == 1)
			structure["multi_season"] = observation(len(seasons) > 1)
		case "structure.tv_absolute":
			structure["absolute_numbers"] = observation([]int{atoi(capture(match, "episode"))})
		}
		return structure, suffix
	}
	return nil, input
}

func before(input string, runeIndex int) string {
	return string([]rune(input)[:runeIndex])
}

func after(input string, runeIndex int) string {
	return string([]rune(input)[runeIndex:])
}

func boundedRange(first, last int) []int {
	result := []int{first}
	if last-first <= 100 {
		for next := first + 1; next <= last; next++ {
			result = append(result, next)
		}
	}
	return result
}

var titleSeparators = strings.NewReplacer(".", " ", "_", " ")

func cleanTitle(title string) string {
	return strings.Join(strings.Fields(titleSeparators.Replace(strings.Trim(title, " ._-(["))), " ")
}

func atoi(value string) int {
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return number
}

func nullableNumber(value int) json.RawMessage {
	if value <= 0 {
		return observation(nil)
	}
	return observation(value)
}
