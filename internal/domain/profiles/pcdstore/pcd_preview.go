package pcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// pcdPreviewChangeLimit bounds the aggregates a preview lists.
const pcdPreviewChangeLimit = 500

var errPcdPreviewRollback = errors.New("update preview rolls back")

// PcdPreviewHooks run inside the preview transaction, before and after the
// pull is applied, so the caller can evaluate the library against the old
// and the new materialised profiles (PRF-094).
type PcdPreviewHooks struct {
	Before func(ctx context.Context, tx *store.Tx) error
	After  func(ctx context.Context, tx *store.Tx) error
}

type pcdPreviewEntity struct {
	kind, name string
	present    bool
	origin     pcdentity.Origin
	doc        string
}

func (repo *Repository) pcdPreviewSnapshot(ctx context.Context, tx *store.Tx, databaseID int64) (map[int64]pcdPreviewEntity, error) {
	rows, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]pcdPreviewEntity, len(rows))
	for _, row := range rows {
		e := pcdPreviewEntity{kind: string(row.Kind), name: row.Name, present: row.UpstreamPresent, origin: row.Origin}
		if row.UpstreamDoc != nil {
			e.doc = *row.UpstreamDoc
		}
		out[row.ID] = e
	}
	return out, nil
}

// PreviewPcdPull applies a prepared pull in a transaction that is always
// rolled back and reports what it would change: aggregates with field
// diffs and renames, the conflicts the database's strategy would leave
// pending, and whatever the hooks measure (PRF-094). Nothing is stored.
func (repo *Repository) PreviewPcdPull(ctx context.Context, pull PcdPullApply, hooks PcdPreviewHooks) (model.PcdUpdatePreview, error) {
	preview := model.PcdUpdatePreview{Commit: pull.Commit, BuiltAt: time.Now().UTC(),
		Changes: []model.PcdPreviewChange{}, Conflicts: []model.PcdPreviewConflict{}, Profiles: []model.PcdPreviewProfileSlot{}}
	pull.OnNewConflicts = nil
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		database, err := repo.lockPcdDatabase(ctx, tx, pull.DatabaseID)
		if err != nil {
			return err
		}
		if database.PinnedCommit != nil {
			preview.FromCommit = *database.PinnedCommit
		}
		pull.ExpectedPinRevision = database.PinRevision
		before, err := repo.pcdPreviewSnapshot(ctx, tx, database.ID)
		if err != nil {
			return err
		}
		pendingBefore, err := repo.pcdPendingPatches(ctx, tx, database.ID)
		if err != nil {
			return err
		}
		if hooks.Before != nil {
			if err := hooks.Before(ctx, tx); err != nil {
				return err
			}
		}
		result, err := repo.applyPcdPull(ctx, tx, pull)
		if err != nil {
			return err
		}
		preview.Stats = result.Stats
		after, err := repo.pcdPreviewSnapshot(ctx, tx, database.ID)
		if err != nil {
			return err
		}
		preview.Changes, preview.Truncated = pcdPreviewChanges(before, after)
		known := map[string]bool{}
		for _, p := range pendingBefore {
			known[pendingKey(p.EntityID, string(p.Layer), p.Path)] = true
		}
		pending, err := repo.pcdPendingPatches(ctx, tx, database.ID)
		if err != nil {
			return err
		}
		for _, p := range pending {
			if known[pendingKey(p.EntityID, string(p.Layer), p.Path)] {
				continue
			}
			e := after[p.EntityID]
			c := model.PcdPreviewConflict{EntityID: p.EntityID, Kind: e.kind, Name: e.name, Layer: string(p.Layer), Path: p.Path}
			if p.ConflictReason != nil {
				c.Reason = string(*p.ConflictReason)
			}
			preview.Conflicts = append(preview.Conflicts, c)
		}
		if hooks.After != nil {
			if err := hooks.After(ctx, tx); err != nil {
				return err
			}
		}
		return errPcdPreviewRollback
	})
	if errors.Is(err, errPcdPreviewRollback) {
		err = nil
	}
	return preview, err
}

func pendingKey(entity int64, layer, path string) string {
	return fmt.Sprintf("%d/%s/%s", entity, layer, path)
}

func pcdPreviewChanges(before, after map[int64]pcdPreviewEntity) ([]model.PcdPreviewChange, bool) {
	out := []model.PcdPreviewChange{}
	ids := slices.Sorted(maps.Keys(after))
	for id := range before {
		if _, ok := after[id]; !ok {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		a, inBefore := before[id]
		b, inAfter := after[id]
		var c model.PcdPreviewChange
		switch {
		case !inAfter:
			c = model.PcdPreviewChange{EntityID: id, Kind: a.kind, Name: a.name, Change: "removed"}
		case (!inBefore || !a.present) && b.present:
			c = model.PcdPreviewChange{EntityID: id, Kind: b.kind, Name: b.name, Change: "added", Fields: docFields("", b.doc)}
		case a.present && !b.present:
			c = model.PcdPreviewChange{EntityID: id, Kind: b.kind, Name: b.name, Change: "removed"}
			if b.origin == pcdentity.OriginDetached {
				c.Change = "detached"
			}
		case a.doc != b.doc || a.name != b.name:
			c = model.PcdPreviewChange{EntityID: id, Kind: b.kind, Name: b.name, Change: "changed", Fields: docFields(a.doc, b.doc)}
			if a.name != b.name {
				c.OldName = a.name
			}
		default:
			continue
		}
		if len(out) == pcdPreviewChangeLimit {
			return out, true
		}
		out = append(out, c)
	}
	return out, false
}

// docFields diffs two encoded upstream docs path by path.
func docFields(before, after string) []model.PcdPreviewField {
	parse := func(doc string) map[string]json.RawMessage {
		m := map[string]json.RawMessage{}
		if doc != "" {
			_ = json.Unmarshal([]byte(doc), &m)
		}
		return m
	}
	a, b := parse(before), parse(after)
	paths := map[string]bool{}
	for p := range a {
		paths[p] = true
	}
	for p := range b {
		paths[p] = true
	}
	var out []model.PcdPreviewField
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		x, y := a[p], b[p]
		if string(x) == string(y) {
			continue
		}
		out = append(out, model.PcdPreviewField{Path: p, Before: x, After: y})
	}
	return out
}

// StorePcdUpdatePreview stores the latest preview of a database.
func (repo *Repository) StorePcdUpdatePreview(ctx context.Context, databaseID int64, preview model.PcdUpdatePreview) error {
	return repo.db.Catalog.PcdDatabase.UpdateOneID(databaseID).SetUpdatePreview(&preview).Exec(ctx)
}
