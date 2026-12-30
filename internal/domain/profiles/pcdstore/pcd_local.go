package pcdstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

// Local authoring (07-profiles §3.6, §3.8, §3.10, PRF-016, PRF-033,
// PRF-050). A local entity (origin local) has no upstream doc; its whole
// doc is the value of one entity-level create patch at path "create", in
// the draft layer when it is meant for publishing and in the local layer
// otherwise. Edits rewrite that value. Deleting an upstream entity stores an
// entity-level delete patch in the chosen layer: in the local layer it hides
// the entity, in the draft layer it is published as a DELETE.
//
// The Local database (kind local) has an empty upstream, so every write to
// it is a draft (PRF-016).

// ErrPcdReferenced reports a delete refused because something still uses
// the entity (PRF-050).
type ErrPcdReferenced struct{ Referrers []string }

func (e *ErrPcdReferenced) Error() string {
	return "profile entity is in use: " + strings.Join(e.Referrers, "; ")
}

// EffectivePcdDoc returns an entity's effective doc: the create patch's doc
// for a local entity, upstream otherwise, with the path-level patches
// merged on top. ok is false when an entity-level delete patch hides it.
func EffectivePcdDoc(state PcdEntityState) (map[string]merge.Value, bool, error) {
	if state.Delete != nil && state.Delete.Patch.State != merge.StatePending {
		return nil, false, nil
	}
	base := state.Upstream
	if state.Create != nil {
		base = state.Create.Doc
	}
	merged, err := merge.Merge(base, state.Patches, state.Strategy)
	if err != nil {
		return nil, false, err
	}
	return merged.Effective, true, nil
}

// PcdLocalCreate creates a local entity.
type PcdLocalCreate struct {
	DatabaseID int64
	Kind       merge.Aggregate
	// Layer is draft or local; the Local database always takes draft.
	Layer    merge.Layer
	Doc      map[string]merge.Value
	AuthorID string
}

// PcdLayerFor returns the layer a write to database goes to: the Local
// database takes only drafts (PRF-016), and a database that is not
// writable takes no drafts (PRF-036).
func PcdLayerFor(database *ent.PcdDatabase, requested merge.Layer) (merge.Layer, error) {
	if database.Kind == pcddatabase.KindLocal {
		return merge.LayerDraft, nil
	}
	if requested == merge.LayerDraft && !database.Writable {
		return "", fmt.Errorf("%w: database %d is not writable, so it takes no drafts", ErrPcdUnsupported, database.ID)
	}
	if requested == "" {
		return merge.LayerLocal, nil
	}
	return requested, nil
}

// CreatePcdLocalEntity validates and stores a new local entity
// (PRF-035), returning its id. References must resolve inside the same
// database (PRF-052) and the name must be unique case-insensitively within
// the database and kind (PRF-053).
func (repo *Repository) CreatePcdLocalEntity(ctx context.Context, tx *store.Tx, create PcdLocalCreate) (int64, error) {
	database, err := repo.lockPcdDatabase(ctx, tx, create.DatabaseID)
	if err != nil {
		return 0, err
	}
	layer, err := PcdLayerFor(database, create.Layer)
	if err != nil {
		return 0, err
	}
	db, err := repo.pcdValidationDatabase(ctx, tx, database.ID)
	if err != nil {
		return 0, err
	}
	if err := validate.CheckWrite(db, 0, create.Kind, nil, create.Doc); err != nil {
		return 0, err
	}
	name, err := docName(create.Doc)
	if err != nil {
		return 0, err
	}
	doc, err := encodeDoc(create.Doc)
	if err != nil {
		return 0, err
	}
	// A tombstoned upstream entity of the same name is reused, so a later
	// re-add keeps one identity (PRF-046).
	row, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(database.ID), pcdentity.KindEQ(pcdentity.Kind(create.Kind)),
		pcdentity.Name(name)).Only(ctx)
	switch {
	case ent.IsNotFound(err):
		row, err = tx.Catalog.PcdEntity.Create().SetDatabaseID(database.ID).SetKind(pcdentity.Kind(create.Kind)).SetName(name).
			SetNameFold(validate.FoldName(name)).SetOrigin(pcdentity.OriginLocal).SetUpstreamPresent(false).Save(ctx)
		if err != nil {
			return 0, err
		}
	case err != nil:
		return 0, err
	case row.Origin == pcdentity.OriginUpstream && !row.UpstreamPresent:
		if _, err := tx.Catalog.PcdPatch.Delete().Where(pcdpatch.EntityID(row.ID)).Exec(ctx); err != nil {
			return 0, err
		}
		if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetOrigin(pcdentity.OriginLocal).ClearUpstreamDoc().AddRevision(1).Exec(ctx); err != nil {
			return 0, err
		}
	default:
		return 0, &validate.Error{Problems: []validate.Problem{{Path: "name", Code: validate.CodeNameDuplicate, Message: "the name is already used in this database"}}}
	}
	value := doc
	patch := tx.Catalog.PcdPatch.Create().SetEntityID(row.ID).SetLayer(pcdpatch.Layer(layer)).SetOp(pcdpatch.OpCreate).
		SetPath(pcdCreatePath).SetValue(value)
	if create.AuthorID != "" {
		patch.SetAuthorID(create.AuthorID)
	}
	if err := patch.Exec(ctx); err != nil {
		return 0, err
	}
	if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: row.ID, Type: pcdevent.TypeCreated,
		Detail: map[string]any{"kind": string(create.Kind), "name": name, "layer": string(layer)}}); err != nil {
		return 0, err
	}
	if _, err := repo.MaterialisePcd(ctx, tx, database.ID); err != nil {
		return 0, err
	}
	return row.ID, nil
}

// lockPcdEntityAny locks the entity's database and checks the revision,
// for entities of any origin.
func (repo *Repository) lockPcdEntityAny(ctx context.Context, tx *store.Tx, id, expected int64) (*ent.PcdDatabase, PcdEntityState, error) {
	row, err := tx.Catalog.PcdEntity.Get(ctx, id)
	if err != nil {
		return nil, PcdEntityState{}, err
	}
	database, err := repo.lockPcdDatabase(ctx, tx, row.DatabaseID)
	if err != nil {
		return nil, PcdEntityState{}, err
	}
	if tx.IsPostgres() {
		if row, err = tx.Catalog.PcdEntity.Get(ctx, id); err != nil {
			return nil, PcdEntityState{}, err
		}
	}
	if row.Revision != expected {
		return nil, PcdEntityState{}, fmt.Errorf("%w: entity %d is at revision %d, the write expected %d", ErrPcdStaleRevision, id, row.Revision, expected)
	}
	row.Edges.Database = database
	rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).All(ctx)
	if err != nil {
		return nil, PcdEntityState{}, err
	}
	state, err := entityState(row, rows)
	return database, state, err
}

// editPcdLocalEntity rewrites a local entity's create patch (PRF-035).
func (repo *Repository) editPcdLocalEntity(ctx context.Context, tx *store.Tx, edit PcdEdit) (PcdWriteResult, error) {
	database, state, err := repo.lockPcdEntityAny(ctx, tx, edit.EntityID, edit.ExpectedRevision)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if state.Create == nil {
		return PcdWriteResult{}, fmt.Errorf("%w: entity %d has no create patch", ErrPcdUnsupported, state.ID)
	}
	db, err := repo.pcdValidationDatabase(ctx, tx, database.ID)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if err := validate.CheckWrite(db, state.ID, state.Kind, state.Create.Doc, edit.Candidate); err != nil {
		return PcdWriteResult{}, err
	}
	name, err := docName(edit.Candidate)
	if err != nil {
		return PcdWriteResult{}, err
	}
	before, err := encodeDoc(state.Create.Doc)
	if err != nil {
		return PcdWriteResult{}, err
	}
	after, err := encodeDoc(edit.Candidate)
	if err != nil {
		return PcdWriteResult{}, err
	}
	result := PcdWriteResult{Revision: state.Revision, Effective: edit.Candidate}
	if before == after {
		return result, nil
	}
	update := tx.Catalog.PcdPatch.UpdateOneID(state.Create.ID).SetValue(after)
	if edit.AuthorID != "" {
		update.SetAuthorID(edit.AuthorID)
	}
	if err := update.Exec(ctx); err != nil {
		return PcdWriteResult{}, err
	}
	n, err := tx.Catalog.PcdEntity.Update().Where(pcdentity.ID(state.ID), pcdentity.Revision(state.Revision)).
		SetName(name).SetNameFold(validate.FoldName(name)).AddRevision(1).Save(ctx)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if n != 1 {
		return PcdWriteResult{}, fmt.Errorf("%w: entity %d moved past revision %d", ErrPcdStaleRevision, state.ID, state.Revision)
	}
	result.Revision, result.Changed = state.Revision+1, true
	return result, repo.materialiseAfterWrite(ctx, tx, database.ID, result)
}

// PcdDelete deletes an entity (PRF-050).
type PcdDelete struct {
	EntityID         int64
	ExpectedRevision int64
	// Layer of the delete patch for an upstream entity; a local entity is
	// removed outright.
	Layer    merge.Layer
	AuthorID string
}

// DeletePcdEntity deletes a local entity, or stores a delete patch on an
// upstream entity. It is refused with *ErrPcdReferenced while a slot, rule
// or local entity uses the entity (PRF-050). A custom format that only
// upstream profiles score may be deleted; those scores become inert.
func (repo *Repository) DeletePcdEntity(ctx context.Context, tx *store.Tx, del PcdDelete) (PcdWriteResult, error) {
	if del.ExpectedRevision <= 0 {
		return PcdWriteResult{}, errNoRevision
	}
	if err := repo.refreshDetachedPcdEntityByID(ctx, tx, del.EntityID); err != nil {
		return PcdWriteResult{}, err
	}
	database, state, err := repo.lockPcdEntityAny(ctx, tx, del.EntityID, del.ExpectedRevision)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if state.Origin == pcdentity.OriginUpstream && !state.UpstreamPresent {
		return PcdWriteResult{}, &ent.NotFoundError{}
	}
	if state.Delete != nil {
		return PcdWriteResult{Revision: state.Revision}, nil
	}
	referrers, err := repo.pcdEntityReferrers(ctx, tx, database.ID, state)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if len(referrers) > 0 {
		return PcdWriteResult{}, &ErrPcdReferenced{Referrers: referrers}
	}
	detail := map[string]any{"kind": string(state.Kind), "name": state.Name}
	if state.Origin == pcdentity.OriginLocal || (state.Origin == pcdentity.OriginDetached && state.Create != nil) {
		if _, err := tx.Catalog.PcdPatch.Delete().Where(pcdpatch.EntityID(state.ID)).Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
		// Tombstone and materialise first: the materialised rows point at
		// the entity, and deleting it would orphan them (SET NULL).
		if err := tx.Catalog.PcdEntity.UpdateOneID(state.ID).SetOrigin(pcdentity.OriginUpstream).SetUpstreamPresent(false).
			AddRevision(1).Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
		if _, err := repo.MaterialisePcd(ctx, tx, database.ID); err != nil {
			return PcdWriteResult{}, err
		}
		if err := tx.Catalog.PcdEntity.DeleteOneID(state.ID).Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
		if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, Type: pcdevent.TypeDeleted, Detail: detail}); err != nil {
			return PcdWriteResult{}, err
		}
		return PcdWriteResult{Changed: true}, nil
	}
	layer, err := PcdLayerFor(database, del.Layer)
	if err != nil {
		return PcdWriteResult{}, err
	}
	create := tx.Catalog.PcdPatch.Create().SetEntityID(state.ID).SetLayer(pcdpatch.Layer(layer)).SetOp(pcdpatch.OpDelete).
		SetPath(pcdDeletePath)
	if upstream, err := encodeDoc(state.Upstream); err == nil && state.UpstreamPresent {
		create.SetBase(upstream)
	}
	if del.AuthorID != "" {
		create.SetAuthorID(del.AuthorID)
	}
	if err := create.Exec(ctx); err != nil {
		return PcdWriteResult{}, err
	}
	if err := tx.Catalog.PcdEntity.UpdateOneID(state.ID).AddRevision(1).Exec(ctx); err != nil {
		return PcdWriteResult{}, err
	}
	detail["layer"] = string(layer)
	if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: state.ID, Type: pcdevent.TypeDeleted, Detail: detail}); err != nil {
		return PcdWriteResult{}, err
	}
	result := PcdWriteResult{Revision: state.Revision + 1, Changed: true}
	return result, repo.materialiseAfterWrite(ctx, tx, database.ID, result)
}

// pcdEntityReferrers lists what uses an entity (PRF-050): slots and local
// profiles through its materialised rows, and the local entities and
// patches of its own database that reference it by id.
func (repo *Repository) pcdEntityReferrers(ctx context.Context, tx *store.Tx, databaseID int64, state PcdEntityState) ([]string, error) {
	var out []string
	row, err := tx.Catalog.PcdEntity.Get(ctx, state.ID)
	if err != nil {
		return nil, err
	}
	if used, err := repo.pcdReferenced(ctx, tx, row); err != nil {
		return nil, err
	} else if used {
		out = append(out, "a version slot or a profile outside the profile databases uses it")
	}
	others, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID), pcdentity.IDNEQ(state.ID)).WithDatabase().All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(others))
	for i, o := range others {
		ids[i] = o.ID
	}
	patches, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityIDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	byEntity := map[int64][]*ent.PcdPatch{}
	for _, p := range patches {
		byEntity[p.EntityID] = append(byEntity[p.EntityID], p)
	}
	for _, o := range others {
		rows := byEntity[o.ID]
		// Only local entities and user patches count: upstream docs that
		// reference the entity keep inert references (PRF-050).
		if o.Origin == pcdentity.OriginUpstream && len(rows) == 0 {
			continue
		}
		other, err := entityState(o, rows)
		if err != nil {
			return nil, err
		}
		var doc map[string]merge.Value
		if other.Create != nil {
			doc = other.Create.Doc
		} else {
			doc = map[string]merge.Value{}
			for _, p := range other.Patches {
				if !p.Value.IsAbsent() {
					doc[p.Path] = p.Value
				}
			}
		}
		if docReferences(doc, state.ID) {
			out = append(out, fmt.Sprintf("%s %q references it", o.Kind, o.Name))
		}
	}
	return out, nil
}

// docReferences reports whether a doc refers to entity id: a score path
// scores[<id>][…], or an object member regex, profile or delay_profile
// holding the id.
func docReferences(doc map[string]merge.Value, id int64) bool {
	key := "[" + strconv.FormatInt(id, 10) + "]"
	for path, v := range doc {
		if strings.HasPrefix(path, "scores"+key) {
			return true
		}
		if path == "delay_profile" || path == "profile" {
			var n int64
			if json.Unmarshal(v.JSON(), &n) == nil && n == id {
				return true
			}
		}
		var obj map[string]any
		if json.Unmarshal(v.JSON(), &obj) == nil {
			for _, field := range []string{"regex", "profile", "delay_profile"} {
				if f, ok := obj[field].(float64); ok && int64(f) == id {
					return true
				}
			}
		}
	}
	return false
}

// PcdDraft is one stored draft-layer patch (PRF-056).
type PcdDraft struct {
	PatchID    int64
	EntityID   int64
	EntityKind merge.Aggregate
	EntityName string
	Patch      merge.Patch
	AuthorID   string
}

// ListPcdDrafts returns every draft-layer patch of a database, by entity
// then path.
func (repo *Repository) ListPcdDrafts(ctx context.Context, databaseID int64) ([]PcdDraft, error) {
	if err := repo.pcdDatabaseExists(ctx, databaseID); err != nil {
		return nil, err
	}
	rows, err := repo.db.Catalog.PcdPatch.Query().Where(pcdpatch.LayerEQ(pcdpatch.LayerDraft),
		pcdpatch.HasEntityWith(pcdentity.DatabaseID(databaseID))).WithEntity().
		Order(ent.Asc(pcdpatch.FieldEntityID), ent.Asc(pcdpatch.FieldPath)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PcdDraft, 0, len(rows))
	for _, r := range rows {
		p, err := patchFromRow(r)
		if err != nil {
			return nil, err
		}
		d := PcdDraft{PatchID: r.ID, EntityID: r.EntityID, EntityKind: merge.Aggregate(r.Edges.Entity.Kind), EntityName: r.Edges.Entity.Name, Patch: p}
		if r.AuthorID != nil {
			d.AuthorID = *r.AuthorID
		}
		out = append(out, d)
	}
	return out, nil
}

// DiscardPcdDrafts deletes draft patches of a database. Discarding the
// create draft of a local entity deletes the entity, which is refused
// while something references it.
func (repo *Repository) DiscardPcdDrafts(ctx context.Context, tx *store.Tx, databaseID int64, patchIDs []int64) (int, error) {
	database, err := repo.lockPcdDatabase(ctx, tx, databaseID)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.IDIn(patchIDs...), pcdpatch.LayerEQ(pcdpatch.LayerDraft),
		pcdpatch.HasEntityWith(pcdentity.DatabaseID(database.ID))).All(ctx)
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if r.Op == pcdpatch.OpCreate {
			entity, err := tx.Catalog.PcdEntity.Get(ctx, r.EntityID)
			if err != nil {
				return 0, err
			}
			if _, err := repo.DeletePcdEntity(ctx, tx, PcdDelete{EntityID: entity.ID, ExpectedRevision: entity.Revision}); err != nil {
				return 0, err
			}
			continue
		}
		if err := tx.Catalog.PcdPatch.DeleteOneID(r.ID).Exec(ctx); err != nil {
			return 0, err
		}
		if err := tx.Catalog.PcdEntity.UpdateOneID(r.EntityID).AddRevision(1).Exec(ctx); err != nil {
			return 0, err
		}
	}
	if len(rows) > 0 {
		if _, err := repo.MaterialisePcd(ctx, tx, database.ID); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// reconcileLocalCreate handles an upstream doc that arrives for an entity
// that holds a create patch (PRF-041 duplicate_key, PRF-048, PRF-061):
// equal docs satisfy the create (a published draft); otherwise a draft
// always pends (PRF-043) and a local create follows the database strategy.
func (repo *Repository) reconcileLocalCreate(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, row *ent.PcdEntity, state PcdEntityState,
	doc map[string]merge.Value, encoded string, stats *PcdPullCounters,
) error {
	create := state.Create
	value, err := encodeDoc(create.Doc)
	if err != nil {
		return err
	}
	strategy := merge.Strategy(database.ConflictStrategy)
	if create.Patch.Layer == merge.LayerDraft {
		strategy = merge.StrategyAsk
	}
	switch {
	case value == encoded || docContains(doc, create.Doc):
		stats.Satisfied++
		return repo.attachLocalCreate(ctx, tx, database.ID, row.ID, state, doc, encoded, false, pcdevent.TypeSatisfied, string(merge.ClassSatisfied))
	case strategy == merge.StrategyAlign:
		return repo.attachLocalCreate(ctx, tx, database.ID, row.ID, state, doc, encoded, false, pcdevent.TypeAligned, "duplicate_key")
	case strategy == merge.StrategyOverride:
		return repo.attachLocalCreate(ctx, tx, database.ID, row.ID, state, doc, encoded, true, pcdevent.TypeRebased, "duplicate_key")
	}
	stats.Conflicts++
	if err := tx.Catalog.PcdPatch.UpdateOneID(create.ID).SetState(pcdpatch.StatePending).
		SetConflictReason(pcdpatch.ConflictReasonDuplicateKey).SetPendingUpstream(encoded).Exec(ctx); err != nil {
		return err
	}
	if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetUpstreamPresent(true).SetUpstreamDoc(encoded).AddRevision(1).Exec(ctx); err != nil {
		return err
	}
	return repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: row.ID, Type: pcdevent.TypePending,
		Detail: map[string]any{"path": pcdCreatePath, "layer": string(create.Patch.Layer), "class": "duplicate_key"}})
}

// docContains reports whether every field of sub has the same value in doc:
// a published create whose upstream decode added defaults (PRF-061).
func docContains(doc, sub map[string]merge.Value) bool {
	for path, v := range sub {
		if doc[path] != v {
			return false
		}
	}
	return true
}

// attachLocalCreate attaches a local entity to the upstream doc of the same
// name. keep converts the create into field patches in its layer, so the
// user's values stay in effect (the override action); otherwise the create
// is dropped and upstream takes effect (align, or satisfied).
func (repo *Repository) attachLocalCreate(ctx context.Context, tx *store.Tx, databaseID, id int64, state PcdEntityState, doc map[string]merge.Value,
	encoded string, keep bool, event pcdevent.Type, class string,
) error {
	create := state.Create
	if err := tx.Catalog.PcdPatch.DeleteOneID(create.ID).Exec(ctx); err != nil {
		return err
	}
	if keep {
		edit, err := merge.Edit(state.Kind, create.Patch.Layer, doc, nil, create.Doc)
		if err != nil {
			return err
		}
		for _, p := range edit.Patches {
			if err := tx.Catalog.PcdPatch.Create().SetEntityID(id).SetLayer(pcdpatch.Layer(p.Layer)).SetOp(pcdpatch.Op(p.Op)).
				SetPath(p.Path).SetNillableBase(text(p.Base)).SetNillableValue(text(p.Value)).Exec(ctx); err != nil {
				return err
			}
		}
	}
	if err := tx.Catalog.PcdEntity.UpdateOneID(id).SetOrigin(pcdentity.OriginUpstream).SetUpstreamPresent(true).
		SetUpstreamDoc(encoded).AddRevision(1).Exec(ctx); err != nil {
		return err
	}
	return repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: databaseID, EntityID: id, Type: event,
		Detail: map[string]any{"path": pcdCreatePath, "layer": string(create.Patch.Layer), "class": class}})
}

// PcdPullCounters are the counts reconcileLocalCreate adds to a pull.
type PcdPullCounters struct{ Satisfied, Conflicts int }

// ResolvePcdLocalCreate resolves a pending duplicate_key create (PRF-042):
// keep applies the override action and take the align action, against the
// upstream doc current at resolution time.
func (repo *Repository) ResolvePcdLocalCreate(ctx context.Context, tx *store.Tx, id, expected int64, resolution merge.Resolution) error {
	database, state, err := repo.lockPcdEntityAny(ctx, tx, id, expected)
	if err != nil {
		return err
	}
	if state.Create == nil || state.Create.Patch.State != merge.StatePending {
		return merge.ErrStaleConflict
	}
	row, err := tx.Catalog.PcdEntity.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.UpstreamDoc == nil {
		return merge.ErrStaleConflict
	}
	doc, err := decodeDoc(row.UpstreamDoc)
	if err != nil {
		return err
	}
	if err := repo.attachLocalCreate(ctx, tx, database.ID, id, state, doc, *row.UpstreamDoc, resolution == merge.ResolutionKeep,
		pcdevent.TypeResolved, string(resolution)); err != nil {
		return err
	}
	_, err = repo.MaterialisePcd(ctx, tx, database.ID)
	return err
}
