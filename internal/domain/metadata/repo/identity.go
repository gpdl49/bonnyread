package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

var ErrIdentityChanged = errors.New("catalogue identity changed during metadata lookup")

func externalOwner(id *ent.ExternalID) predicate.ExternalID {
	if id.ItemID != nil {
		return externalid.ItemIDEQ(*id.ItemID)
	}
	return externalid.EntityIDEQ(*id.EntityID)
}

func OwnerID(id *ent.ExternalID) int64 {
	if id.ItemID != nil {
		return *id.ItemID
	}
	return *id.EntityID
}

func FindIdentity(ctx context.Context, client *ent.Client, provider, namespace, value string) (*ent.ExternalID, error) {
	id, err := client.ExternalID.Query().Where(catalogrow.ExternalIdentity(provider, namespace, value)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return id, err
}

// RefreshIdentity fences provider decisions against re-key, deletion and newer
// refresh results. Use it inside the transaction that writes the verdict.
func RefreshIdentity(ctx context.Context, tx *store.Tx, root *ent.MetadataRefresh, started time.Time) (*ent.ExternalID, error) {
	current, err := tx.Catalog.MetadataRefresh.Get(ctx, root.ID)
	if ent.IsNotFound(err) {
		return nil, ErrIdentityChanged
	}
	if err != nil {
		return nil, err
	}
	if current.LastAttemptAt != nil && !current.LastAttemptAt.Before(started) {
		return nil, ErrIdentityChanged
	}
	id, err := FindIdentity(ctx, tx.Catalog, root.RootSource, root.RootKind, root.RootID)
	if err != nil {
		return nil, err
	}
	if id == nil || id.State != externalid.StateActive || !sameID(id.ItemID, root.ItemID) || !sameID(id.EntityID, root.EntityID) {
		return nil, ErrIdentityChanged
	}
	return id, nil
}

func sameID(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// CheckIdentity detects a competing deletion, replacement or re-link.
func CheckIdentity(ctx context.Context, tx *store.Tx, expected *ent.ExternalID) error {
	got, err := tx.Catalog.ExternalID.Get(ctx, expected.ID)
	if ent.IsNotFound(err) {
		return ErrIdentityChanged
	}
	if err != nil {
		return err
	}
	if got.State != expected.State || !sameID(got.ItemID, expected.ItemID) ||
		!sameID(got.EntityID, expected.EntityID) || !got.UpdatedAt.Equal(expected.UpdatedAt) {
		return ErrIdentityChanged
	}
	return nil
}

// Tombstone marks a confirmed deletion while preserving library references.
func Tombstone(ctx context.Context, tx *store.Tx, id *ent.ExternalID, at time.Time) error {
	if err := setCatalogState(ctx, tx, id, "tombstoned"); err != nil {
		return err
	}
	if err := tx.Catalog.ExternalID.Update().Where(externalOwner(id)).
		SetState(externalid.StateDeleted).ClearMergedIntoValue().SetConfirmedAt(at).Exec(ctx); err != nil {
		return err
	}
	return dropRefreshRoots(ctx, tx, id)
}

func setCatalogState(ctx context.Context, tx *store.Tx, id *ent.ExternalID, state string) error {
	if id.ItemID != nil {
		return tx.Catalog.Item.UpdateOneID(*id.ItemID).SetCatalogState(item.CatalogState(state)).Exec(ctx)
	}
	return tx.Catalog.Entity.UpdateOneID(*id.EntityID).SetCatalogState(entity.CatalogState(state)).Exec(ctx)
}

func dropRefreshRoots(ctx context.Context, tx *store.Tx, id *ent.ExternalID) error {
	query := tx.Catalog.MetadataRefresh.Delete()
	if id.ItemID != nil {
		query.Where(metadatarefresh.ItemIDEQ(*id.ItemID))
	} else {
		query.Where(metadatarefresh.EntityIDEQ(*id.EntityID))
	}
	_, err := query.Exec(ctx)
	return err
}

// Rekey replaces the authoritative ID of the same node. A previously retired
// value can be made active again only when it already belongs to that node.
func Rekey(ctx context.Context, tx *store.Tx, from *ent.ExternalID, next string, at time.Time) error {
	if next == from.Value || next == "" {
		return fmt.Errorf("invalid replacement identity")
	}
	if err := tx.Catalog.ExternalID.Update().Where(externalOwner(from),
		externalid.ProviderEQ(from.Provider), externalid.NamespaceEQ(from.Namespace),
		externalid.ValueNEQ(next)).
		SetState(externalid.StateMerged).SetMergedIntoValue(next).SetConfirmedAt(at).Exec(ctx); err != nil {
		return err
	}
	target, err := FindIdentity(ctx, tx.Catalog, from.Provider, from.Namespace, next)
	if err != nil {
		return err
	}
	if target != nil {
		if !sameID(target.ItemID, from.ItemID) || !sameID(target.EntityID, from.EntityID) {
			return ErrIdentityChanged
		}
		err = target.Update().SetState(externalid.StateActive).ClearMergedIntoValue().SetConfirmedAt(at).Exec(ctx)
	} else {
		err = tx.Catalog.ExternalID.Create().SetProvider(from.Provider).SetNamespace(from.Namespace).
			SetValue(next).SetNillableItemID(from.ItemID).SetNillableEntityID(from.EntityID).SetConfirmedAt(at).Exec(ctx)
	}
	if err != nil {
		return err
	}
	if from.State == externalid.StateDeleted {
		if err := setCatalogState(ctx, tx, from, "complete"); err != nil {
			return err
		}
	}
	return dropRefreshRoots(ctx, tx, from)
}

// MoveIdentities puts all old aliases on the survivor. When both nodes carry
// an active ID in a namespace, keep the survivor's value and alias the old one.
func MoveIdentities(ctx context.Context, tx *store.Tx, kind string, from, to int64, at time.Time) error {
	owner := "entity_id"
	if kind == "item" {
		owner = "item_id"
	}
	if _, err := foldExec(ctx, tx, fmt.Sprintf(`
		UPDATE external_ids AS old SET
			state = 'merged',
			confirmed_at = ?,
			merged_into_value = (SELECT kept.value FROM external_ids kept WHERE kept.%[1]s = ?
				AND kept.provider = old.provider AND kept.namespace = old.namespace AND kept.state = 'active')
		WHERE old.%[1]s = ? AND EXISTS (SELECT 1 FROM external_ids kept WHERE kept.%[1]s = ?
			AND kept.provider = old.provider AND kept.namespace = old.namespace AND kept.state = 'active')`, owner),
		at, to, from, to); err != nil {
		return err
	}
	_, err := foldExec(ctx, tx, "UPDATE external_ids SET "+owner+" = ? WHERE "+owner+" = ?", to, from)
	return err
}

const (
	EntityMerged    = "catalog.entity_merged"
	IdentityRekeyed = "catalog.identity_rekeyed"
)

func PublishMerge(ctx context.Context, tx *store.Tx, kind string, from, to int64) error {
	return publishIdentityChange(ctx, tx, kind, EntityMerged, from, to)
}

func PublishRekey(ctx context.Context, tx *store.Tx, kind string, retained int64) error {
	return publishIdentityChange(ctx, tx, kind, IdentityRekeyed, retained, retained)
}

// IdentityEventTarget returns the surviving catalogue ID of a fold or re-key.
func IdentityEventTarget(row *ent.Event) (int64, error) {
	var event struct {
		To int64 `json:"to,string"`
	}
	err := json.Unmarshal(row.Data, &event)
	return event.To, err
}

func publishIdentityChange(ctx context.Context, tx *store.Tx, kind, event string, from, to int64) error {
	return tx.Publish(ctx, kind, event, struct {
		Type string `json:"type"`
		From int64  `json:"from,string"`
		To   int64  `json:"to,string"`
	}{event, from, to})
}
func (repo *Repository) RecordTVMergeHints(ctx context.Context, hints map[string]string) error {
	if len(hints) == 0 {
		return nil
	}
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		for from, to := range hints {
			if err := tx.Catalog.MetadataRefresh.Update().Where(rootRef("tvdb", "series", from)).SetMergeTarget(to).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}
