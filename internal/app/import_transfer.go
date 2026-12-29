package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// The Clean step of a released import source (06-import.md IMP-044). Each runs
// after the Record transaction that enqueued it.
const (
	releaseSourceAction   = "release_source"
	tvReleaseSourceAction = "tv_release_source"
)

// importMode picks the transfer order from the payload (IMP-049): a torrent
// that is still seeding (client_seeding) keeps its source; a finished Usenet
// download (client_done) gives it up.
func importMode(seeding bool) placement.Mode {
	if seeding {
		return placement.ModeRetain
	}
	return placement.ModeRelease
}

func fileTransfer(transfer placement.Transfer) store.FileTransfer {
	return store.FileTransfer{Method: catalogfile.Transfer(transfer.Method), SourceKey: transfer.SourceKey}
}

// transferMethod is the method an import event reports (IMP-055, IMP-091).
// Files recorded before the method was kept were verified copies.
func transferMethod(file *ent.CatalogFile) string {
	if file.Transfer != nil {
		return string(*file.Transfer)
	}
	return string(catalogfile.TransferCopy)
}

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
	return work.releaseSource(ctx, work.job.Args.RootID, effect)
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
	return work.releaseSource(ctx, *row.RootFolderID, effect)
}

// releaseSource runs Clean for a recorded file. A library file that is gone or
// differs from the journal keeps the source and ends the job: Clean must never
// delete the only copy.
func (work attempt) releaseSource(ctx context.Context, rootID string, effect placement.Effect) error {
	root, err := work.app.store.Catalog.RootFolder.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("the import's root folder no longer exists; the source is kept"))
	}
	if err != nil {
		return err
	}
	effect.RootPath, effect.RootMarker = root.Path, root.Marker
	err = work.app.files.ReleaseSource(effect)
	switch {
	case errors.Is(err, placement.ErrConflict):
		return river.JobCancel(errors.Join(errors.New("the library file differs from the journal; the source is kept"), err))
	case err != nil:
		return err
	}
	return work.complete(ctx, func(*store.Tx) error { return nil })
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
