package health

import (
	"context"
	"database/sql"
	"time"
)

// ReadRiverStats inspects river_job for backlog and failure signals.
func ReadRiverStats(ctx context.Context, db *sql.DB, now time.Time) (RiverStats, error) {
	stats := RiverStats{}
	if err := db.QueryRowContext(ctx, `
		SELECT
			coalesce(sum(CASE WHEN state = 'available' THEN 1 ELSE 0 END), 0),
			coalesce(sum(CASE WHEN state = 'scheduled' THEN 1 ELSE 0 END), 0),
			coalesce(sum(CASE WHEN state = 'running' THEN 1 ELSE 0 END), 0),
			coalesce(sum(CASE WHEN state = 'retryable' THEN 1 ELSE 0 END), 0),
			coalesce(sum(CASE WHEN state = 'discarded' THEN 1 ELSE 0 END), 0)
		FROM river_job
	`).Scan(&stats.Available, &stats.Scheduled, &stats.Running, &stats.Retryable, &stats.Failed); err != nil {
		return stats, err
	}
	var oldest sql.NullTime
	if err := db.QueryRowContext(ctx, `
		SELECT min(attempted_at) FROM river_job WHERE state = 'running' AND attempted_at IS NOT NULL
	`).Scan(&oldest); err != nil {
		return stats, err
	}
	if oldest.Valid {
		stats.OldestRun = now.Sub(oldest.Time)
	}
	return stats, nil
}