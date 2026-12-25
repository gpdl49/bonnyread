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

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/pcdentity"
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
// Not served yet: the draft layer (its profile:execute:publish permission
// facet is not defined, OPN-205) and local and detached entities. Database,
// entity and conflict listings are in profile_listings.go.

const profileEntityTarget = "profile_entity"

func (app *App) GetProfileEntity(ctx context.Context, id int64) (gen.ProfileEntity, error) {
	state, err := app.store.ReadPcdEntity(ctx, id)
	if err != nil {
		return gen.ProfileEntity{}, profileEntityProblem(err, "")
	}
	return profileEntityBody(state)
}

func (app *App) ReplaceProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityInput) (gen.ProfileEntityWrite, error) {
	candidate := make(map[string]merge.Value, len(input.Doc))
	var fields []httpapi.FieldError
	for _, path := range slices.Sorted(stdmaps.Keys(input.Doc)) {
		v, err := merge.ParseValue(input.Doc[path])
		if err != nil {
			fields = append(fields, httpapi.FieldError{Pointer: "/doc/" + pointerToken(path), Code: "value_type", Message: "The value is not valid JSON."})
			continue
		}
		candidate[path] = v
	}
	if len(fields) > 0 {
		return gen.ProfileEntityWrite{}, invalidProfileEntity(fields)
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "edited", "/doc/", func(tx *store.Tx, revision int64, author string) (store.PcdWriteResult, error) {
		return tx.EditPcdEntity(ctx, store.PcdEdit{EntityID: id, ExpectedRevision: revision, Layer: merge.LayerLocal, Candidate: candidate, AuthorID: author})
	})
}

func (app *App) ResetProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityResetInput) (gen.ProfileEntityWrite, error) {
	var paths []string
	if input.Paths != nil {
		paths = append([]string{}, *input.Paths...)
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "reset", "/effective/", func(tx *store.Tx, revision int64, _ string) (store.PcdWriteResult, error) {
		return tx.ResetPcdEntity(ctx, store.PcdReset{EntityID: id, ExpectedRevision: revision, Layer: merge.LayerLocal, Paths: paths})
	})
}

func (app *App) ResolveProfileEntityConflicts(ctx context.Context, id int64, ifMatch string, input gen.ProfileConflictResolutionInput) (gen.ProfileEntityWrite, error) {
	requests := make([]merge.ResolutionRequest, len(input.Resolutions))
	for i, r := range input.Resolutions {
		requests[i] = merge.ResolutionRequest{Layer: merge.LayerLocal, Path: r.Path, Resolution: merge.Resolution(r.Resolution)}
	}
	return app.writeProfileEntity(ctx, id, ifMatch, "conflicts_resolved", "/effective/", func(tx *store.Tx, revision int64, author string) (store.PcdWriteResult, error) {
		return tx.ResolvePcdConflicts(ctx, store.PcdResolution{EntityID: id, ExpectedRevision: revision, Requests: requests, AuthorID: author})
	})
}

// writeProfileEntity runs one local-layer write with its audit event in a
// single transaction, then returns the entity as committed. Any error,
// including a failed audit insert, rolls the patch change back.
func (app *App) writeProfileEntity(ctx context.Context, id int64, ifMatch, action, pointer string,
	write func(tx *store.Tx, revision int64, author string) (store.PcdWriteResult, error),
) (gen.ProfileEntityWrite, error) {
	revision := httpapi.ParseProfileEntityETag(ifMatch)
	if revision == 0 {
		return gen.ProfileEntityWrite{}, problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not name a profile entity revision.")
	}
	author := httpapi.RequestMetaFrom(ctx).Principal.UserID
	var body gen.ProfileEntityWrite
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		before, err := tx.LoadPcdEntity(ctx, id)
		if err != nil {
			return err
		}
		result, err := write(tx, revision, author)
		if err != nil {
			return err
		}
		after, err := tx.LoadPcdEntity(ctx, id)
		if err != nil {
			return err
		}
		entity, err := profileEntityBody(after)
		if err != nil {
			return err
		}
		body = gen.ProfileEntityWrite{Entity: entity, Changed: result.Changed, Shadowed: append([]string{}, result.Shadowed...)}
		return audit.record(auditRecord{
			action: profileEntityTarget + "." + action, targetType: profileEntityTarget, targetID: fmt.Sprint(id),
			targetName: before.Name, outcome: auditevent.OutcomeOk, diff: patchDiff(before, after),
		})
	})
	if err != nil {
		return gen.ProfileEntityWrite{}, profileEntityProblem(err, pointer)
	}
	return body, nil
}

// patchDiff is the audit diff of a write: the revisions and every stored
// patch that changed, keyed by layer and path, before and after.
func patchDiff(before, after store.PcdEntityState) map[string]any {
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

func profileEntityBody(state store.PcdEntityState) (gen.ProfileEntity, error) {
	if state.Origin != pcdentity.OriginUpstream || !state.UpstreamPresent {
		return gen.ProfileEntity{}, problem(http.StatusConflict, "profile_entity_unsupported",
			"Only entities that upstream still has are served; local and detached entities are not.")
	}
	merged, err := merge.Merge(state.Upstream, state.Patches, state.Strategy)
	if err != nil {
		return gen.ProfileEntity{}, err
	}
	body := gen.ProfileEntity{
		Id: state.ID, DatabaseId: state.DatabaseID, Kind: gen.ProfileAggregate(state.Kind), Name: state.Name,
		Origin: gen.ProfileEntityOrigin(state.Origin), Revision: state.Revision,
		Strategy: gen.ProfileEntityStrategy(state.Strategy), Writable: state.Writable,
		Effective: make(map[string]any, len(merged.Effective)),
		Patches:   make([]gen.ProfilePatch, 0, len(state.Patches)),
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
	case errors.Is(err, store.ErrPcdStaleRevision):
		return problem(http.StatusPreconditionFailed, "precondition_failed", "The profile entity changed. Reload it and try again.")
	case errors.Is(err, store.ErrPcdUnsupported):
		return problem(http.StatusConflict, "profile_entity_unsupported", "This profile entity cannot be changed this way.")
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
