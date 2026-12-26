package app

import (
	"context"
	"errors"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"github.com/gpdl49/bonnyread/internal/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionfeed"
)

var _ httpapi.DefinitionFeedBackend = (*App)(nil)

// definitionsUpdateArgs runs the update job of one feed (ACQ-044, ACQ-045).
type definitionsUpdateArgs struct {
	Feed string `json:"feed" river:"unique"`
}

func (definitionsUpdateArgs) Kind() string { return "definitions_update" }

type definitionsUpdateWorker struct {
	river.WorkerDefaults[definitionsUpdateArgs]
	app *App
}

func (w *definitionsUpdateWorker) Timeout(*river.Job[definitionsUpdateArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *definitionsUpdateWorker) Work(ctx context.Context, job *river.Job[definitionsUpdateArgs]) error {
	_, err := w.app.definitionUpdater().Update(ctx, job.Args.Feed)
	if errors.Is(err, definitions.ErrFeedNotFound) || errors.Is(err, definitions.ErrFeedDisabled) ||
		errors.Is(err, definitions.ErrVersion) {
		// Nothing to retry: a deleted, disabled or re-pinned feed is picked up
		// by the job its own change queued.
		return nil
	}
	return err
}

func (app *App) addDefinitionWorkers(workers *river.Workers) {
	river.AddWorker(workers, &definitionsUpdateWorker{app: app})
}

// definitionArchiveOrigin is replaced by tests.
var definitionArchiveOrigin = feed.DefaultOrigin

func (app *App) definitionUpdater() *definitions.Updater {
	return &definitions.Updater{Store: app.store, Origin: definitionArchiveOrigin, Client: app.definitionClient,
		Kinds: map[string]definitions.Kind{"irc": ircFeedKind}}
}

// definitionClient goes through the shared egress: the default proxy when
// one is configured, else a direct client restricted to public addresses.
func (app *App) definitionClient(ctx context.Context) (*httpx.Client, error) {
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, nil)
	if err != nil {
		return nil, err
	}
	class := httpx.Untrusted
	if proxy != nil || definitionArchiveOrigin != feed.DefaultOrigin {
		class = httpx.AdminConfigured
	}
	return httpx.New(httpx.Policy{
		Purpose: "definitions", Host: "codeload.github.com", Class: class, Proxy: proxy,
		Timeout: 2 * time.Minute, MaxResponseBytes: feed.MaxArchiveSize + 1, DisableRetries: false,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
}

func definitionFeedResource(ctx context.Context, catalog *ent.Client, row *ent.DefinitionFeed) (gen.DefinitionFeed, error) {
	out := gen.DefinitionFeed{
		Id: row.ID, Kind: gen.DefinitionFeedKind(row.Kind), RepoUrl: row.RepoURL, Path: row.Path,
		SchemaVersion: row.SchemaVersion, Ref: row.Ref, Enabled: row.Enabled, PinnedCommit: row.PinnedCommit,
		PinnedTree: row.PinnedTree, LastChecked: row.LastChecked, LastError: row.LastError, Version: row.Version,
	}
	if row.ActiveSetID != nil {
		set, err := catalog.DefinitionSet.Get(ctx, *row.ActiveSetID)
		if err != nil {
			return out, err
		}
		out.ActiveCommit = &set.Commit
		out.Definitions, out.ValidDefinitions = set.Report.Definitions, set.Report.Valid
	}
	return out, nil
}

func (app *App) ListDefinitionFeeds(ctx context.Context) ([]gen.DefinitionFeed, error) {
	rows, err := app.store.Catalog.DefinitionFeed.Query().Order(ent.Asc(definitionfeed.FieldPrecedence), ent.Asc(definitionfeed.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gen.DefinitionFeed, 0, len(rows))
	for _, row := range rows {
		item, err := definitionFeedResource(ctx, app.store.Catalog, row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (app *App) UpdateDefinitionFeedPin(ctx context.Context, id, tag string, input gen.DefinitionFeedPin) (out gen.DefinitionFeed, err error) {
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, id)
		if err != nil {
			return notFound(err, "Definition feed not found.")
		}
		if tag != httpapi.NamingETag(row.Version) {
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
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, definitionsUpdateArgs{Feed: id}, nil); err != nil {
			return err
		}
		if out, err = definitionFeedResource(ctx, tx.Catalog, saved); err != nil {
			return err
		}
		return audit.record(auditRecord{action: "definition_feed.pinned", outcome: auditevent.OutcomeOk,
			targetType: "definition_feed", targetID: id})
	})
	return out, err
}

func (app *App) RefreshDefinitionFeed(ctx context.Context, id string) (out gen.DefinitionFeed, err error) {
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, id)
		if err != nil {
			return notFound(err, "Definition feed not found.")
		}
		if !row.Enabled {
			return problem(409, "conflict", "Enable the definition feed before refreshing it.")
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, definitionsUpdateArgs{Feed: id}, nil); err != nil {
			return err
		}
		out, err = definitionFeedResource(ctx, tx.Catalog, row)
		return err
	})
	return out, err
}
