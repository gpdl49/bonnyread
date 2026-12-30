package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

func (app *App) enqueueCleanup(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	// A TV job runs under the download's own fence and carries no item; a
	// season pack targets several items (D30).
	movie, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.NotTVDownload()).Exist(ctx)
	if err != nil {
		return err
	}
	var itemID int64
	// A blocked removal is still owned by the original client. Housekeeping
	// may queue it again when that client is configured.
	if row.RetentionDetail == downloads.DetailClientTargetChanged {
		if row.TorrentTarget != "" {
			current, err := torrenttransport.CurrentTarget(ctx, tx.Catalog)
			if err != nil || current != row.TorrentTarget {
				return err
			}
		} else if row.UsenetTarget == "" || row.UsenetTarget != app.nzbfastTarget {
			return nil
		}
	}
	if movie {
		if itemID, err = downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID); err != nil {
			return err
		}
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: downloads.ClientCleanupAction, ItemID: itemID, Target: row.ID,
		Owner: app.server.OwnerName, TorrentTarget: row.TorrentTarget, UsenetTarget: row.UsenetTarget}, 0)
	return err
}

// releaseImportedSource runs the IMP-044 Clean step for an imported Usenet
// Download. It is idempotent with the release_source job.
func (work attempt) releaseImportedSource(ctx context.Context, row *ent.Download) error {
	catalog := work.app.store.Catalog
	if row.SourcePath == "" || row.LibraryPath == "" {
		return work.verifyImportedPack(ctx, row)
	}
	// The primary placement is on the Download, with any extra placements
	// journaled on its targets. Verify those before releasing the source.
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported), downloadtarget.LibraryPathNotNil()).All(ctx)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if target.RootFolderID == nil || target.LibraryPath == nil {
			return placement.ErrConflict
		}
		root, err := catalog.RootFolder.Get(ctx, *target.RootFolderID)
		if ent.IsNotFound(err) {
			return placement.ErrConflict
		}
		if err != nil {
			return err
		}
		if err := verifyCleanupPlacement(root, *target.LibraryPath, row.SizeBytes); err != nil {
			return err
		}
	}
	var root *ent.RootFolder
	if row.RootFolderID != nil {
		root, err = work.app.store.Catalog.RootFolder.Get(ctx, *row.RootFolderID)
	} else {
		work.app.rootMu.RLock()
		defer work.app.rootMu.RUnlock()
		root, err = defaultMovieRoot(ctx, work.app.store.Catalog)
	}
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	return work.app.files.ReleaseSource(placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Destination: filepath.FromSlash(row.LibraryPath), RootPath: root.Path, RootMarker: root.Marker,
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}})
}

func (work attempt) verifyImportedPack(ctx context.Context, row *ent.Download) error {
	// Season packs journal each placement separately. Check their files
	// again at cleanup, since a file can disappear after import commits.
	pack, err := row.QueryTvPack().Only(ctx)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	catalog := work.app.store.Catalog
	journal, err := readPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		return placement.ErrConflict
	}
	root, err := catalog.RootFolder.Get(ctx, pack.RootFolderID)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || op.RootMarker != root.Marker {
			return placement.ErrConflict
		}
		if err := placement.VerifyPublishedFile(library, filepath.FromSlash(op.LibraryPath), op.SizeBytes); err != nil {
			return err
		}
	}
	return nil
}

func verifyCleanupPlacement(root *ent.RootFolder, path string, size int64) error {
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	return placement.VerifyPublishedFile(library, filepath.FromSlash(path), size)
}

// Cleanup dispatch uses the shared workflow job until R8.
func (app *App) downloadCleanup() *downloads.Cleanup {
	return downloads.NewCleanup(app.store, app.keepCompleted, app.keepFailed, app.enqueueCleanup)
}

func (app *App) planUsenetCleanup(ctx context.Context, tx *store.Tx, id string, removal download.Removal) error {
	return app.downloadCleanup().PlanUsenetCleanup(ctx, tx, id, removal)
}

func (app *App) planImportedUsenetCleanup(ctx context.Context, tx *store.Tx, id string) error {
	return app.downloadCleanup().PlanImportedUsenetCleanup(ctx, tx, id)
}

func (app *App) planFailedUsenetCleanup(ctx context.Context, tx *store.Tx, id, reason string) error {
	return app.downloadCleanup().PlanFailedUsenetCleanup(ctx, tx, id, reason)
}

func (work attempt) cleanupClient(ctx context.Context) error {
	cleanup := downloads.NewCleanupAttempt(work.app.store, work.app.downloadDir, work.job.Args.Target,
		work.job.Args.ItemID == 0, work.job.CreatedAt, observationDelay, work.complete, work.app.torrentClient,
		work.job.Args.TorrentTarget, work.job.Args.UsenetTarget, work.app.nzbfastTarget,
		func(ctx context.Context, tx *store.Tx) error {
			return work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow)
		},
		func() (downloads.UsenetRemover, bool) {
			remover, ok := work.app.downloader.(downloads.UsenetRemover)
			return remover, ok
		},
		// R7b supplies the import journal evidence. TV pack verification moves in R8.
		func(ctx context.Context, row *ent.Download) error {
			err := work.releaseImportedSource(ctx, row)
			if errors.Is(err, placement.ErrConflict) {
				return downloads.ErrUnverifiedImport
			}
			return err
		},
		work.overlapsLibrary,
		func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return publishTVDownload(ctx, tx, row, "updated")
		},
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return publishChange(ctx, tx, "activity", "download", id, "updated", version)
		},
		func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return work.enqueueSeed(ctx, tx, row, 0)
		})
	return cleanup.Run(ctx)
}
