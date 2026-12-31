package downloads

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// requestTargetRedownloads upserts a redownload-lane SearchIntent per
// target that is not imported or not wanted (DLD-089 step 4), subject to the
// per-(item, slot) recurrence guard (DLD-093).
func RequestTargetRedownloads(ctx context.Context, db *store.Store, tx *store.Tx, id string, now time.Time, eligible ...func(*ent.DownloadTarget) (bool, error)) error {
	targets, err := Targets(ctx, tx, id)
	if err != nil {
		return err
	}
	pack, err := tx.Catalog.Download.Query().Where(download.IDEQ(id), download.HasTvPack()).Exist(ctx)
	if err != nil {
		return err
	}
	queued := false
	for _, target := range targets {
		if target.Outcome == downloadtarget.OutcomeImported || target.Outcome == downloadtarget.OutcomeNotWanted ||
			target.Outcome == downloadtarget.OutcomeSuperseded || pack && target.Outcome == downloadtarget.OutcomeSkipped {
			continue
		}
		if pack {
			wanted, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(target.ItemSlotID),
				itemslot.MonitoredEQ(true), itemslot.SearchHoldEQ(false), itemslot.HasTitleSlotWith(titleslot.MonitoredEQ(true)),
				itemslot.HasItemWith(item.CatalogStateEQ(item.CatalogStateComplete))).Exist(ctx)
			if err != nil {
				return err
			}
			if !wanted {
				continue
			}
		}
		if len(eligible) != 0 {
			wanted, err := eligible[0](target)
			if err != nil {
				return err
			}
			if !wanted {
				continue
			}
		}
		recent, err := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGT(now.Add(-RedownloadWindow)),
			download.HasTargetsWith(downloadtarget.ItemIDEQ(target.ItemID), downloadtarget.SlotDefinitionIDEQ(target.SlotDefinitionID),
				downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded))).Count(ctx)
		if err != nil {
			return err
		}
		if recent >= RedownloadLimit {
			if err := tx.Publish(ctx, "activity", "search.intent_dropped", map[string]any{"type": "search.intent_dropped", "reason": "recurrence",
				"itemId": strconv.FormatInt(target.ItemID, 10), "slot": target.SlotDefinitionID}); err != nil {
				return err
			}
			continue
		}
		ok, err := managed.EnqueueSearchIntent(ctx, tx, managed.SearchIntentInput{ItemID: target.ItemID, Slot: target.SlotDefinitionID,
			Lane: searchintent.LaneRedownload, Reason: "redownload"})
		if err != nil {
			return err
		}
		queued = queued || ok
	}
	if queued {
		_, err = db.Queue.InsertTx(ctx, tx.SQL, managed.SearchQueueDispatchArgs{}, nil)
	}
	return err
}

func BlocklistNativeFailure(ctx context.Context, tx *store.Tx, id, detail string) (bool, error) {
	if detail != "native_failed" && detail != "torrent_error" && detail != "missing_files" {
		return true, nil
	}
	degraded, err := HadNetworkOutage(ctx, tx.Catalog, id)
	return !degraded, err
}
