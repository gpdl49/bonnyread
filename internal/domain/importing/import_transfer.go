package importing

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	uuid "github.com/google/uuid"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
)

// ImportMode picks the transfer order from the payload (IMP-049): a torrent
// that is still seeding (client_seeding) keeps its source; a finished Usenet
// download (client_done) gives it up.
func ImportMode(seeding bool) placement.Mode {
	if seeding {
		return placement.ModeRetain
	}
	return placement.ModeRelease
}

func FileTransfer(transfer placement.Transfer) store.FileTransfer {
	return store.FileTransfer{Method: catalogfile.Transfer(transfer.Method), SourceKey: transfer.SourceKey}
}

// TransferMethod is the method an import event reports (IMP-055, IMP-091).
// Files recorded before the method was kept were verified copies.
func TransferMethod(file *ent.CatalogFile) string {
	if file.Transfer != nil {
		return string(*file.Transfer)
	}
	return string(catalogfile.TransferCopy)
}

// releaseSource runs Clean for a recorded file. A library file that is gone or
// differs from the journal keeps the source and ends the job: Clean must never
// delete the only copy.
func ReleaseSource(ctx context.Context, catalog *ent.Client, files SourceReleaser, complete Completion, rootID string, effect placement.Effect) error {
	root, err := catalog.RootFolder.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("the import's root folder no longer exists; the source is kept"))
	}
	if err != nil {
		return err
	}
	effect.RootPath, effect.RootMarker = root.Path, root.Marker
	err = files.ReleaseSource(effect)
	switch {
	case errors.Is(err, placement.ErrConflict):
		return river.JobCancel(errors.Join(errors.New("the library file differs from the journal; the source is kept"), err))
	case err != nil:
		return err
	}
	return complete(ctx, func(*store.Tx) error { return nil })
}

type SourceReleaser interface {
	ReleaseSource(placement.Effect) error
}

type Completion func(context.Context, func(*store.Tx) error) error

type PayloadFiles interface {
	DownloadDir(storage, category, marker string) (string, error)
	DownloadFile(string) (string, error)
	Inspect(context.Context, string) (placement.Fingerprint, error)
}

// inspectPayload fingerprints the one video of a finished Usenet download. The
// storage path must be the download's own directory in the given category.
func InspectPayload(ctx context.Context, files PayloadFiles, category, id, storage string) (placement.Effect, error) {
	dir, err := files.DownloadDir(storage, category, id)
	if err != nil {
		return placement.Effect{}, err
	}
	payload, err := files.DownloadFile(dir)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := files.Inspect(ctx, payload)
	if err != nil {
		return placement.Effect{}, err
	}
	return placement.Effect{ID: id, Source: payload, Fingerprint: fingerprint}, nil
}

func PlaceImport(ctx context.Context, db *store.Store, stateDir, owner string, fence ImportFence, root *ent.RootFolder, effect placement.Effect, upgrade *UpgradePlan,
	checkWrite func(context.Context, string) error, holdRoot func(context.Context, string) (func(), error),
	suppressWatch func(string, string), commit func(context.Context, placement.Effect) (placement.Transfer, error),
) (placement.Transfer, error) {
	if root.ReadOnly || placement.OverlappingRoots(root.Path, stateDir) {
		return placement.Transfer{}, placement.ErrConflict
	}
	if err := checkWrite(ctx, filepath.Join(root.Path, effect.Destination)); err != nil {
		return placement.Transfer{}, placement.ErrConflict
	}
	paths, err := db.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID)).Select(catalogfile.FieldPath).Strings(ctx)
	if err != nil {
		return placement.Transfer{}, err
	}
	key := placement.LibraryPathKey(effect.Destination)
	for _, path := range paths {
		other := placement.LibraryPathKey(path)
		if other == key && effect.Replaces {
			continue // the retire set's file, retired before the link
		}
		if other == key || strings.HasPrefix(other, key+"/") || strings.HasPrefix(key, other+"/") {
			return placement.Transfer{}, placement.ErrConflict
		}
	}
	effect.RootPath, effect.RootMarker = root.Path, root.Marker

	release, err := holdRoot(ctx, root.ID)
	if err != nil {
		return placement.Transfer{}, err
	}
	defer release()
	opened, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return placement.Transfer{}, err
	}
	defer opened.Close()
	if err := placement.VerifyMarker(opened, root.Marker); err != nil {
		return placement.Transfer{}, err
	}
	plan := ImportOpPlan{EffectID: effect.ID, RootID: root.ID, RootPath: root.Path, RootMarker: root.Marker,
		Source: effect.Source, Destination: effect.Destination, Fingerprint: effect.Fingerprint,
		Mode: effect.Mode, Methods: effect.Methods, Private: effect.Mutates}
	if upgrade != nil {
		plan.Retire = upgrade.files
	}
	op, err := openImportOperation(ctx, db, fence, owner, plan)
	if err != nil {
		return placement.Transfer{}, err
	}
	if err := op.resumePlacement(ctx); err != nil {
		return placement.Transfer{}, err
	}
	effect.Mode, effect.Methods, effect.Mutates = op.plan.Mode, op.plan.Methods, op.plan.Private
	if err := op.transferJournal(ctx, &effect); err != nil {
		return placement.Transfer{}, err
	}
	before := effect.BeforePublish
	var unlock func()
	lock := func() error {
		if unlock == nil {
			var err error
			unlock, err = placement.HoldMutationLock(ctx, opened)
			if err != nil {
				return err
			}
		}
		return db.Transact(ctx, func(tx *store.Tx) error { return fence(ctx, tx) })
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	var published bool
	effect.BeforePublish = func(alreadyPublished bool) error {
		published = alreadyPublished
		if err := lock(); err != nil {
			return err
		}
		return before(alreadyPublished)
	}
	if op.row.State == importop.StatePlanned && upgrade != nil && effect.Replaces {
		retired := placement.RetiredName(effect.Destination, effect.ID)
		if info, err := opened.Lstat(retired); err == nil && info.Mode().IsRegular() {
			effect.Journal.Retired = true
		}
	}
	effect.AttemptID = uuid.New()
	if err := op.startPlacement(ctx, opened, &effect); err != nil {
		return placement.Transfer{}, err
	}
	suppressWatch(root.ID, effect.Destination)
	transfer, placeErr := commit(ctx, effect)
	if placeErr == nil || errors.Is(placeErr, store.ErrStaleClaim) {
		return transfer, placeErr
	}
	if upgrade != nil && !published && op.row.State != importop.StateCommitted {
		if err := lock(); err != nil {
			return placement.Transfer{}, errors.Join(placeErr, err)
		}
		if op.row.State == importop.StateRetired {
			// Publication may have linked the new name before returning an
			// error from sync or advancing the journal.
			seen := op.evidence.Stage.Transfer.PublishedWitness
			err := placement.VerifyWitness(ctx, opened, effect.Destination, effect.Fingerprint, &seen, false)
			switch {
			case err == nil:
				published = true
			case !errors.Is(err, placement.ErrConflict):
				return placement.Transfer{}, errors.Join(placeErr, err)
			}
		}
		if !published {
			if err := RestoreUpgrade(upgrade); err != nil {
				return placement.Transfer{}, errors.Join(placeErr, err)
			}
		}
	}
	if errors.Is(placeErr, placement.ErrConflict) {
		if err := op.blockPlacement(ctx); err != nil {
			return placement.Transfer{}, errors.Join(placeErr, err)
		}
	}
	return transfer, placeErr
}

type PackEvidence interface {
	VerifyImportedPack(context.Context, *ent.Client, *ent.Download) error
}

type ImportVerification struct {
	db           *store.Store
	rootReadLock sync.Locker
	packEvidence PackEvidence
}

func NewImportVerification(db *store.Store, rootReadLock sync.Locker, packEvidence PackEvidence) *ImportVerification {
	return &ImportVerification{db: db, rootReadLock: rootReadLock, packEvidence: packEvidence}
}

// ReleaseImportedSource runs the IMP-044 Clean step for an imported Usenet
// Download. It is idempotent with the release_source job.
func ReleaseImportedSource(ctx context.Context, db *store.Store, rootReadLock sync.Locker, files SourceReleaser, row *ent.Download, verifyPack PackEvidence) error {
	return checkImportedSource(ctx, db, rootReadLock, files, row, verifyPack)
}

// VerifyImportedSource checks the same journal evidence as ReleaseImportedSource
// without modifying the source.
func (v *ImportVerification) VerifyImportedSource(ctx context.Context, row *ent.Download) error {
	return checkImportedSource(ctx, v.db, v.rootReadLock, nil, row, v.packEvidence)
}

func checkImportedSource(ctx context.Context, db *store.Store, rootReadLock sync.Locker, files SourceReleaser, row *ent.Download, verifyPack PackEvidence) error {
	catalog := db.Catalog
	if row.SourcePath == "" || row.LibraryPath == "" {
		return verifyPack.VerifyImportedPack(ctx, catalog, row)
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
		root, err = db.Catalog.RootFolder.Get(ctx, *row.RootFolderID)
	} else {
		rootReadLock.Lock()
		defer rootReadLock.Unlock()
		root, err = libraryroots.DefaultMovieRoot(ctx, db.Catalog)
	}
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	witness, err := PlacementWitness(ctx, catalog, row.ID, row.ID)
	if err != nil {
		return err
	}
	effect := placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Destination: filepath.FromSlash(row.LibraryPath), RootPath: root.Path, RootMarker: root.Marker,
		Fingerprint:   placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		SourceWitness: witness.SourceWitness, PublishedWitness: witness.PublishedWitness}
	if files == nil {
		return verifyImportPublication(ctx, ImportOpPlan{RootPath: root.Path, RootMarker: root.Marker,
			Destination: effect.Destination, Fingerprint: effect.Fingerprint}, &effect.PublishedWitness)
	}
	return files.ReleaseSource(effect)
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
// inspectStaged fingerprints the one supported video in a staging
// directory. Extraction output may keep the archive's folders, so the video
// may be in a subfolder; more than one video is ambiguous.
func InspectStaged(ctx context.Context, files PayloadFiles, stagingDir, downloadDir, id, storage string) (placement.Effect, error) {
	if filepath.Clean(storage) != stagingDir {
		return placement.Effect{}, errors.New("staging path is not this download's directory")
	}
	var source string
	err := filepath.WalkDir(storage, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !entry.Type().IsRegular() || (ext != ".mkv" && ext != ".mp4") || fileclass.SampleName(filepath.Base(name)) {
			return nil
		}
		if source != "" {
			return errors.New("ambiguous video payload")
		}
		source = name
		return nil
	})
	if err != nil {
		return placement.Effect{}, err
	}
	if source == "" {
		return placement.Effect{}, errors.New("video payload not found")
	}
	rel, err := filepath.Rel(downloadDir, source)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := files.Inspect(ctx, rel)
	return placement.Effect{ID: id, Source: rel, Fingerprint: fingerprint}, err
}
