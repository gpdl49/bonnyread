package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Shutdown drains an installation that has started. It owns closing the
// application. The caller supplies a separate, later deadline for closing
// listeners and resources after the worker grace expires.
func (app *App) Shutdown(ctx context.Context, drainUntil, workUntil time.Time, closeHTTP func(context.Context) error) error {
	work, cancelWork := context.WithDeadline(ctx, workUntil)
	defer cancelWork()
	if app.isWorker() {
		cutoff, _ := work.Deadline()
		app.store.CloseQueueAdmission(cutoff)
	}
	app.Drain()
	dispatchDone := make(chan error, 1)
	go func() {
		err := app.scheduler.Quiesce(ctx)
		app.stopScans()
		app.managed.StopIRC()
		dispatchDone <- errors.Join(err, app.node.ReleaseLeases(ctx))
	}()

	workersStopped := true
	if app.isWorker() {
		workersStopped = app.store.DrainQueue(work)
		cancelWork()
	}

	drain := time.NewTimer(time.Until(drainUntil))
	defer drain.Stop()
	select {
	case <-drain.C:
	case <-ctx.Done():
	}

	httpErr := closeHTTP(ctx)
	var dispatchErr error
	select {
	case dispatchErr = <-dispatchDone:
	case <-ctx.Done():
		return errors.Join(httpErr, ctx.Err())
	}

	app.stopSetupURL()
	if app.observability != nil {
		app.observability.health.Stop()
	}
	app.plugins.Stop()
	app.tailer.Stop()

	var scheduleErr error
	if dispatchErr == nil && app.scheduler != nil {
		scheduleErr = app.scheduler.DeleteNodeSchedules(ctx)
	}
	jobErr := app.node.CancelPendingJobs(ctx, app.store)
	nodeErr := app.node.StopContext(ctx)
	err := errors.Join(httpErr, dispatchErr, scheduleErr, jobErr, nodeErr)

	if !workersStopped {
		// Give a cooperative worker a short opportunity to return its
		// interrupted attempt even when HTTP and node teardown were fast.
		unwind, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		select {
		case <-app.store.Queue.Stopped():
			workersStopped = true
		case <-unwind.Done():
		}
	}
	if !workersStopped {
		// A worker can still be inside a filesystem call. Process exit releases
		// the handles and SQLite's lock, and the marker forces an integrity
		// check on restart. River recovers any attempts still marked running.
		slog.Warn("Jobs are still unwinding after shutdown grace")
		return err
	}
	if err == nil {
		if checkpointErr := app.store.CheckpointShutdown(ctx); checkpointErr != nil {
			err = fmt.Errorf("checkpoint at shutdown: %w", checkpointErr)
		} else {
			app.integrity.MarkStopped()
		}
	}
	return errors.Join(err, app.Close())
}
