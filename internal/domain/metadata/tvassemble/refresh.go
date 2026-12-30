package tvassemble

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Refresh applies a TVDB snapshot to a series that is already in the catalog; see
// the caller's catalogue writer. It drops the same fields as Ingest. Take fetchStartedAt
// from the clock immediately before Assemble; a snapshot older than the catalog
// returns model.ErrTVRefreshStale.
func Refresh(ctx context.Context, snapshot Snapshot, fetchStartedAt time.Time, apply func(context.Context, model.TVCatalogSeries) (*ent.Entity, error)) (*ent.Entity, error) {
	input, err := catalogSeries(snapshot)
	if err != nil {
		return nil, err
	}
	input.FetchStartedAt = fetchStartedAt
	return apply(ctx, input)
}
