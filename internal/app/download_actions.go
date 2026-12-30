package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// The user actions on a non-terminal movie or TV Download (DLD-094). Each
// moves the Download in the request's transaction; the client is changed
// afterwards by the seeding manager (torrents) or a client_cleanup job.

const downloadActionPermission = "activity:delete"

// Download detail codes of the user actions.
const (
	detailUserFailed  = "user_failed"
	detailUserRemoved = "user_removed"
	detailUserIgnored = "user_ignored"
)

func isDownloadAction(operation string) bool {
	return operation == "failDownload" || operation == "removeDownload" || operation == "ignoreDownload"
}

// authorizeDownloadAction requires activity:delete on every library target of
// the Download: a movie's library, or each episode's current root and the root
// of a journaled import.
func authorizeDownloadAction(ctx context.Context, catalog *ent.Client, id string) error {
	row, err := catalog.Download.Query().Where(download.IDEQ(id)).
		WithTargets(withTVTargetSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot().WithItem() })).Only(ctx)
	if err != nil {
		return notFound(err, "Download not found.")
	}
	for _, target := range row.Edges.Targets {
		slot := target.Edges.ItemSlot
		if slot.Edges.Item.Kind != item.KindEpisode {
			movie, err := store.MovieByID(ctx, catalog, target.ItemID)
			if err != nil {
				return notFound(err, "Download not found.")
			}
			if err := authorizeMovie(ctx, catalog, downloadActionPermission, movie); err != nil {
				return err
			}
			continue
		}
		if err := authorizeTVAcquisitionSlot(ctx, catalog, downloadActionPermission, slot); err != nil {
			return err
		}
		if row.RootFolderID == nil || *row.RootFolderID == slot.Edges.TitleSlot.RootFolderID {
			continue
		}
		groups, err := identity.RootLibraryGroups(ctx, catalog, []string{*row.RootFolderID})
		if err != nil {
			return err
		}
		if err := authorizeTarget(ctx, downloadActionPermission, access.Target{Kind: access.KindTV, LibraryGroups: groups}); err != nil {
			return err
		}
	}
	return nil
}

// downloadAction applies fail, remove or ignore as a compare-and-swap on the
// version the caller read (DLD-043, DLD-094).
func (app *App) downloadAction(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, call httpapi.Call) (httpapi.Reply, error) {
	row, err := tx.Catalog.Download.Get(ctx, call.DownloadID)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Download not found.")
	}
	if downloadrow.DownloadTerminal(row.Phase) {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This download has already finished.")
	}
	stale := problem(http.StatusPreconditionFailed, "precondition_failed", "The download changed since this version.")
	if row.Version != call.Version {
		return httpapi.Reply{}, stale
	}
	tv, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.TargetsItemKind(item.KindEpisode)).Exist(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	// A running import is placing a file that the action could delete or
	// leave without a catalog entry.
	running, err := app.importRunning(ctx, tx, row.ID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if running {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This download is being imported. Try again when the import job ends.")
	}

	phase, detail, event := download.PhaseAbandoned, detailUserIgnored, "user_ignore"
	var data map[string]any
	switch call.Operation {
	case "failDownload":
		phase, detail, event = download.PhaseFailed, detailUserFailed, "user_fail"
		data = map[string]any{"blocklist": call.Blocklist, "search": call.Search}
	case "removeDownload":
		detail, event = detailUserRemoved, "user_remove"
		data = map[string]any{"deleteData": call.DeleteData}
	}
	err = downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, phase, detail)
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return httpapi.Reply{}, stale
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return httpapi.Reply{}, err
	}
	actor := requestPrincipal(ctx).UserID
	create := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(event).SetReason(detail).
		SetActor(downloadevent.ActorUser).SetData(raw)
	if actor != "" {
		create.SetUserID(actor)
	}
	if err := create.Exec(ctx); err != nil {
		return httpapi.Reply{}, err
	}
	if err := app.disposeForUser(ctx, tx, row, call); err != nil {
		return httpapi.Reply{}, err
	}
	updated, err := tx.Catalog.Download.Get(ctx, row.ID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	// The ended grab frees the slot: its holds are re-evaluated (EVL-079).
	if tv {
		if err := publishTVDownload(ctx, tx, updated, "updated"); err != nil {
			return httpapi.Reply{}, err
		}
		if phase == download.PhaseFailed {
			if err := notifyTVObservation(ctx, tx, updated, actor); err != nil {
				return httpapi.Reply{}, err
			}
		}
		err = app.resolveDownloadHolds(ctx, tx, row.ID)
	} else {
		if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version); err != nil {
			return httpapi.Reply{}, err
		}
		if phase == download.PhaseFailed {
			if err := downloads.PublishDownload(ctx, tx, contract.DownloadFailed, updated, actor, detail, Slot, nil, ""); err != nil {
				return httpapi.Reply{}, err
			}
		}
		var movieID int64
		if movieID, err = downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID); err == nil {
			err = app.promoteFallback(ctx, tx, movieID, app.clock())
		}
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := audit.Record(identity.AuditRecord{Action: "download." + event, Outcome: auditevent.OutcomeOk, TargetType: "download", TargetID: row.ID,
		Diff: data}); err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, gen.DownloadActionResult{Id: uuid.MustParse(row.ID), Phase: gen.DownloadActionResultPhase(updated.Phase),
		Detail: updated.Detail, Version: updated.Version})
}

func (app *App) importRunning(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workArgs{}.Kind()).First(1).
		States("running").Where(`args ->> 'action' IN ('import', 'tv_import') AND args ->> 'target' = @target`,
		river.NamedArgs{"target": id}))
	if err != nil || len(jobs.Jobs) > 0 {
		return len(jobs.Jobs) > 0, err
	}
	// A season pack places its files in its own import job (D30).
	jobs, err = app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(tvPackImportArgs{}.Kind()).First(1).
		States("running").Where(`args ->> 'grabId' = @target`, river.NamedArgs{"target": id}))
	if err != nil {
		return false, err
	}
	return len(jobs.Jobs) > 0, nil
}

// disposeForUser applies one user action to the payload in the client. row is
// the Download as it was before the action.
func (app *App) disposeForUser(ctx context.Context, tx *store.Tx, row *ent.Download, call httpapi.Call) error {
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
		if torrent && downloads.KnownPublic(row.Private) {
			options.ClientDisposition = policy.DispositionRemoveData
		}
		client := failureClient{torrent: torrent, blackhole: untouched}
		if err := app.failDownload(ctx, tx, row, client, detailUserFailed, options); err != nil {
			return err
		}
		if untouched {
			return nil
		}
		if !torrent {
			return app.planFailedUsenetCleanup(ctx, tx, row.ID, detailUserFailed)
		}
		removal = downloads.RemovalFor(options.ClientDisposition)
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
			return app.planUsenetCleanup(ctx, tx, row.ID, *removal)
		}
		if !row.AddIntent {
			return nil
		}
		// The ignored item stays in NZBFast. Holding it keeps orphan cleanup
		// away from its files (DLD-106).
		return tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionActive).
			SetRetentionDetail(detailUserIgnored).Exec(ctx)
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
		return app.enqueueCleanup(ctx, tx, updated)
	}
	update.SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding)
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	return app.enqueueSeed(ctx, tx, updated, 0)
}
