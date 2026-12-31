package repo

import (
	"context"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchledger"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// CheckTitleImports checks for work that must settle before retirement starts.
func CheckTitleImports(ctx context.Context, c *ent.Client, titleID int64) error {
	inTitle := titleslot.TitleIDEQ(titleID)
	rows, err := c.Download.Query().Where(download.Or(
		download.HasTargetsWith(downloadtarget.HasItemSlotWith(itemslot.HasTitleSlotWith(inTitle))),
		download.HasTvPackWith(tvpackdownload.HasTitleSlotWith(inTitle)),
	)).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := checkTitleImport(ctx, c, row); err != nil {
			return err
		}
	}
	return nil
}

func checkTitleImport(ctx context.Context, c *ent.Client, row *ent.Download) error {
	if row.Phase == download.PhaseImporting {
		return ErrTitleInUse
	}
	unfinished, err := c.ImportOp.Query().Where(importop.OwnerEQ(row.ID),
		importop.StateNotIn(importop.StateDone, importop.StateFailed)).Exist(ctx)
	if err == nil && unfinished {
		return ErrTitleInUse
	}
	return err
}

func clearTitleAcquisition(ctx context.Context, tx *store.Tx, title *ent.Title, entities, placements []int64, opts RemoveTitleOptions) error {
	c := tx.Catalog
	items, err := c.Item.Query().Where(item.ContainerIDIn(entities...)).IDs(ctx)
	if err != nil {
		return err
	}
	if title.ItemID != nil {
		items = append(items, *title.ItemID)
	}
	if err := metadatarepo.ResolveLibraryIdentityIssues(ctx, tx, items, entities, opts.Now.UTC()); err != nil {
		return err
	}
	slots, err := c.ItemSlot.Query().Where(itemslot.TitleSlotIDIn(placements...)).IDs(ctx)
	if err != nil {
		return err
	}
	movieSearches, err := c.Search.Query().Where(search.ItemIDIn(items...)).IDs(ctx)
	if err != nil {
		return err
	}
	tvSearches, err := c.TVSearch.Query().Where(tvsearch.ItemSlotIDIn(slots...)).IDs(ctx)
	if err != nil {
		return err
	}
	if opts.CancelJobs != nil {
		if err := opts.CancelJobs(ctx, tx, append(movieSearches, tvSearches...), title.ItemID, placements); err != nil {
			return err
		}
	}
	// TV episode searches cascade with their slots; movie searches and
	// indexer result snapshots have logical IDs and need explicit disposal.
	if _, err := c.IndexerSearch.Delete().Where(indexersearch.SearchIDIn(append(movieSearches, tvSearches...)...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.Search.Delete().Where(search.ItemIDIn(items...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.SearchIntent.Delete().Where(searchintent.ItemIDIn(items...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.SearchLedger.Delete().Where(searchledger.ItemIDIn(items...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.PendingGrab.Delete().Where(pendinggrab.Or(pendinggrab.ItemIDIn(items...), pendinggrab.TitleSlotIDIn(placements...))).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.GrabSlot.Delete().Where(grabslot.ItemIDIn(items...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.GrabDecision.Delete().Where(grabdecision.Or(grabdecision.ItemIDIn(items...), grabdecision.TitleSlotIDIn(placements...))).Exec(ctx); err != nil {
		return err
	}
	if _, err := c.ReleaseDecision.Delete().Where(releasedecision.ItemIDIn(items...)).Exec(ctx); err != nil {
		return err
	}
	if err := detachTitleDownloads(ctx, tx, slots, placements, opts); err != nil {
		return err
	}
	if !opts.KeepFiles {
		present, err := c.CatalogFile.Query().Where(catalogfile.TitleSlotIDIn(placements...), catalogfile.StateEQ(catalogfile.StatePresent)).Exist(ctx)
		if err != nil {
			return err
		}
		if present {
			return ErrTitleInUse
		}
		_, err = c.CatalogFile.Delete().Where(catalogfile.TitleSlotIDIn(placements...)).Exec(ctx)
		return err
	}
	return nil
}

func detachTitleDownloads(ctx context.Context, tx *store.Tx, slots, placements []int64, opts RemoveTitleOptions) error {
	c := tx.Catalog
	rows, err := c.Download.Query().Where(download.Or(
		download.HasTargetsWith(downloadtarget.ItemSlotIDIn(slots...)),
		download.HasTvPackWith(tvpackdownload.TitleSlotIDIn(placements...)),
	)).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := checkTitleImport(ctx, c, row); err != nil {
			return err
		}
		if _, err := c.DownloadTarget.Delete().Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.ItemSlotIDIn(slots...)).Exec(ctx); err != nil {
			return err
		}
		if _, err := c.TVPackDownload.Delete().Where(tvpackdownload.DownloadIDEQ(row.ID), tvpackdownload.TitleSlotIDIn(placements...)).Exec(ctx); err != nil {
			return err
		}
		shared, err := c.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).Exist(ctx)
		if err != nil {
			return err
		}
		if shared {
			continue
		}
		if _, err := c.ImportOp.Delete().Where(importop.OwnerEQ(row.ID)).Exec(ctx); err != nil {
			return err
		}
		if _, err := c.TVPackPlacement.Delete().Where(tvpackplacement.DownloadIDEQ(row.ID)).Exec(ctx); err != nil {
			return err
		}
		blackhole, err := c.BlackholeState.Delete().Where(blackholestate.DownloadIDEQ(row.ID)).Exec(ctx)
		if err != nil {
			return err
		}
		if blackhole != 0 && row.ClientID == "" {
			if err := c.Download.DeleteOne(row).Exec(ctx); err != nil {
				return err
			}
			continue
		}
		if err := disposeDetachedDownload(ctx, tx, row, opts); err != nil {
			return err
		}
	}
	return nil
}

// Detached rows survive only while client cleanup or a seed obligation can
// still use them. A running transfer loses its acquisition targets and is
// fenced out of import, even when the client will keep running the torrent.
func disposeDetachedDownload(ctx context.Context, tx *store.Tx, row *ent.Download, opts RemoveTitleOptions) error {
	if store.CheckTVDownloadResumable(row) != nil || row.Retention == download.RetentionRemoved || row.Retention == download.RetentionVanished || row.Retention == download.RetentionStopped ||
		!row.AddIntent && (row.TorrentTarget == "" || row.ClientID == "" && row.HeldClientID == "") {
		return tx.Catalog.Download.DeleteOne(row).Exec(ctx)
	}
	if opts.DisposeDownload == nil && row.TorrentTarget == "" {
		return ErrTitleInUse
	}
	update := row.Update().SetDetail(model.DownloadTitleRemoved).ClearLibraryPath().ClearRootFolderID().AddVersion(1)
	if !downloadrow.DownloadTerminal(row.Phase) {
		update.SetPhase(download.PhaseAbandoned).SetPhaseEnteredAt(opts.Now)
	}
	if row.TorrentTarget != "" && row.ClientID != "" && row.Retention != download.RetentionStopped {
		update.SetRetention(download.RetentionSeeding).ClearRemoval()
	}
	updated, err := update.Save(ctx)
	if err == nil && opts.DisposeDownload != nil {
		err = opts.DisposeDownload(ctx, tx, updated)
	}
	return err
}
