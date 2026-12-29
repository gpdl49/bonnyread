package tvdb

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// ErrChangeWindow indicates that the cursor is missing, expired or in the future.
var ErrChangeWindow = errors.New("invalid TVDB update window")

// Changes returns TVDB updates from the inclusive cursor, rounded down to a
// Unix second. A failed poll returns no records from earlier pages.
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

	now := c.now()
	cursor := since.Unix()
	if since.IsZero() || since.After(now) || cursor <= now.Add(-90*24*time.Hour).Unix() {
		return metadata.ChangeBatch{}, ErrChangeWindow
	}

	var batch metadata.ChangeBatch
	query := url.Values{"since": {strconv.FormatInt(cursor, 10)}, "type": {recordType}}
	for page := 0; ; {
		query.Set("page", strconv.Itoa(page))
		updates, next, err := get[[]update](ctx, c, "/updates", query)
		if err != nil {
			return metadata.ChangeBatch{}, err
		}
		if updates == nil {
			return metadata.ChangeBatch{}, errors.New("missing TVDB updates")
		}
		for _, item := range updates {
			if item.RecordID <= 0 || item.Timestamp <= 0 || item.Timestamp < cursor || item.Method < 1 || item.Method > 3 {
				return metadata.ChangeBatch{}, errors.New("invalid TVDB update record")
			}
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
		if *nextPage != page+1 {
			return metadata.ChangeBatch{}, errors.New("TVDB updates skipped a page")
		}
		page = *nextPage
	}
}
