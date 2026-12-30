package profiles

import (
	"context"
	"encoding/json"
	"fmt"
	stdmaps "maps"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

// CreateProfileEntity creates a local entity (PRF-035): in the local layer
// by default, in the draft layer for publishing. The Local database always
// takes drafts (PRF-016).
func (app *Service) CreateProfileEntity(ctx context.Context, databaseID int64, kind merge.Aggregate, layer merge.Layer, doc map[string]merge.Value, author string,
	authorizeDraft func(context.Context) error, project func(pcdstore.PcdEntityState) error,
) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		database, err := tx.Catalog.PcdDatabase.Get(ctx, databaseID)
		if err != nil {
			return err
		}
		if target, err := pcdstore.PcdLayerFor(database, layer); err != nil {
			return err
		} else if target == merge.LayerDraft {
			if err := authorizeDraft(ctx); err != nil {
				return err
			}
		}
		id, err := app.repo.CreatePcdLocalEntity(ctx, tx, pcdstore.PcdLocalCreate{DatabaseID: databaseID, Kind: kind, Layer: layer, Doc: doc, AuthorID: author})
		if err != nil {
			return err
		}
		after, err := app.repo.LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := project(after); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileEntityTarget + ".created", TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: after.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"kind": string(kind), "layer": string(layer)}})
	})
}

// DeleteProfileEntity deletes a local entity, or stores a delete patch on
// an upstream one in the chosen layer (PRF-050).
func (app *Service) DeleteProfileEntity(ctx context.Context, id, revision int64, target merge.Layer, author string) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		before, err := app.repo.LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := app.repo.DeletePcdEntity(ctx, tx, pcdstore.PcdDelete{EntityID: id, ExpectedRevision: revision, Layer: target, AuthorID: author}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileEntityTarget + ".deleted", TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: before.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"origin": string(before.Origin), "layer": string(target)}})
	})
}

// WriteProfileEntity runs one local-layer write with its audit event in a
// single transaction, then returns the entity as committed. Any error,
// including a failed audit insert, rolls the patch change back.
func (app *Service) WriteProfileEntity(ctx context.Context, id int64, action string,
	write func(*pcdstore.Repository, *store.Tx) (pcdstore.PcdWriteResult, error),
	project func(pcdstore.PcdEntityState, pcdstore.PcdWriteResult) error,
) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		before, err := app.repo.LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		result, err := write(app.repo, tx)
		if err != nil {
			return err
		}
		after, err := app.repo.LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := project(after, result); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{
			Action: profileEntityTarget + "." + action, TargetType: profileEntityTarget, TargetID: fmt.Sprint(id),
			TargetName: before.Name, Outcome: auditevent.OutcomeOk, Diff: patchDiff(before, after),
		})
	})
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
			old[key] = auditPatch(a)
		}
		if inB {
			next[key] = auditPatch(b)
		}
	}
	return map[string]any{
		"revision": map[string]any{"before": before.Revision, "after": after.Revision},
		"before":   old, "after": next,
	}
}

const profileEntityTarget = "profile_entity"

func auditPatch(p merge.Patch) map[string]any {
	out := map[string]any{
		"layer": p.Layer, "op": p.Op, "path": p.Path, "state": p.State,
	}
	if !p.Base.IsAbsent() {
		out["base"] = json.RawMessage(p.Base.JSON())
	}
	if !p.Value.IsAbsent() {
		out["value"] = json.RawMessage(p.Value.JSON())
	}
	if !p.PendingUpstream.IsAbsent() {
		out["pendingUpstream"] = json.RawMessage(p.PendingUpstream.JSON())
	}
	if p.Conflict != "" {
		out["conflict"] = p.Conflict
	}
	return out
}
