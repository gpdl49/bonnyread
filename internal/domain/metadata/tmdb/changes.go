package tmdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

const maxChangeWindow = 14 * 24 * time.Hour

// ErrChangeWindow indicates that the requested interval is invalid, too old
// for polling, or exceeds TMDb's page limit. The caller can use age-based refresh.
var ErrChangeWindow = errors.New("invalid TMDb change window")

// Changes queries through today's UTC date. A zero since uses TMDb's default
// 24-hour window. TMDb returns IDs without per-record change timestamps.
func (c *Client) Changes(ctx context.Context, kind metadata.EntityKind, since time.Time) (metadata.ChangeBatch, error) {
	if since.IsZero() {
		return c.changes(ctx, kind, url.Values{})
	}
	now := c.now()
	if now.Sub(since) > maxChangeWindow {
		return metadata.ChangeBatch{}, ErrChangeWindow
	}
	return c.ChangesBetween(ctx, kind, since, now)
}

// ChangesBetween queries UTC calendar dates up to 14 days apart.
func (c *Client) ChangesBetween(ctx context.Context, kind metadata.EntityKind, start, end time.Time) (metadata.ChangeBatch, error) {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return metadata.ChangeBatch{}, ErrChangeWindow
	}
	start, end = start.UTC().Truncate(24*time.Hour), end.UTC().Truncate(24*time.Hour)
	if end.Sub(start) > maxChangeWindow {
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
	var totalPages int
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var result struct {
			Page       int         `json:"page"`
			TotalPages *int        `json:"total_pages"`
			Results    []changedID `json:"results"`
		}
		if _, err := c.get(ctx, path, query, metadata.Validators{}, &result); err != nil {
			return metadata.ChangeBatch{}, err
		}
		if result.Page != page || result.TotalPages == nil || result.Results == nil {
			return metadata.ChangeBatch{}, errors.New("invalid TMDb change page")
		}
		if page == 1 {
			totalPages = *result.TotalPages
			if totalPages > maxPage {
				return metadata.ChangeBatch{}, ErrChangeWindow
			}
		}
		if *result.TotalPages != totalPages || totalPages < 0 ||
			(totalPages == 0 && len(result.Results) != 0) ||
			(totalPages > 1 && len(result.Results) == 0) {
			return metadata.ChangeBatch{}, errors.New("inconsistent TMDb change pagination")
		}
		for _, item := range result.Results {
			if item.ID <= 0 {
				return metadata.ChangeBatch{}, errors.New("invalid TMDb change ID")
			}
			batch.Changes = append(batch.Changes, metadata.Change{Ref: ref(kind, item.ID)})
		}
		if page >= totalPages {
			return batch, nil
		}
	}
}
