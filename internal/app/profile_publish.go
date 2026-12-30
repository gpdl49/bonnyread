package app

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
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
		return gen.ProfileDraftList{}, httpapi.ProfileDatabaseProblem(err)
	}
	body := gen.ProfileDraftList{Items: make([]gen.ProfileDraft, len(drafts))}
	for i, d := range drafts {
		body.Items[i] = gen.ProfileDraft{PatchId: d.PatchID, EntityId: d.EntityID, EntityKind: gen.ProfileAggregate(d.EntityKind),
			EntityName: d.EntityName, Patch: httpapi.PatchBody(d.Patch)}
	}
	return body, nil
}

func (app *App) DiscardProfileDatabaseDrafts(ctx context.Context, id int64, input gen.ProfileDraftDiscardInput) (gen.ProfileDraftList, error) {
	err := app.profileService().DiscardProfileDatabaseDrafts(ctx, id, input.PatchIds)
	if err != nil {
		return gen.ProfileDraftList{}, httpapi.PublishProblem(err)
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
	err := app.profileService().QueuePublish(ctx, args)
	if err != nil {
		return gen.ProfileDatabase{}, httpapi.PublishProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

// PublishProfileDatabaseRepository publishes the Local database to an
// empty repository and converts it to a git database (PRF-063). It runs
// in the request: the access token must not be stored in job arguments.
func (app *App) PublishProfileDatabaseRepository(ctx context.Context, id int64, input gen.ProfileRepositoryPublishInput) (gen.ProfileDatabase, error) {
	row, err := app.profileService().PublishRepository(ctx, id, profiles.RepositoryPublishInput{
		Name: input.Name, ShortName: input.ShortName, RepoURL: input.RepoUrl, Branch: input.Branch, AccessToken: input.AccessToken,
		GitAuthorName: input.GitAuthorName, GitAuthorEmail: input.GitAuthorEmail,
	}, httpapi.RequestMetaFrom(ctx).Principal.UserID)
	var planErr *profiles.InitialPublishPlanError
	switch {
	case errors.As(err, &planErr):
		return gen.ProfileDatabase{}, httpapi.PublishProblem(planErr.Err)
	case err != nil:
		return gen.ProfileDatabase{}, httpapi.ProfileDatabaseProblem(httpapi.ProfileProblem(err))
	}
	return httpapi.ProfileDatabaseBody(row), nil
}
