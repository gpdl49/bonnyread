package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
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
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".drafts_discarded", TargetType: profiles.ProfileDatabaseTarget,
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
	args := profiles.PublishArgs{DatabaseID: id, PatchIDs: patchIDs, Message: input.Message, ActorID: httpapi.RequestMetaFrom(ctx).Principal.UserID}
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
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: profiles.SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".publish_queued", TargetType: profiles.ProfileDatabaseTarget,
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
	ctx, cancel := context.WithTimeout(ctx, 2*profiles.RemoteTimeout)
	defer cancel()
	plan, err := app.pcdRepository().PlanPcdPublish(ctx, id, nil)
	if err != nil {
		return gen.ProfileDatabase{}, publishProblem(err)
	}
	// The extension dependency makes the repository Profilarr-incompatible,
	// so it is declared only when something published needs it (PRF-063).
	target := pcd.EmitTarget{Extension: profiles.PlanNeedsExtension(plan)}
	op, _, err := app.profileService().EmitAndVerify(ctx, plan, nil, token, nil, input.Name, true, target)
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
			"error": profiles.SafeGitError(result.Err), "commit": result.Commit},
			profiles.NotifyPublishFailed(httpapi.RequestMetaFrom(ctx).Principal.UserID, "push", string(result.Outcome))); err != nil {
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
		return gen.ProfileDatabase{}, problem(http.StatusBadGateway, "publish_failed", "The push failed: "+profiles.SafeGitError(result.Err))
	}
	spec := pcdstore.PcdLinkSpec{Name: input.Name, ShortName: input.ShortName, RepoURL: input.RepoUrl, Branch: branch, Token: token,
		AuthorName: valueOf(input.GitAuthorName), AuthorEmail: valueOf(input.GitAuthorEmail)}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".published_repository", TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: input.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": input.RepoUrl, "branch": branch, "commit": result.Commit, "accessToken": token != ""}})
	})
	if err != nil {
		return gen.ProfileDatabase{}, err
	}
	if err := app.pcdRepository().ConvertPcdLocalToGit(ctx, id, spec); err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	if _, err := app.profileService().PullProfileDatabase(ctx, id, pcdpull.TriggerPublish, result.Commit); err != nil {
		slog.WarnContext(ctx, "the pull after the first publish failed; the next pull applies it", "database", id, "error", profiles.SafeGitError(err))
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
		return problem(http.StatusUnprocessableEntity, "not_publishable", profiles.SafeGitError(err))
	case errors.Is(err, pcd.ErrReplayMismatch):
		return problem(http.StatusUnprocessableEntity, "publish_mismatch", profiles.SafeGitError(err))
	case errors.As(err, &referenced):
		return problem(http.StatusConflict, "profile_entity_in_use", referenced.Error())
	}
	return profileDatabaseProblem(err)
}
