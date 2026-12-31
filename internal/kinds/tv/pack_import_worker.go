package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var (
	ErrPackPayload     = errors.New("TV pack requires its exact settled payload")
	errTVPackEncrypted = errors.New("TV pack payload is encrypted")
)

type PackImportArgs struct {
	GrabID string `json:"grabId" river:"unique"`
}

func packImportSubject(id string) string { return "tv_pack_import:" + id }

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
		placementRoot := pack.RootFolderID
		if foldedPackPlacement(pack) {
			slot, err := tx.Catalog.TitleSlot.Get(ctx, pack.TitleSlotID)
			if err != nil {
				return err
			}
			placementRoot = slot.RootFolderID
			if placementRoot != pack.RootFolderID {
				pinned, err := PackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
				if err != nil {
					return err
				}
				if err := app.search.authorize(ctx, GrabPermission, pinned); err != nil {
					return err
				}
				if _, err := app.search.currentPackPrincipal(ctx, tx.Catalog, principal.UserID, pinned); err != nil {
					return err
				}
			}
		}
		if _, err := app.search.AuthorizePackGrab(ctx, tx.Catalog, pack.TitleSlotID, placementRoot, principal.UserID); err != nil {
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
	version := row.Version
	keys, ctx, err := app.holdPackTitle(ctx, job.JobRow, pack.TitleSlotID)
	if ent.IsNotFound(err) {
		return libraryroots.KeyBusySnooze()
	}
	if err != nil {
		return err
	}
	defer keys.Close(ctx)
	fence, err := app.store.Claim(ctx, packImportSubject(job.Args.GrabID), job.JobRow)
	if err != nil {
		return err
	}
	// The claim ended any earlier attempt; read the version it left.
	if row, err = downloadrow.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID); err != nil {
		return err
	}
	if row.Version != version {
		return libraryroots.KeyBusySnooze()
	}
	work := PackImportAttempt{app: app, Job: job, Fence: fence, Version: row.Version, keys: keys, rootID: pack.RootFolderID}
	if row.Phase == download.PhaseImported {
		return work.Complete(ctx)
	}
	if err := CheckPackPayload(row); err != nil {
		return river.JobCancel(err)
	}
	if err := work.packRetryWait(ctx); err != nil {
		return err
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
	}
	journal, err = work.Plan(ctx, row)
	if errors.Is(err, errTVPackEncrypted) {
		return store.Complete(ctx, app.store, fence, job, func(tx *store.Tx) error {
			return work.changePack(ctx, tx, download.PhaseFailed, nzbfast.DetailEncrypted, func(tx *store.Tx, updated *ent.Download) error {
				return app.failLockedTVPack(ctx, tx, updated, valueOf(row.Edges.TvPack.RequesterID))
			})
		})
	}
	if err != nil {
		return work.refuseOr(ctx, err)
	}
	for _, op := range journal {
		if op.FileID == nil {
			if err := work.Apply(ctx, op.ID, false); err != nil {
				var refusal packUpgradeRefusal
				if !errors.As(err, &refusal) {
					return work.refuseOr(ctx, err)
				}
				if err := work.skipPlacement(ctx, row, op, refusal); err != nil {
					return err
				}
				continue
			}
		}
		if !op.Cleaned {
			if err := work.Apply(ctx, op.ID, true); err != nil {
				return work.refuseOr(ctx, err)
			}
		}
	}
	return work.refuseOr(ctx, work.Complete(ctx))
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
	// Follow the root configuration writer's lock order. Only catalogue work
	// runs here, so the River and title fences never hold a writer over I/O.
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.checkFence(ctx, tx); err != nil {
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

func (work PackImportAttempt) checkFence(ctx context.Context, tx *store.Tx) error {
	if err := work.app.store.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
		return err
	}
	return work.keys.Check(ctx, tx.SQL)
}

func (work PackImportAttempt) Plan(ctx context.Context, row *ent.Download) ([]*ent.TVPackPlacement, error) {
	journal, err := ReadPackJournal(ctx, work.app.store.Catalog, row.ID)
	if err != nil {
		return nil, err
	}
	if len(journal) != 0 {
		return work.recheckPackPlan(ctx, row, journal)
	}
	if !slices.ContainsFunc(row.Edges.Targets, func(target *ent.DownloadTarget) bool {
		return target.Outcome == downloadtarget.OutcomePending
	}) {
		return nil, nil // A previous attempt settled every gain before Finish.
	}
	directory := packPayloadDirectory(row)
	if row.TorrentTarget == "" {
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
		directory, err = work.app.runtime.Files.DownloadDir(found.Storage, nzbfast.TVCategory, row.ID)
		if err != nil {
			return nil, err
		}
	} else if !validTorrentPackDirectory(row.ID, row.OutputPath) {
		return nil, ErrPackPayload
	}
	payload, err := listPackPayload(ctx, work.app.runtime.Files, directory)
	if err != nil {
		return nil, err
	}
	var initial *PackImportSnapshot
	err = work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		journal, err = ReadPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil || len(journal) != 0 {
			return err
		}
		initial = snapshot
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(journal) != 0 {
		return work.recheckPackPlan(ctx, row, journal)
	}

	plan, err := tvimportplan.Build(work.app.runtime.Parser, initial.auth, initial.current, payload)
	if err != nil {
		return nil, err
	}
	sampleInputs, plannedRoot := initial.samples, initial.root
	fingerprints := make(map[string]placement.Fingerprint, len(plan.Placements))
	var overrides []importpipeline.Code
	retire := make(map[string][]model.RetiredFile)
	refused := make(map[string]packUpgradeRefusal)
	for _, op := range plan.Placements {
		ids := initial.packPlacementSlots(op.Episodes)
		files, err := initial.retirement(ctx, work.app.store.Catalog, ids)
		var refusal packUpgradeRefusal
		switch {
		case errors.As(err, &refusal):
			refused[op.Source] = refusal
			continue
		case err != nil:
			return nil, err
		}
		if len(files) > 0 {
			retire[op.Source], err = importing.PrepareRetirement(ctx, work.app.store.Catalog, files)
			if err != nil {
				return nil, err
			}
		}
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

	if err := work.checkPackPaths(ctx, plannedRoot, plan.Placements, retire, refused); err != nil {
		return nil, err
	}

	err = work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		journal, err = ReadPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if len(journal) != 0 {
			return store.ErrStaleClaim
		}
		if snapshot.root.ID != plannedRoot.ID || snapshot.root.Path != plannedRoot.Path || snapshot.root.Marker != plannedRoot.Marker {
			return ErrPackStale
		}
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
		for _, episode := range fresh.MixedGain {
			if err := snapshot.recordSkip(ctx, tx, row.ID, snapshot.packPlacementSlots([]tvimportplan.EpisodeRef{episode}), packUpgradeRefusal(packMixedGain)); err != nil {
				return err
			}
		}
		for i, op := range fresh.Placements {
			checked := plan.Placements[i]
			if checked.Source != op.Source || checked.Destination != op.Destination || !slices.Equal(checked.Episodes, op.Episodes) {
				return ErrPackStale
			}
			ids := snapshot.packPlacementSlots(op.Episodes)
			files, err := snapshot.retirement(ctx, tx.Catalog, ids)
			var refusal packUpgradeRefusal
			if errors.As(err, &refusal) {
				if err := snapshot.recordSkip(ctx, tx, row.ID, ids, refusal); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			if refused[op.Source] != "" || !packRetireMatches(files, retire[op.Source]) {
				return store.ErrStaleClaim
			}
			if err := checkPackCatalogDestination(op.Destination, paths, snapshot.root.ID, retire[op.Source]); err != nil {
				return err
			}
			source := filepath.Join(directory, filepath.FromSlash(op.Source))
			fingerprint, inspected := fingerprints[op.Source]
			if !inspected {
				return ErrPackStale
			}
			saved, err := tx.Catalog.TVPackPlacement.Create().SetID(uuid.New()).SetDownloadID(row.ID).SetOrdinal(i).
				SetRootMarker(snapshot.root.Marker).SetSourcePath(filepath.ToSlash(source)).SetLibraryPath(op.Destination).
				SetSha256(fingerprint.SHA256).SetSizeBytes(fingerprint.Size).SetItemSlotIds(ids).Save(ctx)
			if err != nil {
				return err
			}
			journal = append(journal, saved)
			plan := packFilePlan(snapshot.root, saved)
			plan.Retire = retire[op.Source]
			if err := importing.PlanPackImportOp(ctx, tx, row.ID, plan); err != nil {
				return err
			}
			if len(plan.Retire) > 0 {
				target, err := packRetireTarget(ctx, tx.Catalog, saved)
				if err != nil {
					return err
				}
				if err := target.Update().SetRetire(plan.Retire).Exec(ctx); err != nil {
					return err
				}
			}
		}
		return recordPackOverrides(ctx, tx, row.ID, overrides)
	})
	return journal, err
}

func (work PackImportAttempt) checkPackPaths(ctx context.Context, root *ent.RootFolder, placements []tvimportplan.Placement, retire map[string][]model.RetiredFile, refused map[string]packUpgradeRefusal) error {
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	library, err := work.openPackLibrary(root.Path, root.Marker)
	if err != nil {
		return err
	}
	defer library.Close()
	for _, entry := range placements {
		if refused[entry.Source] != "" {
			continue
		}
		if err := work.app.runtime.Roots.Adoption().CheckWrite(ctx, filepath.Join(root.Path, filepath.FromSlash(entry.Destination))); err != nil {
			return errors.Join(placement.ErrConflict, err)
		}
		if !packReplaces(root.ID, entry.Destination, retire[entry.Source]) {
			if err := placement.CheckPackDestination(library, filepath.FromSlash(entry.Destination)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (work PackImportAttempt) recheckPackPlan(ctx context.Context, row *ent.Download, journal []*ent.TVPackPlacement) ([]*ent.TVPackPlacement, error) {
	var snapshot *PackImportSnapshot
	err := work.Transact(ctx, func(tx *store.Tx, current *ent.Download, view *PackImportSnapshot) error {
		for _, op := range journal {
			if _, err := packOperation(ctx, tx, current, view, op.ID); err != nil {
				return err
			}
		}
		snapshot = view
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Replay uses the saved source directory without consulting the client.
	// Missing download files are allowed only through placement's existing
	// staged or published evidence, which is verified before Record or Clean.
	directory := packPayloadDirectory(row)
	payload, err := listPackPayload(ctx, work.app.runtime.Files, directory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	present := make(map[string]bool, len(payload))
	for _, entry := range payload {
		present[entry.Path] = true
	}
	sources := make([]string, 0, len(journal))
	for _, op := range journal {
		rel := strings.TrimPrefix(op.SourcePath, filepath.ToSlash(directory)+"/")
		if !present[rel] {
			payload = append(payload, tvimportplan.Entry{Path: rel})
		}
		sources = append(sources, rel)
	}
	matched, err := tvimportplan.JournalSources(work.app.runtime.Parser, snapshot.auth, snapshot.current, payload)
	if err != nil {
		return nil, err
	}
	for source, episodes := range matched {
		if slices.Contains(sources, source) {
			continue
		}
		for _, slot := range snapshot.packPlacementSlots(episodes) {
			if !snapshot.settled[slot] {
				return nil, ErrPackStale
			}
		}
	}
	var overrides []importpipeline.Code
	for i, op := range journal {
		episodes := matched[sources[i]]
		ids := make([]int64, 0, len(episodes))
		for _, episode := range episodes {
			ids = append(ids, snapshot.gains[episode.ItemID].ID)
		}
		if !slices.Equal(ids, op.ItemSlotIds) {
			return nil, ErrPackStale
		}
		accepted, err := work.checkPackSamples(ctx, row, filepath.FromSlash(op.SourcePath), episodes, snapshot.samples)
		if err != nil {
			return nil, err
		}
		overrides = append(overrides, accepted...)
	}
	if len(overrides) != 0 {
		if err := work.Transact(ctx, func(tx *store.Tx, row *ent.Download, current *PackImportSnapshot) error {
			if !maps.Equal(snapshot.samples, current.samples) {
				return ErrPackStale
			}
			return recordPackOverrides(ctx, tx, row.ID, overrides)
		}); err != nil {
			return nil, err
		}
	}
	return journal, nil
}

func (work PackImportAttempt) Apply(ctx context.Context, id uuid.UUID, clean bool) error {
	release, err := libraryroots.HoldRootSlot(ctx, work.keys, work.rootID, work.app.runtime.RootWait)
	if err != nil {
		return err
	}
	defer release()
	if clean {
		return work.cleanPlacement(ctx, id)
	}
	attempt, err := work.PreparePlacement(ctx, id)
	if err != nil || attempt == nil {
		return err
	}
	return work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		return work.Record(ctx, tx, row, snapshot, attempt)
	})
}

func packEffectID(op *ent.TVPackPlacement) string {
	return op.DownloadID + "-p" + strconv.Itoa(op.Ordinal)
}

func (work PackImportAttempt) cleanPlacement(ctx context.Context, id uuid.UUID) error {
	var op *ent.TVPackPlacement
	var root *ent.RootFolder
	if err := work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		var err error
		op, err = packOperation(ctx, tx, row, snapshot, id)
		root = snapshot.root
		if err == nil && op.FileID == nil {
			return ErrPackStale
		}
		return err
	}); err != nil || op.Cleaned {
		return err
	}
	plan, err := importing.ReadPackImportPlan(ctx, work.app.store.Catalog, op.DownloadID, packFilePlan(root, op))
	if err != nil {
		return err
	}
	err = importing.CleanPackImportOp(ctx, work.app.store, work.checkPackEffectFence, op.DownloadID, plan, func() error {
		library, err := work.openPackLibrary(root.Path, op.RootMarker)
		if err != nil {
			return err
		}
		defer library.Close()
		if err := placement.CleanLegacyPack(ctx, library, op.ID, plan.Destination, plan.Fingerprint); err != nil {
			return err
		}
		target, err := packRetireTarget(ctx, work.app.store.Catalog, op)
		if err != nil {
			return err
		}
		return importing.CleanRetirement(ctx, work.app.store.Catalog, plan.EffectID, target.Retire)
	})
	if err != nil {
		return err
	}
	return work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		current, err := packOperation(ctx, tx, row, snapshot, id)
		if err != nil {
			return err
		}
		if snapshot.root.Path != root.Path || current.FileID == nil || *current.FileID != *op.FileID {
			return ErrPackStale
		}
		if err := current.Update().SetCleaned(true).Exec(ctx); err != nil {
			return err
		}
		return importing.FinishImportOp(ctx, tx, op.DownloadID, plan.EffectID)
	})
}

func packPayloadDirectory(row *ent.Download) string {
	if row.TorrentTarget != "" {
		return filepath.FromSlash(row.OutputPath)
	}
	return filepath.Join(nzbfast.TVCategory, row.ID)
}

func packOperation(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot, id uuid.UUID) (*ent.TVPackPlacement, error) {
	op, err := tx.Catalog.TVPackPlacement.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	sourcePrefix := filepath.ToSlash(packPayloadDirectory(row)) + "/"
	if row.TorrentTarget != "" && !validTorrentPackDirectory(row.ID, row.OutputPath) ||
		op.DownloadID != row.ID || op.RootMarker != snapshot.root.Marker ||
		!strings.HasPrefix(op.SourcePath, sourcePrefix) || !strings.HasPrefix(op.LibraryPath, row.Edges.TvPack.PlacementPath+"/") {
		return nil, ErrPackStale
	}
	return op, nil
}

type tvPackPlacementAttempt struct {
	op       *ent.TVPackPlacement
	rootPath string
	transfer placement.Transfer
	upgrade  *importing.UpgradePlan
	retire   []model.RetiredFile
}

// PreparePlacement validates the catalogue snapshot and publishes through
// the shared import executor. Record consumes its verified result.
func (work PackImportAttempt) PreparePlacement(ctx context.Context, id uuid.UUID) (*tvPackPlacementAttempt, error) {
	var op *ent.TVPackPlacement
	var root *ent.RootFolder
	var torrent bool
	var reserve int64
	var plan importing.ImportOpPlan
	var target *ent.DownloadTarget
	err := work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot) error {
		var err error
		op, err = packOperation(ctx, tx, row, snapshot, id)
		if err != nil || op.FileID != nil {
			return err
		}
		plan, err = importing.ReadPackImportPlan(ctx, tx.Catalog, row.ID, packFilePlan(snapshot.root, op))
		if err != nil {
			return err
		}
		target, err = packRetireTarget(ctx, tx.Catalog, op)
		if err != nil {
			return err
		}
		if err := work.checkPackRecord(ctx, tx, snapshot, op, plan.Retire); err != nil {
			return err
		}
		root = snapshot.root
		torrent = row.TorrentTarget != ""
		reserve, err = downloads.MinimumFreeBytes(ctx, tx.Catalog)
		return err
	})
	if err != nil || op.FileID != nil {
		return nil, err
	}
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	library, err := work.openPackLibrary(root.Path, op.RootMarker)
	if err != nil {
		return nil, err
	}
	defer library.Close()
	effect := placement.Effect{
		ID: packEffectID(op), Source: filepath.FromSlash(op.SourcePath), Destination: filepath.FromSlash(op.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256},
		BeforeCopy:  downloads.ImportSpaceCheck(work.app.ports.AvailableBytes, op.SizeBytes, reserve),
		Mode:        placement.ModeRetain, RequireWitness: true,
		ValidatePublish: func() error {
			return work.app.store.Transact(ctx, func(tx *store.Tx) error {
				if err := work.checkFence(ctx, tx); err != nil {
					return err
				}
				current, err := work.reservation(ctx, tx)
				if err != nil {
					return err
				}
				view, err := work.snapshot(ctx, tx, current)
				if err != nil {
					return err
				}
				return work.checkPackRecord(ctx, tx, view, op, plan.Retire)
			})
		},
	}
	if torrent {
		effect.Methods = []placement.Method{placement.MethodHardlink, placement.MethodCopy}
	}
	effect.LegacyPublication, err = placement.LegacyPackPublished(ctx, library, op.ID, effect.Destination, effect.Fingerprint)
	if err != nil {
		return nil, err
	}
	upgrade, err := importing.LoadUpgrade(ctx, work.app.store.Catalog, target, plan.EffectID, op.ItemSlotIds...)
	if err != nil {
		return nil, err
	}
	upgrade.Apply(ctx, root.ID, &effect)
	if retire := effect.BeforePublish; retire != nil {
		effect.BeforePublish = func(published bool) error {
			if err := effect.ValidatePublish(); err != nil {
				return err
			}
			return retire(published)
		}
	}
	transfer, err := importing.PlaceImport(ctx, work.app.store, work.app.runtime.StateDir, op.DownloadID, work.checkPackEffectFence,
		root, effect, upgrade, work.app.runtime.Roots.Adoption().CheckWrite, func(context.Context, string) (func(), error) {
			return func() {}, nil // Apply holds the root slot across placement and Record.
		}, work.app.ports.SuppressWatch, work.app.runtime.Files.Commit)
	if err != nil {
		return nil, err
	}
	if err := importing.VerifyPackImportOp(ctx, work.app.store.Catalog, op.DownloadID, packFilePlan(root, op)); err != nil {
		return nil, err
	}
	if err := importing.PrepareRetired(ctx, work.app.store.Catalog, upgrade); err != nil {
		return nil, err
	}
	return &tvPackPlacementAttempt{op: op, rootPath: root.Path, transfer: transfer, upgrade: upgrade, retire: plan.Retire}, nil
}

func packCatalogPaths(ctx context.Context, catalog *ent.Client, rootID string) ([]string, error) {
	// Movie files are catalog files too (RDM-005).
	return catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID)).Select(catalogfile.FieldPath).Strings(ctx)
}

func checkPackCatalogDestination(destination string, paths []string, rootID string, retired []model.RetiredFile) error {
	for _, other := range paths {
		if other == destination && packReplaces(rootID, other, retired) {
			continue
		}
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

func (work PackImportAttempt) checkPackRecord(ctx context.Context, tx *store.Tx, snapshot *PackImportSnapshot, op *ent.TVPackPlacement, retired []model.RetiredFile) error {
	if len(op.ItemSlotIds) == 0 {
		return ErrPackStale
	}
	for _, id := range op.ItemSlotIds {
		if !slices.ContainsFunc(snapshot.auth.Gain, func(itemID int64) bool { return snapshot.gains[itemID].ID == id }) {
			return ErrPackStale
		}
	}
	files, err := snapshot.retirement(ctx, tx.Catalog, op.ItemSlotIds)
	if err != nil {
		return err
	}
	if !packRetireMatches(files, retired) {
		return packUpgradeRefusal("PackIncumbentChanged")
	}
	paths, err := packCatalogPaths(ctx, tx.Catalog, snapshot.root.ID)
	if err != nil {
		return err
	}
	return checkPackCatalogDestination(op.LibraryPath, paths, snapshot.root.ID, retired)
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
	if err := work.checkPackRecord(ctx, tx, snapshot, op, attempt.retire); err != nil {
		return err
	}
	_, slots, err := importing.RecordRetired(ctx, tx, attempt.upgrade, work.app.ports.Clock(), func(context.Context, *store.Tx, *ent.CatalogFile) (func() error, error) {
		return func() error { return nil }, nil // The pack message owns this refresh.
	})
	if err != nil {
		return err
	}
	if len(slots) > 0 {
		if _, err := tvcatalog.RefreshTVCoverage(ctx, tx, slots...); err != nil {
			return err
		}
	}
	if err := tvcatalog.RecordTVPackPlacement(ctx, tx, snapshot.root.ID, op, importing.FileTransfer(attempt.transfer)); err != nil {
		return err
	}
	if len(attempt.retire) > 0 {
		if err := recordPackUpgrade(ctx, tx, row, snapshot, op, attempt.retire); err != nil {
			return err
		}
	}
	if err := importing.RecordImportOp(ctx, tx, row.ID, packEffectID(op)); err != nil {
		return err
	}
	return work.app.ports.EnqueueMetadata(ctx, tx, importing.TVWriteMetadataAction, 0, row.ID, valueOf(row.Edges.TvPack.RequesterID), snapshot.root.ID)
}

func packFilePlan(root *ent.RootFolder, op *ent.TVPackPlacement) importing.ImportOpPlan {
	return importing.ImportOpPlan{EffectID: packEffectID(op), RootID: root.ID, RootPath: root.Path, RootMarker: op.RootMarker,
		Source: filepath.FromSlash(op.SourcePath), Destination: filepath.FromSlash(op.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256}, Mode: placement.ModeRetain}
}

func (work PackImportAttempt) openPackLibrary(path string, marker uuid.UUID) (*os.Root, error) {
	root, err := work.app.runtime.Files.OpenPackLibrary(path, marker)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil, errors.Join(ErrImportRoot, err)
	}
	return root, err
}

func (work PackImportAttempt) checkPackEffectFence(ctx context.Context, tx *store.Tx) error {
	if err := work.checkFence(ctx, tx); err != nil {
		return err
	}
	_, err := work.reservation(ctx, tx)
	return err
}
