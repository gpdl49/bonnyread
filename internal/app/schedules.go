package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Schedule keys of the platform scheduler (PLT-046).
const (
	housekeepingScheduleKey = "system:housekeeping"
	// retiredAutomaticScheduleKey was the 15-minute automatic movie search.
	retiredAutomaticScheduleKey = "system:indexer.automatic"
	rssJitterPct                = 20
)

func rssScheduleKey(indexerID string) string { return "rss:indexer:" + indexerID }

// ircRSSMultiplier stretches an indexer's RSS interval while its IRC facet is
// ok, because announces already deliver new releases (ACQ-095, OPN-004).
const ircRSSMultiplier = 4

func rssSchedule(row *ent.Indexer, ircOK bool) schedule.Def {
	minutes := row.RssIntervalMinutes
	if ircOK {
		minutes *= ircRSSMultiplier
	}
	return schedule.Def{
		Key: rssScheduleKey(row.ID), Kind: indexerRSSArgs{}.Kind(), Args: indexerRSSArgs{ID: row.ID},
		SpecKind: schedule.Interval, Spec: fmt.Sprintf("%dm", minutes), JitterPct: rssJitterPct,
		Overlap: schedule.Skip, OwnerType: "indexer", OwnerID: row.ID,
	}
}

// newScheduler registers the job kinds this build schedules, with their
// bounds (PLT-053).
func newScheduler(db *store.Store, nodeID string) *schedule.Scheduler {
	s := &schedule.Scheduler{Store: db, Node: nodeID, NodeQueue: node.NodeQueue}
	for _, kind := range scheduledJobKinds() {
		if err := s.RegisterKind(kind); err != nil {
			panic(err)
		}
	}
	return s
}

func scheduledJobKinds() []schedule.Kind {
	return []schedule.Kind{
		{Name: indexerRSSArgs{}.Kind(), MinInterval: 10 * time.Minute},
		{Name: housekeeping.ParentKind, Priority: schedule.PriorityBackground},
		{Name: notify.AlertsKind, Queue: notify.Queue, UniqueOpts: notify.AlertsUnique()},
		{Name: health.RunKind, UniqueOpts: health.RunUnique()},
		{Name: indexerDispatchArgs{}.Kind(), UniqueOpts: indexerPendingUnique()},
		{Name: indexerAutomaticArgs{}.Kind(), UniqueOpts: indexerPendingUnique()},
		kindOf(tvImportRecoveryArgs{}),
		kindOf(backupArgs{}),
		kindOf(scanArgs{}),
		{Name: auditPruneArgs{}.Kind(), Priority: schedule.PriorityBackground},
		{Name: loginThrottlePruneArgs{}.Kind(), Priority: schedule.PriorityBackground},
		{Name: pcdScheduleArgs{}.Kind(), UniqueOpts: pcdSyncUnique()},
		{Name: pcdDefaultsArgs{}.Kind(), UniqueOpts: pcdSyncUnique()},
		{Name: definitionsUpdateArgs{}.Kind(), Priority: schedule.PriorityBackground, UniqueOpts: indexerPendingUnique()},
		kindOf(importListSyncArgs{}),
		{Name: definitionsFollowArgs{}.Kind(), Priority: schedule.PriorityBackground},
		{Name: mappingUpdateArgs{}.Kind(), Priority: schedule.PriorityBackground, UniqueOpts: indexerPendingUnique()},
		{Name: mappingsFollowArgs{}.Kind(), Priority: schedule.PriorityBackground},
		{Name: backlogRuleArgs{}.Kind(), MinInterval: time.Minute, UniqueOpts: indexerPendingUnique()},
		{Name: searchQueueDispatchArgs{}.Kind(), UniqueOpts: indexerPendingUnique()},
		{Name: downloadClientPollArgs{}.Kind(), Priority: schedule.PriorityHigh, MinInterval: time.Second},
		{Name: metadataRefreshPlanArgs{}.Kind(), Priority: schedule.PriorityBackground},
		{Name: downloadOrphanArgs{}.Kind(), Priority: schedule.PriorityBackground, UniqueOpts: indexerPendingUnique()},
	}
}

func scheduledJob(args river.JobArgs) registry.JobOptions {
	return scheduledOptions(args.Kind())
}

func scheduledOptions(name string) registry.JobOptions {
	for _, kind := range scheduledJobKinds() {
		if kind.Name == name {
			return registry.JobOptions{Schedule: &kind}
		}
	}
	return registry.JobOptions{Schedule: &schedule.Kind{}}
}

// kindOf takes a kind's queue, attempts and uniqueness from its args'
// InsertOpts.
func kindOf(args river.JobArgs) schedule.Kind {
	kind := schedule.Kind{Name: args.Kind()}
	if withOpts, ok := args.(river.JobArgsWithInsertOpts); ok {
		opts := withOpts.InsertOpts()
		kind.Queue, kind.MaxAttempts, kind.UniqueOpts = opts.Queue, opts.MaxAttempts, opts.UniqueOpts
	}
	return kind
}

// systemSchedules are the platform's fixed periodic jobs (PLT-046). Those
// marked RunOnStart also run at every boot, as their River periodic jobs
// did.
func (app *App) systemSchedules() []schedule.Def {
	if app.registrar != nil {
		return app.registrar.Schedules()
	}
	return app.systemScheduleDefaults(app.profileDefaults)
}

func (app *App) systemScheduleDefaults(profileDefaults bool) []schedule.Def {
	interval := func(key, kind string, args any, every time.Duration, onStart bool) schedule.Def {
		return schedule.Def{Key: key, Kind: kind, Args: args, SpecKind: schedule.Interval,
			Spec: every.String(), Overlap: schedule.Skip, RunOnStart: onStart}
	}
	defs := []schedule.Def{
		{Key: housekeepingScheduleKey, Kind: housekeeping.ParentKind,
			SpecKind: schedule.Cron, Spec: "15 4 * * *", TZ: "UTC", Overlap: schedule.Skip},
		interval("system:notify.alerts", notify.AlertsKind, nil, time.Minute, true),
		interval("system:indexer.dispatch", indexerDispatchArgs{}.Kind(), nil, time.Minute, true),
		interval("system:tv.import_recovery", tvImportRecoveryArgs{}.Kind(), nil, time.Minute, true),
		interval("system:library.scan", scanArgs{}.Kind(),
			scanArgs{Mode: scanModeSchedule, Trigger: scanTriggerSchedule}, scanScheduleInterval, false),
		{Key: "system:audit.prune", Kind: auditPruneArgs{}.Kind(),
			SpecKind: schedule.Cron, Spec: "30 3 * * *", TZ: "UTC", Overlap: schedule.Skip},
		interval("system:login_throttle.prune", loginThrottlePruneArgs{}.Kind(), nil, time.Hour, false),
		interval("system:pcd.schedule", pcdScheduleArgs{}.Kind(), nil, time.Minute, true),
		interval(searchQueueDispatchKey, searchQueueDispatchArgs{}.Kind(), nil, time.Minute, true),
		interval("system:import_lists.sync", importListSyncArgs{}.Kind(), nil, importListSyncInterval, false),
		ircFeedSchedule(),
		definitionsFollowSchedule,
		mappingsFollowSchedule,
		metadataRefreshSchedule,
		interval("system:downloads.orphans", downloadOrphanArgs{}.Kind(), nil, downloadOrphanInterval, false),
	}
	// Seeding the default profile databases is idempotent; the daily run
	// only matters when a first boot's seed failed (PRF-014).
	seed := interval("system:pcd.defaults", pcdDefaultsArgs{}.Kind(), nil, 24*time.Hour, true)
	seed.Disabled = !profileDefaults
	defs = append(defs, seed)
	if app.backups != nil {
		// PostgreSQL physical backups are operator-managed.
		def := backupScheduleDef(app.backups.interval)
		def.Disabled = app.store.IsPostgres()
		defs = append(defs, def)
	}
	return defs
}

// backupScheduleDef runs scheduled backups on the UTC cadence boundaries
// that name their archives (backup.BackupSlot, aligned to Monday 00:00
// UTC). Cadences cron can express keep that alignment; others run every
// interval from boot.
func backupScheduleDef(every time.Duration) schedule.Def {
	def := schedule.Def{Key: "system:backup", Kind: backupArgs{}.Kind(), Args: backupArgs{Action: "scheduled"},
		SpecKind: schedule.Cron, TZ: "UTC", Overlap: schedule.Skip, RunOnStart: true}
	const day = 24 * time.Hour
	switch {
	case every == 7*day:
		def.Spec = "0 0 * * 1"
	case every == day:
		def.Spec = "0 0 * * *"
	case every < day && day%every == 0 && every%time.Hour == 0:
		def.Spec = fmt.Sprintf("0 */%d * * *", every/time.Hour)
	case every < time.Hour && time.Hour%every == 0 && every%time.Minute == 0:
		def.Spec = fmt.Sprintf("*/%d * * * *", every/time.Minute)
	default:
		def.SpecKind, def.Spec = schedule.Interval, every.String()
	}
	return def
}

// healthSchedules runs each health check at its interval, and at boot.
func (app *App) healthSchedules(ctx context.Context) error {
	var checks []health.CheckSchedule
	if app.observability != nil {
		checks = app.observability.health.Schedules()
	}
	keep := make([]string, 0, len(checks))
	for _, check := range checks {
		key := "health:" + check.CheckID
		keep = append(keep, key)
		if err := app.schedules().EnsureSystem(ctx, schedule.Def{Key: key, Kind: health.RunKind,
			Args: health.RunArgs{CheckID: check.CheckID}, SpecKind: schedule.Interval, Spec: check.Interval.String(),
			Overlap: schedule.Skip, RunOnStart: true}); err != nil {
			return fmt.Errorf("health schedule %s: %w", check.CheckID, err)
		}
	}
	return app.schedules().PruneSystem(ctx, "health:", keep)
}

// schedules returns the node's scheduler. Tests that build an App by hand
// get one bound to the default node.
func (app *App) schedules() *schedule.Scheduler {
	app.schedulerOnce.Do(func() {
		if app.scheduler == nil {
			id := "local"
			if app.node != nil {
				id = app.node.ID
			}
			app.scheduler = newScheduler(app.store, id)
		}
	})
	return app.scheduler
}

// setupSchedules upserts the system schedules and each indexer's RSS
// schedule (PLT-046).
func (app *App) setupSchedules(ctx context.Context) error {
	s := app.schedules()
	for _, def := range app.systemSchedules() {
		if err := s.EnsureSystem(ctx, def); err != nil {
			return fmt.Errorf("schedule %s: %w", def.Key, err)
		}
	}
	if err := app.registrar.ReconcileBootSchedules(ctx); err != nil {
		return err
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		return app.registrar.ReconcileSchedules(ctx, tx)
	})
}

func (app *App) reconcileBacklogSchedules(ctx context.Context, tx *store.Tx) error {
	// The backlog rules replace the 15-minute automatic movie search
	// (DLD-113); its schedule is removed and each enabled rule has one.
	if err := app.schedules().Delete(ctx, tx, retiredAutomaticScheduleKey); err != nil {
		return err
	}
	rules, err := tx.Catalog.BacklogRule.Query().All(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if err := app.backlogRuleChanged(ctx, tx, rule); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) reconcileRSSSchedules(ctx context.Context, tx *store.Tx) error {
	rows, err := tx.Catalog.Indexer.Query().All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := app.syncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}

// startScheduler runs the scheduler loop on a worker node (PLT-047).
func (app *App) startScheduler(ctx context.Context) {
	if app.schedulerStop != nil {
		return
	}
	ctx, app.schedulerStop = context.WithCancel(context.WithoutCancel(ctx))
	app.schedulerDone = make(chan struct{})
	go func() {
		defer close(app.schedulerDone)
		app.schedules().Run(ctx)
	}()
}

// stopScheduler stops the loop and removes this node's per-node schedules
// on a clean shutdown (PLT-026 step 5, PLT-054).
func (app *App) stopScheduler(ctx context.Context, clean bool) {
	if app.schedulerStop == nil {
		return
	}
	app.schedulerStop()
	<-app.schedulerDone
	app.schedulerStop, app.schedulerDone = nil, nil
	if !clean {
		return
	}
	if err := app.schedules().DeleteNodeSchedules(ctx); err != nil {
		slog.Warn("Could not delete per-node schedules", "error", err)
	}
}
