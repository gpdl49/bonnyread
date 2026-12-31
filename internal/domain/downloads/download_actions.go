package downloads

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// Download detail codes of the user actions.
const (
	DetailUserFailed  = "user_failed"
	DetailUserRemoved = "user_removed"
	DetailUserIgnored = "user_ignored"
)

// downloadAction applies fail, remove or ignore as a compare-and-swap on the
// version the caller read (DLD-043, DLD-094).
func ApplyUserAction(ctx context.Context, tx *store.Tx, call ActionInput, hooks ActionHooks) (ActionResult, error) {
	row, err := tx.Catalog.Download.Get(ctx, call.ID)
	if ent.IsNotFound(err) {
		return ActionResult{}, ErrActionMissing
	}
	if err != nil {
		return ActionResult{}, err
	}
	if downloadrow.DownloadTerminal(row.Phase) {
		return ActionResult{}, ErrActionFinished
	}
	if row.Version != call.Version {
		return ActionResult{}, ErrActionStale
	}
	tv, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.TargetsItemKind(item.KindEpisode)).Exist(ctx)
	if err != nil {
		return ActionResult{}, err
	}
	// A running import is placing a file that the action could delete or
	// leave without a catalog entry.
	running, err := hooks.ImportRunning(ctx, tx, row.ID)
	if err != nil {
		return ActionResult{}, err
	}
	if running {
		return ActionResult{}, ErrActionImporting
	}

	phase, detail, event := download.PhaseAbandoned, DetailUserIgnored, "user_ignore"
	var data map[string]any
	switch call.Operation {
	case "failDownload":
		phase, detail, event = download.PhaseFailed, DetailUserFailed, "user_fail"
		data = map[string]any{"blocklist": call.Blocklist, "search": call.Search}
	case "removeDownload":
		detail, event = DetailUserRemoved, "user_remove"
		data = map[string]any{"deleteData": call.DeleteData}
	}
	err = downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, phase, detail)
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return ActionResult{}, ErrActionStale
	}
	if err != nil {
		return ActionResult{}, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return ActionResult{}, err
	}
	actor := call.Actor
	create := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(event).SetReason(detail).
		SetActor(downloadevent.ActorUser).SetData(raw)
	if actor != "" {
		create.SetUserID(actor)
	}
	if err := create.Exec(ctx); err != nil {
		return ActionResult{}, err
	}
	if err := disposeForUser(ctx, tx, row, call, hooks); err != nil {
		return ActionResult{}, err
	}
	updated, err := tx.Catalog.Download.Get(ctx, row.ID)
	if err != nil {
		return ActionResult{}, err
	}
	// The ended grab frees the slot: its holds are re-evaluated (EVL-079).
	if err := hooks.AfterDisposition(ctx, tx, updated, tv, phase, actor, detail); err != nil {
		return ActionResult{}, err
	}

	if updated.TorrentTarget != "" {
		pack, err := tx.Catalog.Download.Query().Where(download.IDEQ(updated.ID), download.HasTvPack()).Exist(ctx)
		if err != nil {
			return ActionResult{}, err
		}
		if pack {
			if err := SettleTorrentPackClaims(ctx, tx, updated.ID, detail); err != nil {
				return ActionResult{}, err
			}
		}
	}
	return ActionResult{Download: updated, Event: event, Data: data}, nil
}

// disposeForUser applies one user action to the payload in the client. row is
// the Download as it was before the action.
func disposeForUser(ctx context.Context, tx *store.Tx, row *ent.Download, call ActionInput, hooks ActionHooks) error {
	torrent := row.TorrentTarget != ""
	// A restored Download describes another installation's client items, so
	// only its record changes.
	restored := store.CheckTVDownloadResumable(row) != nil
	// A torrent blackhole has no client item to stop or remove (DLD-030).
	blackhole, err := tx.Catalog.BlackholeState.Query().Where(blackholestate.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil {
		return err
	}
	untouched := restored || blackhole
	var removal *download.Removal
	switch call.Operation {
	case "failDownload":
		// The DLD-058 default disposition.
		options := policy.ActionParams{Blocklist: call.Blocklist, Search: call.Search, ClientDisposition: policy.DispositionKeep}
		if torrent && KnownPublic(row.Private) {
			options.ClientDisposition = policy.DispositionRemoveData
		}
		if err := hooks.Fail(ctx, tx, row, torrent, untouched, options); err != nil {
			return err
		}
		if untouched {
			return nil
		}
		if !torrent {
			return hooks.PlanFailedUsenet(ctx, tx, row.ID, DetailUserFailed)
		}
		removal = RemovalFor(options.ClientDisposition)
		if row.ClientID != "" {
			return nil
		}
	case "removeDownload":
		value := download.RemovalRemove
		if call.DeleteData {
			value = download.RemovalRemoveData
		}
		removal = &value
	}
	if untouched {
		return nil
	}
	if !torrent {
		if removal != nil {
			return hooks.PlanUsenet(ctx, tx, row.ID, *removal)
		}
		if !row.AddIntent {
			return nil
		}
		// The ignored item stays in NZBFast. Holding it keeps orphan cleanup
		// away from its files (DLD-106).
		return tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionActive).
			SetRetentionDetail(DetailUserIgnored).Exec(ctx)
	}
	if !row.AddIntent && row.ClientID == "" {
		// Nothing was sent to the client.
		return nil
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID)
	if removal != nil {
		update.SetRemoval(*removal)
	}
	if row.ClientID == "" {
		// The add may still be in flight: find the item by its marker.
		updated, err := update.Save(ctx)
		if err != nil {
			return err
		}
		return hooks.EnqueueCleanup(ctx, tx, updated)
	}
	update.SetRetention(download.RetentionSeeding).SetRetentionDetail(RetentionSeeding)
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	return hooks.EnqueueSeed(ctx, tx, updated)
}

func SettleTorrentPackClaims(ctx context.Context, tx *store.Tx, id, detail string) error {
	return tx.Catalog.DownloadTarget.Update().Where(downloadtarget.DownloadIDEQ(id), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
		SetOutcome(downloadtarget.OutcomeRejected).SetReason(detail).Exec(ctx)
}
