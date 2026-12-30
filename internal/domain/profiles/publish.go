package profiles

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/riverqueue/river"
)

// PublishTimeout bounds one publish job, both attempts included.
const PublishTimeout = 15 * time.Minute

// pcdDefaultAuthor signs published commits when the database sets none.
var pcdDefaultAuthor = pcd.Author{Name: "bonnyread", Email: "bonnyread@localhost"}

type PublishArgs struct {
	DatabaseID int64   `json:"databaseId" river:"unique"`
	PatchIDs   []int64 `json:"patchIds,omitempty"`
	Message    string  `json:"message"`
	ActorID    string  `json:"actorId,omitempty"`
}

func (PublishArgs) Kind() string { return "pcd_publish" }

type pcdPublishWorker struct {
	river.WorkerDefaults[PublishArgs]
	app *Service
}

func (w *pcdPublishWorker) Timeout(*river.Job[PublishArgs]) time.Duration {
	return PublishTimeout
}

// Work never returns a publish failure as a job error: a retry would be a
// replay, which D28 forbids. Failures are recorded as events.
func (w *pcdPublishWorker) Work(ctx context.Context, job *river.Job[PublishArgs]) error {
	_, err := w.app.PublishProfileDatabase(ctx, job.Args)
	return err
}

// PublishOutcome is what one publish did.
type PublishOutcome struct {
	Outcome pcd.PushOutcome
	Commit  string
	Path    string
}

func (app *Service) PublishProfileDatabase(ctx context.Context, args PublishArgs) (PublishOutcome, error) {
	fail := func(stage string, outcome pcd.PushOutcome, cause error, extra map[string]any) (PublishOutcome, error) {
		detail := map[string]any{"stage": stage, "outcome": string(outcome), "error": SafeGitError(cause)}
		stdmaps.Copy(detail, extra)
		slog.ErrorContext(ctx, "profile database publish did not land", "database", args.DatabaseID, "stage", stage,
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
		if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
			return fail("check", pcd.PushFailed, fmt.Errorf("%w: the database is not a writable git database", pcdstore.ErrPcdUnsupported), nil)
		}
		remote := PcdRemote(row)
		head, err := pcd.Head(ctx, remote, row.Branch)
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		if row.PinnedCommit == nil || *row.PinnedCommit != head {
			if _, err := app.PullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, head); err != nil {
				return fail("pull", pcd.PushFailed, err, nil)
			}
			if row, err = app.store.Catalog.PcdDatabase.Get(ctx, args.DatabaseID); err != nil {
				return PublishOutcome{}, ignoreMissing(err)
			}
			if row.PinnedCommit == nil || *row.PinnedCommit != head {
				return fail("pull", pcd.PushFailed, errors.New("the pull of the remote head did not apply"), map[string]any{"head": head})
			}
		}
		plan, err := app.repo.PlanPcdPublish(ctx, row.ID, args.PatchIDs)
		if err != nil {
			return fail("plan", pcd.PushFailed, err, nil)
		}
		snap, err := pcd.Fetch(ctx, remote, pcd.Target{Commit: head})
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		op, path, err := app.EmitAndVerify(ctx, plan, snap.Files, remote.Token, row.AppliedOps, args.Message, false,
			pcd.EmitTarget{Extension: row.ExtensionVersion != nil})
		if err != nil {
			return fail("verify", pcd.PushFailed, err, nil)
		}
		result := pcd.Push(ctx, pcd.PushRequest{Remote: remote, Branch: row.Branch, Base: head,
			Files: map[string][]byte{path: op}, Message: args.Message, Author: publishAuthor(row), When: time.Now().UTC()})
		switch {
		case result.Outcome == pcd.PushStale && attempt == 0:
			slog.InfoContext(ctx, "profile database publish raced another push; restarting once", "database", row.ID)
			continue
		case !result.Outcome.Landed():
			return fail("push", result.Outcome, result.Err, map[string]any{"commit": result.Commit, "tip": result.Tip, "path": path})
		}
		if _, err := app.PullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, result.Commit); err != nil {
			slog.WarnContext(ctx, "the pull after a publish failed; the next pull applies the commit", "database", row.ID, "error", SafeGitError(err))
		}
		if err := app.repo.RecordPcdPublished(ctx, plan, result.Commit, string(result.Outcome)); err != nil {
			return PublishOutcome{}, err
		}
		slog.InfoContext(ctx, "profile database published", "database", row.ID, "commit", result.Commit, "outcome", result.Outcome, "path", path)
		return PublishOutcome{Outcome: result.Outcome, Commit: result.Commit, Path: path}, nil
	}
}

func publishAuthor(row *ent.PcdDatabase) pcd.Author {
	author := pcdDefaultAuthor
	if row.GitAuthorName != nil && *row.GitAuthorName != "" {
		author.Name = *row.GitAuthorName
	}
	if row.GitAuthorEmail != nil && *row.GitAuthorEmail != "" {
		author.Email = *row.GitAuthorEmail
	}
	return author
}

// EmitAndVerify emits the plan as one op file over files and checks it by
// replay (PRF-058, PRF-059). initial writes the first tree of an empty
// repository instead (PRF-063), returning its files in place of the op.
func (app *Service) EmitAndVerify(ctx context.Context, plan pcdstore.PcdPublishPlan, files map[string][]byte, token string,
	applied []model.PcdAppliedOp, message string, initial bool, target pcd.EmitTarget,
) ([]byte, string, error) {
	changes := make([]pcd.EmitChange, len(plan.Changes))
	want := map[int64]map[string]merge.Value{}
	created := map[int64]bool{}
	stdmaps.Copy(want, plan.Upstream)
	for i, c := range plan.Changes {
		changes[i] = pcd.EmitChange{Kind: c.Kind, Before: c.Before, After: c.After}
		delete(want, c.EntityID)
		if c.After != nil {
			want[c.EntityID] = c.After
		}
		if c.Before == nil {
			created[c.EntityID] = true
		}
	}
	op, err := pcd.EmitOps(message, changes, func(id int64) (string, bool) {
		name, ok := plan.Names[id]
		return name, ok
	}, target)
	if err != nil {
		return nil, "", err
	}
	tree := stdmaps.Clone(files)
	path := "ops/0.initial.sql"
	if initial {
		extensionURL := ""
		if target.Extension {
			extensionURL = app.extensionURL()
		}
		if tree, err = pcd.InitialFiles(message, app.schemaURL(), extensionURL, op); err != nil {
			return nil, "", err
		}
	} else {
		path = pcd.NextOpPath(files, message)
		tree[path] = op
	}
	prepared, err := pcd.PrepareSnapshot(ctx, pcd.Snapshot{Commit: "publish-check", Files: tree}, token, app.repo, applied)
	if err != nil {
		return nil, "", err
	}
	ids := map[pcd.Key]int64{}
	for id, name := range plan.Names {
		ids[pcd.Key{Kind: plan.Kinds[id], Name: name}] = id
	}
	if err := pcd.VerifyReplay(prepared, ids, want, created); err != nil {
		return nil, "", err
	}
	return op, path, nil
}

func PlanNeedsExtension(plan pcdstore.PcdPublishPlan) bool {
	changes := make([]pcd.EmitChange, len(plan.Changes))
	for i, c := range plan.Changes {
		changes[i] = pcd.EmitChange{Kind: c.Kind, Before: c.Before, After: c.After}
	}
	return pcd.NeedsExtension(changes)
}
