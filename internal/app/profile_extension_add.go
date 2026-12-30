package app

import (
	"context"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"net/http"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// Adding the extension schema dependency to a git database (07-profiles
// PRF-068). The request checks what it can at once and queues a job that
// commits only the rewritten pcd.json, pushes it to the branch and pulls it.
// As a publish, an ambiguous push is never replayed (D28).

const profileExtensionWarning = "Adding the extension schema makes this database not Profilarr-compatible: " +
	"Profilarr users of this repository can no longer apply it. The change is pushed to the repository as a commit."

type pcdExtensionArgs struct {
	DatabaseID int64  `json:"databaseId" river:"unique"`
	Version    string `json:"version"`
	ActorID    string `json:"actorId,omitempty"`
}

func (pcdExtensionArgs) Kind() string { return "pcd_add_extension" }

type pcdExtensionWorker struct {
	river.WorkerDefaults[pcdExtensionArgs]
	app *App
}

func (w *pcdExtensionWorker) Timeout(*river.Job[pcdExtensionArgs]) time.Duration {
	return pcdPublishTimeout
}

// Work never returns a push failure as a job error: a retry would be a
// replay. Failures are recorded as events.
func (w *pcdExtensionWorker) Work(ctx context.Context, job *river.Job[pcdExtensionArgs]) error {
	_, err := w.app.addProfileExtension(ctx, job.Args)
	return err
}

// checkExtensionTarget refuses a database the dependency cannot be added to.
func checkExtensionTarget(row *ent.PcdDatabase) error {
	switch {
	case row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable:
		return problem(http.StatusConflict, "profile_database_unsupported", "The extension schema is added only to a writable git database.")
	case row.AccessToken == nil || *row.AccessToken == "":
		return problem(http.StatusUnprocessableEntity, "token_required", "Pushing needs an access token. Add one that can write to the repository.")
	case row.ExtensionVersion != nil:
		return problem(http.StatusConflict, "extension_already_declared", "The database already uses the extension schema.")
	}
	return nil
}

func (app *App) AddProfileDatabaseExtension(ctx context.Context, id int64, input gen.ProfileExtensionInput) (gen.ProfileDatabase, error) {
	if !valueOf(input.Acknowledge) {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "acknowledgement_required", profileExtensionWarning)
	}
	spec := pcd.PublishExtensionSpec
	if input.Version != nil {
		spec = strings.TrimSpace(*input.Version)
	}
	if err := pcd.CheckExtensionSpec(spec); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_extension_version", err.Error())
	}
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	if err := checkExtensionTarget(row); err != nil {
		return gen.ProfileDatabase{}, err
	}
	remoteCtx, cancel := context.WithTimeout(ctx, pcdRemoteTimeout)
	defer cancel()
	if _, err := pcd.ResolveDependency(remoteCtx, pcd.Dependency{URL: pcd.ExtensionSchemaURL, FetchURL: pcdExtensionURL, Spec: spec},
		pcdRemote(row).Token); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "extension_unavailable",
			"The extension schema "+spec+" could not be resolved: "+safeGitError(err))
	}
	args := pcdExtensionArgs{DatabaseID: id, Version: spec, ActorID: httpapi.RequestMetaFrom(ctx).Principal.UserID}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := checkExtensionTarget(row); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: pcdSyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".extension_queued", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"version": spec}})
	})
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

// addProfileExtension pushes the commit that adds the dependency. A
// recorded failure is not an error; the outcome says whether it landed.
func (app *App) addProfileExtension(ctx context.Context, args pcdExtensionArgs) (pcdPublishOutcome, error) {
	fail := func(stage string, outcome pcd.PushOutcome, cause error, extra map[string]any) (pcdPublishOutcome, error) {
		detail := map[string]any{"change": "extension_added", "stage": stage, "outcome": string(outcome), "error": safeGitError(cause)}
		stdmaps.Copy(detail, extra)
		slog.ErrorContext(ctx, "adding the extension schema did not land", "database", args.DatabaseID, "stage", stage,
			"outcome", outcome, "error", safeGitError(cause))
		if err := app.pcdRepository().RecordPcdPublishFailure(ctx, args.DatabaseID, detail,
			notifyPublishFailed(args.ActorID, stage, string(outcome))); err != nil && !ent.IsNotFound(err) {
			return pcdPublishOutcome{Outcome: outcome}, err
		}
		return pcdPublishOutcome{Outcome: outcome}, nil
	}
	for attempt := 0; ; attempt++ {
		row, err := app.store.Catalog.PcdDatabase.Get(ctx, args.DatabaseID)
		if err != nil {
			return pcdPublishOutcome{}, ignoreMissing(err)
		}
		if err := checkExtensionTarget(row); err != nil {
			return fail("check", pcd.PushFailed, err, nil)
		}
		remote := pcdRemote(row)
		head, err := pcd.Head(ctx, remote, row.Branch)
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		snap, err := pcd.Fetch(ctx, remote, pcd.Target{Commit: head})
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		manifest, err := pcd.AddExtensionDependency(snap.Files["pcd.json"], pcdExtensionURL, args.Version)
		if err != nil {
			return fail("check", pcd.PushFailed, err, nil)
		}
		// Nothing is pushed unless the new tree resolves its dependencies,
		// replays and decodes.
		tree := stdmaps.Clone(snap.Files)
		tree["pcd.json"] = manifest
		prepared, err := pcd.PrepareSnapshot(ctx, pcd.Snapshot{Commit: "extension-check", Files: tree}, remote.Token, app.pcdRepository(), row.AppliedOps)
		if err != nil {
			return fail("verify", pcd.PushFailed, err, nil)
		}
		result := pcd.Push(ctx, pcd.PushRequest{Remote: remote, Branch: row.Branch, Base: head,
			Files: map[string][]byte{"pcd.json": manifest}, Message: "Add the bonnyread extension schema " + args.Version,
			Author: publishAuthor(row), When: time.Now().UTC()})
		switch {
		case result.Outcome == pcd.PushStale && attempt == 0:
			continue
		case !result.Outcome.Landed():
			return fail("push", result.Outcome, result.Err, map[string]any{"commit": result.Commit, "tip": result.Tip})
		}
		if _, err := app.pullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, result.Commit); err != nil {
			slog.WarnContext(ctx, "the pull after adding the extension schema failed; the next pull applies it",
				"database", row.ID, "error", safeGitError(err))
		}
		outcome := pcdPublishOutcome{Outcome: result.Outcome, Commit: result.Commit, Path: "pcd.json"}
		return outcome, app.recordExtensionAdded(ctx, row, args, prepared.Extension.Tag, outcome)
	}
}

func (app *App) recordExtensionAdded(ctx context.Context, row *ent.PcdDatabase, args pcdExtensionArgs, tag string, out pcdPublishOutcome) error {
	// The job has no request, so the audit names the user who queued it.
	actor, err := app.store.Catalog.User.Get(ctx, args.ActorID)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	detail := map[string]any{"version": args.Version, "extensionVersion": tag, "commit": out.Commit, "outcome": string(out.Outcome)}
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		event := stdmaps.Clone(detail)
		event["change"] = "extension_added"
		if err := app.pcdRepository().RecordPcdEvent(ctx, tx, pcdstore.PcdEventSpec{DatabaseID: row.ID, Type: pcdevent.TypePublished, Detail: event}); err != nil {
			return err
		}
		record := identity.AuditRecord{Action: profileDatabaseTarget + ".extension_added", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(row.ID), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: detail, ActorUser: actor, OperationID: "addProfileDatabaseExtension"}
		if actor == nil {
			record.System = args.Kind()
		}
		return audit.Record(record)
	})
}
