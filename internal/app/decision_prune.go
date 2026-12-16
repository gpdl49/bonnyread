package app

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/store/ent/releasedecision"
)

// blocklistExpiration implements DLD-091. All first-live Usenet failures
// are permanent. Future torrent callers can indicate a public torrent.
func blocklistExpiration(protocol blocklist.Protocol, public bool, reason string, now time.Time) *time.Time {
	if protocol == blocklist.ProtocolTorrent && public && reason == "no_progress" {
		expires := now.UTC().AddDate(0, 0, 30)
		return &expires
	}
	return nil
}

func pruneEvaluationHistory(ctx context.Context, tx *store.Tx, now time.Time) error {
	expired, err := tx.Catalog.Blocklist.Delete().Where(blocklist.ExpiresAtLTE(now)).Exec(ctx)
	if err != nil {
		return err
	}
	if expired > 0 {
		if err := tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "blocklist", "action": "pruned"}); err != nil {
			return err
		}
	}
	_, err = tx.Catalog.ReleaseDecision.Delete().Where(releasedecision.CreatedAtLTE(now.Add(-decisionRetention))).Exec(ctx)
	return err
}

type evaluationPruneArgs struct{}

func (evaluationPruneArgs) Kind() string { return "evaluation_history_prune" }

type evaluationPruneWorker struct {
	river.WorkerDefaults[evaluationPruneArgs]
	app *App
}

func (w *evaluationPruneWorker) Work(ctx context.Context, job *river.Job[evaluationPruneArgs]) error {
	fence, err := w.app.store.Claim(ctx, job.Args.Kind(), job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		return pruneEvaluationHistory(ctx, tx, time.Now().UTC())
	})
}

func (app *App) scheduleEvaluationPrune() {
	app.store.Queue.PeriodicJobs().Add(river.NewPeriodicJob(dailyAt{hour: 3, minute: 45},
		func() (river.JobArgs, *river.InsertOpts) {
			return evaluationPruneArgs{}, &river.InsertOpts{UniqueOpts: indexerPendingUnique()}
		}, nil))
}
