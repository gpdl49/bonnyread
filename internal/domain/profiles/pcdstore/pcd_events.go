package pcdstore

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
)

// PCD events (07-profiles §4 PcdEvent): one row per merge outcome that
// changed a patch (satisfied, rebased, aligned, pending, resolved), per
// upstream rename and detach, per applied or failed pull, and per publish.
// Events are written in the transaction that made the change, so a rolled
// back write leaves none. Pull-time events are tied to their pull record
// once it exists (linkPcdEvents).

// PcdEventSpec is one event to record.
type PcdEventSpec struct {
	DatabaseID int64
	EntityID   int64 // 0 for none
	PullID     int64 // 0 for none
	Type       pcdevent.Type
	Detail     map[string]any
}

// RecordPcdEvent writes one event in the caller's transaction.
func (repo *Repository) RecordPcdEvent(ctx context.Context, tx *store.Tx, spec PcdEventSpec) error {
	create := tx.Catalog.PcdEvent.Create().SetDatabaseID(spec.DatabaseID).SetType(spec.Type)
	if spec.EntityID != 0 {
		create.SetEntityID(spec.EntityID)
	}
	if spec.PullID != 0 {
		create.SetPullID(spec.PullID)
	}
	if spec.Detail != nil {
		create.SetDetail(spec.Detail)
	}
	return create.Exec(ctx)
}

// recordMergeEvents writes the events of a re-merge's outcomes.
func (repo *Repository) recordMergeEvents(ctx context.Context, tx *store.Tx, databaseID, entityID int64, outcomes []merge.Outcome) error {
	for _, o := range outcomes {
		if o.Event == merge.EventNone {
			continue
		}
		detail := map[string]any{"path": o.Patch.Path, "layer": string(o.Patch.Layer)}
		if o.Class != "" {
			detail["class"] = string(o.Class)
		}
		if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: databaseID, EntityID: entityID,
			Type: pcdevent.Type(o.Event), Detail: detail}); err != nil {
			return err
		}
	}
	return nil
}

// pcdEventMark returns the highest event id, so events written after it
// can be tied to a pull.
func (repo *Repository) pcdEventMark(ctx context.Context, tx *store.Tx) (int64, error) {
	row, err := tx.Catalog.PcdEvent.Query().Order(ent.Desc(pcdevent.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// linkPcdEvents ties the database's events written after mark to a pull.
func (repo *Repository) linkPcdEvents(ctx context.Context, tx *store.Tx, databaseID, mark, pullID int64) error {
	return tx.Catalog.PcdEvent.Update().Where(pcdevent.DatabaseID(databaseID), pcdevent.IDGT(mark), pcdevent.PullIDIsNil()).
		SetPullID(pullID).Exec(ctx)
}

// PcdEventFilter selects events of one database.
type PcdEventFilter struct {
	DatabaseID int64
	EntityID   int64 // 0 for every entity
	Before     int64 // 0 starts at the newest
	Limit      int
}

// ListPcdEvents returns events newest first and the cursor of the next page.
func (repo *Repository) ListPcdEvents(ctx context.Context, filter PcdEventFilter) ([]*ent.PcdEvent, int64, error) {
	if err := repo.pcdDatabaseExists(ctx, filter.DatabaseID); err != nil {
		return nil, 0, err
	}
	query := repo.db.Catalog.PcdEvent.Query().Where(pcdevent.DatabaseID(filter.DatabaseID))
	if filter.EntityID != 0 {
		query.Where(pcdevent.EntityID(filter.EntityID))
	}
	if filter.Before > 0 {
		query.Where(pcdevent.IDLT(filter.Before))
	}
	rows, err := query.Order(ent.Desc(pcdevent.FieldID)).Limit(filter.Limit + 1).All(ctx)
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
	return rows, nextAfter(more, rows[len(rows)-1].ID), nil
}
