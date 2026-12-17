package tvdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/metadata"
)

func (c *Client) Fetch(ctx context.Context, ref metadata.Ref, _ metadata.FetchOpts) (metadata.Doc, error) {
	id, err := strconv.ParseInt(ref.ID, 10, 64)
	if ref.Source != SourceID || ref.Kind != metadata.Series || err != nil || id <= 0 {
		return nil, errors.New("TVDB fetch requires a TVDB series reference")
	}
	series, err := c.SeriesExtended(ctx, id)
	if err != nil {
		return nil, err
	}
	return series, nil
}

func (c *Client) SeriesExtended(ctx context.Context, id int64) (Series, error) {
	if id <= 0 {
		return Series{}, errors.New("TVDB series ID must be positive")
	}
	path := "/series/" + strconv.FormatInt(id, 10) + "/extended"
	series, _, err := get[Series](ctx, c, path, url.Values{"meta": {"translations"}, "short": {"true"}})
	if err == nil && series.ID != id {
		err = errors.New("TVDB response did not contain the requested series")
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

func (c *Client) Changes(ctx context.Context, kind metadata.EntityKind, since time.Time) (metadata.ChangeBatch, error) {
	var recordType string
	switch kind {
	case metadata.Series:
		recordType = "series"
	case metadata.Season, metadata.Episode:
		recordType = string(kind) + "s"
	default:
		return metadata.ChangeBatch{}, errors.New("unsupported TVDB update kind")
	}

	var batch metadata.ChangeBatch
	query := url.Values{"since": {strconv.FormatInt(since.Unix(), 10)}, "type": {recordType}}
	for page := 0; ; {
		query.Set("page", strconv.Itoa(page))
		updates, next, err := get[[]update](ctx, c, "/updates", query)
		if err != nil {
			return metadata.ChangeBatch{}, err
		}
		for _, item := range updates {
			change := metadata.Change{
				Ref:       ref(kind, item.RecordID),
				ChangedAt: time.Unix(item.Timestamp, 0).UTC(),
				Deleted:   item.Method == 3,
			}
			if item.SeriesID > 0 {
				series := ref(metadata.Series, item.SeriesID)
				change.Series = &series
			}
			if item.MergeToID > 0 {
				targetKind := kind
				switch item.MergeToType {
				case "":
				case "series":
					targetKind = metadata.Series
				default:
					targetKind = metadata.EntityKind(strings.TrimSuffix(item.MergeToType, "s"))
				}
				target := ref(targetKind, item.MergeToID)
				change.MergedInto = &target
			}
			batch.Changes = append(batch.Changes, change)
		}
		nextPage, err := parseNextPage(next, page)
		if err != nil {
			return metadata.ChangeBatch{}, err
		}
		if nextPage == nil {
			return batch, nil
		}
		page = *nextPage
	}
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
