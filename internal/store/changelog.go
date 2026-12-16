package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/event"
)

// PruneChangeLog removes SSE change-log rows that are safe to drop (PLT-070).
func PruneChangeLog(ctx context.Context, catalog *ent.Client, db *sql.DB, now time.Time, minAge time.Duration, keepNewest int) (int, error) {
	if keepNewest < 1 {
		return 0, nil
	}
	row := db.QueryRowContext(ctx, "SELECT coalesce(MAX(id), 0) FROM events")
	var newest int64
	if err := row.Scan(&newest); err != nil {
		return 0, err
	}
	cutoffID := newest - int64(keepNewest)
	if cutoffID <= 0 {
		return 0, nil
	}
	before := now.Add(-minAge)
	return catalog.Event.Delete().
		Where(event.IDLTE(int(cutoffID)), event.CreatedAtLT(before)).
		Exec(ctx)
}
