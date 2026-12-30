package managed

import (
	"github.com/gpdl49/bonnyread/internal/platform/registry"

	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
)

// definitionsUpdateArgs runs the update job of one feed (ACQ-044, ACQ-045).
type DefinitionsUpdateArgs struct {
	Feed string `json:"feed" river:"unique"`
}

func (DefinitionsUpdateArgs) Kind() string { return "definitions_update" }

type definitionsUpdateWorker struct {
	river.WorkerDefaults[DefinitionsUpdateArgs]
	app *Service
}

func (w *definitionsUpdateWorker) Timeout(*river.Job[DefinitionsUpdateArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *definitionsUpdateWorker) Work(ctx context.Context, job *river.Job[DefinitionsUpdateArgs]) error {
	_, err := w.app.definitionUpdater().Update(ctx, job.Args.Feed)
	if errors.Is(err, definitions.ErrFeedNotFound) || errors.Is(err, definitions.ErrFeedDisabled) ||
		errors.Is(err, definitions.ErrVersion) {
		// Nothing to retry: a deleted, disabled or re-pinned feed is picked up
		// by the job its own change queued.
		return nil
	}
	return err
}

// The GitHub origins are replaced by tests.
var (
	definitionArchiveOrigin = feed.DefaultOrigin
	definitionAPIOrigin     = feed.DefaultAPIOrigin
)

func (app *Service) definitionUpdater() *definitions.Updater {
	return &definitions.Updater{
		Store: app.store, Origin: definitionArchiveOrigin, APIOrigin: definitionAPIOrigin,
		Client: func(ctx context.Context) (*httpx.Client, error) {
			return app.definitionClient(ctx, "codeload.github.com", definitionArchiveOrigin != feed.DefaultOrigin, feed.MaxArchiveSize+1)
		},
		APIClient: func(ctx context.Context) (*httpx.Client, error) {
			return app.definitionClient(ctx, "api.github.com", definitionAPIOrigin != feed.DefaultAPIOrigin, feed.MaxAPIBytes)
		},
		Kinds: map[string]definitions.Kind{"irc": ircFeedKind},
	}
}

// definitionsFollowArgs queues the update of every enabled feed that is due
// (ACQ-044). The hourly system schedule selects feeds not checked for a day,
// so a fresh install fetches within the hour and a missed run catches up.
type DefinitionsFollowArgs struct{}

func (DefinitionsFollowArgs) Kind() string { return "definitions_follow" }

// definitionsCheckInterval is a day, less the hourly tick's slack.
const definitionsCheckInterval = 24*time.Hour - 30*time.Minute

type definitionsFollowWorker struct {
	river.WorkerDefaults[DefinitionsFollowArgs]
	app *Service
}

func (w *definitionsFollowWorker) Work(ctx context.Context, _ *river.Job[DefinitionsFollowArgs]) error {
	return w.app.store.Transact(ctx, func(tx *store.Tx) error {
		ids, err := tx.Catalog.DefinitionFeed.Query().Where(
			definitionfeed.EnabledEQ(true), definitionfeed.KindEQ(definitionfeed.KindCardigann),
			definitionfeed.Or(definitionfeed.LastCheckedIsNil(), definitionfeed.LastCheckedLT(time.Now().UTC().Add(-definitionsCheckInterval))),
		).IDs(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := w.app.store.Queue.InsertTx(ctx, tx.SQL, DefinitionsUpdateArgs{Feed: id},
				&river.InsertOpts{UniqueOpts: IndexerPendingUnique()}); err != nil {
				return err
			}
		}
		return nil
	})
}

// definitionsFollowSchedule is the system schedule of the follow check
// (PLT-046).
var DefinitionsFollowSchedule = schedule.Def{
	Key: "system:definitions_follow", Kind: DefinitionsFollowArgs{}.Kind(),
	SpecKind: schedule.Cron, Spec: "20 * * * *", TZ: "UTC", Overlap: schedule.Skip,
}

// definitionClient goes through the shared egress: the default proxy when
// one is configured, else a direct client restricted to public addresses.
func (app *Service) definitionClient(ctx context.Context, host string, stubbed bool, maxBytes int64) (*httpx.Client, error) {
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, settings.Feeds(), nil)
	if err != nil {
		return nil, err
	}
	class := httpx.Untrusted
	if proxy != nil || stubbed {
		class = httpx.AdminConfigured
	}
	return httpx.New(httpx.Policy{
		Purpose: "definitions", Host: host, Class: class, Proxy: proxy,
		Timeout: 2 * time.Minute, MaxResponseBytes: maxBytes, DisableRetries: false,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
}

func definitionFeedResource(ctx context.Context, catalog *ent.Client, row *ent.DefinitionFeed) (DefinitionFeed, error) {
	result := DefinitionFeed{Row: row}
	if row.ActiveSetID != nil {
		set, err := catalog.DefinitionSet.Get(ctx, *row.ActiveSetID)
		if err != nil {
			return result, err
		}
		result.ActiveSet = set
	}
	return result, nil
}

func (app *Service) ListDefinitionFeeds(ctx context.Context) ([]DefinitionFeed, error) {
	rows, err := app.store.Catalog.DefinitionFeed.Query().Order(ent.Asc(definitionfeed.FieldPrecedence), ent.Asc(definitionfeed.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DefinitionFeed, 0, len(rows))
	for _, row := range rows {
		item, err := definitionFeedResource(ctx, app.store.Catalog, row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (app *Service) UpdateDefinitionFeedPin(ctx context.Context, id, tag string, input definitions.Pin) (out DefinitionFeed, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, id)
		if err != nil {
			return notFound(err, "Definition feed not found.")
		}
		if tag != versionTag(row.Version) {
			return problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
		}
		saved, err := definitions.SetPin(ctx, tx.Catalog, id, row.Version, definitions.Pin{Commit: input.Commit, Tree: input.Tree})
		switch {
		case errors.Is(err, definitions.ErrPin):
			return problem(422, "validation_failed", "Enter a full commit and tree ID.")
		case errors.Is(err, definitions.ErrVersion):
			return problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
		case err != nil:
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, DefinitionsUpdateArgs{Feed: id}, nil); err != nil {
			return err
		}
		if out, err = definitionFeedResource(ctx, tx.Catalog, saved); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "definition_feed.pinned", Outcome: auditevent.OutcomeOk,
			TargetType: "definition_feed", TargetID: id})
	})
	return out, err
}

// UpdateDefinitionFeed enables or disables a feed and switches following.
func (app *Service) UpdateDefinitionFeed(ctx context.Context, id, tag string, input DefinitionFeedOptions) (out DefinitionFeed, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, id)
		if err != nil {
			return notFound(err, "Definition feed not found.")
		}
		if tag != versionTag(row.Version) {
			return problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
		}
		saved, err := definitions.SetOptions(ctx, tx.Catalog, id, row.Version, input.Enabled, input.Follow)
		switch {
		case errors.Is(err, definitions.ErrPin):
			return problem(422, "validation_failed", "Pin a commit instead; this feed has none to stay on.")
		case errors.Is(err, definitions.ErrVersion):
			return problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
		case err != nil:
			return err
		}
		if saved.Enabled {
			if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, DefinitionsUpdateArgs{Feed: id}, nil); err != nil {
				return err
			}
		}
		// Enabling or disabling a feed changes which bodies indexers resolve.
		if err := tx.Publish(ctx, "health", "indexer.changed", map[string]string{"id": "", "action": "definition_feed"}); err != nil {
			return err
		}
		if out, err = definitionFeedResource(ctx, tx.Catalog, saved); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "definition_feed.updated", Outcome: auditevent.OutcomeOk,
			TargetType: "definition_feed", TargetID: id})
	})
	return out, err
}

func (app *Service) RefreshDefinitionFeed(ctx context.Context, id string) (out DefinitionFeed, err error) {
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, id)
		if err != nil {
			return notFound(err, "Definition feed not found.")
		}
		if !row.Enabled {
			return problem(409, "conflict", "Enable the definition feed before refreshing it.")
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, DefinitionsUpdateArgs{Feed: id},
			&river.InsertOpts{UniqueOpts: IndexerPendingUnique()}); err != nil {
			return err
		}
		out, err = definitionFeedResource(ctx, tx.Catalog, row)
		return err
	})
	return out, err
}

type DefinitionFeed struct {
	Row       *ent.DefinitionFeed
	ActiveSet *ent.DefinitionSet
}

type DefinitionFeedOptions struct {
	Enabled, Follow *bool
}

func (app *Service) DefinitionUpdateWorker() river.Worker[DefinitionsUpdateArgs] {
	return &definitionsUpdateWorker{app: app}
}

func (app *Service) DefinitionFollowWorker() river.Worker[DefinitionsFollowArgs] {
	return &definitionsFollowWorker{app: app}
}

type DefinitionModule struct{ service *Service }

func (app *Service) DefinitionModule() DefinitionModule { return DefinitionModule{service: app} }
func (DefinitionModule) Name() string                   { return "definition feeds" }

func (m DefinitionModule) Register(r *registry.Registrar) error {
	update, follow := DefinitionUpdateKind(), DefinitionFollowKind()
	return errors.Join(
		registry.Job(r, m.service.DefinitionUpdateWorker(), registry.JobOptions{Schedule: &update}),
		registry.Job(r, m.service.DefinitionFollowWorker(), registry.JobOptions{Schedule: &follow}),
	)
}

func DefinitionUpdateKind() schedule.Kind {
	return schedule.Kind{Name: DefinitionsUpdateArgs{}.Kind(), Priority: schedule.PriorityBackground, UniqueOpts: IndexerPendingUnique()}
}

func DefinitionFollowKind() schedule.Kind {
	return schedule.Kind{Name: DefinitionsFollowArgs{}.Kind(), Priority: schedule.PriorityBackground}
}

func SetDefinitionArchiveOriginForTest(origin string) func() {
	previous := definitionArchiveOrigin
	definitionArchiveOrigin = origin
	return func() { definitionArchiveOrigin = previous }
}
