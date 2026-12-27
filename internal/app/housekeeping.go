package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/housekeeping"
	"github.com/gpdl49/bonnyread/internal/lease"
	"github.com/gpdl49/bonnyread/internal/node"
	"github.com/gpdl49/bonnyread/internal/notify"
	"github.com/gpdl49/bonnyread/internal/schedule"
	"github.com/gpdl49/bonnyread/internal/store"
)

func (app *App) setupHousekeeping(retention housekeeping.Retention) (*housekeeping.Service, error) {
	reg := housekeeping.NewRegistry()
	now := app.now
	if now == nil {
		now = time.Now
	}
	db := app.store
	register := func(name string, timeout time.Duration, run func(context.Context) (housekeeping.Result, error)) error {
		return reg.Register(housekeeping.Task{Name: name, Timeout: timeout, Run: run})
	}
	if err := register("platform.job_records", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		n := now()
		deleted, err := store.PruneJobRecords(ctx, db.State.DB, n.Add(-retention.CompletedJobHorizon()), n.Add(-retention.FailedJobHorizon()))
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.notification_delivery", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := notify.PruneAllDeliveries(ctx, db.Catalog, now())
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.resolved_health", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := health.PruneResolved(ctx, db.Catalog, now())
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.change_log", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := store.PruneChangeLog(ctx, db.Catalog, db.State.DB, now(), retention.ChangeLogMinAgeHorizon(), retention.ChangeLogNewestKept())
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.stale_nodes", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := node.PruneStale(ctx, db.State.DB, 24*time.Hour)
		return housekeeping.Result{Deleted: int(deleted)}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.node_schedules", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		var deleted int
		err := db.Transact(ctx, func(tx *store.Tx) (err error) {
			deleted, err = schedule.PruneNodeSchedules(ctx, tx, 24*time.Hour)
			return err
		})
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.expired_leases", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := lease.PruneExpired(ctx, db.State.DB, 24*time.Hour)
		return housekeeping.Result{Deleted: int(deleted)}, err
	}); err != nil {
		return nil, err
	}
	// Staging directories of terminal downloads (05-downloads §10, §11).
	if err := register("downloads.staging", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		return housekeeping.Result{}, app.sweepStaging(ctx)
	}); err != nil {
		return nil, err
	}
	if err := register("profiles.pcd_objects", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		result, err := db.CollectPcdGarbage(ctx)
		return housekeeping.Result{Deleted: result.TreeFiles + result.Blobs}, err
	}); err != nil {
		return nil, err
	}
	if err := register("platform.rate_limit_usage", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		deleted, err := app.rateLimiter().Prune(ctx, time.Time{})
		return housekeeping.Result{Deleted: int(deleted)}, err
	}); err != nil {
		return nil, err
	}
	if err := register(housekeeping.TMDbTermsTask, 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		return housekeeping.TMDbTermsSweep(ctx, db, nil, now())
	}); err != nil {
		return nil, err
	}
	if err := register("import.recycle_bin", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		purged, err := app.purgeRecycleBins(ctx, now())
		return housekeeping.Result{Deleted: purged}, err
	}); err != nil {
		return nil, err
	}
	if err := register("evaluation.history", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		var deleted int
		err := db.Transact(ctx, func(tx *store.Tx) error {
			n, err := pruneEvaluationHistory(ctx, tx, now())
			deleted = n
			return err
		})
		return housekeeping.Result{Deleted: deleted}, err
	}); err != nil {
		return nil, err
	}
	if app.backups != nil {
		directory := app.backups.directory
		if err := register("platform.backup_retention", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
			var deleted int
			for kind, keep := range map[backup.Kind]int{backup.KindScheduled: backup.ScheduledRetention, backup.KindPreMigration: backup.PreMigrationRetention} {
				entries, err := backup.List(directory)
				if err != nil {
					return housekeeping.Result{}, err
				}
				before := len(entries)
				if err := backup.Prune(directory, kind, keep); err != nil {
					return housekeeping.Result{}, err
				}
				after, err := backup.List(directory)
				if err != nil {
					return housekeeping.Result{}, err
				}
				deleted += before - len(after)
			}
			_ = ctx
			return housekeeping.Result{Deleted: deleted}, nil
		}); err != nil {
			return nil, err
		}
	}
	if err := register("platform.sqlite_maintenance", 30*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		return housekeeping.SQLiteMaintenance(ctx, db.State.DB, app.stateDir, now())
	}); err != nil {
		return nil, err
	}
	if err := register("platform.temp_scratch", 2*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		return housekeeping.ScratchCleanup(ctx, app.stateDir, db.State.DB, (backupArgs{}).Kind(), now())
	}); err != nil {
		return nil, err
	}
	if err := app.registerTorrentSeeding(register); err != nil {
		return nil, err
	}
	if err := app.registerClientCleanup(register); err != nil {
		return nil, err
	}
	if err := app.registerDownloadHousekeeping(register); err != nil {
		return nil, err
	}
	service := housekeeping.NewService(db, reg)
	return service, nil
}
