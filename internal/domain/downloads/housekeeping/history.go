package housekeeping

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// DefaultHistoryRetention is the DLD-109 history retention.
const DefaultHistoryRetention = 365 * 24 * time.Hour

// expired matches the Downloads DLD-109 removes: terminal, holding nothing in
// a client and last changed before the cutoff. Movie Downloads older than the
// timestamp columns have neither and are kept.
func expired(before time.Time) predicate.Download {
	return download.And(
		download.PhaseIn(downloadrow.DownloadTerminalPhases...),
		download.RetentionIn(download.RetentionRemoved, download.RetentionNone, download.RetentionVanished),
		download.Or(download.UpdatedAtLT(before), download.And(download.UpdatedAtIsNil(), download.CreatedAtLT(before))),
	)
}

// ExpiredHistory lists the Downloads past the history retention.
func ExpiredHistory(ctx context.Context, catalog *ent.Client, before time.Time) ([]string, error) {
	return catalog.Download.Query().Where(expired(before)).Order(ent.Asc(download.FieldID)).IDs(ctx)
}

// Compact writes one Download and its events into the shared history, in the
// transaction that then deletes them.
type Compact func(context.Context, *store.Tx, *ent.Download, []*ent.DownloadEvent) error

var errNoHistory = errors.New("download history cannot be deleted without a history to compact it into")

// DeleteHistory deletes those of ids that are still past the retention, after
// compact recorded each one (DLD-109). Targets, events and files go with the
// row; blocklist rows stay.
//
// Nothing calls it yet: the shared History table is undefined (OPN-203).
func DeleteHistory(ctx context.Context, tx *store.Tx, ids []string, before time.Time, compact Compact) (int, error) {
	if compact == nil {
		return 0, errNoHistory
	}
	rows, err := tx.Catalog.Download.Query().Where(download.IDIn(ids...), expired(before)).All(ctx)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		events, err := tx.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(row.ID)).
			Order(ent.Asc(downloadevent.FieldAt, downloadevent.FieldID)).All(ctx)
		if err != nil {
			return 0, err
		}
		if err := compact(ctx, tx, row, events); err != nil {
			return 0, err
		}
		// The blackhole intent restricts the delete of its Download.
		if _, err := tx.Catalog.BlackholeState.Delete().Where(blackholestate.DownloadIDEQ(row.ID)).Exec(ctx); err != nil {
			return 0, err
		}
		if err := tx.Catalog.Download.DeleteOneID(row.ID).Exec(ctx); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}
