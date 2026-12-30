package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	stdmaps "maps"
	"net/http"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
)

// PCD profile entities over HTTP (07-profiles §3.6, §3.7, PRF-107). Reads
// return the effective document with per-path provenance; writes go to the
// local layer only, each in one transaction that holds the database lock
// (PRF-104), checks the If-Match revision and records one audit event.
//
// Each write re-materialises the database's effective rows in the same
// transaction (store.MaterialisePcd), so evaluation reads the new state and
// profiles.changed is published only when an effective row changed.
//
// Draft-layer writes need profile:execute:publish (OPN-205 proposed
// default) on top of the route's permission. Local entities are created
// and deleted here (PRF-035, PRF-050); publishing is in profile_publish.go.
// Database, entity and conflict listings are in profile_listings.go.

const profileEntityTarget = "profile_entity"

func (app *App) GetProfileEntity(ctx context.Context, id int64) (gen.ProfileEntity, error) {
	state, err := app.pcdRepository().ReadPcdEntity(ctx, id)
	if err != nil {
		return gen.ProfileEntity{}, profileEntityProblem(err, "")
	}
	return profileEntityBody(state)
}

func parseDoc(doc map[string]json.RawMessage) (map[string]merge.Value, error) {
	candidate := make(map[string]merge.Value, len(doc))
	var fields []httpapi.FieldError
	for _, path := range slices.Sorted(stdmaps.Keys(doc)) {
		v, err := merge.ParseValue(doc[path])
		if err != nil {
			fields = append(fields, httpapi.FieldError{Pointer: "/doc/" + pointerToken(path), Code: "value_type", Message: "The value is not valid JSON."})
			continue
		}
		candidate[path] = v
	}
	if len(fields) > 0 {
		return nil, invalidProfileEntity(fields)
	}
	return candidate, nil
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
	candidate, err := parseDoc(input.Doc)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	target, err := writeLayer(ctx, layer)
	if err != nil {
		return gen.ProfileEntityWrite{}, err
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "edited", "/doc/", func(tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error) {
		return app.pcdRepository().EditPcdEntity(ctx, tx, pcdstore.PcdEdit{EntityID: id, ExpectedRevision: revision, Layer: target, Candidate: candidate, AuthorID: author})
	})
}

// CreateProfileEntity creates a local entity (PRF-035): in the local layer
// by default, in the draft layer for publishing. The Local database always
// takes drafts (PRF-016).
func (app *App) CreateProfileEntity(ctx context.Context, databaseID int64, input gen.ProfileEntityCreateInput) (gen.ProfileEntityWrite, error) {
	doc, err := parseDoc(input.Doc)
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
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		database, err := tx.Catalog.PcdDatabase.Get(ctx, databaseID)
		if err != nil {
			return err
		}
		if target, err := pcdstore.PcdLayerFor(database, layer); err != nil {
			return err
		} else if target == merge.LayerDraft {
			if err := requirePublishPermission(ctx); err != nil {
				return err
			}
		}
		id, err := app.pcdRepository().CreatePcdLocalEntity(ctx, tx, pcdstore.PcdLocalCreate{DatabaseID: databaseID, Kind: merge.Aggregate(input.Kind), Layer: layer, Doc: doc, AuthorID: author})
		if err != nil {
			return err
		}
		after, err := app.pcdRepository().LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		entity, err := profileEntityBody(after)
		if err != nil {
			return err
		}
		body = gen.ProfileEntityWrite{Entity: entity, Changed: true, Shadowed: []string{}}
		return audit.Record(identity.AuditRecord{Action: profileEntityTarget + ".created", TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: after.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"kind": string(input.Kind), "layer": string(layer)}})
	})
	if err != nil {
		return gen.ProfileEntityWrite{}, profileEntityProblem(err, "/doc/")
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
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		before, err := app.pcdRepository().LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := app.pcdRepository().DeletePcdEntity(ctx, tx, pcdstore.PcdDelete{EntityID: id, ExpectedRevision: revision, Layer: target, AuthorID: author}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileEntityTarget + ".deleted", TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: before.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"origin": string(before.Origin), "layer": string(target)}})
	})
	if err != nil {
		return profileEntityProblem(err, "")
	}
	return nil
}

func (app *App) ResetProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityResetInput) (gen.ProfileEntityWrite, error) {
	var paths []string
	if input.Paths != nil {
		paths = append([]string{}, *input.Paths...)
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "reset", "/effective/", func(tx *store.Tx, revision int64, _ string) (pcdstore.PcdWriteResult, error) {
		return app.pcdRepository().ResetPcdEntity(ctx, tx, pcdstore.PcdReset{EntityID: id, ExpectedRevision: revision, Layer: merge.LayerLocal, Paths: paths})
	})
}

func (app *App) ResolveProfileEntityConflicts(ctx context.Context, id int64, ifMatch string, input gen.ProfileConflictResolutionInput) (gen.ProfileEntityWrite, error) {
	requests := make([]merge.ResolutionRequest, len(input.Resolutions))
	for i, r := range input.Resolutions {
		requests[i] = merge.ResolutionRequest{Layer: merge.LayerLocal, Path: r.Path, Resolution: merge.Resolution(r.Resolution)}
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "conflicts_resolved", "/effective/", func(tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error) {
		return app.pcdRepository().ResolvePcdConflicts(ctx, tx, pcdstore.PcdResolution{EntityID: id, ExpectedRevision: revision, Requests: requests, AuthorID: author})
	})
}

// writeProfileEntity runs one local-layer write with its audit event in a
// single transaction, then returns the entity as committed. Any error,
// including a failed audit insert, rolls the patch change back.
func (app *App) writeProfileEntity(ctx context.Context, id int64, ifMatch, action, pointer string,
	write func(tx *store.Tx, revision int64, author string) (pcdstore.PcdWriteResult, error),
) (gen.ProfileEntityWrite, error) {
	revision := httpapi.ParseProfileEntityETag(ifMatch)
	if revision == 0 {
		return gen.ProfileEntityWrite{}, problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not name a profile entity revision.")
	}
	author := httpapi.RequestMetaFrom(ctx).Principal.UserID
	var body gen.ProfileEntityWrite
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		before, err := app.pcdRepository().LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		result, err := write(tx, revision, author)
		if err != nil {
			return err
		}
		after, err := app.pcdRepository().LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		entity, err := profileEntityBody(after)
		if err != nil {
			return err
		}
		body = gen.ProfileEntityWrite{Entity: entity, Changed: result.Changed, Shadowed: append([]string{}, result.Shadowed...)}
		return audit.Record(identity.AuditRecord{
			Action: profileEntityTarget + "." + action, TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: before.Name, Outcome: auditevent.OutcomeOk, Diff: patchDiff(before, after),
		})
	})
	if err != nil {
		return gen.ProfileEntityWrite{}, profileEntityProblem(err, pointer)
	}
	return body, nil
}

// patchDiff is the audit diff of a write: the revisions and every stored
// patch that changed, keyed by layer and path, before and after.
func patchDiff(before, after pcdstore.PcdEntityState) map[string]any {
	index := func(patches []merge.Patch) map[string]merge.Patch {
		out := make(map[string]merge.Patch, len(patches))
		for _, p := range patches {
			out[string(p.Layer)+":"+p.Path] = p
		}
		return out
	}
	was, now := index(before.Patches), index(after.Patches)
	old, next := map[string]any{}, map[string]any{}
	keys := map[string]bool{}
	for k := range was {
		keys[k] = true
	}
	for k := range now {
		keys[k] = true
	}
	for _, key := range slices.Sorted(stdmaps.Keys(keys)) {
		a, inA := was[key]
		b, inB := now[key]
		if inA && inB && a == b {
			continue
		}
		if inA {
			old[key] = patchBody(a)
		}
		if inB {
			next[key] = patchBody(b)
		}
	}
	return map[string]any{
		"revision": map[string]any{"before": before.Revision, "after": after.Revision},
		"before":   old, "after": next,
	}
}

func profileEntityBody(state pcdstore.PcdEntityState) (gen.ProfileEntity, error) {
	if state.Origin == pcdentity.OriginUpstream && !state.UpstreamPresent {
		return gen.ProfileEntity{}, problem(http.StatusConflict, "profile_entity_unsupported",
			"Upstream removed this entity; it is no longer served.")
	}
	base := state.Upstream
	if state.Create != nil {
		base = state.Create.Doc
	}
	merged, err := merge.Merge(base, state.Patches, state.Strategy)
	if err != nil {
		return gen.ProfileEntity{}, err
	}
	body := gen.ProfileEntity{
		Id: state.ID, DatabaseId: state.DatabaseID, Kind: gen.ProfileAggregate(state.Kind), Name: state.Name,
		Origin: gen.ProfileEntityOrigin(state.Origin), Revision: state.Revision,
		Strategy: gen.ProfileEntityStrategy(state.Strategy), Writable: state.Writable,
		Deleted:   new(state.Delete != nil && state.Delete.Patch.State != merge.StatePending),
		Effective: make(map[string]any, len(merged.Effective)),
		Patches:   make([]gen.ProfilePatch, 0, len(state.Patches)+2),
	}
	for _, entry := range []*pcdstore.PcdEntityPatch{state.Create, state.Delete} {
		if entry != nil {
			body.Patches = append(body.Patches, patchBody(entry.Patch))
		}
	}
	paths := map[string]*gen.ProfileEntityPath{}
	at := func(path string) *gen.ProfileEntityPath {
		if p, ok := paths[path]; ok {
			return p
		}
		p := &gen.ProfileEntityPath{Path: path, State: gen.ProfileEntityPathStateClean}
		paths[path] = p
		return p
	}
	for path, v := range state.Upstream {
		at(path).Upstream = jsonValue(v)
	}
	for path, v := range merged.Effective {
		body.Effective[path] = jsonValue(v)
		at(path).Effective = jsonValue(v)
	}
	for _, p := range state.Patches {
		patch := patchBody(p)
		body.Patches = append(body.Patches, patch)
		entry := at(p.Path)
		if p.Layer == merge.LayerDraft {
			entry.Draft = &patch
		} else {
			entry.Local = &patch
		}
		switch {
		case p.State == merge.StatePending:
			entry.State = gen.ProfileEntityPathStatePending
		case entry.State == gen.ProfileEntityPathStateClean && p.State == merge.StateActive:
			entry.State = gen.ProfileEntityPathStateOverridden
		}
	}
	body.Paths = make([]gen.ProfileEntityPath, 0, len(paths))
	for _, path := range slices.Sorted(stdmaps.Keys(paths)) {
		body.Paths = append(body.Paths, *paths[path])
	}
	return body, nil
}

func patchBody(p merge.Patch) gen.ProfilePatch {
	body := gen.ProfilePatch{
		Layer: gen.ProfilePatchLayer(p.Layer), Op: gen.ProfilePatchOp(p.Op), Path: p.Path, State: gen.ProfilePatchState(p.State),
		Base: jsonValue(p.Base), Value: jsonValue(p.Value), PendingUpstream: jsonValue(p.PendingUpstream),
	}
	if p.Conflict != "" {
		conflict := gen.ProfilePatchConflict(p.Conflict)
		body.Conflict = &conflict
	}
	return body
}

// jsonValue returns the canonical JSON of a present value, which encodes
// verbatim (so JSON null stays null), and nil for an absent one, which
// omitempty drops.
func jsonValue(v merge.Value) any {
	if v.IsAbsent() {
		return nil
	}
	return json.RawMessage(v.JSON())
}

func profileEntityProblem(err error, pointer string) error {
	var problemErr *httpapi.Problem
	var invalid *validate.Error
	switch {
	case errors.As(err, &problemErr):
		return err
	case ent.IsNotFound(err):
		return problem(http.StatusNotFound, "not_found", "Profile entity not found")
	case errors.Is(err, pcdstore.ErrPcdStaleRevision):
		return problem(http.StatusPreconditionFailed, "precondition_failed", "The profile entity changed. Reload it and try again.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return problem(http.StatusConflict, "profile_entity_unsupported", "This profile entity cannot be changed this way.")
	case errors.As(err, new(*pcdstore.ErrPcdReferenced)):
		var referenced *pcdstore.ErrPcdReferenced
		errors.As(err, &referenced)
		return problem(http.StatusConflict, "profile_entity_in_use", referenced.Error())
	case errors.Is(err, merge.ErrStaleConflict):
		return problem(http.StatusConflict, "conflict_not_pending", "A selected path has no pending conflict. Reload the entity and try again.")
	case errors.As(err, &invalid):
		fields := make([]httpapi.FieldError, len(invalid.Problems))
		for i, p := range invalid.Problems {
			fields[i] = httpapi.FieldError{Pointer: pointer + pointerToken(p.Path), Code: string(p.Code), Message: p.Message}
		}
		return invalidProfileEntity(fields)
	case errors.Is(err, merge.ErrInvalidPatch):
		// Merge messages name paths and operations, never values.
		return &httpapi.Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_profile_entity",
			Detail: strings.TrimPrefix(err.Error(), merge.ErrInvalidPatch.Error()+": ")}
	}
	return err
}

func invalidProfileEntity(fields []httpapi.FieldError) error {
	return &httpapi.Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_profile_entity",
		Detail: "The profile entity is not valid.", Errors: fields}
}

// pointerToken escapes a path as one JSON pointer token (RFC 6901).
func pointerToken(path string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(path)
}
