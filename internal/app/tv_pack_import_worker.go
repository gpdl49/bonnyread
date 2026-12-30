package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
	"github.com/gpdl49/bonnyread/internal/tvimportplan"
)

var (
	errTVPackPayload   = errors.New("TV pack requires the exact settled NZBFast payload")
	errTVPackEncrypted = errors.New("TV pack payload is encrypted")
)

type tvPackImportArgs struct {
	GrabID string `json:"grabId" river:"unique"`
}

func (tvPackImportArgs) Kind() string { return "tv_pack_import" }

// InsertOpts puts pack imports in the io queue (IMP-093), unique like
// submissions.
func (tvPackImportArgs) InsertOpts() river.InsertOpts {
	opts := tvPackArgs{}.InsertOpts()
	opts.Queue = ioQueue
	return opts
}

// enqueueTVPackImport is the private handoff for a settled reservation. It can
// also recreate a job after a full logical restore. Submission queues the
// same job itself when it records the settled payload (handOffTVPackImport).
func (app *App) enqueueTVPackImport(ctx context.Context, id string) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := store.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return tv.ErrPackUnavailable
		}
		if err != nil {
			return err
		}
		pack := row.Edges.TvPack
		principal := requestPrincipal(ctx)
		// An automatic pack has no requester; grab authority alone suffices.
		if pack.RequesterID != nil && *pack.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return tv.ErrPackUnavailable
		}
		if _, err := app.tvSearch().AuthorizePackGrab(ctx, tx.Catalog, pack.TitleSlotID, pack.RootFolderID, requestPrincipal(ctx).UserID); err != nil {
			return err
		}
		if row.Phase == download.PhaseImported {
			return nil
		}
		if err := checkTVPackPayload(row); err != nil {
			return err
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, tvPackImportArgs{GrabID: id}, nil)
		return err
	})
}

// checkTVPackPayload requires a pack Download (read with store.ReadTVPack)
// whose payload is settled for import under its own client identity.
func checkTVPackPayload(row *ent.Download) error {
	if row.NzbURL == "" {
		return tv.ErrPackRestored
	}
	marker, err := uuid.Parse(row.ID)
	if err != nil || marker == uuid.Nil || marker.String() != row.ID || row.Phase != download.PhaseImporting ||
		row.Edges.TvPack == nil || !row.AddIntent || row.Edges.TvPack.OfferSnapshot == nil || row.ClientID == "" || row.ClientID == row.HeldClientID {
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
	// keys holds the series' title key and, while copying, a root I/O slot
	// (IMP-093, IMP-094).
	keys   *jobkey.Ring
	rootID string
}

func (worker *tvPackImportWorker) Work(ctx context.Context, job *river.Job[tvPackImportArgs]) error {
	app := worker.app
	row, err := store.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(tv.ErrPackUnavailable)
	}
	if err != nil {
		return err
	}
	pack := row.Edges.TvPack
	keys, ctx, err := app.holdPackTitle(ctx, job.JobRow, pack.TitleSlotID)
	if err != nil {
		return err
	}
	defer keys.Close(ctx)
	fence, err := app.store.Claim(ctx, "tv_pack_import:"+job.Args.GrabID, job.JobRow)
	if err != nil {
		return err
	}
	// The claim ended any earlier attempt; read the version it left.
	if row, err = store.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID); err != nil {
		return err
	}
	work := tvPackImportAttempt{app: app, job: job, fence: fence, version: row.Version, keys: keys, rootID: pack.RootFolderID}
	if row.Phase == download.PhaseImported {
		return work.complete(ctx)
	}
	if err := checkTVPackPayload(row); err != nil {
		return river.JobCancel(err)
	}
	journal, err := readPackJournal(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		if row.UsenetTarget != "" && row.UsenetTarget != app.nzbfastTarget {
			return waitForClientTarget(ctx, app.store, fence, job, func(tx *store.Tx) error {
				if err := work.keys.Check(ctx, tx.SQL); err != nil {
					return err
				}
				return recordBlockedSubmission(ctx, tx, row)
			})
		}
		journal, err = work.plan(ctx, row)
		if errors.Is(err, errTVPackEncrypted) {
			return store.Complete(ctx, app.store, fence, job, func(tx *store.Tx) error {
				return work.changePack(ctx, tx, download.PhaseFailed, nzbfast.DetailEncrypted, func(tx *store.Tx, updated *ent.Download) error {
					return app.failLockedTVPack(ctx, tx, updated, valueOf(pack.RequesterID))
				})
			})
		}
		if err != nil {
			return work.refuseOr(ctx, err)
		}
	}
	for _, op := range journal {
		if op.FileID == nil {
			if err := work.apply(ctx, op.ID, false); err != nil {
				return work.refuseOr(ctx, err)
			}
		}
		if !op.Cleaned {
			if err := work.apply(ctx, op.ID, true); err != nil {
				return err
			}
		}
	}
	return work.complete(ctx)
}

func readPackJournal(ctx context.Context, catalog *ent.Client, id string) ([]*ent.TVPackPlacement, error) {
	return catalog.TVPackPlacement.Query().Where(tvpackplacement.DownloadIDEQ(id)).Order(tvpackplacement.ByOrdinal()).All(ctx)
}

func (work tvPackImportAttempt) reservation(ctx context.Context, tx *store.Tx) (*ent.Download, error) {
	row, err := store.ReadTVPack(ctx, tx.Catalog, work.job.Args.GrabID)
	if err != nil {
		return nil, err
	}
	if row.Version != work.version {
		return nil, store.ErrStaleClaim
	}
	return row, checkTVPackPayload(row)
}

func (work tvPackImportAttempt) transaction(ctx context.Context, callback func(*store.Tx, *ent.Download, *tvPackImportSnapshot) error) error {
	// Follow the root configuration writer's lock order. The catalog and
	// River locks also cover publication, so a superseded attempt cannot write.
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		if err := work.keys.Check(ctx, tx.SQL); err != nil {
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

func (work tvPackImportAttempt) plan(ctx context.Context, row *ent.Download) ([]*ent.TVPackPlacement, error) {
	client, ok := work.app.downloader.(tvDownloader)
	if !ok {
		return nil, errTVPackPayload
	}
	found, err := client.Observe(ctx, row.ID, row.ClientID)
	if err != nil {
		return nil, err
	}
	if found.Phase == "failed" && found.Detail == nzbfast.DetailEncrypted && found.ClientID == row.ClientID {
		return nil, errTVPackEncrypted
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
	var plan tvimportplan.Plan
	err = work.transaction(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot) error {
		journal, err = readPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		plan, err = tvimportplan.Build(work.app.releaseParser, snapshot.auth, snapshot.current, payload)
		return err
	})
	if err != nil || len(journal) != 0 {
		return journal, err
	}

	fingerprints := make(map[string]placement.Fingerprint, len(plan.Placements))
	for _, op := range plan.Placements {
		source := filepath.Join(directory, filepath.FromSlash(op.Source))
		fingerprint, err := work.app.files.Inspect(ctx, source)
		if err != nil {
			return nil, err
		}
		fingerprints[op.Source] = fingerprint
	}

	err = work.transaction(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot) error {
		journal, err = readPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, snapshot.root.Marker)
		if err != nil {
			return err
		}
		defer root.Close()
		plan, err := tvimportplan.Build(work.app.releaseParser, snapshot.auth, snapshot.current, payload)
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
			fingerprint, inspected := fingerprints[op.Source]
			if !inspected {
				return tv.ErrPackStale
			}
			creates = append(creates, tx.Catalog.TVPackPlacement.Create().SetID(uuid.New()).SetDownloadID(row.ID).SetOrdinal(i).
				SetRootMarker(snapshot.root.Marker).SetSourcePath(filepath.ToSlash(source)).SetLibraryPath(op.Destination).
				SetSha256(fingerprint.SHA256).SetSizeBytes(fingerprint.Size).SetItemSlotIds(ids))
		}
		journal, err = tx.Catalog.TVPackPlacement.CreateBulk(creates...).Save(ctx)
		return err
	})
	return journal, err
}

func (work tvPackImportAttempt) apply(ctx context.Context, id uuid.UUID, clean bool) (result error) {
	if !clean {
		release, err := holdRootSlot(ctx, work.keys, work.rootID)
		if err != nil {
			return err
		}
		defer release()
		attempt, err := work.preparePlacement(ctx, id)
		if err != nil || attempt == nil {
			return err
		}
		defer func() { result = errors.Join(result, attempt.close()) }()
		return work.transaction(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot) error {
			return work.record(ctx, tx, row, snapshot, attempt)
		})
	}
	return work.transaction(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot) error {
		op, err := packOperation(ctx, tx, row, snapshot, id)
		if err != nil {
			return err
		}
		if op.FileID == nil {
			return tv.ErrPackStale
		}
		if op.Cleaned {
			return nil
		}
		root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
		if err != nil {
			return err
		}
		defer root.Close()
		if err := work.checkDestination(ctx, snapshot, op.LibraryPath, nil); err != nil {
			return err
		}
		if err := placement.CleanPack(root, op.ID, filepath.FromSlash(op.LibraryPath)); err != nil {
			return err
		}
		return op.Update().SetCleaned(true).Exec(ctx)
	})
}

func packOperation(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot, id uuid.UUID) (*ent.TVPackPlacement, error) {
	op, err := tx.Catalog.TVPackPlacement.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	sourcePrefix := nzbfast.TVCategory + "/" + row.ID + "/"
	if op.DownloadID != row.ID || op.RootMarker != snapshot.root.Marker ||
		!strings.HasPrefix(op.SourcePath, sourcePrefix) || !strings.HasPrefix(op.LibraryPath, row.Edges.TvPack.PlacementPath+"/") {
		return nil, tv.ErrPackStale
	}
	return op, nil
}

type tvPackPlacementAttempt struct {
	op       *ent.TVPackPlacement
	rootPath string
	target   *os.Root
	prepared *placement.PreparedPack
}

func (attempt *tvPackPlacementAttempt) close() error {
	return errors.Join(attempt.prepared.Close(), attempt.target.Close())
}

func (work tvPackImportAttempt) preparePlacement(ctx context.Context, id uuid.UUID) (*tvPackPlacementAttempt, error) {
	attempt := &tvPackPlacementAttempt{}
	var reserve int64
	err := work.transaction(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot) error {
		op, err := packOperation(ctx, tx, row, snapshot, id)
		if err != nil || op.FileID != nil {
			return err
		}
		if err := work.checkPackRecord(ctx, tx, snapshot, op); err != nil {
			return err
		}
		reserve, err = downloads.MinimumFreeBytes(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
		if err != nil {
			return err
		}
		defer root.Close()
		attempt.op, attempt.rootPath = op, snapshot.root.Path
		attempt.target, err = placement.OpenPackTarget(root, filepath.FromSlash(op.LibraryPath))
		return err
	})
	if err != nil {
		if attempt.target != nil {
			err = errors.Join(err, attempt.target.Close())
		}
		return nil, err
	}
	if attempt.op == nil {
		return nil, nil // Already recorded.
	}

	// Only an attempt-private temporary file can be written here. Recheck all
	// publication conditions after the long copy or replay verification.
	op := attempt.op
	attempt.prepared, err = work.app.files.PreparePack(ctx, attempt.target, op.ID, placement.Effect{
		Source: filepath.FromSlash(op.SourcePath), Destination: filepath.FromSlash(op.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256},
		BeforeCopy:  downloads.ImportSpaceCheck(availableDirectoryBytes, op.SizeBytes, reserve),
	})
	if err != nil {
		return nil, errors.Join(err, attempt.target.Close())
	}
	return attempt, nil
}

func packCatalogPaths(ctx context.Context, catalog *ent.Client, rootID string) ([]string, error) {
	// Movie files are catalog files too (RDM-005).
	return catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID)).Select(catalogfile.FieldPath).Strings(ctx)
}

func (work tvPackImportAttempt) checkDestination(ctx context.Context, snapshot *tvPackImportSnapshot, destination string, paths []string) error {
	if err := work.app.rootMu.Adoption().CheckWrite(ctx, filepath.Join(snapshot.root.Path, filepath.FromSlash(destination))); err != nil {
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

func (work tvPackImportAttempt) checkPackRecord(ctx context.Context, tx *store.Tx, snapshot *tvPackImportSnapshot, op *ent.TVPackPlacement) error {
	if len(op.ItemSlotIds) == 0 {
		return tv.ErrPackStale
	}
	for _, id := range op.ItemSlotIds {
		if !slices.ContainsFunc(snapshot.auth.Gain, func(itemID int64) bool { return snapshot.gains[itemID].ID == id }) {
			return tv.ErrPackStale
		}
	}
	if err := snapshot.missing(ctx, tx.Catalog, op.ItemSlotIds); err != nil {
		return err
	}
	paths, err := packCatalogPaths(ctx, tx.Catalog, snapshot.root.ID)
	if err != nil {
		return err
	}
	return work.checkDestination(ctx, snapshot, op.LibraryPath, paths)
}

func (work tvPackImportAttempt) record(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *tvPackImportSnapshot, attempt *tvPackPlacementAttempt) error {
	planned := attempt.op
	op, err := packOperation(ctx, tx, row, snapshot, planned.ID)
	if err != nil || op.FileID != nil {
		return err
	}
	if snapshot.root.Path != attempt.rootPath || op.RootMarker != planned.RootMarker ||
		op.SourcePath != planned.SourcePath || op.LibraryPath != planned.LibraryPath ||
		op.SizeBytes != planned.SizeBytes || op.Sha256 != planned.Sha256 || !slices.Equal(op.ItemSlotIds, planned.ItemSlotIds) {
		return tv.ErrPackStale
	}
	if err := work.checkPackRecord(ctx, tx, snapshot, op); err != nil {
		return err
	}
	root, err := work.app.files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
	if err != nil {
		return err
	}
	defer root.Close()
	work.app.SuppressWatch(snapshot.root.ID, op.LibraryPath)
	if err := attempt.prepared.Publish(ctx, root); err != nil {
		return err
	}
	// Pack sources are kept: a pack file is always a private reflink or copy.
	if err := tx.RecordTVPackPlacement(ctx, snapshot.root.ID, op, store.FileTransfer{Method: catalogfile.Transfer(attempt.prepared.Method())}); err != nil {
		return err
	}
	return work.app.enqueueMetadata(ctx, tx, importing.TVWriteMetadataAction, 0, row.ID, valueOf(row.Edges.TvPack.RequesterID), snapshot.root.ID)
}
