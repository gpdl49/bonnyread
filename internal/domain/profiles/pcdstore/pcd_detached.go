package pcdstore

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

// refreshDetachedPcdEntity puts a detached entity into the form PRF-047
// prescribes: its last effective doc as a local create patch, with no path
// patches and no upstream doc. From then on it is edited, deleted and
// reconciled like a local entity: a later upstream re-add of the same name
// is a duplicate_key (PRF-048) under the database strategy.
//
// The effective doc is unchanged, so the revision does not move and a
// write prepared against the detached entity still applies. An entity that
// already has a create patch is left as it is. The caller holds the
// database lock.
func (repo *Repository) refreshDetachedPcdEntity(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, row *ent.PcdEntity) error {
	if row.Origin != pcdentity.OriginDetached {
		return nil
	}
	rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(row.ID)).All(ctx)
	if err != nil {
		return err
	}
	row.Edges.Database = database
	state, err := entityState(row, rows)
	if err != nil || state.Create != nil {
		return err
	}
	state.Strategy = merge.Strategy(database.ConflictStrategy)
	effective, live, err := EffectivePcdDoc(state)
	if err != nil {
		return err
	}
	if !live {
		return nil // a delete patch is pending; it keeps its own form
	}
	doc, err := encodeDoc(effective)
	if err != nil {
		return err
	}
	if _, err := tx.Catalog.PcdPatch.Delete().Where(pcdpatch.EntityID(row.ID)).Exec(ctx); err != nil {
		return err
	}
	if err := tx.Catalog.PcdPatch.Create().SetEntityID(row.ID).SetLayer(pcdpatch.LayerLocal).SetOp(pcdpatch.OpCreate).
		SetPath(pcdCreatePath).SetValue(doc).Exec(ctx); err != nil {
		return err
	}
	return tx.Catalog.PcdEntity.UpdateOneID(row.ID).ClearUpstreamDoc().Exec(ctx)
}

// refreshDetachedPcdEntityByID locks the entity's database and refreshes
// the entity if it is detached.
func (repo *Repository) refreshDetachedPcdEntityByID(ctx context.Context, tx *store.Tx, id int64) error {
	row, err := tx.Catalog.PcdEntity.Get(ctx, id)
	if err != nil || row.Origin != pcdentity.OriginDetached {
		return err
	}
	database, err := repo.lockPcdDatabase(ctx, tx, row.DatabaseID)
	if err != nil {
		return err
	}
	if tx.IsPostgres() {
		if row, err = tx.Catalog.PcdEntity.Get(ctx, id); err != nil {
			return err
		}
	}
	return repo.refreshDetachedPcdEntity(ctx, tx, database, row)
}
