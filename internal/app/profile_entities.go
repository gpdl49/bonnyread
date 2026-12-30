package app

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// PCD profile entities over HTTP (07-profiles §3.6, §3.7, PRF-107). Reads
// return the effective document with per-path provenance; writes go to the
// local layer only, each in one transaction that holds the database lock
// (PRF-104), checks the If-Match revision and records one audit event.
//
// Each write re-materialises the database's effective rows in the same
// transaction (pcdstore materialisation), so evaluation reads the new state and
// profiles.changed is published only when an effective row changed.
//
// Draft-layer writes need profile:execute:publish (OPN-205 proposed
// default) on top of the route's permission. Local entities are created
// and deleted here (PRF-035, PRF-050); publishing is in profile_publish.go.
// Database, entity and conflict listings are in profile_listings.go.

func (app *App) GetProfileEntity(ctx context.Context, id int64) (gen.ProfileEntity, error) {
	state, err := app.pcdRepository().ReadPcdEntity(ctx, id)
	if err != nil {
		return gen.ProfileEntity{}, httpapi.ProfileEntityProblem(err, "")
	}
	return httpapi.ProfileEntityBody(state)
}

// writeLayer maps the layer query parameter; draft needs the publish facet.
func writeLayer(ctx context.Context, layer *string) (merge.Layer, error) {
	if layer == nil || *layer == "" || *layer == string(merge.LayerLocal) {
		return merge.LayerLocal, nil
	}
	if *layer != string(merge.LayerDraft) {
		return "", problem(http.StatusBadRequest, "validation_failed", "layer must be local or draft.")
	}
	return merge.LayerDraft, requirePublishPermission(ctx)
}

func (app *App) ReplaceProfileEntity(ctx context.Context, id int64, ifMatch string, layer *string, input gen.ProfileEntityInput) (gen.ProfileEntityWrite, error) {
	candidate, err := httpapi.ParseDoc(input.Doc)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	target, err := writeLayer(ctx, layer)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "edited", "/doc/", func(repo *pcdstore.Repository, tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error) {
		return repo.EditPcdEntity(ctx, tx, pcdstore.PcdEdit{EntityID: id, ExpectedRevision: revision, Layer: target, Candidate: candidate, AuthorID: author})
	})
}

func (app *App) ResetProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityResetInput) (gen.ProfileEntityWrite, error) {
	var paths []string
	if input.Paths != nil {
		paths = append([]string{}, *input.Paths...)
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "reset", "/effective/", func(repo *pcdstore.Repository, tx *store.Tx, revision int64, _ string) (pcdstore.PcdWriteResult, error) {
		return repo.ResetPcdEntity(ctx, tx, pcdstore.PcdReset{EntityID: id, ExpectedRevision: revision, Layer: merge.LayerLocal, Paths: paths})
	})
}

func (app *App) ResolveProfileEntityConflicts(ctx context.Context, id int64, ifMatch string, input gen.ProfileConflictResolutionInput) (gen.ProfileEntityWrite, error) {
	requests := make([]merge.ResolutionRequest, len(input.Resolutions))
	for i, r := range input.Resolutions {
		requests[i] = merge.ResolutionRequest{Layer: merge.LayerLocal, Path: r.Path, Resolution: merge.Resolution(r.Resolution)}
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "conflicts_resolved", "/effective/", func(repo *pcdstore.Repository, tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error) {
		return repo.ResolvePcdConflicts(ctx, tx, pcdstore.PcdResolution{EntityID: id, ExpectedRevision: revision, Requests: requests, AuthorID: author})
	})
}

// CreateProfileEntity creates a local entity (PRF-035): in the local layer
// by default, in the draft layer for publishing. The Local database always
// takes drafts (PRF-016).
func (app *App) CreateProfileEntity(ctx context.Context, databaseID int64, input gen.ProfileEntityCreateInput) (gen.ProfileEntityWrite, error) {
	doc, err := httpapi.ParseDoc(input.Doc)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	var requested *string
	if input.Layer != nil {
		l := string(*input.Layer)
		requested = &l
	}
	layer, err := writeLayer(ctx, requested)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	author := httpapi.RequestMetaFrom(ctx).Principal.UserID
	var body gen.ProfileEntityWrite
	err = app.profileService().CreateProfileEntity(ctx, databaseID, merge.Aggregate(input.Kind), layer, doc, author,
		requirePublishPermission, func(after pcdstore.PcdEntityState) error {
			entity, err := httpapi.ProfileEntityBody(after)
			if err == nil {
				body = gen.ProfileEntityWrite{Entity: entity, Changed: true, Shadowed: []string{}}
			}
			return err
		})
	if err != nil {
		return gen.ProfileEntityWrite{}, httpapi.ProfileEntityProblem(err, "/doc/")
	}
	return body, nil
}

// DeleteProfileEntity deletes a local entity, or stores a delete patch on
// an upstream one in the chosen layer (PRF-050).
func (app *App) DeleteProfileEntity(ctx context.Context, id int64, ifMatch string, layer *string) error {
	revision := httpapi.ParseProfileEntityETag(ifMatch)
	if revision == 0 {
		return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not name a profile entity revision.")
	}
	target, err := writeLayer(ctx, layer)
	if err != nil {
		return err
	}
	author := httpapi.RequestMetaFrom(ctx).Principal.UserID
	err = app.profileService().DeleteProfileEntity(ctx, id, revision, target, author)
	if err != nil {
		return httpapi.ProfileEntityProblem(err, "")
	}
	return nil
}

// writeProfileEntity runs one local-layer write with its audit event in a
// single transaction, then returns the entity as committed. Any error,
// including a failed audit insert, rolls the patch change back.
func (app *App) writeProfileEntity(ctx context.Context, id int64, ifMatch, action, pointer string,
	write func(repo *pcdstore.Repository, tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error),
) (gen.ProfileEntityWrite, error) {
	revision := httpapi.ParseProfileEntityETag(ifMatch)
	if revision == 0 {
		return gen.ProfileEntityWrite{}, problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not name a profile entity revision.")
	}
	author := httpapi.RequestMetaFrom(ctx).Principal.UserID
	var body gen.ProfileEntityWrite
	err := app.profileService().WriteProfileEntity(ctx, id, action, func(repo *pcdstore.Repository, tx *store.Tx) (pcdstore.PcdWriteResult, error) {
		return write(repo, tx, revision, author)
	}, func(after pcdstore.PcdEntityState, result pcdstore.PcdWriteResult) error {
		entity, err := httpapi.ProfileEntityBody(after)
		if err == nil {
			body = gen.ProfileEntityWrite{Entity: entity, Changed: result.Changed, Shadowed: append([]string{}, result.Shadowed...)}
		}
		return err
	})
	if err != nil {
		return gen.ProfileEntityWrite{}, httpapi.ProfileEntityProblem(err, pointer)
	}
	return body, nil
}
