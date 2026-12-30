package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// The metadata refresh planner (MET-070 to MET-077). Every minute the plan
// job creates missing refresh roots, polls the change feeds that are due,
// and enqueues due roots within each source's budget. The refresh job
// re-assembles one root.

const (
	// refreshPollEvery is the least time between two polls of one feed.
	refreshPollEvery = 15 * time.Minute
	// refreshLease frees a claimed root whose job never finished.
	refreshLease = 30 * time.Minute
	// refreshBackfillSpread spreads the first refresh of series that
	// predate the planner over a day.
	refreshBackfillSpread = 24 * time.Hour
)

// refreshBudget is forecast_budget(source, next 5 min) in roots (MET-074).
// TVDB publishes no rate limit; the planner assumes 2 requests per second
// for background work, about three requests per series (the extended record
// and two episode orders), and leaves a quarter for interactive use
// (MET-082): 300 s × 2 / 3 × 0.75 = 150. A source that cools down gets none.
var refreshBudget = map[metadata.SourceID]int{tvdb.SourceID: 150}

// metadataRefreshPlanArgs runs one planner tick.
type metadataRefreshPlanArgs struct{}

func (metadataRefreshPlanArgs) Kind() string { return "metadata_refresh_plan" }

// metadataRefreshArgs refreshes one root. Key is the dedupe key
// metadata:refresh:<root_ref> (MET-074).
type metadataRefreshArgs struct {
	Key  string `json:"key" river:"unique"`
	Root int64  `json:"root"`
}

func (metadataRefreshArgs) Kind() string { return "metadata_refresh" }

func refreshKey(root *ent.MetadataRefresh) string {
	return "metadata:refresh:" + root.RootSource + ":" + root.RootKind + ":" + root.RootID
}

var metadataRefreshSchedule = schedule.Def{
	Key: "system:metadata.refresh_plan", Kind: metadataRefreshPlanArgs{}.Kind(),
	SpecKind: schedule.Interval, Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true,
}

func (app *App) addMetadataRefreshWorkers(workers *river.Workers) {
	river.AddWorker(workers, &metadataRefreshPlanWorker{app: app})
	river.AddWorker(workers, &metadataRefreshWorker{app: app})
}

func (app *App) refreshPlanner() *refresh.Planner {
	feeds := []refresh.Feed{{
		Source: tvdb.SourceID, Feed: app.metadataSources.TVDB(), Kinds: []metadata.EntityKind{metadata.Series, metadata.Episode},
		Namespaces: []string{string(metadata.Series)}, Window: 90 * 24 * time.Hour, WindowError: tvdb.ErrChangeWindow,
	}, {
		Source: tmdb.SourceID, Feed: app.metadataSources.TMDb(), Kinds: []metadata.EntityKind{metadata.Series},
		Namespaces: []string{refresh.TMDbNamespace, string(metadata.Series)}, Window: 14 * 24 * time.Hour,
		WindowError: tmdb.ErrChangeWindow, Spread: true,
	}}
	return &refresh.Planner{Store: app.store, Feeds: feeds, PollEvery: refreshPollEvery, Now: app.clock}
}

func (app *App) tvRefresher() *refresh.TV {
	return &refresh.TV{Store: app.store, Assembler: app.metadataSources.Assembler(), TMDb: app.metadataSources.TMDb(), Now: app.clock}
}

type metadataRefreshPlanWorker struct {
	river.WorkerDefaults[metadataRefreshPlanArgs]
	app *App
}

func (w *metadataRefreshPlanWorker) Work(ctx context.Context, _ *river.Job[metadataRefreshPlanArgs]) error {
	return w.app.planMetadataRefresh(ctx)
}

func (app *App) planMetadataRefresh(ctx context.Context) error {
	now := app.clock().UTC()
	if created, err := metadatarepo.New(app.store).EnsureTVRefreshRoots(ctx, now, refreshBackfillSpread); err != nil {
		return err
	} else if created > 0 {
		slog.InfoContext(ctx, "created metadata refresh roots", "count", created)
	}
	for _, result := range app.refreshPlanner().Poll(ctx) {
		metrics.ObserveMetadataFeedPoll(string(result.Source), result.Outcome)
		if result.Err != nil && refresh.Classify(result.Err) == refresh.OutcomeError {
			slog.WarnContext(ctx, "metadata change feed poll failed", "source", result.Source, "error", result.Err)
		}
	}
	priorities := make([]string, len(refresh.Priorities))
	for i, priority := range refresh.Priorities {
		priorities[i] = string(priority)
	}
	for source, budget := range refreshBudget {
		if gate := app.metadataSources.Gate(source); gate != nil {
			left, _, err := gate.CoolingDown(ctx)
			if err != nil {
				return err
			}
			if left > 0 {
				continue
			}
		}
		_, err := metadatarepo.New(app.store).ClaimRefreshRoots(ctx, string(source), priorities, now, budget, refreshLease,
			func(tx *store.Tx, root *ent.MetadataRefresh) error {
				_, err := app.store.Queue.InsertTx(ctx, tx.SQL, metadataRefreshArgs{Key: refreshKey(root), Root: root.ID},
					&river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()})
				return err
			})
		if err != nil {
			return fmt.Errorf("enqueue %s refreshes: %w", source, err)
		}
	}
	return nil
}

type metadataRefreshWorker struct {
	river.WorkerDefaults[metadataRefreshArgs]
	app *App
}

func (w *metadataRefreshWorker) Timeout(*river.Job[metadataRefreshArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *metadataRefreshWorker) Work(ctx context.Context, job *river.Job[metadataRefreshArgs]) error {
	root, err := w.app.store.Catalog.MetadataRefresh.Get(ctx, job.Args.Root)
	if ent.IsNotFound(err) { // the series was deleted
		return nil
	}
	if err != nil {
		return err
	}
	lane := metadata.LaneRefresh
	if root.Priority == "change" {
		lane = metadata.LaneChange
	}
	_, err = w.app.runRefresh(metadata.WithLane(ctx, lane), root)
	return err
}

// runRefresh refreshes a root and records metrics. Only a failure to record
// the outcome is returned; the refresh's own error is in the result.
func (app *App) runRefresh(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	if root.RootSource != string(tvdb.SourceID) {
		return refresh.Result{}, fmt.Errorf("no refresh worker for source %q", root.RootSource)
	}
	result, err := app.tvRefresher().Refresh(ctx, root)
	metrics.ObserveMetadataRefresh(root.RootSource, string(result.Outcome))
	if result.Err != nil {
		slog.WarnContext(ctx, "metadata refresh failed", "root", refreshKey(root), "outcome", result.Outcome, "error", result.Err)
	}
	return result, err
}

// trackTVSeries records a series just ingested: its TVDB document, its TMDb
// id (tmdbID, or a TMDb lookup by TVDB id when zero), its anime ids and its
// refresh root (MET-077). It is best effort: a failure is logged, and the
// planner's backfill and the first refresh repeat what failed.
func (app *App) trackTVSeries(ctx context.Context, seriesID int64, snapshot tvassemble.Snapshot, tmdbID int64) {
	if err := app.tvRefresher().Track(metadata.WithLane(ctx, metadata.LaneAdd), seriesID, snapshot, tmdbID); err != nil {
		slog.WarnContext(ctx, "could not record metadata for a new series", "series", seriesID, "error", err)
	}
}
