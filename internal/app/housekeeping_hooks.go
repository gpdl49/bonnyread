package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	housekeepingmodule "github.com/gpdl49/bonnyread/internal/platform/housekeeping/module"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (app *App) housekeepingHooks(now func() time.Time) housekeeping.TaskHooks {
	return housekeeping.TaskHooks{
		NotificationDelivery: func(ctx context.Context) (housekeeping.Result, error) {
			deleted, err := notify.PruneAllDeliveries(ctx, app.store.Catalog, now())
			return housekeeping.Result{Deleted: deleted}, err
		},
		ResolvedHealth: func(ctx context.Context) (housekeeping.Result, error) {
			deleted, err := health.PruneResolved(ctx, app.store.Catalog, now())
			return housekeeping.Result{Deleted: deleted}, err
		},
		StaleNodes: func(ctx context.Context) (housekeeping.Result, error) {
			deleted, err := node.PruneStale(ctx, app.store.State.DB, 24*time.Hour)
			return housekeeping.Result{Deleted: int(deleted)}, err
		},
		NodeSchedules: func(ctx context.Context) (housekeeping.Result, error) {
			var deleted int
			err := app.store.Transact(ctx, func(tx *store.Tx) (err error) {
				deleted, err = schedule.PruneNodeSchedules(ctx, tx, 24*time.Hour)
				return err
			})
			return housekeeping.Result{Deleted: deleted}, err
		},

		BeforeMaintenance: func(register housekeeping.RegisterTask) error {
			db := app.store
			// Staging directories of terminal downloads (05-downloads §10, §11).
			if err := register("downloads.staging", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
				return housekeeping.Result{}, app.sweepStaging(ctx)
			}); err != nil {
				return err
			}
			if err := register("profiles.pcd_objects", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
				result, err := app.pcdRepository().CollectPcdGarbage(ctx)
				return housekeeping.Result{Deleted: result.TreeFiles + result.Blobs}, err
			}); err != nil {
				return err
			}
			if err := register("platform.rate_limit_usage", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
				deleted, err := app.managed.RateLimiter().Prune(ctx, time.Time{})
				return housekeeping.Result{Deleted: int(deleted)}, err
			}); err != nil {
				return err
			}
			task := tmdb.TMDbTermsTask(db, nil, now)
			if err := register(task.Name, task.Timeout, task.Run); err != nil {
				return err
			}
			if err := register("import.recycle_bin", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
				purged, err := app.purgeRecycleBins(ctx, now())
				return housekeeping.Result{Deleted: purged}, err
			}); err != nil {
				return err
			}
			if err := register("evaluation.history", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
				var deleted int
				err := db.Transact(ctx, func(tx *store.Tx) error {
					n, err := evaluation.PruneEvaluationHistory(ctx, tx, now())
					deleted = n
					return err
				})
				return housekeeping.Result{Deleted: deleted}, err
			}); err != nil {
				return err
			}
			if app.backups != nil {
				task := app.backups.RetentionTask()
				return register(task.Name, task.Timeout, task.Run)
			}
			return nil
		},
		AfterMaintenance: func(register housekeeping.RegisterTask) error {
			if err := app.registerTorrentSeeding(register); err != nil {
				return err
			}
			if err := app.registerClientCleanup(register); err != nil {
				return err
			}
			if err := app.registerDownloadHousekeeping(register); err != nil {
				return err
			}
			return nil
		},
	}
}

func (app *App) housekeepingModule() housekeepingmodule.Module {
	now := time.Now
	if app.credentials != nil {
		now = app.credentials.Clock()
	}
	return housekeepingmodule.Module{Service: app.housekeeping, Store: app.store, StateDir: app.stateDir, BackupKind: (backupservice.Args{}).Kind(), Now: now, Hooks: app.housekeepingHooks(now)}
}
