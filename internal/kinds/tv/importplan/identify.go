package tvimportplan

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	coordinate      = regexp.MustCompile(`(?i)s[0-9]{1,4}e([0-9]{1,4})`)
	bareSeason      = regexp.MustCompile(`(?i)^(?:s[0-9]|season[-._ ]?[0-9])`)
	ambiguousSuffix = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:(?:part|pt|vol|volume|disc|disk|cd|d)[-._ ]*[0-9ivx]+|(?:thru|or|[+&])[-._ ]*[0-9]+)(?:$|[^\p{L}\p{N}])`)
)

// withBareCoordinate supplies series context for a coordinate at the start
// of a filename or folder. A name with its own prefix must match the catalog.
func withBareCoordinate(name string, titles []string) (string, []string) {
	const contextTitle = "Payload"
	if bareSeason.MatchString(name) {
		return contextTitle + "." + name, []string{contextTitle}
	}
	return name, titles
}

func videoEpisodes(engine releaseparser.Engine, name string, titles []string, season, year int) ([]int, bool) {
	name, titles = withBareCoordinate(name, titles)
	if coverage, ok := namedCoverage(engine, name, titles, year); ok {
		return coverage.Episodes, coverage.Season == season && !coverage.FullSeason
	}
	// Extract a candidate number, then let the existing single matcher
	// confirm the complete claim, including the title and suffix.
	match := coordinate.FindStringSubmatchIndex(name)
	if match == nil || ambiguousSuffix.MatchString(name[match[1]:]) {
		return nil, false
	}
	number, _ := strconv.Atoi(name[match[2]:match[3]])
	for _, title := range titles {
		if engine.MatchTVSingleEpisode(name, title, season, number, year) {
			return []int{number}, true
		}
	}
	return nil, false
}

func foldersAgree(engine releaseparser.Engine, dir string, titles []string, season, year int, numbers []int, release map[int]Episode) bool {
	if dir == "." {
		return true
	}
	for _, folder := range strings.Split(dir, "/") {
		if slices.ContainsFunc(titles, func(title string) bool { return titlekey.MatchSeries(folder, title, year) }) {
			continue
		}
		name, candidates := withBareCoordinate(folder, titles)
		coverage, matched := namedCoverage(engine, name, candidates, year)
		if matched && coverage.FullSeason {
			if coverage.Season != season {
				return false
			}
			continue
		}
		episodes, ok := videoEpisodes(engine, folder, titles, season, year)
		if !ok {
			return false
		}
		for _, number := range episodes {
			if _, ok := release[number]; !ok {
				return false
			}
		}
		for _, number := range numbers {
			if !slices.Contains(episodes, number) {
				return false
			}
		}
	}
	return true
}

func auxiliaryVideo(relative string) bool {
	parts := strings.Split(relative, "/")
	name := parts[len(parts)-1]
	stem := strings.TrimRight(strings.TrimSuffix(name, path.Ext(name)), " ])")
	last := strings.LastIndexAny(stem, " ._-([")
	if auxiliary(stem[last+1:]) {
		return true
	}
	return slices.ContainsFunc(parts[:len(parts)-1], auxiliary)
}

func auxiliary(name string) bool {
	switch strings.ToLower(name) {
	case "sample", "samples", "trailer", "trailers", "extra", "extras":
		return true
	default:
		return false
	}
}
