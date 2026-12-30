package pcdstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

// Publishing (07-profiles §5.3, PRF-056..061). The store computes what a
// publish would change; the app emits, validates, pushes and pulls.

// ErrPcdDraftsPending refuses a publish while a selected draft is pending
// (PRF-057).
var ErrPcdDraftsPending = errors.New("a selected draft has a pending conflict")

// ErrPcdNoDrafts refuses a publish with nothing selected.
var ErrPcdNoDrafts = errors.New("no drafts to publish")

// ErrPcdLocalReference refuses a publish whose drafts reference an entity
// that exists only in the local layer: the remote could not resolve it.
var ErrPcdLocalReference = errors.New("a draft references an entity that is not published")

// PcdPublishChange is one aggregate a publish touches. Before is its
// upstream doc (nil for a create), After its doc once the selected drafts
// apply (nil for a delete).
type PcdPublishChange struct {
	EntityID      int64
	Kind          merge.Aggregate
	Before, After map[string]merge.Value
}

// PcdPublishPlan is the content of a publish.
type PcdPublishPlan struct {
	DatabaseID int64
	// PinnedCommit is the commit the plan was computed against.
	PinnedCommit string
	// PatchIDs is the selection with its dependency closure (PRF-056).
	PatchIDs []int64
	Changes  []PcdPublishChange
	// Names maps every entity id of the database to its name once the
	// publish applies; Kinds to its kind.
	Names map[int64]string
	Kinds map[int64]merge.Aggregate
	// Upstream holds the current upstream doc of every entity present
	// upstream, for checking that untouched docs stay unchanged (PRF-059).
	Upstream map[int64]map[string]merge.Value
}

// PlanPcdPublish computes the publish of the selected draft patches (every
// draft when patchIDs is empty), adding the drafts they depend on: the
// create of any entity a selected value references by id (PRF-056).
func (repo *Repository) PlanPcdPublish(ctx context.Context, databaseID int64, patchIDs []int64) (PcdPublishPlan, error) {
	database, err := repo.db.Catalog.PcdDatabase.Get(ctx, databaseID)
	if err != nil {
		return PcdPublishPlan{}, err
	}
	plan := PcdPublishPlan{DatabaseID: databaseID, Names: map[int64]string{}, Kinds: map[int64]merge.Aggregate{},
		Upstream: map[int64]map[string]merge.Value{}}
	if database.PinnedCommit != nil {
		plan.PinnedCommit = *database.PinnedCommit
	}
	rows, err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID)).All(ctx)
	if err != nil {
		return PcdPublishPlan{}, err
	}
	patchRows, err := repo.db.Catalog.PcdPatch.Query().Where(pcdpatch.HasEntityWith(pcdentity.DatabaseID(databaseID))).All(ctx)
	if err != nil {
		return PcdPublishPlan{}, err
	}
	byEntity := map[int64][]*ent.PcdPatch{}
	for _, p := range patchRows {
		byEntity[p.EntityID] = append(byEntity[p.EntityID], p)
	}
	states := map[int64]PcdEntityState{}
	for _, row := range rows {
		state, err := entityState(row, byEntity[row.ID])
		if err != nil {
			return PcdPublishPlan{}, err
		}
		state.Strategy, state.Writable = merge.Strategy(database.ConflictStrategy), database.Writable
		states[row.ID] = state
		plan.Kinds[row.ID] = state.Kind
		if state.Origin == pcdentity.OriginUpstream && !state.UpstreamPresent {
			continue
		}
		plan.Names[row.ID] = state.Name
		if state.UpstreamPresent && state.Origin != pcdentity.OriginLocal {
			plan.Upstream[row.ID] = state.Upstream
		}
	}

	selected := map[int64]bool{}
	drafts := map[int64]*ent.PcdPatch{}
	for _, p := range patchRows {
		if p.Layer == pcdpatch.LayerDraft {
			drafts[p.ID] = p
			if len(patchIDs) == 0 {
				selected[p.ID] = true
			}
		}
	}
	for _, id := range patchIDs {
		if _, ok := drafts[id]; ok {
			selected[id] = true
		}
	}
	if len(selected) == 0 {
		return PcdPublishPlan{}, ErrPcdNoDrafts
	}
	// Closure: a selected value referencing an entity created in a draft
	// adds that create; one created only locally cannot be published.
	for changed := true; changed; {
		changed = false
		for id := range selected {
			p := drafts[id]
			doc := map[string]merge.Value{}
			if p.Value != nil {
				v, err := merge.ParseValue([]byte(*p.Value))
				if err != nil {
					return PcdPublishPlan{}, err
				}
				if p.Op == pcdpatch.OpCreate {
					state := states[p.EntityID]
					doc = state.Create.Doc
				} else {
					doc[p.Path] = v
				}
			}
			for other, state := range states {
				if other == p.EntityID || state.Create == nil || !docReferences(doc, other) {
					continue
				}
				if state.Create.Patch.Layer != merge.LayerDraft {
					return PcdPublishPlan{}, fmt.Errorf("%w: %s %q is local only", ErrPcdLocalReference, state.Kind, state.Name)
				}
				if !selected[state.Create.ID] {
					selected[state.Create.ID], changed = true, true
				}
			}
		}
	}

	touched := map[int64][]*ent.PcdPatch{}
	for id := range selected {
		p := drafts[id]
		if p.State == pcdpatch.StatePending {
			return PcdPublishPlan{}, fmt.Errorf("%w: %s %q path %s", ErrPcdDraftsPending, states[p.EntityID].Kind, states[p.EntityID].Name, p.Path)
		}
		touched[p.EntityID] = append(touched[p.EntityID], p)
		plan.PatchIDs = append(plan.PatchIDs, id)
	}
	slices.Sort(plan.PatchIDs)
	for _, id := range slices.Sorted(maps.Keys(touched)) {
		state := states[id]
		change := PcdPublishChange{EntityID: id, Kind: state.Kind}
		if state.Origin != pcdentity.OriginLocal {
			change.Before = state.Upstream
		}
		var paths []merge.Patch
		deleted := false
		var created map[string]merge.Value
		for _, p := range touched[id] {
			switch p.Op {
			case pcdpatch.OpDelete:
				if p.Path == pcdDeletePath {
					deleted = true
					continue
				}
			case pcdpatch.OpCreate:
				created = state.Create.Doc
				continue
			}
			patch, err := patchFromRow(p)
			if err != nil {
				return PcdPublishPlan{}, err
			}
			paths = append(paths, patch)
		}
		switch {
		case deleted:
			delete(plan.Names, id)
		case created != nil:
			change.After = created
		default:
			if state.Origin == pcdentity.OriginLocal {
				return PcdPublishPlan{}, fmt.Errorf("%w: %s %q is local only", ErrPcdLocalReference, state.Kind, state.Name)
			}
			merged, err := merge.Merge(state.Upstream, paths, state.Strategy)
			if err != nil {
				return PcdPublishPlan{}, err
			}
			change.After = merged.Effective
		}
		if change.After != nil {
			name, err := docName(change.After)
			if err != nil {
				return PcdPublishPlan{}, err
			}
			plan.Names[id] = name
		}
		plan.Changes = append(plan.Changes, change)
	}
	return plan, nil
}

// RecordPcdPublished records a landed publish: a published event per
// touched entity with the commit (PRF-061). Drafts the post-publish pull
// did not satisfy stay, so nothing is lost if the remote differs.
func (repo *Repository) RecordPcdPublished(ctx context.Context, plan PcdPublishPlan, commit string, outcome string) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		for _, c := range plan.Changes {
			entity := c.EntityID
			if exists, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.ID(entity)).Exist(ctx); err != nil {
				return err
			} else if !exists {
				entity = 0
			}
			if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: plan.DatabaseID, EntityID: entity, Type: pcdevent.TypePublished,
				Detail: map[string]any{"commit": commit, "kind": string(c.Kind), "name": plan.Names[c.EntityID], "outcome": outcome}}); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecordPcdPublishFailure records a publish that did not land, or whose
// outcome is unknown (D28): the drafts stay, and an unknown outcome is
// never replayed automatically. onRecord, if set, runs in the same
// transaction with the database (PRF-109).
func (repo *Repository) RecordPcdPublishFailure(ctx context.Context, databaseID int64, detail map[string]any,
	onRecord func(context.Context, *store.Tx, *ent.PcdDatabase) error,
) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: databaseID, Type: pcdevent.TypePublishFailed, Detail: detail}); err != nil {
			return err
		}
		if onRecord == nil {
			return nil
		}
		database, err := tx.Catalog.PcdDatabase.Get(ctx, databaseID)
		if err != nil {
			return err
		}
		return onRecord(ctx, tx, database)
	})
}

// ConvertPcdLocalToGit turns the Local database into a git database after
// its first publish (PRF-063), keeping every entity id, and creates a new
// empty Local database so one always exists (PRF-016). spec names the
// converted database and its repository.
func (repo *Repository) ConvertPcdLocalToGit(ctx context.Context, id int64, spec PcdLinkSpec) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		database, err := repo.lockPcdDatabase(ctx, tx, id)
		if err != nil {
			return err
		}
		if database.Kind != pcddatabase.KindLocal {
			return fmt.Errorf("%w: database %d is not the Local database", ErrPcdUnsupported, id)
		}
		top, err := tx.Catalog.PcdDatabase.Query().Where(pcddatabase.PriorityNotNil()).Order(ent.Desc(pcddatabase.FieldPriority)).First(ctx)
		priority := 1
		switch {
		case err == nil:
			priority = *top.Priority + 1
		case !ent.IsNotFound(err):
			return err
		}
		update := tx.Catalog.PcdDatabase.UpdateOneID(id).SetName(spec.Name).SetShortName(spec.ShortName).
			SetKind(pcddatabase.KindGit).SetRepoURL(spec.RepoURL).SetBranch(spec.Branch).SetPriority(priority).SetWritable(true)
		if spec.Token != "" {
			update.SetAccessToken(spec.Token)
		}
		if spec.AuthorName != "" {
			update.SetGitAuthorName(spec.AuthorName)
		}
		if spec.AuthorEmail != "" {
			update.SetGitAuthorEmail(spec.AuthorEmail)
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).
			SetWritable(true).Exec(ctx); err != nil {
			return err
		}
		_, err = repo.MaterialisePcd(ctx, tx, id)
		return err
	})
}
