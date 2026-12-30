package acquisition

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
)

// MovieQueries plans the advertised ID tiers before title search. A title is
// sent to generic search if the movie mode has no text parameter.
func MovieQueries(movie Movie, caps Caps, overrides map[string][]string, categories []int) []url.Values {
	title := titlekey.SearchText(movie.Title)
	movieParams := searchParameters(caps, overrides, "movie")
	var queries []url.Values
	for _, key := range []string{"imdbid", "tmdbid"} {
		if !slices.Contains(movieParams, key) {
			continue
		}
		prefix := strings.TrimSuffix(key, "id") + ":"
		for _, external := range movie.ExternalIDs {
			value, ok := strings.CutPrefix(external, prefix)
			if !ok || value == "" {
				continue
			}
			if key == "imdbid" {
				value = strings.TrimPrefix(value, "tt")
			}
			queries = append(queries, url.Values{"t": {"movie"}, key: {value}})
			break
		}
	}
	switch {
	case slices.Contains(movieParams, "q"):
		query := url.Values{"t": {"movie"}, "q": {title}}
		if slices.Contains(movieParams, "year") {
			query.Set("year", strconv.Itoa(movie.Year))
		} else {
			query.Set("q", title+" "+strconv.Itoa(movie.Year))
		}
		queries = append(queries, query)
	case slices.Contains(searchParameters(caps, overrides, "search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {title + " " + strconv.Itoa(movie.Year)}})
	}
	for _, query := range queries {
		setCategories(query, categories)
	}
	return queries
}

// TVEpisode describes one standard episode in the provider's default order,
// or one daily episode by its air date.
type TVEpisode struct {
	Title           string
	TVDBID          int64 // Series ID.
	Season, Episode int
	AllowSpecial    bool
	// Daily searches by AirDate: EpisodeInfo.air_date (yyyy-MM-dd), the local
	// calendar date of first broadcast and never a UTC date.
	Daily   bool
	AirDate string
	// Aliases are approved alternate search titles (scene mappings, XEM
	// names), each searched in a title tier after the series title.
	Aliases []string
}

// TVEpisodeQueries uses an advertised season and episode pair for tvsearch.
// It tries a TVDB series ID first and adds a title tier. A textual query
// carries SxxEyy when the indexer lacks structured TV title search. The
// caller still needs to validate the release against the requested episode.
// Season zero uses the standard coordinates; absolute numbering needs its own criteria. A daily
// episode is searched by air date instead (ACQ-079).
func TVEpisodeQueries(episode TVEpisode, caps Caps, overrides map[string][]string, categories []int) []url.Values {
	queries := tvEpisodeQueries(episode, caps, overrides, categories)
	seen := map[string]bool{}
	for _, query := range queries {
		seen[query.Encode()] = true
	}
	for _, alias := range episode.Aliases {
		alt := episode
		alt.Title, alt.TVDBID, alt.Aliases = alias, 0, nil
		for _, query := range tvEpisodeQueries(alt, caps, overrides, categories) {
			if key := query.Encode(); !seen[key] {
				seen[key] = true
				queries = append(queries, query)
			}
		}
	}
	return queries
}

func tvEpisodeQueries(episode TVEpisode, caps Caps, overrides map[string][]string, categories []int) []url.Values {
	title := titlekey.SearchText(episode.Title)
	if episode.Daily {
		return tvDailyQueries(title, episode, caps, overrides, categories)
	}
	if title == "" || episode.Season < 0 || episode.Season == 0 && !episode.AllowSpecial || episode.Episode <= 0 {
		return nil
	}
	tv := searchParameters(caps, overrides, "tv")
	coordinates := slices.Contains(tv, "season") && slices.Contains(tv, "ep")
	tvTitle := slices.Contains(tv, "q")
	var queries []url.Values
	if coordinates && episode.TVDBID > 0 && slices.Contains(tv, "tvdbid") {
		queries = append(queries, url.Values{
			"t": {"tvsearch"}, "season": {strconv.Itoa(episode.Season)}, "ep": {strconv.Itoa(episode.Episode)},
			"tvdbid": {strconv.FormatInt(episode.TVDBID, 10)},
		})
	}
	switch {
	case coordinates && tvTitle:
		queries = append(queries, url.Values{
			"t": {"tvsearch"}, "season": {strconv.Itoa(episode.Season)}, "ep": {strconv.Itoa(episode.Episode)}, "q": {title},
		})
	case slices.Contains(searchParameters(caps, overrides, "search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {fmt.Sprintf("%s S%02dE%02d", title, episode.Season, episode.Episode)}})
	case tvTitle:
		queries = append(queries, url.Values{"t": {"tvsearch"}, "q": {fmt.Sprintf("%s S%02dE%02d", title, episode.Season, episode.Episode)}})
	}
	for _, query := range queries {
		setCategories(query, categories)
	}
	return queries
}

// tvDailyQueries tries the Newznab daily convention (season=yyyy, ep=MM/dd)
// with the TVDB series ID first, then a title search for "<title> yyyy.MM.dd".
func tvDailyQueries(title string, episode TVEpisode, caps Caps, overrides map[string][]string, categories []int) []url.Values {
	aired, err := time.Parse(time.DateOnly, episode.AirDate)
	if title == "" || err != nil {
		return nil
	}
	tv := searchParameters(caps, overrides, "tv")
	var queries []url.Values
	if episode.TVDBID > 0 && slices.Contains(tv, "tvdbid") && slices.Contains(tv, "season") && slices.Contains(tv, "ep") {
		queries = append(queries, url.Values{
			"t": {"tvsearch"}, "season": {aired.Format("2006")}, "ep": {aired.Format("01/02")},
			"tvdbid": {strconv.FormatInt(episode.TVDBID, 10)},
		})
	}
	text := title + " " + aired.Format("2006.01.02")
	switch {
	case slices.Contains(tv, "q"):
		queries = append(queries, url.Values{"t": {"tvsearch"}, "q": {text}})
	case slices.Contains(searchParameters(caps, overrides, "search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {text}})
	}
	for _, query := range queries {
		setCategories(query, categories)
	}
	return queries
}

func searchParameters(caps Caps, overrides map[string][]string, mode string) []string {
	if params, ok := overrides[mode]; ok {
		return params
	}
	return caps.Modes[mode]
}

func RecentQuery(categories []int) url.Values {
	query := url.Values{"t": {"search"}}
	setCategories(query, categories)
	return query
}

func setCategories(query url.Values, categories []int) {
	values := make([]string, 0, len(categories))
	for _, category := range categories {
		values = append(values, strconv.Itoa(category))
	}
	if len(values) > 0 {
		query.Set("cat", strings.Join(values, ","))
	}
}

func ExpandCategories(categories []int, caps Caps) []int {
	out := slices.Clone(categories)
	for _, parent := range caps.Categories {
		if slices.Contains(categories, parent.ID) {
			for _, child := range parent.Children {
				out = append(out, child.ID)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func MatchesCategory(categories, wanted []int) bool {
	return len(categories) == 0 || slices.ContainsFunc(categories, func(cat int) bool {
		return slices.Contains(wanted, cat) || slices.Contains(wanted, cat/1000*1000)
	})
}
