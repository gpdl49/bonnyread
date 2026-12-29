package health

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ScheduledBackupCheck reports a failed last scheduled backup. The last one
// is the newest scheduled backup job that has an outcome: completed,
// discarded, cancelled, or attempted with an error and not yet finished. A
// job waiting to retry counts as failed, because River's retries can take
// days to discard it.
type ScheduledBackupCheck struct {
	DB *sql.DB
	// Kind is the River job kind of backup jobs.
	Kind string
}

func (ScheduledBackupCheck) ID() string              { return "backup_failed" }
func (ScheduledBackupCheck) Scope() Scope            { return ScopeCluster }
func (ScheduledBackupCheck) Triggers() []string      { return []string{"job"} }
func (ScheduledBackupCheck) Interval() time.Duration { return 5 * time.Minute }

func (c ScheduledBackupCheck) Run(ctx context.Context) ([]Issue, error) {
	query := `SELECT id, state, attempt FROM river_job
		WHERE kind = ?1 AND json_extract(args, '$.action') = 'scheduled'
			AND (state IN ('completed', 'discarded', 'cancelled') OR coalesce(json_array_length(errors), 0) > 0)
		ORDER BY id DESC LIMIT 1`
	if store.IsPostgresDB(c.DB) {
		query = `SELECT id, state::text, attempt FROM river_job
			WHERE kind = $1 AND args->>'action' = 'scheduled'
				AND (state IN ('completed', 'discarded', 'cancelled') OR coalesce(cardinality(errors), 0) > 0)
			ORDER BY id DESC LIMIT 1`
	}
	var id int64
	var state string
	var attempt int
	err := c.DB.QueryRowContext(ctx, query, c.Kind).Scan(&id, &state, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || state == "completed" {
		return nil, err
	}
	return []Issue{{Code: CodeBackupFailed, Severity: SeverityWarning, Subject: "backup",
		Args: map[string]any{"jobId": id, "state": state, "attempt": attempt}}}, nil
}
