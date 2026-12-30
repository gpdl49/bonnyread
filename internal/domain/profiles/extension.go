package profiles

import (
	"context"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/riverqueue/river"
)

const ProfileExtensionWarning = "Adding the extension schema makes this database not Profilarr-compatible: " +
	"Profilarr users of this repository can no longer apply it. The change is pushed to the repository as a commit."

type ExtensionArgs struct {
	DatabaseID int64  `json:"databaseId" river:"unique"`
	Version    string `json:"version"`
	ActorID    string `json:"actorId,omitempty"`
}

func (ExtensionArgs) Kind() string { return "pcd_add_extension" }

type pcdExtensionWorker struct {
	river.WorkerDefaults[ExtensionArgs]
	app *Service
}

func (w *pcdExtensionWorker) Timeout(*river.Job[ExtensionArgs]) time.Duration {
	return PublishTimeout
}

// Work never returns a push failure as a job error: a retry would be a
// replay. Failures are recorded as events.
func (w *pcdExtensionWorker) Work(ctx context.Context, job *river.Job[ExtensionArgs]) error {
	_, err := w.app.AddProfileExtension(ctx, job.Args)
	return err
}

// AddProfileExtension pushes the commit that adds the dependency. A
// recorded failure is not an error; the outcome says whether it landed.
func (app *Service) AddProfileExtension(ctx context.Context, args ExtensionArgs) (PublishOutcome, error) {
	fail := func(stage string, outcome pcd.PushOutcome, cause error, extra map[string]any) (PublishOutcome, error) {
		detail := map[string]any{"change": "extension_added", "stage": stage, "outcome": string(outcome), "error": SafeGitError(cause)}
		stdmaps.Copy(detail, extra)
		slog.ErrorContext(ctx, "adding the extension schema did not land", "database", args.DatabaseID, "stage", stage,
			"outcome", outcome, "error", SafeGitError(cause))
		if err := app.repo.RecordPcdPublishFailure(ctx, args.DatabaseID, detail,
			NotifyPublishFailed(args.ActorID, stage, string(outcome))); err != nil && !ent.IsNotFound(err) {
			return PublishOutcome{Outcome: outcome}, err
		}
		return PublishOutcome{Outcome: outcome}, nil
	}
	for attempt := 0; ; attempt++ {
		row, err := app.store.Catalog.PcdDatabase.Get(ctx, args.DatabaseID)
		if err != nil {
			return PublishOutcome{}, ignoreMissing(err)
		}
		if err := CheckExtensionTarget(row); err != nil {
			return fail("check", pcd.PushFailed, err, nil)
		}
		remote := PcdRemote(row)
		head, err := pcd.Head(ctx, remote, row.Branch)
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		snap, err := pcd.Fetch(ctx, remote, pcd.Target{Commit: head})
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		manifest, err := pcd.AddExtensionDependency(snap.Files["pcd.json"], app.extensionURL(), args.Version)
		if err != nil {
			return fail("check", pcd.PushFailed, err, nil)
		}
		// Nothing is pushed unless the new tree resolves its dependencies,
		// replays and decodes.
		tree := stdmaps.Clone(snap.Files)
		tree["pcd.json"] = manifest
		prepared, err := pcd.PrepareSnapshot(ctx, pcd.Snapshot{Commit: "extension-check", Files: tree}, remote.Token, app.repo, row.AppliedOps)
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
		if _, err := app.PullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, result.Commit); err != nil {
			slog.WarnContext(ctx, "the pull after adding the extension schema failed; the next pull applies it",
				"database", row.ID, "error", SafeGitError(err))
		}
		outcome := PublishOutcome{Outcome: result.Outcome, Commit: result.Commit, Path: "pcd.json"}
		return outcome, app.recordExtensionAdded(ctx, row, args, prepared.Extension.Tag, outcome)
	}
}

func (app *Service) recordExtensionAdded(ctx context.Context, row *ent.PcdDatabase, args ExtensionArgs, tag string, out PublishOutcome) error {
	// The job has no request, so the audit names the user who queued it.
	actor, err := app.store.Catalog.User.Get(ctx, args.ActorID)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	detail := map[string]any{"version": args.Version, "extensionVersion": tag, "commit": out.Commit, "outcome": string(out.Outcome)}
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		event := stdmaps.Clone(detail)
		event["change"] = "extension_added"
		if err := app.repo.RecordPcdEvent(ctx, tx, pcdstore.PcdEventSpec{DatabaseID: row.ID, Type: pcdevent.TypePublished, Detail: event}); err != nil {
			return err
		}
		record := identity.AuditRecord{Action: ProfileDatabaseTarget + ".extension_added", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(row.ID), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: detail, ActorUser: actor, OperationID: "addProfileDatabaseExtension"}
		if actor == nil {
			record.System = args.Kind()
		}
		return audit.Record(record)
	})
}

var ErrExtensionUnsupported = &Error{Code: "profile_database_unsupported", Detail: "The extension schema is added only to a writable git database."}
var ErrExtensionToken = &Error{Code: "token_required", Detail: "Pushing needs an access token. Add one that can write to the repository."}
var ErrExtensionDeclared = &Error{Code: "extension_already_declared", Detail: "The database already uses the extension schema."}

// CheckExtensionTarget refuses a database the dependency cannot be added to.
func CheckExtensionTarget(row *ent.PcdDatabase) error {
	switch {
	case row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable:
		return ErrExtensionUnsupported
	case row.AccessToken == nil || *row.AccessToken == "":
		return ErrExtensionToken
	case row.ExtensionVersion != nil:
		return ErrExtensionDeclared
	}
	return nil
}
