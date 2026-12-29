package tmdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// TMDb implements Discoverer for movies and series (MET-100). Wrap the
// client in metadata.CachedDiscoverer so results stay in memory (MET-101).
var _ metadata.Discoverer = (*Client)(nil)

// discoverResult is a movie, series or person-credit entry of a TMDb list.
type discoverResult struct {
	ID           int64  `json:"id"`
	MediaType    string `json:"media_type"`
	Title        string `json:"title"`
	Name         string `json:"name"`
	ReleaseDate  string `json:"release_date"`
	FirstAirDate string `json:"first_air_date"`
	Overview     string `json:"overview"`
}

// item converts an entry of kind (movie or series); ok is false for entries
// without an ID or title.
func (r discoverResult) item(kind metadata.EntityKind) (metadata.DiscoverItem, bool) {
	title, date := r.Title, r.ReleaseDate
	if kind == metadata.Series {
		title, date = r.Name, r.FirstAirDate
	}
	title = strings.TrimSpace(title)
	if r.ID <= 0 || title == "" {
		return metadata.DiscoverItem{}, false
	}
	return metadata.DiscoverItem{Ref: ref(kind, r.ID), Title: title, Year: dateYear(date), Overview: r.Overview}, true
}

func items(kind metadata.EntityKind, results []discoverResult) []metadata.DiscoverItem {
	out := make([]metadata.DiscoverItem, 0, len(results))
	seen := make(map[int64]bool, len(results))
	for _, result := range results {
		if item, ok := result.item(kind); ok && !seen[result.ID] {
			seen[result.ID] = true
			out = append(out, item)
		}
	}
	return out
}

func kindPath(kind metadata.EntityKind) (string, error) {
	switch kind {
	case metadata.Movie:
		return "movie", nil
	case metadata.Series:
		return "tv", nil
	}
	return "", errors.New("TMDb discovery supports movies and series")
}

func (c *Client) discoverPage(ctx context.Context, kind metadata.EntityKind, path string, query url.Values, page int) (metadata.DiscoverPage, error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("language", "en-US")
	result, err := getPage[discoverResult](ctx, c, path, query, page)
	if err != nil {
		return metadata.DiscoverPage{}, err
	}
	return metadata.DiscoverPage{Page: result.Number, TotalPages: min(result.TotalPages, maxPage), Items: items(kind, result.Results)}, nil
}

// List returns a page of trending (this week), popular or upcoming titles.
// Upcoming series are those airing in the next seven days.
func (c *Client) List(ctx context.Context, kind metadata.EntityKind, list metadata.DiscoverList, page int) (metadata.DiscoverPage, error) {
	media, err := kindPath(kind)
	if err != nil {
		return metadata.DiscoverPage{}, err
	}
	var path string
	switch list {
	case metadata.ListTrending:
		path = "/trending/" + media + "/week"
	case metadata.ListPopular:
		path = "/" + media + "/popular"
	case metadata.ListUpcoming:
		path = "/movie/upcoming"
		if kind == metadata.Series {
			path = "/tv/on_the_air"
		}
	default:
		return metadata.DiscoverPage{}, errors.New("unknown TMDb discovery list")
	}
	return c.discoverPage(ctx, kind, path, nil, page)
}

var sortKeys = map[string]bool{
	"popularity.desc": true, "popularity.asc": true, "vote_average.desc": true, "vote_average.asc": true,
	"primary_release_date.desc": true, "primary_release_date.asc": true, "first_air_date.desc": true,
	"first_air_date.asc": true,
}

func idList(values []int64) (string, error) {
	parts := make([]string, len(values))
	for i, value := range values {
		if value <= 0 {
			return "", errors.New("TMDb discovery filter IDs must be positive")
		}
		parts[i] = strconv.FormatInt(value, 10)
	}
	return strings.Join(parts, ","), nil
}

// Discover runs /discover/movie or /discover/tv with the filter. Several IDs
// in one filter match any of them.
func (c *Client) Discover(ctx context.Context, kind metadata.EntityKind, filter metadata.DiscoverFilter) (metadata.DiscoverPage, error) {
	media, err := kindPath(kind)
	if err != nil {
		return metadata.DiscoverPage{}, err
	}
	if filter.Year < 0 || filter.Year > 9999 || (filter.SortBy != "" && !sortKeys[filter.SortBy]) ||
		(kind == metadata.Movie && len(filter.Networks) > 0) {
		return metadata.DiscoverPage{}, errors.New("invalid TMDb discovery filter")
	}
	query := url.Values{"include_adult": {"false"}}
	for name, values := range map[string][]int64{"with_genres": filter.Genres, "with_keywords": filter.Keywords,
		"with_companies": filter.Companies, "with_networks": filter.Networks} {
		if len(values) == 0 {
			continue
		}
		list, err := idList(values)
		if err != nil {
			return metadata.DiscoverPage{}, err
		}
		query.Set(name, strings.ReplaceAll(list, ",", "|"))
	}
	if filter.Year > 0 {
		key := "primary_release_year"
		if kind == metadata.Series {
			key = "first_air_date_year"
		}
		query.Set(key, strconv.Itoa(filter.Year))
	}
	if filter.SortBy != "" {
		query.Set("sort_by", filter.SortBy)
	}
	page := filter.Page
	if page == 0 {
		page = 1
	}
	return c.discoverPage(ctx, kind, "/discover/"+media, query, page)
}

// Related returns TMDb's recommendations for, or titles similar to, a title.
func (c *Client) Related(ctx context.Context, target metadata.Ref, relation metadata.Relation, page int) (metadata.DiscoverPage, error) {
	media, err := kindPath(target.Kind)
	if err != nil {
		return metadata.DiscoverPage{}, err
	}
	id, err := strconv.ParseInt(target.ID, 10, 64)
	if target.Source != SourceID || err != nil || id <= 0 || (relation != metadata.Recommendations && relation != metadata.Similar) {
		return metadata.DiscoverPage{}, errors.New("TMDb related titles need a TMDb reference and a relation")
	}
	return c.discoverPage(ctx, target.Kind, "/"+media+"/"+strconv.FormatInt(id, 10)+"/"+string(relation), nil, page)
}

func positive(id int64, what string) error {
	if id <= 0 {
		return errors.New("TMDb " + what + " ID must be positive")
	}
	return nil
}

// Person returns a person and the movies and series they are credited in,
// in TMDb's order.
func (c *Client) Person(ctx context.Context, id int64) (metadata.Person, error) {
	if err := positive(id, "person"); err != nil {
		return metadata.Person{}, err
	}
	var body struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Credits struct {
			Cast []discoverResult `json:"cast"`
			Crew []discoverResult `json:"crew"`
		} `json:"combined_credits"`
	}
	query := url.Values{"append_to_response": {"combined_credits"}, "language": {"en-US"}}
	if _, err := c.get(ctx, "/person/"+strconv.FormatInt(id, 10), query, metadata.Validators{}, &body); err != nil {
		return metadata.Person{}, err
	}
	if body.ID != id {
		return metadata.Person{}, errors.New("TMDb response did not contain the requested ID")
	}
	person := metadata.Person{Ref: metadata.Ref{Source: SourceID, Kind: "person", ID: strconv.FormatInt(id, 10)}, Name: body.Name}
	seen := map[string]bool{}
	for _, credit := range append(body.Credits.Cast, body.Credits.Crew...) {
		kind := metadata.Movie
		switch credit.MediaType {
		case "movie":
		case "tv":
			kind = metadata.Series
		default:
			continue
		}
		item, ok := credit.item(kind)
		if key := string(kind) + "/" + item.Ref.ID; ok && !seen[key] {
			seen[key] = true
			person.Credits = append(person.Credits, item)
		}
	}
	return person, nil
}

// Collection returns a movie collection and its parts.
func (c *Client) Collection(ctx context.Context, id int64) (metadata.Collection, error) {
	if err := positive(id, "collection"); err != nil {
		return metadata.Collection{}, err
	}
	var body struct {
		ID    int64            `json:"id"`
		Name  string           `json:"name"`
		Parts []discoverResult `json:"parts"`
	}
	if _, err := c.get(ctx, "/collection/"+strconv.FormatInt(id, 10), url.Values{"language": {"en-US"}}, metadata.Validators{}, &body); err != nil {
		return metadata.Collection{}, err
	}
	if body.ID != id {
		return metadata.Collection{}, errors.New("TMDb response did not contain the requested ID")
	}
	return metadata.Collection{Ref: metadata.Ref{Source: SourceID, Kind: "collection", ID: strconv.FormatInt(id, 10)},
		Name: body.Name, Parts: items(metadata.Movie, body.Parts)}, nil
}

func (c *Client) searchNamed(ctx context.Context, path, query string) ([]metadata.Named, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("TMDb lookups need a query")
	}
	page, err := getPage[metadata.Named](ctx, c, path, url.Values{"query": {query}}, 1)
	if err != nil {
		return nil, err
	}
	out := make([]metadata.Named, 0, len(page.Results))
	for _, named := range page.Results {
		if named.ID > 0 && strings.TrimSpace(named.Name) != "" {
			out = append(out, named)
		}
	}
	return out, nil
}

// SearchKeywords returns the first page of keywords matching query.
func (c *Client) SearchKeywords(ctx context.Context, query string) ([]metadata.Named, error) {
	return c.searchNamed(ctx, "/search/keyword", query)
}

// SearchCompanies returns the first page of production companies matching query.
func (c *Client) SearchCompanies(ctx context.Context, query string) ([]metadata.Named, error) {
	return c.searchNamed(ctx, "/search/company", query)
}

// Network returns a TV network by ID; TMDb has no network search.
func (c *Client) Network(ctx context.Context, id int64) (metadata.Named, error) {
	if err := positive(id, "network"); err != nil {
		return metadata.Named{}, err
	}
	var body metadata.Named
	if _, err := c.get(ctx, "/network/"+strconv.FormatInt(id, 10), nil, metadata.Validators{}, &body); err != nil {
		return metadata.Named{}, err
	}
	if body.ID != id {
		return metadata.Named{}, errors.New("TMDb response did not contain the requested ID")
	}
	return body, nil
}
