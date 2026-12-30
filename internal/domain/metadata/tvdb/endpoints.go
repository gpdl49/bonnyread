package tvdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func (c *Client) Fetch(ctx context.Context, ref metadata.Ref, _ metadata.FetchOpts) (metadata.Doc, error) {
	id, err := strconv.ParseInt(ref.ID, 10, 64)
	if ref.Source != SourceID || err != nil || id <= 0 {
		return nil, errors.New("TVDB fetch requires a TVDB reference with a positive ID")
	}
	switch ref.Kind {
	case metadata.Series:
		return c.SeriesExtended(ctx, id)
	case metadata.Season:
		return lookupChild[Season](ctx, c, ref.Kind, id, func(row Season) int64 { return row.ID })
	case metadata.Episode:
		return lookupChild[Episode](ctx, c, ref.Kind, id, func(row Episode) int64 { return row.ID })
	default:
		return nil, errors.New("unsupported TVDB fetch kind")
	}
}

func lookupChild[T any](ctx context.Context, c *Client, kind metadata.EntityKind, id int64, recordID func(T) int64) (T, error) {
	data, _, err := get[T](ctx, c, "/"+string(kind)+"s/"+strconv.FormatInt(id, 10)+"/extended", nil)
	if err != nil {
		return data, err
	}
	actual := recordID(data)
	if actual <= 0 {
		return data, errors.New("TVDB child response contained no ID")
	}
	if actual != id {
		return data, &metadata.RedirectedError{To: ref(kind, actual)}
	}
	return data, nil
}

func (c *Client) SeriesExtended(ctx context.Context, id int64) (Series, error) {
	if id <= 0 {
		return Series{}, errors.New("TVDB series ID must be positive")
	}
	path := "/series/" + strconv.FormatInt(id, 10) + "/extended"
	series, _, err := get[Series](ctx, c, path, url.Values{"meta": {"translations"}, "short": {"true"}})
	if err == nil && series.ID != id {
		if series.ID <= 0 {
			return Series{}, errors.New("TVDB response contained no series ID")
		}
		return Series{}, &metadata.RedirectedError{To: ref(metadata.Series, series.ID)}
	}
	return series, err
}

// EpisodesPage fetches one zero-based page in the requested order. In absolute
// order, Number is the position in that order, independent of AbsoluteNumber.
func (c *Client) EpisodesPage(ctx context.Context, id int64, order EpisodeOrder, page int) (EpisodePage, error) {
	if id <= 0 || page < 0 || (order != DefaultOrder && order != AbsoluteOrder) {
		return EpisodePage{}, errors.New("invalid TVDB episode page request")
	}
	path := "/series/" + strconv.FormatInt(id, 10) + "/episodes/" + string(order)
	data, next, err := get[struct {
		Series   identity  `json:"series"`
		Episodes []Episode `json:"episodes"`
	}](ctx, c, path, url.Values{"page": {strconv.Itoa(page)}})
	if err != nil {
		return EpisodePage{}, err
	}
	if data.Series.ID != id {
		return EpisodePage{}, errors.New("TVDB episode page did not contain the requested series")
	}
	nextPage, err := parseNextPage(next, page)
	if err != nil {
		return EpisodePage{}, err
	}
	return EpisodePage{SeriesID: data.Series.ID, Episodes: data.Episodes, NextPage: nextPage}, nil
}

func (c *Client) Episodes(ctx context.Context, id int64, order EpisodeOrder) ([]Episode, error) {
	var episodes []Episode
	for page := 0; ; {
		result, err := c.EpisodesPage(ctx, id, order, page)
		if err != nil {
			return nil, err
		}
		episodes = append(episodes, result.Episodes...)
		if result.NextPage == nil {
			return episodes, nil
		}
		page = *result.NextPage
	}
}

// Search returns series and episode candidates for an IMDb or TMDb ID. The
// endpoint matches the raw ID across providers, so callers should treat numeric
// matches as candidates until they verify the provider association.
func (c *Client) Search(ctx context.Context, query metadata.Query) ([]metadata.Candidate, error) {
	id := strings.TrimPrefix(query.RemoteID, "tt")
	if id == "" || strings.IndexFunc(id, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return nil, errors.New("TVDB search requires an IMDb or TMDb ID")
	}
	matches, _, err := get[[]remoteMatch](ctx, c, "/search/remoteid/"+query.RemoteID, nil)
	if err != nil {
		return nil, err
	}
	var candidates []metadata.Candidate
	for _, match := range matches {
		if match.Series != nil && match.Series.ID > 0 {
			candidates = append(candidates, metadata.Candidate{Ref: ref(metadata.Series, match.Series.ID), Name: match.Series.Name})
		}
		if match.Episode != nil && match.Episode.ID > 0 {
			candidates = append(candidates, metadata.Candidate{Ref: ref(metadata.Episode, match.Episode.ID), Name: match.Episode.Name})
		}
	}
	return candidates, nil
}

func ref(kind metadata.EntityKind, id int64) metadata.Ref {
	return metadata.Ref{Source: SourceID, Kind: kind, ID: strconv.FormatInt(id, 10)}
}

func parseNextPage(next string, page int) (*int, error) {
	if next == "" {
		return nil, nil
	}
	// Use only the page number. Every request stays on the configured origin
	// and retains the caller's filters.
	u, err := url.Parse(next)
	if err == nil {
		if n, err := strconv.Atoi(u.Query().Get("page")); err == nil && n > page {
			return &n, nil
		}
	}
	return nil, errors.New("invalid TVDB pagination link")
}
