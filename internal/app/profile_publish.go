package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Publishing drafts (07-profiles §5.3, PRF-056..064, D28). A publish runs
// as one job per database (pcd.publish:<db>): fetch the head and pull first
// if it moved, plan the selected drafts with their closure, emit one op
// file, check it by round-trip replay, push it directly to the branch, and
// pull the new head so the published drafts become satisfied. A rejected
// push whose remote tip provably lacks the commit (stale) restarts once
// (PRF-060). An ambiguous outcome is unknown and is never replayed: the
// drafts stay, a publish_failed event records it, and the user decides.

// pcdPublishPermission is the facet for drafts and publishing (OPN-205
// proposed default).
const pcdPublishPermission = "profile:execute:publish"

// pcdPublishTimeout bounds one publish job, both attempts included.
const pcdPublishTimeout = 15 * time.Minute

// pcdDefaultAuthor signs published commits when the database sets none.
var pcdDefaultAuthor = pcd.Author{Name: "bonnyread", Email: "bonnyread@localhost"}

// pcdSchemaURL and pcdExtensionURL are the schema dependencies of a first
// publish; tests replace them.
var pcdSchemaURL, pcdExtensionURL = pcd.UpstreamSchemaURL, pcd.ExtensionSchemaURL

type pcdPublishArgs struct {
	DatabaseID int64   `json:"databaseId" river:"unique"`
	PatchIDs   []int64 `json:"patchIds,omitempty"`
	Message    string  `json:"message"`
	ActorID    string  `json:"actorId,omitempty"`
}

func (pcdPublishArgs) Kind() string { return "pcd_publish" }

type pcdPublishWorker struct {
	river.WorkerDefaults[pcdPublishArgs]
	app *App
}

func (w *pcdPublishWorker) Timeout(*river.Job[pcdPublishArgs]) time.Duration {
	return pcdPublishTimeout
}

// Work never returns a publish failure as a job error: a retry would be a
// replay, which D28 forbids. Failures are recorded as events.
func (w *pcdPublishWorker) Work(ctx context.Context, job *river.Job[pcdPublishArgs]) error {
	_, err := w.app.publishProfileDatabase(ctx, job.Args)
	return err
}

// pcdPublishOutcome is what one publish did.
type pcdPublishOutcome struct {
	Outcome pcd.PushOutcome
	Commit  string
	Path    string
}

func (app *App) publishProfileDatabase(ctx context.Context, args pcdPublishArgs) (pcdPublishOutcome, error) {
	fail := func(stage string, outcome pcd.PushOutcome, cause error, extra map[string]any) (pcdPublishOutcome, error) {
		detail := map[string]any{"stage": stage, "outcome": string(outcome), "error": safeGitError(cause)}
		stdmaps.Copy(detail, extra)
		slog.ErrorContext(ctx, "profile database publish did not land", "database", args.DatabaseID, "stage", stage,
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
		if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
			return fail("check", pcd.PushFailed, fmt.Errorf("%w: the database is not a writable git database", pcdstore.ErrPcdUnsupported), nil)
		}
		remote := pcdRemote(row)
		head, err := pcd.Head(ctx, remote, row.Branch)
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		if row.PinnedCommit == nil || *row.PinnedCommit != head {
			if _, err := app.pullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, head); err != nil {
				return fail("pull", pcd.PushFailed, err, nil)
			}
			if row, err = app.store.Catalog.PcdDatabase.Get(ctx, args.DatabaseID); err != nil {
				return pcdPublishOutcome{}, ignoreMissing(err)
			}
			if row.PinnedCommit == nil || *row.PinnedCommit != head {
				return fail("pull", pcd.PushFailed, errors.New("the pull of the remote head did not apply"), map[string]any{"head": head})
			}
		}
		plan, err := app.pcdRepository().PlanPcdPublish(ctx, row.ID, args.PatchIDs)
		if err != nil {
			return fail("plan", pcd.PushFailed, err, nil)
		}
		snap, err := pcd.Fetch(ctx, remote, pcd.Target{Commit: head})
		if err != nil {
			return fail("fetch", pcd.PushFailed, err, nil)
		}
		op, path, err := app.emitAndVerify(ctx, plan, snap.Files, remote.Token, row.AppliedOps, args.Message, false,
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
		if _, err := app.pullProfileDatabase(ctx, row.ID, pcdpull.TriggerPublish, result.Commit); err != nil {
			slog.WarnContext(ctx, "the pull after a publish failed; the next pull applies the commit", "database", row.ID, "error", safeGitError(err))
		}
		if err := app.pcdRepository().RecordPcdPublished(ctx, plan, result.Commit, string(result.Outcome)); err != nil {
			return pcdPublishOutcome{}, err
		}
		slog.InfoContext(ctx, "profile database published", "database", row.ID, "commit", result.Commit, "outcome", result.Outcome, "path", path)
		return pcdPublishOutcome{Outcome: result.Outcome, Commit: result.Commit, Path: path}, nil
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

// emitAndVerify emits the plan as one op file over files and checks it by
// replay (PRF-058, PRF-059). initial writes the first tree of an empty
// repository instead (PRF-063), returning its files in place of the op.
func (app *App) emitAndVerify(ctx context.Context, plan pcdstore.PcdPublishPlan, files map[string][]byte, token string,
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
			extensionURL = pcdExtensionURL
		}
		if tree, err = pcd.InitialFiles(message, pcdSchemaURL, extensionURL, op); err != nil {
			return nil, "", err
		}
	} else {
		path = pcd.NextOpPath(files, message)
		tree[path] = op
	}
	prepared, err := pcd.PrepareSnapshot(ctx, pcd.Snapshot{Commit: "publish-check", Files: tree}, token, app.pcdRepository(), applied)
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

func planNeedsExtension(plan pcdstore.PcdPublishPlan) bool {
	changes := make([]pcd.EmitChange, len(plan.Changes))
	for i, c := range plan.Changes {
		changes[i] = pcd.EmitChange{Kind: c.Kind, Before: c.Before, After: c.After}
	}
	return pcd.NeedsExtension(changes)
}

// ---- HTTP ----

func requirePublishPermission(ctx context.Context) error {
	if !httpapi.RequestMetaFrom(ctx).Principal.Can(pcdPublishPermission) {
		return problem(http.StatusForbidden, "forbidden", "Drafts and publishing need the "+pcdPublishPermission+" permission.")
	}
	return nil
}

func (app *App) ListProfileDatabaseDrafts(ctx context.Context, id int64) (gen.ProfileDraftList, error) {
	drafts, err := app.pcdRepository().ListPcdDrafts(ctx, id)
	if err != nil {
		return gen.ProfileDraftList{}, profileDatabaseProblem(err)
	}
	body := gen.ProfileDraftList{Items: make([]gen.ProfileDraft, len(drafts))}
	for i, d := range drafts {
		body.Items[i] = gen.ProfileDraft{PatchId: d.PatchID, EntityId: d.EntityID, EntityKind: gen.ProfileAggregate(d.EntityKind),
			EntityName: d.EntityName, Patch: patchBody(d.Patch)}
	}
	return body, nil
}

func (app *App) DiscardProfileDatabaseDrafts(ctx context.Context, id int64, input gen.ProfileDraftDiscardInput) (gen.ProfileDraftList, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		n, err := app.pcdRepository().DiscardPcdDrafts(ctx, tx, id, input.PatchIds)
		if err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".drafts_discarded", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"patchIds": input.PatchIds, "discarded": n}})
	})
	if err != nil {
		return gen.ProfileDraftList{}, publishProblem(err)
	}
	return app.ListProfileDatabaseDrafts(ctx, id)
}

// PublishProfileDatabase checks the selection now, so a pending draft or
// an empty selection answers at once, then queues the publish job.
func (app *App) PublishProfileDatabase(ctx context.Context, id int64, input gen.ProfilePublishInput) (gen.ProfileDatabase, error) {
	var patchIDs []int64
	if input.PatchIds != nil {
		patchIDs = slices.Clone(*input.PatchIds)
	}
	args := pcdPublishArgs{DatabaseID: id, PatchIDs: patchIDs, Message: input.Message, ActorID: httpapi.RequestMetaFrom(ctx).Principal.UserID}
	// The selection is checked before the transaction: the plan reads
	// through the store, and SQLite has one connection.
	if row, err := app.store.Catalog.PcdDatabase.Get(ctx, id); err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	} else if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
		return gen.ProfileDatabase{}, publishProblem(pcdstore.ErrPcdUnsupported)
	}
	if _, err := app.pcdRepository().PlanPcdPublish(ctx, id, patchIDs); err != nil {
		return gen.ProfileDatabase{}, publishProblem(err)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
			return pcdstore.ErrPcdUnsupported
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: pcdSyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".publish_queued", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"patchIds": patchIDs, "message": input.Message}})
	})
	if err != nil {
		return gen.ProfileDatabase{}, publishProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

// PublishProfileDatabaseRepository publishes the Local database to an
// empty repository and converts it to a git database (PRF-063). It runs
// in the request: the access token must not be stored in job arguments.
func (app *App) PublishProfileDatabaseRepository(ctx context.Context, id int64, input gen.ProfileRepositoryPublishInput) (gen.ProfileDatabase, error) {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	if row.Kind != pcddatabase.KindLocal {
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "Only the Local database is published to a new repository.")
	}
	if strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.ShortName) == "" {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_profile_database", "Name and short name are required.")
	}
	if err := pcd.CheckRemoteURL(input.RepoUrl); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_repository", "The repository must be an https URL without credentials, query or fragment.")
	}
	branch := valueOf(input.Branch)
	if branch == "" {
		branch = "main"
	}
	token := valueOf(input.AccessToken)
	remote := pcd.Remote{URL: input.RepoUrl, Token: token}
	if token != "" {
		metrics.Secrets.Add(token)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*pcdRemoteTimeout)
	defer cancel()
	plan, err := app.pcdRepository().PlanPcdPublish(ctx, id, nil)
	if err != nil {
		return gen.ProfileDatabase{}, publishProblem(err)
	}
	// The extension dependency makes the repository Profilarr-incompatible,
	// so it is declared only when something published needs it (PRF-063).
	target := pcd.EmitTarget{Extension: planNeedsExtension(plan)}
	op, _, err := app.emitAndVerify(ctx, plan, nil, token, nil, input.Name, true, target)
	if err != nil {
		return gen.ProfileDatabase{}, publishProblem(err)
	}
	extensionURL := ""
	if target.Extension {
		extensionURL = pcdExtensionURL
	}
	files, err := pcd.InitialFiles(input.Name, pcdSchemaURL, extensionURL, op)
	if err != nil {
		return gen.ProfileDatabase{}, err
	}
	author := pcdDefaultAuthor
	if input.GitAuthorName != nil && *input.GitAuthorName != "" {
		author.Name = *input.GitAuthorName
	}
	if input.GitAuthorEmail != nil && *input.GitAuthorEmail != "" {
		author.Email = *input.GitAuthorEmail
	}
	result := pcd.Push(ctx, pcd.PushRequest{Remote: remote, Branch: branch, Files: files,
		Message: "Publish " + input.Name, Author: author, When: time.Now().UTC()})
	if !result.Outcome.Landed() {
		if err := app.pcdRepository().RecordPcdPublishFailure(context.WithoutCancel(ctx), id, map[string]any{"stage": "push", "outcome": string(result.Outcome),
			"error": safeGitError(result.Err), "commit": result.Commit},
			notifyPublishFailed(httpapi.RequestMetaFrom(ctx).Principal.UserID, "push", string(result.Outcome))); err != nil {
			slog.ErrorContext(ctx, "the publish failure was not recorded", "database", id, "error", err)
		}
		switch {
		case errors.Is(result.Err, pcd.ErrRemoteNotEmpty):
			return gen.ProfileDatabase{}, problem(http.StatusConflict, "repository_not_empty", "The repository already has commits. Publish to an empty repository.")
		case errors.Is(result.Err, pcd.ErrAuthRequired):
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "token_required", "The repository refused the push. Enter an access token that can write to it.")
		case result.Outcome == pcd.PushUnknown:
			return gen.ProfileDatabase{}, problem(http.StatusBadGateway, "publish_unknown", "The push outcome is unknown. Check the repository before publishing again.")
		}
		return gen.ProfileDatabase{}, problem(http.StatusBadGateway, "publish_failed", "The push failed: "+safeGitError(result.Err))
	}
	spec := pcdstore.PcdLinkSpec{Name: input.Name, ShortName: input.ShortName, RepoURL: input.RepoUrl, Branch: branch, Token: token,
		AuthorName: valueOf(input.GitAuthorName), AuthorEmail: valueOf(input.GitAuthorEmail)}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".published_repository", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: input.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": input.RepoUrl, "branch": branch, "commit": result.Commit, "accessToken": token != ""}})
	})
	if err != nil {
		return gen.ProfileDatabase{}, err
	}
	if err := app.pcdRepository().ConvertPcdLocalToGit(ctx, id, spec); err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	if _, err := app.pullProfileDatabase(ctx, id, pcdpull.TriggerPublish, result.Commit); err != nil {
		slog.WarnContext(ctx, "the pull after the first publish failed; the next pull applies it", "database", id, "error", safeGitError(err))
	}
	if err := app.pcdRepository().RecordPcdPublished(ctx, plan, result.Commit, string(result.Outcome)); err != nil {
		return gen.ProfileDatabase{}, err
	}
	return app.GetProfileDatabase(ctx, id)
}

func publishProblem(err error) error {
	var referenced *pcdstore.ErrPcdReferenced
	switch {
	case errors.Is(err, pcdstore.ErrPcdDraftsPending):
		return problem(http.StatusConflict, "drafts_pending", "A selected draft has a pending conflict. Resolve it, then publish.")
	case errors.Is(err, pcdstore.ErrPcdNoDrafts):
		return problem(http.StatusConflict, "no_drafts", "There are no drafts to publish.")
	case errors.Is(err, pcdstore.ErrPcdLocalReference):
		return problem(http.StatusConflict, "draft_references_local", "A draft references an entity that exists only locally. Create it as a draft too.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return problem(http.StatusConflict, "profile_database_unsupported", "This database does not take drafts: it must be a writable git database.")
	case errors.Is(err, pcd.ErrNotPublishable):
		return problem(http.StatusUnprocessableEntity, "not_publishable", safeGitError(err))
	case errors.Is(err, pcd.ErrReplayMismatch):
		return problem(http.StatusUnprocessableEntity, "publish_mismatch", safeGitError(err))
	case errors.As(err, &referenced):
		return problem(http.StatusConflict, "profile_entity_in_use", referenced.Error())
	}
	return profileDatabaseProblem(err)
}
