package tv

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

// ReleaseSource unlinks a TV episode import's released source.
func (work *DownloadAttempt) ReleaseSource(ctx context.Context) error {
	row, err := work.search.db.Catalog.Download.Get(ctx, work.Job.Args.Target)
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
	return importing.ReleaseSource(ctx, work.search.db.Catalog, work.files, work.complete, *row.RootFolderID, effect)
}

// enqueueRelease schedules Clean in the Record transaction, so a crash after
// Record still releases the source.
func (work *DownloadAttempt) enqueueRelease(ctx context.Context, tx *store.Tx, mode placement.Mode, action string, itemID int64, target, rootID string) error {
	if mode != placement.ModeRelease {
		return nil
	}
	_, err := work.search.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: itemID, Target: target, Owner: work.Job.Args.Owner, RootID: rootID}, 0)
	return err
}

func (work *DownloadAttempt) finishNotWanted(ctx context.Context, tx *store.Tx, row *ent.Download, l importpipeline.Lifecycle) (*ent.Download, error) {
	return importing.FinishNotWanted(ctx, tx, row, l, work.Job.Args.Requester, work.startSeeding)
}

func (work *DownloadAttempt) PlaceImport(ctx context.Context, root *ent.RootFolder, adoption *libraryadoption.Library, effect placement.Effect) (placement.Transfer, error) {
	return importing.PlaceImport(ctx, work.search.db, work.stateDir, root, effect, adoption.CheckWrite, work.holdRoot,
		work.ports.SuppressWatch, func(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
			return work.files.Commit(ctx, effect)
		})
}
