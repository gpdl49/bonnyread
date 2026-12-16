package store

import (
	"context"
	"database/sql"
	"time"
)

// PruneJobRecords deletes Bonnyread rows associated with River jobs that are
// past retention (PLT-044). River owns river_job rows; this covers subject
// guards and notification failure markers.
func PruneJobRecords(ctx context.Context, db *sql.DB, completedBefore, failedBefore time.Time) (int, error) {
	var deleted int
	for _, spec := range []struct {
		query string
		when  time.Time
	}{
		{
			`DELETE FROM subjects WHERE job_id IN (
				SELECT id FROM river_job WHERE state IN ('completed', 'cancelled') AND finalized_at < ?
			) OR job_id NOT IN (SELECT id FROM river_job)`,
			completedBefore,
		},
		{
			`DELETE FROM notification_job_failures WHERE finalized_at < ?
				OR id NOT IN (SELECT id FROM river_job)`,
			failedBefore,
		},
	} {
		postgres := IsPostgresDB(db)
		var cutoff any = spec.when.UTC().Format("2006-01-02 15:04:05")
		if postgres {
			cutoff = spec.when
		}
		result, err := db.ExecContext(ctx, Bind(postgres, spec.query), cutoff)
		if err != nil {
			return deleted, err
		}
		if n, err := result.RowsAffected(); err == nil {
			deleted += int(n)
		}
	}
	return deleted, nil
}
