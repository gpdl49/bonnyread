package tv

import (
	"context"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

func ImportCancellation(ctx context.Context, tx *store.Tx, id string) (string, string, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if ent.IsNotFound(err) {
		return "", "The download no longer exists.", nil
	}
	if err != nil {
		return "", "", err
	}
	if row.Phase != download.PhaseImporting || row.RootFolderID == nil || row.SourcePath == "" || row.LibraryPath == "" || row.Sha256 == "" ||
		store.CheckTVDownloadResumable(row) != nil {
		return "", "This import has no retryable file journal.", nil
	}
	targets, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).
		WithItemSlot(func(q *ent.ItemSlotQuery) { q.WithItem() }).All(ctx)
	if err != nil {
		return "", "", err
	}
	if len(targets) != 1 || len(targets[0].Retire) != 0 || targets[0].Edges.ItemSlot == nil ||
		targets[0].Edges.ItemSlot.Coverage == itemslot.CoverageComplete ||
		targets[0].Edges.ItemSlot.Edges.Item == nil || string(targets[0].Edges.ItemSlot.Edges.Item.CatalogState) == "tombstoned" {
		return "", "This import may be replacing an existing file or has multiple targets.", nil
	}
	return "Stop this import and keep its files and journal. You can retry it from Downloads.", "", nil
}

func CancelImport(ctx context.Context, tx *store.Tx, id string) error {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return err
	}
	updated, _, err := tvcatalog.RecordTVObservation(ctx, tx, row.ID, row.Version, store.TVObservation{
		Phase: download.PhaseImportBlocked, Detail: "import_cancelled",
	})
	if err != nil {
		return err
	}
	return PublishDownload(ctx, tx, updated, "updated")

}

func CancelEpisodeSearch(ctx context.Context, tx *store.Tx, id string) error {
	return tx.Catalog.TVSearch.Update().Where(tvsearch.IDEQ(id), tvsearch.StateEQ(tvsearch.StateQueued)).SetState(tvsearch.StateFailed).Exec(ctx)
}
