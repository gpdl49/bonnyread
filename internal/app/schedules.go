package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/housekeeping"
	"github.com/gpdl49/bonnyread/internal/node"
	"github.com/gpdl49/bonnyread/internal/schedule"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
)

// Schedule keys of the platform scheduler (PLT-046).
const (
	housekeepingScheduleKey = "system:housekeeping"
	rssJitterPct            = 20
)

func rssScheduleKey(indexerID string) string { return "rss:indexer:" + indexerID }

func rssSchedule(row *ent.Indexer) schedule.Def {
	return schedule.Def{
		Key: rssScheduleKey(row.ID), Kind: indexerRSSArgs{}.Kind(), Args: indexerRSSArgs{ID: row.ID},
		SpecKind: schedule.Interval, Spec: fmt.Sprintf("%dm", row.RssIntervalMinutes), JitterPct: rssJitterPct,
		Overlap: schedule.Skip, OwnerType: "indexer", OwnerID: row.ID,
	}
}

// newScheduler registers the job kinds this build schedules, with their
// bounds (PLT-053).
func newScheduler(db *store.Store, nodeID string) *schedule.Scheduler {
	s := &schedule.Scheduler{Store: db, Node: nodeID, NodeQueue: node.NodeQueue}
	for _, kind := range []schedule.Kind{
		{Name: indexerRSSArgs{}.Kind(), MinInterval: 10 * time.Minute},
		{Name: housekeeping.ParentKind, Priority: schedule.PriorityBackground},
	} {
		if err := s.RegisterKind(kind); err != nil {
			panic(err)
		}
	}
	return s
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

// setupSchedules upserts the system schedules and moves indexer RSS polls
// from the legacy indexer_schedules table onto the scheduler (PLT-046).
func (app *App) setupSchedules(ctx context.Context) error {
	s := app.schedules()
	if err := s.EnsureSystem(ctx, schedule.Def{
		Key: housekeepingScheduleKey, Kind: housekeeping.ParentKind,
		SpecKind: schedule.Cron, Spec: "15 4 * * *", TZ: "UTC", Overlap: schedule.Skip,
	}); err != nil {
		return err
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.Indexer.Query().WithSchedule().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			legacy := row.Edges.Schedule
			_, err := tx.Catalog.Schedule.Get(ctx, rssScheduleKey(row.ID))
			fresh := ent.IsNotFound(err)
			if err != nil && !fresh {
				return err
			}
			if err := app.syncIndexerSchedule(ctx, tx, row); err != nil {
				return err
			}
			if fresh && legacy != nil && row.EnableRss {
				// Keep the poll phase the indexer already had.
				if err := tx.Catalog.Schedule.UpdateOneID(rssScheduleKey(row.ID)).
					SetNextRunAtMs(legacy.NextAt.UnixMilli()).Exec(ctx); err != nil {
					return err
				}
			}
		}
		return nil
	})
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
