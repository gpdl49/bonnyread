package tmdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/metadata"
)

const (
	maxPage         = 500
	maxChangeWindow = 14 * 24 * time.Hour
)

// ErrChangeWindow indicates that the requested dates cannot be queried in one
// TMDb change window. The refresh planner can fall back to refreshing its roots.
var ErrChangeWindow = errors.New("invalid TMDb change window")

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
	query := url.Values{"query": {title}}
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
			return nil, errors.New("TMDb response did not contain the requested ID")
		}
		result.Record = record
	}
	return result, nil
}

// Changes queries through today's UTC date. A zero since uses TMDb's default
// 24-hour window. TMDb returns IDs without per-record change timestamps.
func (c *Client) Changes(ctx context.Context, kind metadata.EntityKind, since time.Time) (metadata.ChangeBatch, error) {
	if since.IsZero() {
		return c.changes(ctx, kind, url.Values{})
	}
	return c.ChangesBetween(ctx, kind, since, c.now())
}

// ChangesBetween queries UTC calendar dates up to 14 days apart.
func (c *Client) ChangesBetween(ctx context.Context, kind metadata.EntityKind, start, end time.Time) (metadata.ChangeBatch, error) {
	start, end = start.UTC().Truncate(24*time.Hour), end.UTC().Truncate(24*time.Hour)
	if start.IsZero() || end.IsZero() || end.Before(start) || end.Sub(start) > maxChangeWindow {
		return metadata.ChangeBatch{}, ErrChangeWindow
	}
	return c.changes(ctx, kind, url.Values{
		"start_date": {start.Format(time.DateOnly)},
		"end_date":   {end.Format(time.DateOnly)},
	})
}

func (c *Client) changes(ctx context.Context, kind metadata.EntityKind, query url.Values) (metadata.ChangeBatch, error) {
	var path string
	switch kind {
	case metadata.Movie:
		path = "/movie/changes"
	case metadata.Series:
		path = "/tv/changes"
	default:
		return metadata.ChangeBatch{}, errors.New("unsupported TMDb change kind")
	}
	type changedID struct {
		ID int64 `json:"id"`
	}
	var batch metadata.ChangeBatch
	for page := 1; ; page++ {
		result, err := getPage[changedID](ctx, c, path, query, page)
		if err != nil {
			return metadata.ChangeBatch{}, err
		}
		if result.TotalPages > maxPage {
			return metadata.ChangeBatch{}, errors.New("TMDb change window exceeds the page limit")
		}
		for _, item := range result.Results {
			if item.ID <= 0 {
				return metadata.ChangeBatch{}, errors.New("invalid TMDb change ID")
			}
			batch.Changes = append(batch.Changes, metadata.Change{Ref: ref(kind, item.ID)})
		}
		if page >= result.TotalPages {
			return batch, nil
		}
	}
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
