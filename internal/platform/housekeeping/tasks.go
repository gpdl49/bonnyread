package housekeeping

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type RegisterTask func(string, time.Duration, func(context.Context) (Result, error)) error

type TaskHooks struct {
	NotificationDelivery func(context.Context) (Result, error)
	ResolvedHealth       func(context.Context) (Result, error)
	StaleNodes           func(context.Context) (Result, error)
	NodeSchedules        func(context.Context) (Result, error)
	BeforeMaintenance    func(RegisterTask) error
	AfterMaintenance     func(RegisterTask) error
}

func RegisterTasks(register RegisterTask, db *store.Store, retention Retention, stateDir, backupKind string, now func() time.Time, hooks TaskHooks) error {
	if err := register("platform.job_records", 10*time.Minute, func(ctx context.Context) (Result, error) {
		n := now()
		deleted, err := store.PruneJobRecords(ctx, db.State.DB, n.Add(-retention.CompletedJobHorizon()), n.Add(-retention.FailedJobHorizon()))
		return Result{Deleted: deleted}, err
	}); err != nil {
		return err
	}
	if err := register("platform.notification_delivery", 5*time.Minute, hooks.NotificationDelivery); err != nil {
		return err
	}
	if err := register("platform.resolved_health", time.Minute, hooks.ResolvedHealth); err != nil {
		return err
	}
	if err := register("platform.change_log", 5*time.Minute, func(ctx context.Context) (Result, error) {
		deleted, err := store.PruneChangeLog(ctx, db.Catalog, db.State.DB, now(), retention.ChangeLogMinAgeHorizon(), retention.ChangeLogNewestKept())
		return Result{Deleted: deleted}, err
	}); err != nil {
		return err
	}
	if err := register("platform.stale_nodes", time.Minute, hooks.StaleNodes); err != nil {
		return err
	}
	if err := register("platform.node_schedules", time.Minute, hooks.NodeSchedules); err != nil {
		return err
	}
	if err := register("platform.expired_leases", time.Minute, func(ctx context.Context) (Result, error) {
		deleted, err := lease.PruneExpired(ctx, db.State.DB, 24*time.Hour)
		return Result{Deleted: int(deleted)}, err
	}); err != nil {
		return err
	}
	if err := hooks.BeforeMaintenance(register); err != nil {
		return err
	}
	if err := register("platform.sqlite_maintenance", 30*time.Minute, func(ctx context.Context) (Result, error) {
		return SQLiteMaintenance(ctx, db.State.DB, stateDir, now())
	}); err != nil {
		return err
	}
	if err := register("platform.temp_scratch", 2*time.Minute, func(ctx context.Context) (Result, error) {
		return ScratchCleanup(ctx, stateDir, db.State.DB, backupKind, now())
	}); err != nil {
		return err
	}
	return hooks.AfterMaintenance(register)
}
