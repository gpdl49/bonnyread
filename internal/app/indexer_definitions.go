package app

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionset"
)

var _ httpapi.IndexerDefinitionBackend = (*App)(nil)

// definitionsUpdateArgs brings a feed's active set to its pin (ACQ-044,
// ACQ-045): reuse a retained set for the pinned commit, or download, verify,
// validate, stage and activate it.
type definitionsUpdateArgs struct {
	Feed string `json:"feed" river:"unique"`
}

func (definitionsUpdateArgs) Kind() string { return "definitions_update" }

type definitionsUpdateWorker struct {
	river.WorkerDefaults[definitionsUpdateArgs]
	app *App
}

func (w *definitionsUpdateWorker) Timeout(*river.Job[definitionsUpdateArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *definitionsUpdateWorker) Work(ctx context.Context, job *river.Job[definitionsUpdateArgs]) error {
	return w.app.updateDefinitionFeed(ctx)
}

func definitionsUpdateJob() (river.JobArgs, *river.InsertOpts) {
	return definitionsUpdateArgs{Feed: feed.DefaultName}, &river.InsertOpts{UniqueOpts: indexerPendingUnique()}
}

// updateDefinitionFeed runs one update of the primary feed. Upstream and
// verification failures are recorded on the feed as fixed codes and do not
// retry the job; the daily schedule or an admin action tries again.
func (app *App) updateDefinitionFeed(ctx context.Context) error {
	row, err := app.store.EnsureDefaultDefinitionFeed(ctx)
	if err != nil || !row.Enabled {
		return err
	}
	pin := feed.Pin{Commit: row.PinnedCommit, Tree: row.PinnedTree}
	active, err := store.ActiveDefinitionSet(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	if active != nil && active.Commit == pin.Commit {
		return app.store.RecordDefinitionFeedCheck(ctx, row.ID, "")
	}
	retained, err := app.store.Catalog.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(row.ID), definitionset.CommitEQ(pin.Commit), definitionset.TreeEQ(pin.Tree)).Exist(ctx)
	if err != nil {
		return err
	}
	if !retained {
		code, err := app.stageDefinitionFeed(ctx, row, pin)
		if err != nil || code != "" {
			if err == nil {
				err = app.store.RecordDefinitionFeedCheck(ctx, row.ID, code)
			}
			return err
		}
	}
	if _, err := app.store.ActivateDefinitionSet(ctx, row.ID, pin.Commit); err != nil {
		return err
	}
	return app.store.RecordDefinitionFeedCheck(ctx, row.ID, "")
}

// stageDefinitionFeed downloads the pinned tarball through the shared egress
// and stores the validated files as a staged set. It returns a fixed failure
// code for upstream and verification failures.
func (app *App) stageDefinitionFeed(ctx context.Context, row *ent.DefinitionFeed, pin feed.Pin) (string, error) {
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, row.ProxyID)
	if err != nil {
		return "", err
	}
	client, err := feed.NewClient(proxy, nil)
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	source := feed.Source{Repository: row.Repository, Path: row.Path, ArchiveBase: app.definitionArchiveBase}
	files, err := feed.Fetch(ctx, client, source, pin)
	switch {
	case errors.Is(err, feed.ErrNotFound):
		return "not_found", nil
	case errors.Is(err, feed.ErrTree):
		return "tree_mismatch", nil
	case errors.Is(err, feed.ErrCommit):
		return "commit_mismatch", nil
	case errors.Is(err, feed.ErrArchive):
		return "archive_invalid", nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "transient", nil
	}
	defs := feed.Definitions(files, row.SchemaVersion)
	valid := 0
	for _, d := range defs {
		if d.Valid {
			valid++
		}
	}
	if valid == 0 {
		return "no_valid_definitions", nil
	}
	_, err = app.store.StageDefinitionSet(ctx, row.ID, pin, defs)
	return "", err
}

func (app *App) GetIndexerDefinitionFeed(ctx context.Context) (gen.IndexerDefinitionFeed, error) {
	row, err := app.store.EnsureDefaultDefinitionFeed(ctx)
	if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	return app.definitionFeedResource(ctx, row)
}

func (app *App) UpdateIndexerDefinitionPin(ctx context.Context, tag string, input gen.IndexerDefinitionPin) (gen.IndexerDefinitionFeed, error) {
	current, err := app.store.EnsureDefaultDefinitionFeed(ctx)
	if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	version, err := strconv.Unquote(tag)
	if err != nil || version != strconv.Itoa(current.Version) {
		return gen.IndexerDefinitionFeed{}, problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
	}
	pin := feed.Pin{Commit: input.Commit, Tree: input.Tree}
	if pin.Validate() != nil {
		return gen.IndexerDefinitionFeed{}, problem(422, "validation_failed", "Enter the full 40-character commit and tree IDs.")
	}
	var row *ent.DefinitionFeed
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		var err error
		row, err = tx.UpdateDefinitionFeedPin(ctx, feed.DefaultName, current.Version, pin)
		if errors.Is(err, store.ErrDefinitionFeedPin) {
			return problem(412, "precondition_failed", "The definition feed changed. Reload and try again.")
		}
		if err != nil {
			return err
		}
		if err := audit.record(auditRecord{action: "definition_feed.pinned", outcome: auditevent.OutcomeOk,
			targetType: "definition_feed", targetID: row.Name,
			diff: map[string]any{"commit": map[string]string{"from": current.PinnedCommit, "to": pin.Commit}}}); err != nil {
			return err
		}
		args, opts := definitionsUpdateJob()
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, args, opts)
		return err
	})
	if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	return app.definitionFeedResource(ctx, row)
}

func (app *App) ActivateIndexerDefinitionSet(ctx context.Context, commit string) (gen.IndexerDefinitionFeed, error) {
	row, err := app.store.EnsureDefaultDefinitionFeed(ctx)
	if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	if _, err := app.store.ActivateDefinitionSet(ctx, row.ID, commit); errors.Is(err, store.ErrDefinitionSetGone) {
		return gen.IndexerDefinitionFeed{}, problem(404, "not_found", "That definition set is not retained.")
	} else if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	if err := app.transact(ctx, func(_ *store.Tx, audit *auditLog) error {
		return audit.record(auditRecord{action: "definition_feed.activated", outcome: auditevent.OutcomeOk,
			targetType: "definition_feed", targetID: row.Name, diff: map[string]any{"commit": commit}})
	}); err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	return app.definitionFeedResource(ctx, row)
}

func (app *App) definitionFeedResource(ctx context.Context, row *ent.DefinitionFeed) (gen.IndexerDefinitionFeed, error) {
	sets, err := app.store.Catalog.DefinitionSet.Query().Where(definitionset.FeedIDEQ(row.ID)).
		Order(ent.Desc(definitionset.FieldFetchedAt), ent.Desc(definitionset.FieldID)).Limit(16).All(ctx)
	if err != nil {
		return gen.IndexerDefinitionFeed{}, err
	}
	out := gen.IndexerDefinitionFeed{
		Name: row.Name, Repository: row.Repository, Path: row.Path, SchemaVersion: row.SchemaVersion,
		Pin: gen.IndexerDefinitionPin{Commit: row.PinnedCommit, Tree: row.PinnedTree}, Enabled: row.Enabled,
		LastCheckedAt: nullable.NewNullNullable[time.Time](), LastError: row.LastError,
		Version: row.Version, Sets: []gen.IndexerDefinitionSet{},
	}
	if row.LastCheckedAt != nil {
		out.LastCheckedAt.Set(row.LastCheckedAt.UTC())
	}
	for _, set := range sets {
		r := set.Report
		report := gen.IndexerDefinitionSetReport{
			Definitions: r.Definitions, Valid: r.Valid, Invalid: r.Invalid, Carried: r.Carried,
			Added: nonNil(r.Added), Changed: nonNil(r.Changed), Removed: nonNil(r.Removed), Failures: []gen.IndexerDefinitionFailure{},
		}
		for _, f := range r.Failures {
			failure := gen.IndexerDefinitionFailure{Id: f.ID, Errors: f.Errors}
			for _, issue := range f.Issues {
				failure.Issues = append(failure.Issues, struct {
					Code   string `json:"code"`
					Column int    `json:"column"`
					Line   int    `json:"line"`
				}{issue.Code, issue.Column, issue.Line})
			}
			report.Failures = append(report.Failures, failure)
		}
		resource := gen.IndexerDefinitionSet{Commit: set.Commit, Tree: set.Tree, Status: gen.IndexerDefinitionSetStatus(set.Status),
			FetchedAt: set.FetchedAt.UTC(), ActivatedAt: nullable.NewNullNullable[time.Time](), Report: report}
		if set.ActivatedAt != nil {
			resource.ActivatedAt.Set(set.ActivatedAt.UTC())
		}
		out.Sets = append(out.Sets, resource)
	}
	return out, nil
}

// ensureCardigannDefinitions queues a feed update in tx when a Cardigann
// indexer is saved, so an installation fetches definitions on first use.
// The job does nothing when the pinned set is already active.
func (app *App) ensureCardigannDefinitions(ctx context.Context, tx *store.Tx, row *ent.Indexer) error {
	if string(row.Driver) != acquisition.Cardigann {
		return nil
	}
	args, opts := definitionsUpdateJob()
	_, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, opts)
	return err
}
