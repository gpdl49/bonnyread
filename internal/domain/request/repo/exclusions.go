package repo

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

// RequestExcluded reports whether an Exclusion that applies to user requests
// (applies_to user_requests or both, DOM-097) covers a request target: the
// node itself, a season's or episode's series, or an external id of one of
// them.
func RequestExcluded(ctx context.Context, tx *store.Tx, entityID, itemID int64) (bool, error) {
	var entities, items []int64
	if itemID != 0 {
		items = append(items, itemID)
		row, err := tx.Catalog.Item.Get(ctx, itemID)
		if err != nil {
			return false, err
		}
		if row.ContainerID != nil {
			entityID = *row.ContainerID
		}
	}
	for id := entityID; id != 0 && len(entities) < 8; {
		entities = append(entities, id)
		row, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(id)).Only(ctx)
		if err != nil {
			return false, err
		}
		if row.ParentID == nil {
			break
		}
		id = *row.ParentID
	}
	applies := exclusion.AppliesToIn(exclusion.AppliesToUserRequests, exclusion.AppliesToBoth)
	direct, err := tx.Catalog.Exclusion.Query().Where(applies, exclusion.Or(exclusion.EntityIDIn(entities...), exclusion.ItemIDIn(items...))).Exist(ctx)
	if err != nil || direct {
		return direct, err
	}
	refs, err := tx.Catalog.ExternalID.Query().Where(externalid.Or(externalid.EntityIDIn(entities...), externalid.ItemIDIn(items...))).All(ctx)
	if err != nil {
		return false, err
	}
	for _, ref := range refs {
		hit, err := tx.Catalog.Exclusion.Query().Where(applies, exclusion.ProviderEQ(ref.Provider),
			exclusion.NamespaceEQ(ref.Namespace), exclusion.ValueEQ(ref.Value)).Exist(ctx)
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

// RequestExcludedRef reports whether an Exclusion that applies to user
// requests names an external reference, before any catalog node exists.
func RequestExcludedRef(ctx context.Context, tx *store.Tx, provider, namespace, value string) (bool, error) {
	return tx.Catalog.Exclusion.Query().Where(exclusion.AppliesToIn(exclusion.AppliesToUserRequests, exclusion.AppliesToBoth),
		exclusion.ProviderEQ(provider), exclusion.NamespaceEQ(namespace), exclusion.ValueEQ(value)).Exist(ctx)
}
