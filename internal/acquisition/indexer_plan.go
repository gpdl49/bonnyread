package acquisition

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// MovieQueries plans the advertised ID tiers before title search. A title is
// sent to generic search if the movie mode has no text parameter.
func MovieQueries(movie Movie, caps Caps, overrides map[string][]string, categories []int) []url.Values {
	mode := func(name string) []string {
		if params, ok := overrides[name]; ok {
			return params
		}
		return caps.Modes[name]
	}
	movieParams := mode("movie")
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
		query := url.Values{"t": {"movie"}, "q": {movie.Title}}
		if slices.Contains(movieParams, "year") {
			query.Set("year", strconv.Itoa(movie.Year))
		} else {
			query.Set("q", movie.Title+" "+strconv.Itoa(movie.Year))
		}
		queries = append(queries, query)
	case slices.Contains(mode("search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {movie.Title + " " + strconv.Itoa(movie.Year)}})
	}
	for _, query := range queries {
		setCategories(query, categories)
	}
	return queries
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
