package app

import (
	"context"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// The Clean step of a released import source (06-import.md IMP-044). Each runs
// after the Record transaction that enqueued it.
const (
	releaseSourceAction   = workflow.ReleaseSourceAction
	tvReleaseSourceAction = workflow.TVReleaseSourceAction
)

// releaseMovieSource unlinks a movie import's released source.
func (work attempt) releaseMovieSource(ctx context.Context) error {
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseImported || row.SourcePath == "" || row.LibraryPath == "" {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	effect := placement.Effect{ID: row.ID, Source: row.SourcePath, Destination: row.LibraryPath,
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}}
	return importing.ReleaseSource(ctx, work.app.store.Catalog, work.app.files, work.complete, work.job.Args.RootID, effect)
}

// releaseTVSource unlinks a TV episode import's released source.
func (work attempt) releaseTVSource(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseImported || row.SourcePath == "" || row.LibraryPath == "" || row.RootFolderID == nil {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	effect := placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath), Destination: filepath.FromSlash(row.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}}
	return importing.ReleaseSource(ctx, work.app.store.Catalog, work.app.files, work.complete, *row.RootFolderID, effect)
}

// enqueueRelease schedules Clean in the Record transaction, so a crash after
// Record still releases the source.
func (work attempt) enqueueRelease(ctx context.Context, tx *store.Tx, mode placement.Mode, action string, itemID int64, target, rootID string) error {
	if mode != placement.ModeRelease {
		return nil
	}
	_, err := work.app.enqueue(ctx, tx, workArgs{Action: action, ItemID: itemID, Target: target, Owner: work.job.Args.Owner, RootID: rootID}, 0)
	return err
}

func (work attempt) finishNotWanted(ctx context.Context, tx *store.Tx, row *ent.Download, l importpipeline.Lifecycle) (*ent.Download, error) {
	return importing.FinishNotWanted(ctx, tx, row, l, work.job.Args.Requester, work.startSeeding)
}

func (app *App) inspectPayload(ctx context.Context, category, id, storage string) (placement.Effect, error) {
	return importing.InspectPayload(ctx, app.files, category, id, storage)
}

func (work attempt) placeImport(ctx context.Context, root *ent.RootFolder, adoption *libraryadoption.Library, effect placement.Effect) (placement.Transfer, error) {
	return importing.PlaceImport(ctx, work.app.store, work.app.stateDir, root, effect, adoption.CheckWrite, work.holdRoot,
		work.app.SuppressWatch, func(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
			return work.app.files.Commit(ctx, effect)
		})
}
