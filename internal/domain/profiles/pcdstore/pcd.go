package pcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

// PCD patch storage (07-profiles §3.6, §3.7, PRF-104). Each write runs inside
// the caller's Transact: it locks the PcdDatabase row, checks the entity
// revision the caller read, computes the change with the pure merge and
// validate packages, re-merges only that entity and stores the resulting
// patch set. Any error leaves the transaction to roll back, so no partial
// patch set is ever committed.
//
// Effective rows, PcdEvent rows and the profiles.changed event are not
// written yet: the result reports the effective state and merge events for
// the caller.

// ErrPcdStaleRevision reports a write prepared against an entity revision
// that is no longer current: another write or a pull committed in between.
var ErrPcdStaleRevision = errors.New("profile entity changed since it was read")

var errNoRevision = fmt.Errorf("%w: a write must name the revision it was prepared against", ErrPcdStaleRevision)

// ErrPcdUnsupported reports a write this slice refuses: local or detached
// entities (whole-entity create patches), entities that upstream removed,
// and drafts on a database that is not writable (PRF-036).
var ErrPcdUnsupported = errors.New("profile entity is not editable by path")

// PcdDatabaseSpec describes a linked profile database.
type PcdDatabaseSpec struct {
	Name      string
	ShortName string
	Kind      pcddatabase.Kind
	Strategy  merge.Strategy
	Writable  bool
}

// PcdEntityState is one entity as stored.
type PcdEntityState struct {
	ID         int64
	DatabaseID int64
	Kind       merge.Aggregate
	Name       string
	Origin     pcdentity.Origin
	// UpstreamPresent is false once upstream removed the entity.
	UpstreamPresent bool
	Revision        int64
	Strategy        merge.Strategy
	// Writable reports whether the database accepts draft-layer writes.
	Writable bool
	Upstream map[string]merge.Value
	// Patches holds every stored path-level patch of the entity, sorted by
	// path, then draft before local.
	Patches []merge.Patch
	// Create is the entity-level create patch of a local entity, whose
	// value is the whole doc (PRF-033); Delete is an entity-level delete
	// (tombstone) patch on an upstream entity. Either may be nil.
	Create, Delete *PcdEntityPatch
}

// PcdEntityPatch is an entity-level create or delete patch.
type PcdEntityPatch struct {
	ID    int64
	Patch merge.Patch
	// Doc is the decoded value of a create patch.
	Doc map[string]merge.Value
}

// PcdEdit is a user write of one entity (PRF-035). Candidate maps each present
// path of the edited entity to its value (see merge.Edit).
type PcdEdit struct {
	EntityID int64
	// ExpectedRevision is the revision the candidate was prepared against.
	ExpectedRevision int64
	Layer            merge.Layer
	Candidate        map[string]merge.Value
	// AuthorID is the user recorded on the patches this write changes;
	// empty for none.
	AuthorID string
}

// PcdResolution resolves pending conflicts of one entity (PRF-042).
type PcdResolution struct {
	EntityID         int64
	ExpectedRevision int64
	Requests         []merge.ResolutionRequest
	AuthorID         string
}

// PcdReset removes patches from one layer of an upstream entity (PRF-037).
type PcdReset struct {
	EntityID         int64
	ExpectedRevision int64
	Layer            merge.Layer
	// Nil Paths resets the whole layer. An empty non-nil slice resets nothing.
	Paths []string
}

// PcdWriteResult is the committed state after a write.
type PcdWriteResult struct {
	// Revision is the entity revision after the write. It is unchanged when
	// the write changed no stored patch.
	Revision  int64
	Changed   bool
	Effective map[string]merge.Value
	// Outcomes are the merge outcomes of the re-merge, including the
	// events to record.
	Outcomes []merge.Outcome
	// Shadowed lists the paths whose effective value still differs from the
	// candidate (merge.Edit). Set only for edits.
	Shadowed []string
	// Patches is the stored patch set after the write, as LoadPcdEntity
	// returns it.
	Patches []merge.Patch
}

// CreatePcdDatabase stores a linked profile database.
func (repo *Repository) CreatePcdDatabase(ctx context.Context, tx *store.Tx, spec PcdDatabaseSpec) (int64, error) {
	strategy := spec.Strategy
	if strategy == "" {
		strategy = merge.StrategyOverride
	}
	row, err := tx.Catalog.PcdDatabase.Create().SetName(spec.Name).SetShortName(spec.ShortName).SetKind(spec.Kind).
		SetConflictStrategy(pcddatabase.ConflictStrategy(strategy)).SetWritable(spec.Writable).Save(ctx)
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// CreatePcdEntity seeds an upstream entity in an unpinned database.
// Its name is upstream["name"], which must be a JSON string.
func (repo *Repository) CreatePcdEntity(ctx context.Context, tx *store.Tx, databaseID int64, kind merge.Aggregate, upstream map[string]merge.Value) (int64, error) {
	database, err := repo.lockPcdDatabase(ctx, tx, databaseID)
	if err != nil {
		return 0, err
	}
	if database.PinnedCommit != nil {
		return 0, fmt.Errorf("%w: database %d has a recorded pin", ErrPcdUnsupported, databaseID)
	}
	name, err := docName(upstream)
	if err != nil {
		return 0, err
	}
	doc, err := encodeDoc(upstream)
	if err != nil {
		return 0, err
	}
	row, err := tx.Catalog.PcdEntity.Create().SetDatabaseID(databaseID).SetKind(pcdentity.Kind(kind)).SetName(name).
		SetNameFold(validate.FoldName(name)).SetUpstreamDoc(doc).Save(ctx)
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// LoadPcdEntity reads one entity with its stored patches.
func (repo *Repository) LoadPcdEntity(ctx context.Context, tx *store.Tx, id int64) (PcdEntityState, error) {
	row, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.ID(id)).WithDatabase().Only(ctx)
	if err != nil {
		return PcdEntityState{}, err
	}
	rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).All(ctx)
	if err != nil {
		return PcdEntityState{}, err
	}
	return entityState(row, rows)
}

// ReadPcdEntity reads one entity with its stored patches outside a write
// transaction. It reads the entity row before the patches, so a write that
// commits in between leaves the returned revision older than the patches,
// never newer: a write prepared against it fails its revision check instead
// of overwriting a state the reader did not see.
func (repo *Repository) ReadPcdEntity(ctx context.Context, id int64) (PcdEntityState, error) {
	row, err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.ID(id)).WithDatabase().Only(ctx)
	if err != nil {
		return PcdEntityState{}, err
	}
	rows, err := repo.db.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).All(ctx)
	if err != nil {
		return PcdEntityState{}, err
	}
	return entityState(row, rows)
}

// EditPcdEntity stores a user write into one layer (PRF-035, PRF-036): it
// validates the candidate through validate.CheckEdit, re-merges only this
// entity and stores the patch set. Patches of other layers and entities,
// pending conflicts the write does not touch, and authorship of unchanged
// patches are preserved.
func (repo *Repository) EditPcdEntity(ctx context.Context, tx *store.Tx, edit PcdEdit) (PcdWriteResult, error) {
	if edit.ExpectedRevision <= 0 {
		return PcdWriteResult{}, errNoRevision
	}
	if row, err := tx.Catalog.PcdEntity.Get(ctx, edit.EntityID); err != nil {
		return PcdWriteResult{}, err
	} else if row.Origin == pcdentity.OriginLocal {
		return repo.editPcdLocalEntity(ctx, tx, edit)
	} else if row.Origin == pcdentity.OriginDetached {
		// A detached entity is edited as the local create it becomes.
		if err := repo.refreshDetachedPcdEntityByID(ctx, tx, edit.EntityID); err != nil {
			return PcdWriteResult{}, err
		}
		return repo.editPcdLocalEntity(ctx, tx, edit)
	}
	state, rows, err := repo.lockPcdEntity(ctx, tx, edit.EntityID, edit.ExpectedRevision)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if state.Delete != nil {
		return PcdWriteResult{}, fmt.Errorf("%w: entity %d is deleted in the %s layer", ErrPcdUnsupported, state.ID, state.Delete.Patch.Layer)
	}
	// The caller checks profiles:author and the "edit as draft" choice.
	if edit.Layer == merge.LayerDraft && !state.Writable {
		return PcdWriteResult{}, fmt.Errorf("%w: database %d is not writable, so it takes no drafts", ErrPcdUnsupported, state.DatabaseID)
	}
	db, err := repo.pcdValidationDatabase(ctx, tx, state.DatabaseID)
	if err != nil {
		return PcdWriteResult{}, err
	}
	change, err := validate.CheckEdit(db, state.ID, state.Kind, edit.Layer, state.Strategy, state.Upstream, state.Patches, edit.Candidate)
	if err != nil {
		return PcdWriteResult{}, err
	}
	next := make([]merge.Patch, 0, len(state.Patches)+len(change.Patches))
	for _, p := range state.Patches {
		if p.Layer != edit.Layer {
			next = append(next, p)
		}
	}
	next = append(next, change.Patches...)
	merged, err := merge.Merge(state.Upstream, next, state.Strategy)
	if err != nil {
		return PcdWriteResult{}, err
	}
	authored := func(p merge.Patch) bool { return p.Layer == edit.Layer }
	result, err := repo.storePcdOutcomes(ctx, tx, state, rows, merged, edit.AuthorID, authored, false)
	if err != nil {
		return PcdWriteResult{}, err
	}
	result.Shadowed = change.Shadowed
	return result, repo.materialiseAfterWrite(ctx, tx, state.DatabaseID, result)
}

// ResolvePcdConflicts applies a batch of conflict resolutions to one entity
// (PRF-042) through validate.CheckResolution. A stale selection fails the
// whole batch with merge.ErrStaleConflict.
func (repo *Repository) ResolvePcdConflicts(ctx context.Context, tx *store.Tx, resolution PcdResolution) (PcdWriteResult, error) {
	if resolution.ExpectedRevision <= 0 {
		return PcdWriteResult{}, errNoRevision
	}
	state, rows, err := repo.lockPcdEntity(ctx, tx, resolution.EntityID, resolution.ExpectedRevision)
	if err != nil {
		return PcdWriteResult{}, err
	}
	db, err := repo.pcdValidationDatabase(ctx, tx, state.DatabaseID)
	if err != nil {
		return PcdWriteResult{}, err
	}
	resolved, err := validate.CheckResolution(db, state.ID, state.Kind, state.Upstream, state.Patches, state.Strategy, resolution.Requests)
	if err != nil {
		return PcdWriteResult{}, err
	}
	selected := make(map[[2]string]bool, len(resolution.Requests))
	for _, r := range resolution.Requests {
		selected[[2]string{string(r.Layer), r.Path}] = true
	}
	authored := func(p merge.Patch) bool { return selected[[2]string{string(p.Layer), p.Path}] }
	result, err := repo.storePcdOutcomes(ctx, tx, state, rows, resolved, resolution.AuthorID, authored, false)
	if err != nil {
		return PcdWriteResult{}, err
	}
	return result, repo.materialiseAfterWrite(ctx, tx, state.DatabaseID, result)
}

// ResetPcdEntity removes the selected layer patches and validates the new
// effective state under the same database lock and revision guard as edits.
func (repo *Repository) ResetPcdEntity(ctx context.Context, tx *store.Tx, reset PcdReset) (PcdWriteResult, error) {
	if reset.ExpectedRevision <= 0 {
		return PcdWriteResult{}, errNoRevision
	}
	state, rows, err := repo.lockPcdEntity(ctx, tx, reset.EntityID, reset.ExpectedRevision)
	if err != nil {
		return PcdWriteResult{}, err
	}
	if reset.Layer == merge.LayerDraft && !state.Writable {
		return PcdWriteResult{}, fmt.Errorf("%w: database %d is not writable, so it takes no drafts", ErrPcdUnsupported, state.DatabaseID)
	}
	db, err := repo.pcdValidationDatabase(ctx, tx, state.DatabaseID)
	if err != nil {
		return PcdWriteResult{}, err
	}
	merged, err := validate.CheckReset(db, state.ID, state.Kind, reset.Layer, state.Strategy, state.Upstream, state.Patches, reset.Paths)
	if err != nil {
		return PcdWriteResult{}, err
	}
	result, err := repo.storePcdOutcomes(ctx, tx, state, rows, merged, "", nil, false)
	if err != nil {
		return PcdWriteResult{}, err
	}
	return result, repo.materialiseAfterWrite(ctx, tx, state.DatabaseID, result)
}

// UpdatePcdUpstream updates a single upstream document in an unpinned
// database. Use RefreshPcdUpstream to change documents at a recorded pin.
func (repo *Repository) UpdatePcdUpstream(ctx context.Context, tx *store.Tx, id int64, upstream map[string]merge.Value) (PcdWriteResult, error) {
	state, rows, err := repo.lockPcdEntity(ctx, tx, id, 0)
	if err != nil {
		return PcdWriteResult{}, err
	}
	result, err := repo.updatePcdUpstream(ctx, tx, state, rows, upstream)
	if err != nil {
		return PcdWriteResult{}, err
	}
	return result, repo.materialiseAfterWrite(ctx, tx, state.DatabaseID, result)
}

// updatePcdUpstream re-merges the current patches under the database's
// strategy. The caller holds the database lock and has checked revisions.
func (repo *Repository) updatePcdUpstream(ctx context.Context, tx *store.Tx, state PcdEntityState, rows []*ent.PcdPatch, upstream map[string]merge.Value) (PcdWriteResult, error) {
	name, err := docName(upstream)
	if err != nil {
		return PcdWriteResult{}, err
	}
	doc, err := encodeDoc(upstream)
	if err != nil {
		return PcdWriteResult{}, err
	}
	merged, err := merge.Merge(upstream, state.Patches, state.Strategy)
	if err != nil {
		return PcdWriteResult{}, err
	}
	previous, err := encodeDoc(state.Upstream)
	if err != nil {
		return PcdWriteResult{}, err
	}
	docChanged := previous != doc || name != state.Name
	if docChanged {
		if err := tx.Catalog.PcdEntity.UpdateOneID(state.ID).SetUpstreamDoc(doc).SetName(name).
			SetNameFold(validate.FoldName(name)).Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
	}
	result, err := repo.storePcdOutcomes(ctx, tx, state, rows, merged, "", func(merge.Patch) bool { return false }, docChanged)
	if err != nil {
		return PcdWriteResult{}, err
	}
	return result, nil
}

// lockPcdEntity serialises the write with pulls and other writes of the
// entity's database (PRF-104) and checks the caller's revision. A zero
// revision is reserved for unpinned updates. SQLite transactions already
// hold the writer lock.
func (repo *Repository) lockPcdEntity(ctx context.Context, tx *store.Tx, id, expected int64) (PcdEntityState, []*ent.PcdPatch, error) {
	row, err := tx.Catalog.PcdEntity.Get(ctx, id)
	if err != nil {
		return PcdEntityState{}, nil, err
	}
	database, err := repo.lockPcdDatabase(ctx, tx, row.DatabaseID)
	if err != nil {
		return PcdEntityState{}, nil, err
	}
	if expected == 0 && database.PinnedCommit != nil {
		return PcdEntityState{}, nil, fmt.Errorf("%w: database %d has a recorded pin", ErrPcdUnsupported, database.ID)
	}
	// Re-read after locking on PostgreSQL: a previous writer may have committed.
	if tx.IsPostgres() {
		if row, err = tx.Catalog.PcdEntity.Get(ctx, id); err != nil {
			return PcdEntityState{}, nil, err
		}
	}
	return repo.loadPcdEntityForWrite(ctx, tx, database, row, expected)
}

func (repo *Repository) lockPcdDatabase(ctx context.Context, tx *store.Tx, id int64) (*ent.PcdDatabase, error) {
	if tx.IsPostgres() {
		if _, err := tx.SQL.ExecContext(ctx, "SELECT id FROM pcd_databases WHERE id = $1 FOR UPDATE", id); err != nil {
			return nil, err
		}
	}
	return tx.Catalog.PcdDatabase.Get(ctx, id)
}

func (repo *Repository) loadPcdEntityForWrite(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, row *ent.PcdEntity, expected int64) (PcdEntityState, []*ent.PcdPatch, error) {
	id := row.ID
	if expected != 0 && row.Revision != expected {
		return PcdEntityState{}, nil, fmt.Errorf("%w: entity %d is at revision %d, the write expected %d", ErrPcdStaleRevision, id, row.Revision, expected)
	}
	if row.Origin != pcdentity.OriginUpstream || !row.UpstreamPresent {
		return PcdEntityState{}, nil, fmt.Errorf("%w: entity %d has origin %s", ErrPcdUnsupported, id, row.Origin)
	}
	row.Edges.Database = database
	rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).All(ctx)
	if err != nil {
		return PcdEntityState{}, nil, err
	}
	state, err := entityState(row, rows)
	// Entity-level patches are not part of a path re-merge; the caller
	// handles them.
	return state, pathRows(rows), err
}

// The paths of entity-level create and delete patches (merge's pseudo-paths).
const (
	pcdCreatePath = "create"
	pcdDeletePath = "delete"
)

func entityPath(path string) bool { return path == pcdCreatePath || path == pcdDeletePath }

func pathRows(rows []*ent.PcdPatch) []*ent.PcdPatch {
	out := make([]*ent.PcdPatch, 0, len(rows))
	for _, r := range rows {
		if !entityPath(r.Path) {
			out = append(out, r)
		}
	}
	return out
}

// pcdValidationDatabase lists the effective identities of every entity of
// one database, with names after their draft and local patches.
func (repo *Repository) pcdValidationDatabase(ctx context.Context, tx *store.Tx, databaseID int64) (*validate.Database, error) {
	entities, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID)).WithDatabase().All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(entities))
	for i, e := range entities {
		ids[i] = e.ID
	}
	namePatches, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityIDIn(ids...), pcdpatch.Path("name")).All(ctx)
	if err != nil {
		return nil, err
	}
	byEntity := map[int64][]*ent.PcdPatch{}
	for _, p := range namePatches {
		byEntity[p.EntityID] = append(byEntity[p.EntityID], p)
	}
	list := make([]validate.Entity, 0, len(entities))
	for _, e := range entities {
		if !e.UpstreamPresent && e.Origin == pcdentity.OriginUpstream {
			continue // tombstoned (PRF-046)
		}
		name := e.Name
		state, err := entityState(e, byEntity[e.ID])
		if err != nil {
			return nil, err
		}
		upstream := map[string]merge.Value{"name": state.Upstream["name"]}
		merged, err := merge.Merge(upstream, state.Patches, state.Strategy)
		if err != nil {
			return nil, fmt.Errorf("entity %d name: %w", e.ID, err)
		}
		var effective string
		if v, ok := merged.Effective["name"]; ok && json.Unmarshal(v.JSON(), &effective) == nil {
			name = effective
		}
		list = append(list, validate.Entity{ID: e.ID, Kind: merge.Aggregate(e.Kind), Name: name})
	}
	return validate.NewDatabase(list)
}

// storePcdOutcomes writes the patch set a re-merge produced: deleted and
// dropped patches are removed, changed ones updated in place (keeping their
// id, local_only flag and, unless authored, their author) and new ones
// inserted. The revision bump is conditional on the revision read, so a
// concurrent commit can never be overwritten.
func (repo *Repository) storePcdOutcomes(ctx context.Context, tx *store.Tx, state PcdEntityState, rows []*ent.PcdPatch, merged merge.Result,
	authorID string, authored func(merge.Patch) bool, bump bool,
) (PcdWriteResult, error) {
	stored := make(map[[2]string]*ent.PcdPatch, len(rows))
	for _, r := range rows {
		stored[[2]string{string(r.Layer), r.Path}] = r
	}
	keep := map[[2]string]bool{}
	changed := bump
	for _, outcome := range merged.Outcomes {
		p := outcome.Patch
		key := [2]string{string(p.Layer), p.Path}
		if outcome.Deleted {
			continue
		}
		keep[key] = true
		row, exists := stored[key]
		if exists {
			current, err := patchFromRow(row)
			if err != nil {
				return PcdWriteResult{}, err
			}
			if current == p {
				continue
			}
			update := tx.Catalog.PcdPatch.UpdateOne(row).SetOp(pcdpatch.Op(p.Op)).
				SetNillableBase(text(p.Base)).SetNillableValue(text(p.Value)).SetState(pcdpatch.State(p.State)).
				SetNillableConflictReason(reason(p.Conflict)).SetNillablePendingUpstream(text(p.PendingUpstream))
			if p.Base.IsAbsent() {
				update.ClearBase()
			}
			if p.Value.IsAbsent() {
				update.ClearValue()
			}
			if p.Conflict == "" {
				update.ClearConflictReason()
			}
			if p.PendingUpstream.IsAbsent() {
				update.ClearPendingUpstream()
			}
			if authorID != "" && authored(p) {
				update.SetAuthorID(authorID)
			}
			if err := update.Exec(ctx); err != nil {
				return PcdWriteResult{}, err
			}
			changed = true
			continue
		}
		create := tx.Catalog.PcdPatch.Create().SetEntityID(state.ID).SetLayer(pcdpatch.Layer(p.Layer)).SetOp(pcdpatch.Op(p.Op)).
			SetPath(p.Path).SetNillableBase(text(p.Base)).SetNillableValue(text(p.Value)).SetState(pcdpatch.State(p.State)).
			SetNillableConflictReason(reason(p.Conflict)).SetNillablePendingUpstream(text(p.PendingUpstream))
		if authorID != "" && authored(p) {
			create.SetAuthorID(authorID)
		}
		if err := create.Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
		changed = true
	}
	var drop []int64
	for key, row := range stored {
		if !keep[key] {
			drop = append(drop, row.ID)
		}
	}
	if len(drop) > 0 {
		if _, err := tx.Catalog.PcdPatch.Delete().Where(pcdpatch.IDIn(drop...)).Exec(ctx); err != nil {
			return PcdWriteResult{}, err
		}
		changed = true
	}
	revision := state.Revision
	if changed {
		n, err := tx.Catalog.PcdEntity.Update().Where(pcdentity.ID(state.ID), pcdentity.Revision(state.Revision)).
			AddRevision(1).Save(ctx)
		if err != nil {
			return PcdWriteResult{}, err
		}
		if n != 1 {
			return PcdWriteResult{}, fmt.Errorf("%w: entity %d moved past revision %d", ErrPcdStaleRevision, state.ID, state.Revision)
		}
		revision++
	}
	after, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(state.ID)).All(ctx)
	if err != nil {
		return PcdWriteResult{}, err
	}
	patches, err := sortedPatches(pathRows(after))
	if err != nil {
		return PcdWriteResult{}, err
	}
	if err := repo.recordMergeEvents(ctx, tx, state.DatabaseID, state.ID, merged.Outcomes); err != nil {
		return PcdWriteResult{}, err
	}
	return PcdWriteResult{Revision: revision, Changed: changed, Effective: merged.Effective, Outcomes: merged.Outcomes, Patches: patches}, nil
}

func entityState(row *ent.PcdEntity, rows []*ent.PcdPatch) (PcdEntityState, error) {
	upstream, err := decodeDoc(row.UpstreamDoc)
	if err != nil {
		return PcdEntityState{}, fmt.Errorf("entity %d upstream doc: %w", row.ID, err)
	}
	patches, err := sortedPatches(pathRows(rows))
	if err != nil {
		return PcdEntityState{}, fmt.Errorf("entity %d: %w", row.ID, err)
	}
	state := PcdEntityState{
		ID: row.ID, DatabaseID: row.DatabaseID, Kind: merge.Aggregate(row.Kind), Name: row.Name,
		Origin: row.Origin, UpstreamPresent: row.UpstreamPresent, Revision: row.Revision, Upstream: upstream, Patches: patches,
	}
	for _, r := range rows {
		if !entityPath(r.Path) {
			continue
		}
		p, err := patchFromRow(r)
		if err != nil {
			return PcdEntityState{}, err
		}
		entry := &PcdEntityPatch{ID: r.ID, Patch: p}
		switch p.Op {
		case merge.OpCreate:
			raw := string(p.Value.JSON())
			if entry.Doc, err = decodeDoc(&raw); err != nil {
				return PcdEntityState{}, fmt.Errorf("entity %d create patch: %w", row.ID, err)
			}
			state.Create = entry
		case merge.OpDelete:
			state.Delete = entry
		}
	}
	if row.Edges.Database != nil {
		state.Strategy = merge.Strategy(row.Edges.Database.ConflictStrategy)
		state.Writable = row.Edges.Database.Writable
	}
	return state, nil
}

func sortedPatches(rows []*ent.PcdPatch) ([]merge.Patch, error) {
	patches := make([]merge.Patch, 0, len(rows))
	for _, r := range rows {
		p, err := patchFromRow(r)
		if err != nil {
			return nil, err
		}
		patches = append(patches, p)
	}
	slices.SortFunc(patches, func(a, b merge.Patch) int {
		if a.Path != b.Path {
			if a.Path < b.Path {
				return -1
			}
			return 1
		}
		switch {
		case a.Layer < b.Layer:
			return -1
		case a.Layer > b.Layer:
			return 1
		}
		return 0
	})
	return patches, nil
}

func patchFromRow(r *ent.PcdPatch) (merge.Patch, error) {
	p := merge.Patch{Layer: merge.Layer(r.Layer), Op: merge.Op(r.Op), Path: r.Path, State: merge.State(r.State)}
	var err error
	if p.Base, err = value(r.Base); err != nil {
		return merge.Patch{}, fmt.Errorf("patch %d base: %w", r.ID, err)
	}
	if p.Value, err = value(r.Value); err != nil {
		return merge.Patch{}, fmt.Errorf("patch %d value: %w", r.ID, err)
	}
	if p.PendingUpstream, err = value(r.PendingUpstream); err != nil {
		return merge.Patch{}, fmt.Errorf("patch %d pending upstream: %w", r.ID, err)
	}
	if r.ConflictReason != nil {
		p.Conflict = merge.Class(*r.ConflictReason)
	}
	return p, nil
}

func value(s *string) (merge.Value, error) {
	if s == nil {
		return merge.Absent, nil
	}
	return merge.ParseValue([]byte(*s))
}

func text(v merge.Value) *string {
	if v.IsAbsent() {
		return nil
	}
	s := string(v.JSON())
	return &s
}

func reason(c merge.Class) *pcdpatch.ConflictReason {
	if c == "" {
		return nil
	}
	r := pcdpatch.ConflictReason(c)
	return &r
}

func docName(doc map[string]merge.Value) (string, error) {
	var name string
	if err := json.Unmarshal(doc["name"].JSON(), &name); err != nil || name == "" {
		return "", fmt.Errorf("%w: the upstream doc has no name", merge.ErrInvalidPatch)
	}
	return name, nil
}

func encodeDoc(doc map[string]merge.Value) (string, error) {
	raw := make(map[string]json.RawMessage, len(doc))
	for _, path := range slices.Sorted(maps.Keys(doc)) {
		if v := doc[path]; !v.IsAbsent() {
			raw[path] = v.JSON()
		}
	}
	encoded, err := json.Marshal(raw)
	return string(encoded), err
}

func decodeDoc(doc *string) (map[string]merge.Value, error) {
	out := map[string]merge.Value{}
	if doc == nil {
		return out, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*doc), &raw); err != nil {
		return nil, err
	}
	for path, r := range raw {
		v, err := merge.ParseValue(r)
		if err != nil {
			return nil, fmt.Errorf("path %q: %w", path, err)
		}
		out[path] = v
	}
	return out, nil
}
