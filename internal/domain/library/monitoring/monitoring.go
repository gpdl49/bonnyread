// Package monitoring changes item-slot acquisition state.
package monitoring

import (
	"context"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

func ClearSearchHold(ctx context.Context, tx *store.Tx, slotID int64) error {
	return tx.Catalog.ItemSlot.Update().Where(itemslot.IDEQ(slotID), itemslot.SearchHoldEQ(true)).
		SetSearchHold(false).AddVersion(1).Exec(ctx)
}

// PublishChange records a monitoring transition under Invariant M.
func PublishChange(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot, cause string) error {
	return tx.Publish(ctx, "library", "item_slot.monitoring_changed", map[string]any{
		"type": "item_slot.monitoring_changed", "item": strconv.FormatInt(slot.ItemID, 10),
		"slot": slot.SlotDefinitionID, "old": !slot.Monitored, "new": slot.Monitored,
		"cause": cause, "version": slot.Version,
	})
}
