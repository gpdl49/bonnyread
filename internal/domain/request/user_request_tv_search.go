package request

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

// Share equivalent work while it is active. Fulfilment transactions serialize
// the lookup with other fulfilments. Expired searches and terminal jobs do
// not suppress a later request.
func HasActiveTVSearch(ctx context.Context, tx *store.Tx, id int64, lifetime time.Duration, match func(string) (bool, error)) (bool, error) {
	ids, err := tx.Catalog.TVSearch.Query().Where(tvsearch.ItemSlotIDEQ(id), tvsearch.StateEQ(tvsearch.StateQueued),
		tvsearch.CreatedAtGT(time.Now().UTC().Add(-lifetime))).IDs(ctx)
	if err != nil {
		return false, err
	}

	for _, searchID := range ids {
		active, err := match(searchID)
		if err != nil || active {
			return active, err
		}
	}
	return false, nil
}
