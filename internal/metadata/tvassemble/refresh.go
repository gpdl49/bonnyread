package tvassemble

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Refresh applies a TVDB snapshot to a series that is already in the catalog; see
// store.RefreshTVSeries. It drops the same fields as Ingest. Take fetchStartedAt
// from the clock immediately before Assemble; a snapshot older than the catalog
// returns store.ErrTVRefreshStale.
func Refresh(ctx context.Context, db *store.Store, snapshot Snapshot, fetchStartedAt time.Time) (*ent.Entity, error) {
	input, err := catalogSeries(snapshot)
	if err != nil {
		return nil, err
	}
	input.FetchStartedAt = fetchStartedAt
	return db.RefreshTVSeries(ctx, input)
}
