package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackplacement"
	"github.com/gpdl49/bonnyread/internal/tvimportplan"
)

var errTVPackPayload = errors.New("TV pack requires the exact settled NZBFast payload")

type tvPackImportArgs tvPackArgs

func (tvPackImportArgs) Kind() string { return "tv_pack_import" }

func (args tvPackImportArgs) InsertOpts() river.InsertOpts { return tvPackArgs(args).InsertOpts() }

// enqueueTVPackImport is the private handoff for a settled reservation. It can
// also recreate a job after a full logical restore. Submission never calls it.
func (app *App) enqueueTVPackImport(ctx context.Context, id string) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.TVPackGrab.Get(ctx, id)
		if ent.IsNotFound(err) {
			return errTVPackUnavailable
		}
		if err != nil {
			return err
		}
		principal := requestPrincipal(ctx)
		if row.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return errTVPackUnavailable
		}
		if _, err := authorizeTVPackGrab(ctx, tx.Catalog, row.TitleSlotID, row.RootFolderID); err != nil {
			return err
		}
		if err := checkTVPackPayload(row); err != nil {
			return err
		}
		journal, err := readPackJournal(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if len(journal) > 0 && slices.IndexFunc(journal, func(op *ent.TVPackPlacement) bool { return !op.Cleaned }) < 0 {
			return nil
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, tvPackImportArgs{GrabID: id}, nil)
		return err
	})
}

func checkTVPackPayload(row *ent.TVPackGrab) error {
	if row.NzbURL == "" {
		return errTVPackRestored
	}
	marker, err := uuid.Parse(row.ID)
	if err != nil || marker == uuid.Nil || marker.String() != row.ID || row.Phase != tvpackgrab.PhasePayloadReady ||
		!row.AddIntent || row.OfferSnapshot == nil || row.ClientID == "" || row.ClientID == row.HeldClientID {
		return errTVPackPayload
	}
	return nil
}

type tvPackImportWorker struct {
	river.WorkerDefaults[tvPackImportArgs]
	app *App
}

func (*tvPackImportWorker) Timeout(*river.Job[tvPackImportArgs]) time.Duration { return tvFileTimeout }

type tvPackImportAttempt struct {
	app     *App
	job     *river.Job[tvPackImportArgs]
	fence   store.Fence
	version int64
}

func (worker *tvPackImportWorker) Work(ctx context.Context, job *river.Job[tvPackImportArgs]) error {
	app := worker.app
	fence, err := app.store.Claim(ctx, "tv_pack_import:"+job.Args.GrabID, job.JobRow)
	if err != nil {
		return err
	}
	row, err := app.store.Catalog.TVPackGrab.Get(ctx, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(errTVPackUnavailable)
	}
	if err != nil {
		return err
	}
	if err := checkTVPackPayload(row); err != nil {
		return river.JobCancel(err)
	}
	work := tvPackImportAttempt{app: app, job: job, fence: fence, version: row.Version}
	journal, err := readPackJournal(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		journal, err = work.plan(ctx, row)
		if err != nil {
			return err
		}
	}
	for _, op := range journal {
		if op.FileID == nil {
			if err := work.apply(ctx, op.ID, false); err != nil {
				return err
			}
		}
		if !op.Cleaned {
			if err := work.apply(ctx, op.ID, true); err != nil {
				return err
			}
		}
	}
	return store.Complete(ctx, app.store, fence, job, func(tx *store.Tx) error {
		_, err := work.reservation(ctx, tx)
		return err
	})
}

func readPackJournal(ctx context.Context, catalog *ent.Client, id string) ([]*ent.TVPackPlacement, error) {
	return catalog.TVPackPlacement.Query().Where(tvpackplacement.GrabIDEQ(id)).Order(tvpackplacement.ByOrdinal()).All(ctx)
}

func (work tvPackImportAttempt) reservation(ctx context.Context, tx *store.Tx) (*ent.TVPackGrab, error) {
	row, err := readTVPackReservation(ctx, tx.Catalog, work.job.Args.GrabID)
	if err != nil {
		return nil, err
	}
	if row.Version != work.version {
		return nil, store.ErrStaleClaim
	}
	return row, checkTVPackPayload(row)
}

func (work tvPackImportAttempt) transaction(ctx context.Context, callback func(*store.Tx, *ent.TVPackGrab, *tvPackImportSnapshot) error) error {
	// Follow the root configuration writer's lock order. The catalog and
	// River locks also cover publication, so a superseded attempt cannot write.
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		row, err := work.reservation(ctx, tx)
		if err != nil {
			return err
		}
		snapshot, err := work.snapshot(ctx, tx, row)
		if err != nil {
			return err
		}
		return callback(tx, row, snapshot)
	})
}

func (work tvPackImportAttempt) plan(ctx context.Context, row *ent.TVPackGrab) ([]*ent.TVPackPlacement, error) {
	client, ok := work.app.downloader.(tvDownloader)
	if !ok {
		return nil, errTVPackPayload
	}
	found, err := client.Observe(ctx, row.ID, row.ClientID)
	if err != nil {
		return nil, err
	}
	if found.Phase != "importing" || found.Detail != "history_settled" || found.ClientID != row.ClientID {
		return nil, errTVPackPayload
	}
	directory, err := work.app.files.DownloadDir(found.Storage, nzbfast.TVCategory, row.ID)
	if err != nil {
		return nil, err
	}
	payload, err := listPackPayload(ctx, work.app.files, directory)
	if err != nil {
		return nil, err
	}
	var journal []*ent.TVPackPlacement
	err = work.transaction(ctx, func(tx *store.Tx, row *ent.TVPackGrab, snapshot *tvPackImportSnapshot) error {
		journal, err = readPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, snapshot.root.Marker)
		if err != nil {
			return err
		}
		defer root.Close()
		plan, err := tvimportplan.Build(snapshot.auth, snapshot.current, payload)
		if err != nil {
			return err
		}
		paths, err := packCatalogPaths(ctx, tx.Catalog, snapshot.root.ID)
		if err != nil {
			return err
		}
		creates := make([]*ent.TVPackPlacementCreate, 0, len(plan.Placements))
		for i, op := range plan.Placements {
			ids := make([]int64, 0, len(op.Episodes))
			for _, episode := range op.Episodes {
				ids = append(ids, snapshot.gains[episode.ItemID].ID)
			}
			if err := snapshot.missing(ctx, tx.Catalog, ids); err != nil {
				return err
			}
			if err := work.checkDestination(ctx, snapshot, op.Destination, paths); err != nil {
				return err
			}
			if err := placement.CheckPackDestination(root, filepath.FromSlash(op.Destination)); err != nil {
				return err
			}
			source := filepath.Join(directory, filepath.FromSlash(op.Source))
			fingerprint, err := work.app.files.Inspect(ctx, source)
			if err != nil {
				return err
			}
			creates = append(creates, tx.Catalog.TVPackPlacement.Create().SetID(uuid.New()).SetGrabID(row.ID).SetOrdinal(i).
				SetRootMarker(snapshot.root.Marker).SetSourcePath(filepath.ToSlash(source)).SetLibraryPath(op.Destination).
				SetSha256(fingerprint.SHA256).SetSizeBytes(fingerprint.Size).SetItemSlotIds(ids))
		}
		journal, err = tx.Catalog.TVPackPlacement.CreateBulk(creates...).Save(ctx)
		return err
	})
	return journal, err
}

func (work tvPackImportAttempt) apply(ctx context.Context, id uuid.UUID, clean bool) error {
	return work.transaction(ctx, func(tx *store.Tx, row *ent.TVPackGrab, snapshot *tvPackImportSnapshot) error {
		op, err := tx.Catalog.TVPackPlacement.Get(ctx, id)
		if err != nil {
			return err
		}
		sourcePrefix := nzbfast.TVCategory + "/" + row.ID + "/"
		if op.GrabID != row.ID || op.RootMarker != snapshot.root.Marker ||
			!strings.HasPrefix(op.SourcePath, sourcePrefix) || !strings.HasPrefix(op.LibraryPath, row.PlacementPath+"/") {
			return errTVPackStale
		}
		root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
		if err != nil {
			return err
		}
		defer root.Close()
		if clean {
			if op.FileID == nil {
				return errTVPackStale
			}
			if !op.Cleaned {
				if err := work.checkDestination(ctx, snapshot, op.LibraryPath, nil); err != nil {
					return err
				}
				if err := placement.CleanPack(root, op.ID, filepath.FromSlash(op.LibraryPath)); err != nil {
					return err
				}
				return op.Update().SetCleaned(true).Exec(ctx)
			}
			return nil
		}
		if op.FileID != nil {
			return nil
		}
		return work.record(ctx, tx, snapshot, root, op)
	})
}

func packCatalogPaths(ctx context.Context, catalog *ent.Client, rootID string) ([]string, error) {
	paths, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID)).Select(catalogfile.FieldPath).Strings(ctx)
	if err != nil {
		return nil, err
	}
	movies, err := catalog.MediaFile.Query().Where(mediafile.RootIDEQ(rootID)).Select(mediafile.FieldPath).Strings(ctx)
	return append(paths, movies...), err
}

func (work tvPackImportAttempt) checkDestination(ctx context.Context, snapshot *tvPackImportSnapshot, destination string, paths []string) error {
	if err := work.app.adoption.CheckWrite(ctx, filepath.Join(snapshot.root.Path, filepath.FromSlash(destination))); err != nil {
		return placement.ErrConflict
	}
	for _, other := range paths {
		a, b := strings.Split(destination, "/"), strings.Split(other, "/")
		for i := 0; i < min(len(a), len(b)); i++ {
			if placement.LibraryPathKey(a[i]) != placement.LibraryPathKey(b[i]) {
				break
			}
			if a[i] != b[i] || i == len(a)-1 || i == len(b)-1 {
				return store.ErrTVImportPathTaken
			}
		}
	}
	return nil
}

func (work tvPackImportAttempt) record(ctx context.Context, tx *store.Tx, snapshot *tvPackImportSnapshot, root *os.Root, op *ent.TVPackPlacement) error {
	if len(op.ItemSlotIds) == 0 {
		return errTVPackStale
	}
	for _, id := range op.ItemSlotIds {
		if !slices.ContainsFunc(snapshot.auth.Gain, func(itemID int64) bool { return snapshot.gains[itemID].ID == id }) {
			return errTVPackStale
		}
	}
	if err := snapshot.missing(ctx, tx.Catalog, op.ItemSlotIds); err != nil {
		return err
	}
	paths, err := packCatalogPaths(ctx, tx.Catalog, snapshot.root.ID)
	if err != nil {
		return err
	}
	if err := work.checkDestination(ctx, snapshot, op.LibraryPath, paths); err != nil {
		return err
	}
	reserve, err := minimumFreeBytes(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	work.app.SuppressWatch(snapshot.root.ID, op.LibraryPath)
	if err := work.app.files.CommitPack(ctx, root, op.ID, placement.Effect{
		Source: filepath.FromSlash(op.SourcePath), Destination: filepath.FromSlash(op.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256},
		BeforeCopy:  importSpaceCheck(availableDirectoryBytes, op.SizeBytes, reserve),
	}); err != nil {
		return err
	}
	return tx.RecordTVPackPlacement(ctx, snapshot.root.ID, op)
}
