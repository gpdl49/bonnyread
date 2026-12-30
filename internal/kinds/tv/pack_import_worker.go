package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"maps"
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
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/importplan"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

var (
	ErrPackPayload     = errors.New("TV pack requires the exact settled NZBFast payload")
	errTVPackEncrypted = errors.New("TV pack payload is encrypted")
)

type PackImportArgs struct {
	GrabID string `json:"grabId" river:"unique"`
}

func (PackImportArgs) Kind() string { return "tv_pack_import" }

// InsertOpts puts pack imports in the io queue (IMP-093), unique like
// submissions.
func (PackImportArgs) InsertOpts() river.InsertOpts {
	opts := PackArgs{}.InsertOpts()
	opts.Queue = workflow.IOQueue
	return opts
}

// EnqueueImport is the private handoff for a settled reservation. It can
// also recreate a job after a full logical restore. Submission queues the
// same job itself when it records the settled payload (handOffTVPackImport).
func (app *Packs) EnqueueImport(ctx context.Context, id string, principal access.Principal) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return ErrPackUnavailable
		}
		if err != nil {
			return err
		}
		pack := row.Edges.TvPack
		// An automatic pack has no requester; grab authority alone suffices.
		if pack.RequesterID != nil && *pack.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return ErrPackUnavailable
		}
		if _, err := app.search.AuthorizePackGrab(ctx, tx.Catalog, pack.TitleSlotID, pack.RootFolderID, principal.UserID); err != nil {
			return err
		}
		if row.Phase == download.PhaseImported {
			return nil
		}
		if err := CheckPackPayload(row); err != nil {
			return err
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, PackImportArgs{GrabID: id}, nil)
		return err
	})
}

// CheckPackPayload requires a pack Download (read with downloadrow.ReadTVPack)
// whose payload is settled for import under its own client identity.
func CheckPackPayload(row *ent.Download) error {
	if row.NzbURL == "" {
		return ErrPackRestored
	}
	marker, err := uuid.Parse(row.ID)
	if err != nil || marker == uuid.Nil || marker.String() != row.ID || row.Phase != download.PhaseImporting ||
		row.Edges.TvPack == nil || !row.AddIntent || row.Edges.TvPack.OfferSnapshot == nil || row.ClientID == "" || row.ClientID == row.HeldClientID {
		return ErrPackPayload
	}
	return nil
}

type PackImportWorker struct {
	river.WorkerDefaults[PackImportArgs]
	service func() *Packs
}

func (*PackImportWorker) Timeout(*river.Job[PackImportArgs]) time.Duration {
	return workflow.TVFileTimeout
}

type PackImportAttempt struct {
	app     *Packs
	Job     *river.Job[PackImportArgs]
	Fence   store.Fence
	Version int64
	// keys holds the series' title key and, while copying, a root I/O slot
	// (IMP-093, IMP-094).
	keys   *jobkey.Ring
	rootID string
}

func (worker *PackImportWorker) Work(ctx context.Context, job *river.Job[PackImportArgs]) error {
	app := worker.service()
	row, err := downloadrow.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(ErrPackUnavailable)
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
	if row, err = downloadrow.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID); err != nil {
		return err
	}
	work := PackImportAttempt{app: app, Job: job, Fence: fence, Version: row.Version, keys: keys, rootID: pack.RootFolderID}
	if row.Phase == download.PhaseImported {
		return work.Complete(ctx)
	}
	if err := CheckPackPayload(row); err != nil {
		return river.JobCancel(err)
	}
	journal, err := ReadPackJournal(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		if row.UsenetTarget != "" && row.UsenetTarget != app.runtime.UsenetTarget {
			return workflow.WaitForClientTarget(ctx, app.store, fence, job, func(tx *store.Tx) error {
				if err := work.keys.Check(ctx, tx.SQL); err != nil {
					return err
				}
				return app.ports.RecordBlockedSubmission(ctx, tx, row)
			})
		}
		journal, err = work.Plan(ctx, row)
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
			if err := work.Apply(ctx, op.ID, false); err != nil {
				return work.refuseOr(ctx, err)
			}
		}
		if !op.Cleaned {
			if err := work.Apply(ctx, op.ID, true); err != nil {
				return err
			}
		}
	}
	return work.Complete(ctx)
}

func ReadPackJournal(ctx context.Context, catalog *ent.Client, id string) ([]*ent.TVPackPlacement, error) {
	return catalog.TVPackPlacement.Query().Where(tvpackplacement.DownloadIDEQ(id)).Order(tvpackplacement.ByOrdinal()).All(ctx)
}

func (work PackImportAttempt) reservation(ctx context.Context, tx *store.Tx) (*ent.Download, error) {
	row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, work.Job.Args.GrabID)
	if err != nil {
		return nil, err
	}
	if row.Version != work.Version {
		return nil, store.ErrStaleClaim
	}
	return row, CheckPackPayload(row)
}

func (work PackImportAttempt) Transact(ctx context.Context, callback func(*store.Tx, *ent.Download, *PackImportSnapshot) error) error {
	// Follow the root configuration writer's lock order. The catalog and
	// River locks also cover publication, so a superseded attempt cannot write.
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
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

func (work PackImportAttempt) Plan(ctx context.Context, row *ent.Download) ([]*ent.TVPackPlacement, error) {
	client, ok := work.app.runtime.Downloader.(UsenetClient)
	if !ok {
		return nil, ErrPackPayload
	}
	found, err := client.Observe(ctx, row.ID, row.ClientID)
	if err != nil {
		return nil, err
	}
	if found.Phase == "failed" && found.Detail == nzbfast.DetailEncrypted && found.ClientID == row.ClientID {
		return nil, errTVPackEncrypted
	}
	if found.Phase != "importing" || found.Detail != "history_settled" || found.ClientID != row.ClientID {
		return nil, ErrPackPayload
	}
	directory, err := work.app.runtime.Files.DownloadDir(found.Storage, nzbfast.TVCategory, row.ID)
	if err != nil {
		return nil, err
	}
	payload, err := listPackPayload(ctx, work.app.runtime.Files, directory)
	if err != nil {
		return nil, err
	}
	var journal []*ent.TVPackPlacement
	var plan tvimportplan.Plan
	var sampleInputs map[int64]packSampleInput
	err = work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		journal, err = ReadPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		plan, err = tvimportplan.Build(work.app.runtime.Parser, snapshot.auth, snapshot.current, payload)
		sampleInputs = snapshot.samples
		return err
	})
	if err != nil || len(journal) != 0 {
		return journal, err
	}

	fingerprints := make(map[string]placement.Fingerprint, len(plan.Placements))
	var overrides []importpipeline.Code
	for _, op := range plan.Placements {
		source := filepath.Join(directory, filepath.FromSlash(op.Source))
		fingerprint, err := work.app.runtime.Files.Inspect(ctx, source)
		if err != nil {
			return nil, err
		}
		fingerprints[op.Source] = fingerprint
		accepted, err := work.checkPackSamples(ctx, row, source, op.Episodes, sampleInputs)
		if err != nil {
			return nil, err
		}
		overrides = append(overrides, accepted...)
	}

	err = work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		journal, err = ReadPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		root, err := work.app.runtime.Files.OpenPackLibrary(snapshot.root.Path, snapshot.root.Marker)
		if err != nil {
			return err
		}
		defer root.Close()
		fresh, err := tvimportplan.Build(work.app.runtime.Parser, snapshot.auth, snapshot.current, payload)
		if err != nil {
			return err
		}
		if !maps.Equal(sampleInputs, snapshot.samples) || len(fresh.Placements) != len(plan.Placements) {
			return ErrPackStale
		}
		paths, err := packCatalogPaths(ctx, tx.Catalog, snapshot.root.ID)
		if err != nil {
			return err
		}
		creates := make([]*ent.TVPackPlacementCreate, 0, len(fresh.Placements))
		for i, op := range fresh.Placements {
			checked := plan.Placements[i]
			if checked.Source != op.Source || !slices.Equal(checked.Episodes, op.Episodes) {
				return ErrPackStale
			}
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
				return ErrPackStale
			}
			creates = append(creates, tx.Catalog.TVPackPlacement.Create().SetID(uuid.New()).SetDownloadID(row.ID).SetOrdinal(i).
				SetRootMarker(snapshot.root.Marker).SetSourcePath(filepath.ToSlash(source)).SetLibraryPath(op.Destination).
				SetSha256(fingerprint.SHA256).SetSizeBytes(fingerprint.Size).SetItemSlotIds(ids))
		}
		journal, err = tx.Catalog.TVPackPlacement.CreateBulk(creates...).Save(ctx)
		if err != nil {
			return err
		}
		return recordPackOverrides(ctx, tx, row.ID, overrides)
	})
	return journal, err
}

func (work PackImportAttempt) Apply(ctx context.Context, id uuid.UUID, clean bool) (result error) {
	if !clean {
		release, err := libraryroots.HoldRootSlot(ctx, work.keys, work.rootID, work.app.runtime.RootWait)
		if err != nil {
			return err
		}
		defer release()
		attempt, err := work.PreparePlacement(ctx, id)
		if err != nil || attempt == nil {
			return err
		}
		defer func() { result = errors.Join(result, attempt.Close()) }()
		return work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
			return work.Record(ctx, tx, row, snapshot, attempt)
		})
	}
	return work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		op, err := packOperation(ctx, tx, row, snapshot, id)
		if err != nil {
			return err
		}
		if op.FileID == nil {
			return ErrPackStale
		}
		if op.Cleaned {
			return nil
		}
		root, err := work.app.runtime.Files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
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

func packOperation(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot, id uuid.UUID) (*ent.TVPackPlacement, error) {
	op, err := tx.Catalog.TVPackPlacement.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	sourcePrefix := nzbfast.TVCategory + "/" + row.ID + "/"
	if op.DownloadID != row.ID || op.RootMarker != snapshot.root.Marker ||
		!strings.HasPrefix(op.SourcePath, sourcePrefix) || !strings.HasPrefix(op.LibraryPath, row.Edges.TvPack.PlacementPath+"/") {
		return nil, ErrPackStale
	}
	return op, nil
}

type tvPackPlacementAttempt struct {
	op       *ent.TVPackPlacement
	rootPath string
	target   *os.Root
	prepared *placement.PreparedPack
}

func (attempt *tvPackPlacementAttempt) Close() error {
	return errors.Join(attempt.prepared.Close(), attempt.target.Close())
}

func (work PackImportAttempt) PreparePlacement(ctx context.Context, id uuid.UUID) (*tvPackPlacementAttempt, error) {
	attempt := &tvPackPlacementAttempt{}
	var reserve int64
	err := work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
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
		root, err := work.app.runtime.Files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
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
	attempt.prepared, err = work.app.runtime.Files.PreparePack(ctx, attempt.target, op.ID, placement.Effect{
		Source: filepath.FromSlash(op.SourcePath), Destination: filepath.FromSlash(op.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256},
		BeforeCopy:  downloads.ImportSpaceCheck(work.app.ports.AvailableBytes, op.SizeBytes, reserve),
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

func (work PackImportAttempt) checkDestination(ctx context.Context, snapshot *PackImportSnapshot, destination string, paths []string) error {
	if err := work.app.runtime.Roots.Adoption().CheckWrite(ctx, filepath.Join(snapshot.root.Path, filepath.FromSlash(destination))); err != nil {
		return placement.ErrConflict
	}
	for _, other := range paths {
		a, b := strings.Split(destination, "/"), strings.Split(other, "/")
		for i := 0; i < min(len(a), len(b)); i++ {
			if placement.LibraryPathKey(a[i]) != placement.LibraryPathKey(b[i]) {
				break
			}
			if a[i] != b[i] || i == len(a)-1 || i == len(b)-1 {
				return tvcatalog.ErrTVImportPathTaken
			}
		}
	}
	return nil
}

func (work PackImportAttempt) checkPackRecord(ctx context.Context, tx *store.Tx, snapshot *PackImportSnapshot, op *ent.TVPackPlacement) error {
	if len(op.ItemSlotIds) == 0 {
		return ErrPackStale
	}
	for _, id := range op.ItemSlotIds {
		if !slices.ContainsFunc(snapshot.auth.Gain, func(itemID int64) bool { return snapshot.gains[itemID].ID == id }) {
			return ErrPackStale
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

func (work PackImportAttempt) Record(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot, attempt *tvPackPlacementAttempt) error {
	planned := attempt.op
	op, err := packOperation(ctx, tx, row, snapshot, planned.ID)
	if err != nil || op.FileID != nil {
		return err
	}
	if snapshot.root.Path != attempt.rootPath || op.RootMarker != planned.RootMarker ||
		op.SourcePath != planned.SourcePath || op.LibraryPath != planned.LibraryPath ||
		op.SizeBytes != planned.SizeBytes || op.Sha256 != planned.Sha256 || !slices.Equal(op.ItemSlotIds, planned.ItemSlotIds) {
		return ErrPackStale
	}
	if err := work.checkPackRecord(ctx, tx, snapshot, op); err != nil {
		return err
	}
	root, err := work.app.runtime.Files.OpenPackLibrary(snapshot.root.Path, op.RootMarker)
	if err != nil {
		return err
	}
	defer root.Close()
	work.app.ports.SuppressWatch(snapshot.root.ID, op.LibraryPath)
	if err := attempt.prepared.Publish(ctx, root); err != nil {
		return err
	}
	// Pack sources are kept: a pack file is always a private reflink or copy.
	if err := tvcatalog.RecordTVPackPlacement(ctx, tx, snapshot.root.ID, op, store.FileTransfer{Method: catalogfile.Transfer(attempt.prepared.Method())}); err != nil {
		return err
	}
	return work.app.ports.EnqueueMetadata(ctx, tx, importing.TVWriteMetadataAction, 0, row.ID, valueOf(row.Edges.TvPack.RequesterID), snapshot.root.ID)
}
