package refresh

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/cooldown"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/registry"

	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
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

// Args refreshes one root. Key is the dedupe key
// metadata:refresh:<root_ref> (MET-074).
type Args struct {
	Key  string `json:"key" river:"unique"`
	Root int64  `json:"root"`
}

func (Args) Kind() string { return "metadata_refresh" }

func refreshKey(root *ent.MetadataRefresh) string {
	return "metadata:refresh:" + root.RootSource + ":" + root.RootKind + ":" + root.RootID
}

var PlanSchedule = schedule.Def{
	Key: "system:metadata.refresh_plan", Kind: metadataRefreshPlanArgs{}.Kind(),
	SpecKind: schedule.Interval, Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true,
}

// ApplyRoot applies a kind-specific refresh through the application's catalogue adapter.
type ApplyRoot func(context.Context, *ent.MetadataRefresh) (Result, error)

type Jobs struct {
	db    *store.Store
	tvdb  metadata.ChangeFeed
	tmdb  metadata.ChangeFeed
	gate  func(metadata.SourceID) *cooldown.Gate
	now   func() time.Time
	apply ApplyRoot
}

func NewJobs(db *store.Store, tvdb, tmdb metadata.ChangeFeed, gate func(metadata.SourceID) *cooldown.Gate, now func() time.Time, apply ApplyRoot) *Jobs {
	return &Jobs{db: db, tvdb: tvdb, tmdb: tmdb, gate: gate, now: now, apply: apply}
}

func PlanKind() schedule.Kind {
	return schedule.Kind{Name: (metadataRefreshPlanArgs{}).Kind(), Priority: schedule.PriorityBackground}
}

func (jobs *Jobs) RegisterJobs(r *registry.Registrar) error {
	kind := PlanKind()
	return errors.Join(
		registry.Job(r, &metadataRefreshPlanWorker{jobs: jobs}, registry.JobOptions{Schedule: &kind}),
		registry.Job(r, &metadataRefreshWorker{jobs: jobs}, registry.JobOptions{}),
	)
}

func (jobs *Jobs) planner() *Planner {
	feeds := []Feed{{
		Source: tvdb.SourceID, Feed: jobs.tvdb, Kinds: []metadata.EntityKind{metadata.Series, metadata.Episode},
		Namespaces: []string{string(metadata.Series)}, Window: 90 * 24 * time.Hour, WindowError: tvdb.ErrChangeWindow,
	}, {
		Source: tmdb.SourceID, Feed: jobs.tmdb, Kinds: []metadata.EntityKind{metadata.Series},
		Namespaces: []string{TMDbNamespace, string(metadata.Series)}, Window: 14 * 24 * time.Hour,
		WindowError: tmdb.ErrChangeWindow, Spread: true,
	}}
	return &Planner{Store: jobs.db, Feeds: feeds, PollEvery: refreshPollEvery, Now: jobs.now}
}

type metadataRefreshPlanWorker struct {
	river.WorkerDefaults[metadataRefreshPlanArgs]
	jobs *Jobs
}

func (w *metadataRefreshPlanWorker) Work(ctx context.Context, _ *river.Job[metadataRefreshPlanArgs]) error {
	return w.jobs.Plan(ctx)
}

func (jobs *Jobs) Plan(ctx context.Context) error {
	now := jobs.now().UTC()
	if created, err := metadatarepo.New(jobs.db).EnsureTVRefreshRoots(ctx, now, refreshBackfillSpread); err != nil {
		return err
	} else if created > 0 {
		slog.InfoContext(ctx, "created metadata refresh roots", "count", created)
	}
	for _, result := range jobs.planner().Poll(ctx) {
		metrics.ObserveMetadataFeedPoll(string(result.Source), result.Outcome)
		if result.Err != nil && Classify(result.Err) == OutcomeError {
			slog.WarnContext(ctx, "metadata change feed poll failed", "source", result.Source, "error", result.Err)
		}
	}
	priorities := make([]string, len(Priorities))
	for i, priority := range Priorities {
		priorities[i] = string(priority)
	}
	for source, budget := range refreshBudget {
		if gate := jobs.gate(source); gate != nil {
			left, _, err := gate.CoolingDown(ctx)
			if err != nil {
				return err
			}
			if left > 0 {
				continue
			}
		}
		_, err := metadatarepo.New(jobs.db).ClaimRefreshRoots(ctx, string(source), priorities, now, budget, refreshLease,
			func(tx *store.Tx, root *ent.MetadataRefresh) error {
				_, err := jobs.db.Queue.InsertTx(ctx, tx.SQL, Args{Key: refreshKey(root), Root: root.ID},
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
	river.WorkerDefaults[Args]
	jobs *Jobs
}

func (w *metadataRefreshWorker) Timeout(*river.Job[Args]) time.Duration {
	return 10 * time.Minute
}

func (w *metadataRefreshWorker) Work(ctx context.Context, job *river.Job[Args]) error {
	root, err := w.jobs.db.Catalog.MetadataRefresh.Get(ctx, job.Args.Root)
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
	_, err = w.jobs.Run(metadata.WithLane(ctx, lane), root)
	return err
}

// Run refreshes a root and records metrics. Only a failure to record
// the outcome is returned; the refresh's own error is in the result.
func (jobs *Jobs) Run(ctx context.Context, root *ent.MetadataRefresh) (Result, error) {
	if root.RootSource != string(tvdb.SourceID) {
		return Result{}, fmt.Errorf("no refresh worker for source %q", root.RootSource)
	}
	result, err := jobs.apply(ctx, root)
	metrics.ObserveMetadataRefresh(root.RootSource, string(result.Outcome))
	if result.Err != nil {
		slog.WarnContext(ctx, "metadata refresh failed", "root", refreshKey(root), "outcome", result.Outcome, "error", result.Err)
	}
	return result, err
}

// NewModule binds the mapping and refresh workers in their runtime order.
func NewModule(datasets *mappings.Service, refresh *Jobs) *Module {
	return &Module{mappings: datasets, refresh: refresh}
}

type Module struct {
	mappings *mappings.Service
	refresh  *Jobs
}

func (Module) Name() string { return "metadata" }

func (module Module) Register(r *registry.Registrar) error {
	return errors.Join(module.mappings.RegisterJobs(r), module.refresh.RegisterJobs(r))
}
