package store

import (
	"context"
	"errors"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// CloseQueueAdmission stops admitting jobs to workers on this node and sets
// the deadline for existing claims to commit.
func (store *Store) CloseQueueAdmission(deadline time.Time) {
	store.queueCutoff.Store(&deadline)
}

// DrainQueue stops all of this client's producers. A fetch already in flight
// may still return jobs, which the worker middleware puts back without running.
// If the grace expires, cancel work and let the caller continue closing while
// River returns cooperative attempts to the queue.
func (store *Store) DrainQueue(ctx context.Context) bool {
	if store.Queue.Stop(ctx) == nil {
		return true
	}
	store.queueCutoff.Store(new(time.Now()))
	_ = store.Queue.StopAndCancel(ctx)
	return false
}

// queueWorkExpired also guards workers that have detached from their context.
func (store *Store) queueWorkExpired() bool {
	cutoff := store.queueCutoff.Load()
	return cutoff != nil && !cutoff.IsZero() && !time.Now().Before(*cutoff)
}

func (store *Store) drainWorker(ctx context.Context, _ *rivertype.JobRow, work func(context.Context) error) error {
	if store.queueCutoff.Load() != nil {
		return river.JobSnooze(0)
	}
	err := work(ctx)
	if store.queueWorkExpired() {
		// River returns shutdown-cancelled attempts to the queue. If the
		// cancellation has not reached us yet, snooze without using an attempt.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return river.JobSnooze(0)
	}
	return err
}

// CancelPendingQueue cancels work bound to a departed node. Running attempts
// remain recoverable and shared queues are untouched.
func (store *Store) CancelPendingQueue(ctx context.Context, queue string) error {
	params := river.NewJobListParams().Queues(queue).First(100).States(
		rivertype.JobStateAvailable, rivertype.JobStatePending,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	)
	for {
		result, err := store.Queue.JobList(ctx, params)
		if err != nil || len(result.Jobs) == 0 {
			return err
		}
		for _, job := range result.Jobs {
			if _, err := store.Queue.JobCancel(ctx, job.ID); err != nil && !errors.Is(err, rivertype.ErrNotFound) {
				return err
			}
		}
	}
}

// CheckpointShutdown prepares SQLite for a clean close under the writer lock.
func (store *Store) CheckpointShutdown(ctx context.Context) error {
	if store.IsPostgres() {
		return nil
	}
	if _, err := store.State.DB.ExecContext(ctx, "PRAGMA optimize"); err != nil {
		return err
	}
	var busy, wal, checkpointed int
	if err := store.State.DB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &wal, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("SQLite shutdown checkpoint was busy")
	}
	return nil
}
