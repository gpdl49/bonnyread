package pcdstore

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// PCD listings (07-profiles PRF-044, PRF-107). Each list is keyset-paged by
// id ascending: ids are stable across upstream renames and compare the same
// on both engines, so pages never skip or repeat a row that existed when
// the walk started. A list returns at most limit rows and the cursor of the
// next page: next is the id to pass as After for the next page, 0 at the end.
// Listings never return upstream documents, patch authors or other
// columns the API does not serve.

// PcdDatabaseSummary is one linked database with its counts.
type PcdDatabaseSummary struct {
	ID               int64
	Name             string
	ShortName        string
	Kind             pcddatabase.Kind
	Strategy         merge.Strategy
	Writable         bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
	EntityCount      int64
	PendingConflicts int64
	// Row carries the git lifecycle columns (07-profiles §4 PcdDatabase).
	Row *ent.PcdDatabase
}

// PcdEntitySummary is one entity without its document.
type PcdEntitySummary struct {
	ID              int64
	DatabaseID      int64
	Kind            merge.Aggregate
	Name            string
	Origin          pcdentity.Origin
	UpstreamPresent bool
	Revision        int64
	// OverriddenPaths counts active local-layer patches.
	OverriddenPaths int
	// PendingConflicts counts pending patches of either layer.
	PendingConflicts int
	DraftPatches     int
}

// PcdConflict is one pending patch with the entity it belongs to.
type PcdConflict struct {
	PatchID        int64
	EntityID       int64
	EntityKind     merge.Aggregate
	EntityName     string
	EntityRevision int64
	// Reason is the stored conflict reason; empty when none was recorded.
	Reason string
	Patch  merge.Patch
}

// PcdListFilter selects the rows of one database list page.
type PcdListFilter struct {
	DatabaseID int64
	// Kinds keeps entities of any of these aggregates; empty keeps all.
	Kinds []merge.Aggregate
	// After is the id of the last row of the previous page; 0 starts.
	After int64
	Limit int
}

// ListPcdDatabases returns up to limit databases with ids above after.
func (repo *Repository) ListPcdDatabases(ctx context.Context, after int64, limit int) ([]PcdDatabaseSummary, int64, error) {
	rows, err := repo.db.Catalog.PcdDatabase.Query().Where(pcddatabase.IDGT(after)).
		Order(ent.Asc(pcddatabase.FieldID)).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	if len(rows) == 0 {
		return nil, 0, nil
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	var entityCounts []struct {
		DatabaseID int64 `json:"database_id"`
		Count      int64 `json:"count"`
	}
	if err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseIDIn(ids...)).
		GroupBy(pcdentity.FieldDatabaseID).Aggregate(ent.Count()).Scan(ctx, &entityCounts); err != nil {
		return nil, 0, err
	}
	entities := make(map[int64]int64, len(entityCounts))
	for _, c := range entityCounts {
		entities[c.DatabaseID] = c.Count
	}
	pending, err := repo.pendingByDatabase(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	out := make([]PcdDatabaseSummary, len(rows))
	for i, r := range rows {
		out[i] = PcdDatabaseSummary{
			ID: r.ID, Name: r.Name, ShortName: r.ShortName, Kind: r.Kind, Strategy: merge.Strategy(r.ConflictStrategy),
			Writable: r.Writable, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			EntityCount: entities[r.ID], PendingConflicts: pending[r.ID], Row: r,
		}
	}
	return out, nextAfter(more, rows[len(rows)-1].ID), nil
}

// pendingByDatabase counts pending patches per database.
func (repo *Repository) pendingByDatabase(ctx context.Context, databases []int64) (map[int64]int64, error) {
	var perEntity []struct {
		EntityID int64 `json:"entity_id"`
		Count    int64 `json:"count"`
	}
	if err := repo.db.Catalog.PcdPatch.Query().
		Where(pcdpatch.StateEQ(pcdpatch.StatePending), pcdpatch.HasEntityWith(pcdentity.DatabaseIDIn(databases...))).
		GroupBy(pcdpatch.FieldEntityID).Aggregate(ent.Count()).Scan(ctx, &perEntity); err != nil {
		return nil, err
	}
	out := map[int64]int64{}
	if len(perEntity) == 0 {
		return out, nil
	}
	ids := make([]int64, len(perEntity))
	for i, c := range perEntity {
		ids[i] = c.EntityID
	}
	var owners []struct {
		ID         int64 `json:"id"`
		DatabaseID int64 `json:"database_id"`
	}
	if err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.IDIn(ids...)).
		Select(pcdentity.FieldID, pcdentity.FieldDatabaseID).Scan(ctx, &owners); err != nil {
		return nil, err
	}
	database := make(map[int64]int64, len(owners))
	for _, o := range owners {
		database[o.ID] = o.DatabaseID
	}
	for _, c := range perEntity {
		if db, ok := database[c.EntityID]; ok {
			out[db] += c.Count
		}
	}
	return out, nil
}

// ListPcdEntities returns one page of a database's entities. An unknown
// database is an ent not-found error. The entity rows are read before their
// patches, so the counts may be newer than the returned revision, never
// older (see ReadPcdEntity).
func (repo *Repository) ListPcdEntities(ctx context.Context, filter PcdListFilter) ([]PcdEntitySummary, int64, error) {
	if err := repo.pcdDatabaseExists(ctx, filter.DatabaseID); err != nil {
		return nil, 0, err
	}
	rows, err := repo.db.Catalog.PcdEntity.Query().Where(entityFilter(filter)...).Where(pcdentity.IDGT(filter.After)).
		Order(ent.Asc(pcdentity.FieldID)).Limit(filter.Limit + 1).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	more := len(rows) > filter.Limit
	if more {
		rows = rows[:filter.Limit]
	}
	if len(rows) == 0 {
		return nil, 0, nil
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	var patches []struct {
		EntityID int64          `json:"entity_id"`
		Layer    pcdpatch.Layer `json:"layer"`
		State    pcdpatch.State `json:"state"`
	}
	if err := repo.db.Catalog.PcdPatch.Query().Where(pcdpatch.EntityIDIn(ids...)).
		Select(pcdpatch.FieldEntityID, pcdpatch.FieldLayer, pcdpatch.FieldState).Scan(ctx, &patches); err != nil {
		return nil, 0, err
	}
	out := make([]PcdEntitySummary, len(rows))
	index := make(map[int64]*PcdEntitySummary, len(rows))
	for i, r := range rows {
		out[i] = PcdEntitySummary{
			ID: r.ID, DatabaseID: r.DatabaseID, Kind: merge.Aggregate(r.Kind), Name: r.Name, Origin: r.Origin,
			UpstreamPresent: r.UpstreamPresent, Revision: r.Revision,
		}
		index[r.ID] = &out[i]
	}
	for _, p := range patches {
		s := index[p.EntityID]
		switch {
		case p.State == pcdpatch.StatePending:
			s.PendingConflicts++
		case p.Layer == pcdpatch.LayerLocal && p.State == pcdpatch.StateActive:
			s.OverriddenPaths++
		}
		if p.Layer == pcdpatch.LayerDraft {
			s.DraftPatches++
		}
	}
	return out, nextAfter(more, rows[len(rows)-1].ID), nil
}

// ListPcdConflicts returns one page of a database's pending patches by
// patch id. An unknown database is an ent not-found error.
//
// It selects the page's patch ids, then reads their entities, then re-reads
// the patches, so a returned revision is never newer than the patch values
// returned with it: a resolution sent with that revision either applies to
// what the client saw or fails its revision check. A patch resolved in
// between is dropped, so a page may be shorter than limit while more
// follow; the cursor still advances past it.
func (repo *Repository) ListPcdConflicts(ctx context.Context, filter PcdListFilter) ([]PcdConflict, int64, error) {
	if err := repo.pcdDatabaseExists(ctx, filter.DatabaseID); err != nil {
		return nil, 0, err
	}
	pending := []predicate.PcdPatch{pcdpatch.StateEQ(pcdpatch.StatePending), pcdpatch.HasEntityWith(entityFilter(filter)...)}
	var page []struct {
		ID       int64 `json:"id"`
		EntityID int64 `json:"entity_id"`
	}
	if err := repo.db.Catalog.PcdPatch.Query().Where(pending...).Where(pcdpatch.IDGT(filter.After)).
		Order(ent.Asc(pcdpatch.FieldID)).Limit(filter.Limit+1).
		Select(pcdpatch.FieldID, pcdpatch.FieldEntityID).Scan(ctx, &page); err != nil {
		return nil, 0, err
	}
	more := len(page) > filter.Limit
	if more {
		page = page[:filter.Limit]
	}
	if len(page) == 0 {
		return nil, 0, nil
	}
	ids := make([]int64, len(page))
	entityIDs := make([]int64, 0, len(page))
	seen := map[int64]bool{}
	for i, p := range page {
		ids[i] = p.ID
		if !seen[p.EntityID] {
			seen[p.EntityID] = true
			entityIDs = append(entityIDs, p.EntityID)
		}
	}
	entities, err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.IDIn(entityIDs...)).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[int64]*ent.PcdEntity, len(entities))
	for _, e := range entities {
		byID[e.ID] = e
	}
	rows, err := repo.db.Catalog.PcdPatch.Query().Where(pcdpatch.IDIn(ids...), pcdpatch.StateEQ(pcdpatch.StatePending)).
		Order(ent.Asc(pcdpatch.FieldID)).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]PcdConflict, 0, len(rows))
	for _, r := range rows {
		e, ok := byID[r.EntityID]
		if !ok {
			continue
		}
		p, err := patchFromRow(r)
		if err != nil {
			return nil, 0, fmt.Errorf("entity %d: %w", r.EntityID, err)
		}
		c := PcdConflict{
			PatchID: r.ID, EntityID: e.ID, EntityKind: merge.Aggregate(e.Kind), EntityName: e.Name,
			EntityRevision: e.Revision, Patch: p,
		}
		if r.ConflictReason != nil {
			c.Reason = string(*r.ConflictReason)
		}
		out = append(out, c)
	}
	return out, nextAfter(more, ids[len(ids)-1]), nil
}

func nextAfter(more bool, last int64) int64 {
	if more {
		return last
	}
	return 0
}

func (repo *Repository) pcdDatabaseExists(ctx context.Context, id int64) error {
	_, err := repo.db.Catalog.PcdDatabase.Query().Where(pcddatabase.ID(id)).OnlyID(ctx)
	return err
}

func entityFilter(filter PcdListFilter) []predicate.PcdEntity {
	preds := []predicate.PcdEntity{pcdentity.DatabaseID(filter.DatabaseID)}
	if len(filter.Kinds) > 0 {
		kinds := make([]pcdentity.Kind, len(filter.Kinds))
		for i, k := range filter.Kinds {
			kinds[i] = pcdentity.Kind(k)
		}
		preds = append(preds, pcdentity.KindIn(kinds...))
	}
	return preds
}
