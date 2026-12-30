package tmdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

const maxPage = 500

// Search looks up movie titles or finds a movie or series by external ID.
// A RemoteID starting with tt is an IMDb ID. A numeric RemoteID is a TVDB ID.
func (c *Client) Search(ctx context.Context, query metadata.Query) ([]metadata.Candidate, error) {
	if query.RemoteID != "" {
		source := TVDB
		if strings.HasPrefix(query.RemoteID, "tt") {
			source = IMDb
		}
		return c.Find(ctx, source, query.RemoteID)
	}

	var candidates []metadata.Candidate
	for page := 1; ; page++ {
		result, err := c.SearchMovies(ctx, query.Title, query.Year, page)
		if err != nil {
			return nil, err
		}
		for _, item := range result.Results {
			if item.ID > 0 {
				candidates = append(candidates, metadata.Candidate{Ref: ref(metadata.Movie, item.ID), Name: item.Title})
			}
		}
		if page >= min(maxPage, result.TotalPages) {
			return candidates, nil
		}
	}
}

// SearchMovies returns one page of a title search. A zero year omits the filter.
func (c *Client) SearchMovies(ctx context.Context, title string, year, page int) (Page[MovieSummary], error) {
	title = strings.TrimSpace(title)
	if title == "" || year < 0 || year > 9999 {
		return Page[MovieSummary]{}, errors.New("invalid TMDb movie search")
	}
	query := url.Values{"query": {title}, "include_adult": {"false"}}
	if year > 0 {
		query.Set("year", strconv.Itoa(year))
	}
	return getPage[MovieSummary](ctx, c, "/search/movie", query, page)
}

// SearchTV returns one page of a series title search.
func (c *Client) SearchTV(ctx context.Context, title string, page int) (Page[TVSummary], error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Page[TVSummary]{}, errors.New("invalid TMDb TV search")
	}
	return getPage[TVSummary](ctx, c, "/search/tv", url.Values{"query": {title}}, page)
}

type ExternalSource string

const (
	IMDb ExternalSource = "imdb_id"
	TVDB ExternalSource = "tvdb_id"
)

// Find returns movie and series matches. TMDb supports TVDB IDs for TV, so
// callers looking for a movie should use its IMDb ID.
func (c *Client) Find(ctx context.Context, source ExternalSource, externalID string) ([]metadata.Candidate, error) {
	digits := externalID
	switch source {
	case IMDb:
		var ok bool
		digits, ok = strings.CutPrefix(externalID, "tt")
		if !ok {
			return nil, errors.New("TMDb requires an IMDb title ID")
		}
	case TVDB:
	default:
		return nil, errors.New("unsupported TMDb external source")
	}
	if digits == "" || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return nil, errors.New("invalid TMDb external ID")
	}
	var result struct {
		Movies []MovieSummary `json:"movie_results"`
		TV     []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"tv_results"`
	}
	query := url.Values{"external_source": {string(source)}}
	if _, err := c.get(ctx, "/find/"+externalID, query, metadata.Validators{}, &result); err != nil {
		return nil, err
	}
	var candidates []metadata.Candidate
	for _, item := range result.Movies {
		if item.ID > 0 {
			candidates = append(candidates, metadata.Candidate{Ref: ref(metadata.Movie, item.ID), Name: item.Title})
		}
	}
	for _, item := range result.TV {
		if item.ID > 0 {
			candidates = append(candidates, metadata.Candidate{Ref: ref(metadata.Series, item.ID), Name: item.Name})
		}
	}
	return candidates, nil
}

// Fetch returns a metadata.FetchResult containing a *Movie or *TV record,
// or a NotModified result when TMDb revalidates the caller's cached record.
func (c *Client) Fetch(ctx context.Context, target metadata.Ref, opts metadata.FetchOpts) (metadata.Doc, error) {
	id, err := strconv.ParseInt(target.ID, 10, 64)
	if target.Source != SourceID || err != nil || id <= 0 {
		return nil, errors.New("TMDb fetch requires a TMDb reference with a positive ID")
	}
	var path, appendages string
	var record metadata.Doc
	var responseID *int64
	switch target.Kind {
	case metadata.Movie:
		path, appendages = "/movie/", "external_ids,release_dates,alternative_titles,translations,images"
		movie := new(Movie)
		record, responseID = movie, &movie.ID
	case metadata.Series:
		path, appendages = "/tv/", "images,content_ratings,external_ids"
		tv := new(TV)
		record, responseID = tv, &tv.ID
	default:
		return nil, errors.New("unsupported TMDb fetch kind")
	}
	language := opts.Language
	if language == "" {
		language = "en-US"
	}
	imageLanguage, _, _ := strings.Cut(language, "-")
	query := url.Values{
		"append_to_response":     {appendages},
		"language":               {language},
		"include_image_language": {imageLanguage + ",null"},
	}
	result, err := c.get(ctx, path+strconv.FormatInt(id, 10), query, opts.Validators, record)
	if err != nil {
		return nil, err
	}
	if !result.NotModified {
		if *responseID != id {
			if *responseID <= 0 {
				return nil, errors.New("TMDb response contained no ID")
			}
			return nil, &metadata.RedirectedError{To: ref(target.Kind, *responseID)}
		}
		result.Record = record
	}
	return result, nil
}

func getPage[T any](ctx context.Context, c *Client, path string, query url.Values, page int) (Page[T], error) {
	if page < 1 || page > maxPage {
		return Page[T]{}, errors.New("TMDb page is outside the supported range")
	}
	query.Set("page", strconv.Itoa(page))
	var result Page[T]
	if _, err := c.get(ctx, path, query, metadata.Validators{}, &result); err != nil {
		return Page[T]{}, err
	}
	if result.Number != page || result.TotalPages < 0 {
		return Page[T]{}, errors.New("invalid TMDb pagination response")
	}
	return result, nil
}

func ref(kind metadata.EntityKind, id int64) metadata.Ref {
	return metadata.Ref{Source: SourceID, Kind: kind, ID: strconv.FormatInt(id, 10)}
}
