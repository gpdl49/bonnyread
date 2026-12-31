package importing

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/importing/recycle"
	"github.com/gpdl49/bonnyread/internal/domain/library/probe"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Upgrade replace (06-import.md IMP-032, IMP-041, IMP-044, IMP-045). When a
// Download's first target lands in a slot that already has files, the import
// replaces them only if the new release is better by quality, then revision,
// then custom-format score. The journal steps are:
//
//  1. Decide and Plan: compare with the slot's present files under the
//     slot's profile; journal the retire set on the DownloadTarget before
//     any file is touched (IMP-042).
//  2. Stage: placement copies, links or clones the payload under a private
//     name and verifies it.
//  3. Retire: only then each replaced file is renamed beside itself to its
//     hidden retired name (placement.RetiredName), in placement's
//     BeforePublish hook, so the slot never loses its file to a crash or a
//     failed copy. A failure afterwards restores the retired files.
//  4. Commit: the staged file is linked to its final name.
//  5. Record: one transaction deletes the replaced MediaFiles, records the
//     new one, plans each retired file's recycle-bin path (and its
//     recycle_entries row) and publishes file.deleted(upgrade) and
//     file.upgraded.
//  6. Clean: a retire_clean job moves each retired file into the recycle
//     bin, or deletes it when the root has none. Deletion therefore
//     happens only after Record.
//
// Each step checks its postcondition first, so a replay rolls forward.
// Extra targets (EVL-090) still refuse a covered slot with AlreadyImported.

const RetireCleanAction = "retire_clean"

// CleanupConflictDetail identifies a recorded import whose publication needs
// attention before cleanup may discard another copy.
const CleanupConflictDetail = "library_cleanup_conflict"

// UpgradePlan is a journaled retire set.
type UpgradePlan struct {
	target   *ent.DownloadTarget
	opID     string
	files    []model.RetiredFile
	roots    map[string]*ent.RootFolder
	prepared []model.RetiredFile
	slots    []int64
}

// replaces reports whether rel in rootID is a file of the retire set.
func (plan *UpgradePlan) replaces(rootID, rel string) bool {
	if plan == nil {
		return false
	}
	key := placement.LibraryPathKey(rel)
	for _, f := range plan.files {
		if f.RootID == rootID && placement.LibraryPathKey(f.RelPath) == key {
			return true
		}
	}
	return false
}

// retire is the Retire step, run by placement after staging. When the
// destination is already published, the file that was at the destination
// is retired already, and the name now holds the new file.
func (plan *UpgradePlan) retire(ctx context.Context, rootID, destination string, published bool) error {
	if plan == nil {
		return nil
	}
	key := placement.LibraryPathKey(destination)
	for i, f := range plan.files {
		if published && f.RootID == rootID && placement.LibraryPathKey(f.RelPath) == key {
			continue
		}
		root := plan.roots[f.RootID]
		if root == nil {
			return errors.New("a replaced file's root folder no longer exists")
		}
		rel := filepath.FromSlash(f.RelPath)
		if f.Witness != nil || f.SHA256 != "" {
			library, err := placement.OpenLibrary(root.Path)
			if err != nil {
				return err
			}
			seen := model.FileWitness{}
			if f.Witness != nil {
				seen = *f.Witness
			}
			if err = placement.VerifyMarker(library, root.Marker); err == nil {
				want := placement.Fingerprint{Size: f.SizeBytes, SHA256: f.SHA256}
				err = placement.VerifyWitness(ctx, library, rel, want, &seen, false)
				if errors.Is(err, fs.ErrNotExist) {
					err = placement.VerifyWitness(ctx, library, placement.RetiredName(rel, plan.opID), want, &seen, true)
				}
			}
			library.Close()
			if err != nil {
				return err
			}
			plan.files[i].Witness = &seen
		}
		err := placement.Retire(root.Path, root.Marker, rel, plan.opID)
		if errors.Is(err, placement.ErrRetiredMissing) {
			continue // already gone from disk; Record removes its row
		}
		if err != nil {
			return errors.Join(err, plan.restore())
		}
	}
	return nil
}

// restore compensates the Retire step of a placement that did not commit
// (IMP-047). It is a no-op for files that were never retired.
func (plan *UpgradePlan) restore() error {
	if plan == nil {
		return nil
	}
	var errs []error
	for _, f := range plan.files {
		if root := plan.roots[f.RootID]; root != nil {
			errs = append(errs, placement.Unretire(root.Path, root.Marker, filepath.FromSlash(f.RelPath), plan.opID))
		}
	}
	return errors.Join(errs...)
}

// RestoreSharedUpgrade uses G3's verified undo when a new slot link makes
// a pending retirement unsafe. Legacy entries retain the no-overwrite undo.
func RestoreSharedUpgrade(ctx context.Context, plan *UpgradePlan) error {
	ctx = context.WithoutCancel(ctx)
	var errs []error
	for _, f := range plan.files {
		root := plan.roots[f.RootID]
		if root == nil {
			continue
		}
		rel := filepath.FromSlash(f.RelPath)
		if f.Witness != nil || f.SHA256 != "" {
			errs = append(errs, undoWitnessedRetirement(ctx, root, plan.opID, rel, f))
		} else {
			errs = append(errs, placement.Unretire(root.Path, root.Marker, rel, plan.opID))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return river.JobCancel(errors.Join(errors.New("a shared file could not be restored"), err))
	}
	return nil
}

func undoWitnessedRetirement(ctx context.Context, root *ent.RootFolder, opID, rel string, f model.RetiredFile) error {
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	var witness model.FileWitness
	if f.Witness != nil {
		witness = *f.Witness
	}
	if _, err := library.Lstat(placement.RetiredName(rel, opID)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return placement.UndoLibraryMove(ctx, library, opID, rel, "", placement.Fingerprint{Size: f.SizeBytes, SHA256: f.SHA256}, witness)
}

// apply sets the effect's retire hook.
func (plan *UpgradePlan) Apply(ctx context.Context, rootID string, effect *placement.Effect) {
	if plan == nil {
		return
	}
	destination := effect.Destination
	effect.Replaces = plan.replaces(rootID, destination)
	effect.BeforePublish = func(published bool) error { return plan.retire(ctx, rootID, destination, published) }
}

// planUpgrade decides and journals the retire set of the Download's first
// target. It returns a nil plan when the slot has no present file or the
// Download has no targets (from before targets), and a rejection code when
// the payload does not upgrade the slot. opID is the placement's effect id.
func PlanUpgrade(ctx context.Context, db *store.Store, engine releaseparser.Engine, checkFence func(context.Context, *store.Tx) error, row *ent.Download, itemSlotID int64, opID string) (*UpgradePlan, importpipeline.Code, error) {
	catalog := db.Catalog
	target, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.ItemSlotIDEQ(itemSlotID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if len(target.Retire) == 0 {
		files, err := slotFiles(ctx, catalog, itemSlotID)
		if err != nil || len(files) == 0 {
			return nil, "", err
		}
		code, err := upgradeRejection(ctx, engine, catalog, itemSlotID, row, files)
		if err != nil || code != "" {
			return nil, code, err
		}
		set, err := PrepareRetirement(ctx, catalog, files)
		if errors.Is(err, placement.ErrConflict) {
			return nil, importpipeline.DestinationOccupied, nil
		}
		if err != nil {
			return nil, "", err
		}
		shared, err := hasOtherFileLinks(ctx, catalog, []int64{itemSlotID}, set)
		if err != nil {
			return nil, "", err
		}
		if shared {
			return nil, importpipeline.AlreadyImported, nil
		}
		err = db.Transact(ctx, func(tx *store.Tx) error {
			if err := FenceDownloadVersion(checkFence, row.ID, row.Version)(ctx, tx); err != nil {
				return err
			}
			if err := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.IDEQ(target.ID),
				downloadtarget.OutcomeEQ(downloadtarget.OutcomePending), downloadtarget.RetireIsNil()).SetRetire(set).Exec(ctx); err != nil {
				return err
			}
			target, err = tx.Catalog.DownloadTarget.Get(ctx, target.ID)
			return err
		})
		if err != nil {
			return nil, "", err
		}
	}
	plan, err := LoadUpgrade(ctx, catalog, target, opID, itemSlotID)
	if err != nil {
		return nil, "", err
	}
	shared, err := hasOtherFileLinks(ctx, catalog, []int64{itemSlotID}, plan.files)
	if err != nil {
		return nil, "", err
	}
	if shared {
		if err := RestoreSharedUpgrade(ctx, plan); err != nil {
			return nil, "", err
		}
		return nil, importpipeline.AlreadyImported, nil
	}
	return plan, "", nil
}

// PrepareRetirement captures the old content before journaling an upgrade.
func PrepareRetirement(ctx context.Context, catalog *ent.Client, files []*ent.CatalogFile) ([]model.RetiredFile, error) {
	set := make([]model.RetiredFile, 0, len(files))
	for _, f := range files {
		retire := model.RetiredFile{FileID: f.ID, RootID: f.RootFolderID, RelPath: filepath.ToSlash(f.Path), SizeBytes: f.SizeBytes}
		root, err := catalog.RootFolder.Get(ctx, f.RootFolderID)
		if err != nil {
			return nil, err
		}
		evidence, err := placement.ReadLibraryWitness(root.Path, root.Marker, filepath.FromSlash(f.Path))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			if evidence.Size != f.SizeBytes {
				return nil, placement.ErrConflict
			}
			retire.Witness = &evidence
			if f.Sha256 != nil {
				retire.SHA256 = *f.Sha256
			}
		}
		set = append(set, retire)
		extras, err := retirementExtras(ctx, catalog, root, f)
		if err != nil {
			return nil, err
		}
		set = append(set, extras...)
	}
	return set, nil
}

// LoadUpgrade binds a persisted retirement set to its placement effect.
func LoadUpgrade(ctx context.Context, catalog *ent.Client, target *ent.DownloadTarget, opID string, slots ...int64) (*UpgradePlan, error) {
	if len(target.Retire) == 0 {
		return nil, nil
	}
	plan := &UpgradePlan{target: target, opID: opID, files: target.Retire, slots: slots, roots: map[string]*ent.RootFolder{}}
	for _, f := range plan.files {
		if _, ok := plan.roots[f.RootID]; ok {
			continue
		}
		root, err := catalog.RootFolder.Get(ctx, f.RootID)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		plan.roots[f.RootID] = root
	}
	return plan, nil
}

// retirementExtras snapshots files that belong only to the replaced media
// file. Shared or missing extras are left in place.
func retirementExtras(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, file *ent.CatalogFile) ([]model.RetiredFile, error) {
	paths, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(file.ID)).
		Select(catalogfileextra.FieldPath).Strings(ctx)
	if err != nil {
		return nil, err
	}
	subtitles, err := catalog.CatalogExtraFile.Query().Where(catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDEQ(file.ID))).
		Select(catalogextrafile.FieldPath).Strings(ctx)
	if err != nil {
		return nil, err
	}
	paths = append(paths, subtitles...)
	if len(paths) == 0 {
		return nil, nil
	}
	videoPaths, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID)).Select(catalogfile.FieldPath).Strings(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	moves := make([]model.RetiredFile, 0, len(paths))
	for _, name := range slices.Compact(paths) {
		shared, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.PathEQ(name),
			catalogfileextra.FileIDNEQ(file.ID)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if shared || slices.ContainsFunc(videoPaths, func(video string) bool {
			return placement.LibraryPathKey(video) == placement.LibraryPathKey(name)
		}) {
			continue
		}
		shared, err = catalog.CatalogExtraFile.Query().Where(catalogextrafile.PathEQ(name),
			catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDNEQ(file.ID))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if shared {
			continue
		}
		evidence, err := placement.ReadLibraryWitness(root.Path, root.Marker, filepath.FromSlash(name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		moves = append(moves, model.RetiredFile{FileID: file.ID, Extra: true, RootID: root.ID,
			RelPath: filepath.ToSlash(name), SizeBytes: evidence.Size, Witness: &evidence})
	}
	return moves, nil
}

// slotFiles returns the present library files of an ItemSlot.
func slotFiles(ctx context.Context, catalog *ent.Client, itemSlotID int64) ([]*ent.CatalogFile, error) {
	return catalog.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
		catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(itemSlotID))).Order(ent.Asc(catalogfile.FieldID)).All(ctx)
}

// TVFileEvidenceName follows the imported file ID so a rename never hides
// the original release name or associates it with a different file.
func TVFileEvidenceName(ctx context.Context, client *ent.Client, fileID int64, filePath string) (string, error) {
	imported, err := importedFileRelease(ctx, client, fileID)
	if err == nil {
		return imported.ReleaseTitle, nil
	}
	if !ent.IsNotFound(err) {
		return "", err
	}
	name := path.Base(filepath.ToSlash(filePath))
	return strings.TrimSuffix(name, path.Ext(name)), nil
}

func importedFileRelease(ctx context.Context, client *ent.Client, fileID int64) (*ent.Download, error) {
	return client.Download.Query().Where(download.PhaseEQ(download.PhaseImported),
		download.ReleaseTitleNEQ(""), download.HasTargetsWith(downloadtarget.MediaFileIDEQ(fileID))).
		Order(ent.Desc(download.FieldID)).First(ctx)
}

// ApplyDownloadEvidence overlays the same acquisition evidence on an imported
// file and on a download in flight. A rename cannot rewrite its languages.
func ApplyDownloadEvidence(holder *evaluate.Incumbent, row *ent.Download, now time.Time) {
	if row == nil || row.ReleaseMetadata == nil {
		return
	}
	meta := row.ReleaseMetadata
	protocol := model.ProtocolUsenet
	if row.TorrentTarget != "" {
		protocol = model.ProtocolTorrent
	}
	var size int64
	if row.ReleaseSizeBytes != nil {
		size = *row.ReleaseSizeBytes
	}
	var indexer string
	if row.IndexerID != nil {
		indexer = *row.IndexerID
	}
	release := evaluation.EvaluateRelease(row.ReleaseID, indexer, acquisition.Release{
		Protocol: protocol, PublishedAt: meta.PublishedAt, Attributes: meta.Attributes, Size: size,
		IndexerTags: meta.IndexerTags, IndexerDefinition: meta.IndexerDefinition,
	})
	release.Languages = meta.Languages
	evaluate.ApplyReleaseFacts(&holder.Facts, release, now)
	if original := meta.OriginalLanguage; original != "" {
		holder.Facts.OriginalLanguage = cond.Is(original)
	}
}

// FileHolder uses the same release-name and probe evidence as a TV rescan.
func FileHolder(ctx context.Context, engine releaseparser.Engine, client *ent.Client, f *ent.CatalogFile, mediaKind string) (evaluate.Incumbent, error) {
	var row *ent.Download
	if mediaKind == "tv" {
		var err error
		row, err = importedFileRelease(ctx, client, f.ID)
		if err != nil && !ent.IsNotFound(err) {
			return evaluate.Incumbent{}, err
		}
	}
	return makeFileHolder(engine, f, mediaKind, row, probe.Cached(ctx, client, f), facts.Item{}), nil
}

// ApplyTVFileQuality uses the named release's source and modifier when
// present. Sonarr's defaults (for example 1080p alone implies HDTV) are
// weaker evidence than a stored quality. A probe wins for resolution.
func ApplyTVFileQuality(holder *evaluate.Incumbent, stored string, info *libraryscan.MediaInfo) {
	source := holder.Facts.Source.Value
	if !holder.NamedSource && stored != "" && stored != quality.Unknown {
		holder.Quality.Quality = stored
		holder.Facts.Quality = cond.Is(stored)
		if fallback, ok := quality.Lookup(stored); ok {
			source = fallback.Source
			holder.Facts.Source = cond.Is(source)
			holder.Facts.QualityModifier = cond.Is(fallback.Modifier)
			if fallback.Resolution > 0 {
				holder.Facts.Resolution = cond.Is(strconv.Itoa(fallback.Resolution) + "p")
			}
		} else {
			source = "" // The stored ID has no source we can combine with a probe.
		}
	}
	if info == nil || info.Resolution() <= 0 {
		return
	}
	resolution := info.Resolution()
	holder.Facts.Resolution = cond.Is(strconv.Itoa(resolution) + "p")
	switch source {
	case "television":
		source = "hdtv"
	case "web_dl":
		source = "webdl"
	}
	if observed := quality.Derive(source, resolution, holder.Facts.QualityModifier.Value); observed != quality.Unknown {
		holder.Quality.Quality = observed
		holder.Facts.Quality = cond.Is(observed)
	}
}

// upgradeRejection compares the release with each present file of the slot
// under the slot's profile (IMP-032): every file must be beaten. A slot
// without a usable profile keeps its file (AlreadyImported).
func upgradeRejection(ctx context.Context, engine releaseparser.Engine, client *ent.Client, itemSlotID int64, row *ent.Download, files []*ent.CatalogFile) (importpipeline.Code, error) {
	slot, err := client.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID)).
		WithTitleSlot(func(q *ent.TitleSlotQuery) { q.WithTitle() }).Only(ctx)
	if err != nil {
		return "", err
	}
	ts := slot.Edges.TitleSlot
	if ts == nil || ts.Edges.Title == nil {
		return importpipeline.AlreadyImported, nil
	}
	profile, err := client.QualityProfile.Get(ctx, ts.QualityProfileID)
	if ent.IsNotFound(err) {
		return importpipeline.AlreadyImported, nil
	}
	if err != nil {
		return "", err
	}
	mediaKind := string(ts.Edges.Title.MediaKind)
	compiled, err := evaluation.CompileProfileForDomain(ctx, engine, client, profile, mediaKind)
	if err != nil || compiled == nil {
		return importpipeline.AlreadyImported, err
	}
	quality := func(holder evaluate.Incumbent) importpipeline.FileQuality {
		_, _, score := compiled.HolderCutoff(ctx, holder)
		return importpipeline.FileQuality{Quality: holder.Quality.Quality, QualityRank: compiled.QualityIndex(holder.Quality.Quality),
			RevisionVersion: holder.Quality.Revision.Version, RevisionReal: holder.Quality.Revision.Real, Score: score}
	}
	newHolder := evaluate.NewIncumbent(engine, mediaKind, evaluate.InFlight, row.ID, row.ReleaseTitle, time.Time{}, facts.Item{})
	ApplyDownloadEvidence(&newHolder, row, time.Now())
	candidate := quality(newHolder)
	holders, err := FileHolders(ctx, engine, client, files, mediaKind)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		holder := holders[f.ID]
		if r, rejected := importpipeline.UpgradeRejection(quality(holder), candidate); rejected {
			return r.Code, nil
		}
	}
	return "", nil
}

// RetiredRecord is one replaced file as file.upgraded reports it.
type RetiredRecord struct {
	file    *ent.CatalogFile
	binPath string
}

// PrepareRetired captures the facts Record needs without holding a database
// transaction open on the library or recycle mount.
func PrepareRetired(ctx context.Context, catalog *ent.Client, plan *UpgradePlan) error {
	if plan == nil {
		return nil
	}
	roots, global, err := recycleBins(ctx, catalog)
	if err != nil {
		return err
	}
	plan.prepared = append([]model.RetiredFile(nil), plan.files...)
	for i := range plan.prepared {
		f := &plan.prepared[i]
		root := plan.roots[f.RootID]
		if root == nil {
			return placement.ErrConflict
		}
		retired := placement.RetiredName(filepath.FromSlash(f.RelPath), plan.opID)
		size, key, err := recycle.Stat(root.Path, retired)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		f.RetiredSize, f.RetiredKey = &size, key
		bin := binFor(roots, global, f.RootID)
		if bin.path == "" {
			continue
		}
		target, err := recycle.Plan(bin.path, root.ID, filepath.FromSlash(f.RelPath), plan.opID)
		if err != nil {
			return err
		}
		f.Bin, f.BinPath = bin.path, target
	}
	return nil
}

// RecordRetired is the Record step of the retire set, in the import's
// Record Tx and before the new file is recorded: it deletes the replaced
// MediaFiles (their links, extras and subtitles cascade), publishes
// file.deleted(upgrade) for each, and plans each retired file's recycle-bin
// path with its recycle_entries row. It returns the affected ItemSlots.
func RecordRetired(ctx context.Context, tx *store.Tx, plan *UpgradePlan, now time.Time, fileDeletedNotice func(context.Context, *store.Tx, *ent.CatalogFile) (func() error, error)) ([]RetiredRecord, []int64, error) {
	if plan == nil {
		return nil, nil, nil
	}
	var out []RetiredRecord
	var slots []int64
	journal := plan.prepared
	if len(journal) != len(plan.files) {
		return nil, nil, errors.New("retirement was not verified before Record")
	}
	shared, err := hasOtherFileLinks(ctx, tx.Catalog, plan.slots, journal)
	if err != nil {
		return nil, nil, err
	}
	if shared {
		return nil, nil, ErrSharedRetirement
	}
	for _, f := range journal {
		if f.Extra {
			if err := recordRecycleEntry(ctx, tx, f, now); err != nil {
				return nil, nil, err
			}
			continue
		}
		row, err := tx.Catalog.CatalogFile.Get(ctx, f.FileID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		links, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(row.ID)).All(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, link := range links {
			slots = append(slots, link.ItemSlotID)
		}
		notice, err := fileDeletedNotice(ctx, tx, row)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Catalog.CatalogFile.DeleteOne(row).Exec(ctx); err != nil {
			return nil, nil, err
		}
		if err := notice(); err != nil {
			return nil, nil, err
		}
		if err := recordRecycleEntry(ctx, tx, f, now); err != nil {
			return nil, nil, err
		}
		out = append(out, RetiredRecord{file: row, binPath: f.BinPath})
	}
	if err := tx.Catalog.DownloadTarget.UpdateOneID(plan.target.ID).SetRetire(journal).Exec(ctx); err != nil {
		return nil, nil, err
	}
	return out, slots, nil
}

func recordRecycleEntry(ctx context.Context, tx *store.Tx, f model.RetiredFile, now time.Time) error {
	if f.BinPath == "" || f.RetiredSize == nil {
		return nil
	}
	return tx.Catalog.RecycleEntry.Create().SetRootFolderID(f.RootID).SetRelPath(f.RelPath).SetBin(f.Bin).
		SetBinPath(f.BinPath).SetSizeBytes(*f.RetiredSize).SetContentKey(f.RetiredKey).SetRetiredAt(now.UTC()).Exec(ctx)
}

// NotifyUpgraded publishes file.upgraded (IMP-095) for a recorded upgrade.
func NotifyUpgraded(ctx context.Context, tx *store.Tx, subject contract.Subject, row *ent.Download, owner string, file *ent.CatalogFile, retired []RetiredRecord) error {
	if len(retired) == 0 {
		return nil
	}
	list := make([]map[string]any, 0, len(retired))
	for _, r := range retired {
		entry := map[string]any{"id": strconv.FormatInt(r.file.ID, 10), "rootId": r.file.RootFolderID, "path": filepath.ToSlash(r.file.Path)}
		if r.binPath != "" {
			entry["recyclePath"] = r.binPath
		}
		list = append(list, entry)
	}
	payload, err := json.Marshal(map[string]any{
		"file":    map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes},
		"retired": list, "slot": subject.Slot, "itemId": subject.ID, "downloadId": row.ID,
	})
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", contract.FileUpgraded, contract.Source{Actor: actor, Subject: subject, OwnerID: owner, Data: payload})
}

// cleanRetired is the Clean step of an upgrade: each retired file goes to
// its planned recycle-bin path, or is deleted when its root has no bin.
// Files already cleaned are skipped, so the job is replay-safe.
func CleanRetired(ctx context.Context, db *store.Store, targetID string, keepCompleted bool, files SourceReleaser, fence ImportFence, complete Completion) (result error) {
	catalog := db.Catalog
	row, err := catalog.Download.Get(ctx, targetID)
	if ent.IsNotFound(err) {
		return complete(ctx, func(*store.Tx) error { return nil })
	}
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseImported {
		return complete(ctx, func(*store.Tx) error { return nil })
	}
	defer func() {
		if !errors.Is(result, placement.ErrConflict) && !errors.Is(result, recycle.ErrConflict) || row.Detail == CleanupConflictDetail {
			return
		}
		result = errors.Join(result, db.Transact(ctx, func(tx *store.Tx) error {
			if err := fence(ctx, tx); err != nil {
				return err
			}
			updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
				update.SetDetail(CleanupConflictDetail)
			})
			if err != nil {
				return err
			}
			return store.PublishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version)
		}))
	}()
	if err := cleanImportSources(ctx, db, fence, row, keepCompleted, files); err != nil {
		return err
	}
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported), downloadtarget.RetireNotNil()).All(ctx)
	if err != nil {
		return err
	}
	for _, target := range targets {
		opID := row.ID
		if target.LibraryPath != nil {
			opID = TargetEffectID(row.ID, target.ID)
		}
		if err := CleanRetirement(ctx, catalog, opID, target.Retire); err != nil {
			return err
		}
	}
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if err := fence(ctx, tx); err != nil {
			return err
		}
		return tx.Catalog.ImportOp.Update().Where(importop.OwnerEQ(row.ID), importop.StateEQ(importop.StateRecorded)).
			SetState(importop.StateCleaned).Exec(ctx)
	}); err != nil {
		return err
	}
	return complete(ctx, func(tx *store.Tx) error {
		if err := finishImportOps(ctx, tx, importop.OwnerEQ(row.ID)); err != nil {
			return err
		}
		if row.Detail != CleanupConflictDetail {
			return nil
		}
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
			update.SetDetail("library_file_recorded")
		})
		if err != nil {
			return err
		}
		return store.PublishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version)
	})
}

// CleanRetirement removes or recycles the old files after Record commits.
func CleanRetirement(ctx context.Context, catalog *ent.Client, opID string, retired []model.RetiredFile) error {
	for _, f := range retired {
		root, err := catalog.RootFolder.Get(ctx, f.RootID)
		if ent.IsNotFound(err) {
			continue // the root is gone; nothing is left to clean there
		}
		if err != nil {
			return err
		}
		rel := filepath.FromSlash(f.RelPath)
		if f.RetiredSize != nil {
			retired := placement.RetiredName(rel, opID)
			size, key, err := recycle.Stat(root.Path, retired)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err == nil {
				if f.Witness != nil || f.SHA256 != "" {
					library, err := placement.OpenLibrary(root.Path)
					if err != nil {
						return err
					}
					seen := model.FileWitness{}
					if f.Witness != nil {
						seen = *f.Witness
					}
					if err = placement.VerifyMarker(library, root.Marker); err == nil {
						err = placement.VerifyWitness(ctx, library, retired,
							placement.Fingerprint{Size: f.SizeBytes, SHA256: f.SHA256}, &seen, true)
					}
					library.Close()
					if err != nil {
						return err
					}
				} else if size != *f.RetiredSize || key != f.RetiredKey {
					return placement.ErrConflict
				}
			}
		}
		destination := "deleted"
		if f.BinPath != "" {
			destination = "recycle_bin"
			err = recycle.MoveTo(root.Path, placement.RetiredName(rel, opID), f.Bin, f.BinPath)
		} else {
			err = placement.DeleteRetired(root.Path, root.Marker, rel, opID)
		}
		if err != nil {
			return err
		}
		series.ImportRetired(destination)
	}
	return nil
}

// RestoreUpgrade compensates a journaled retire set when the import stops
// before Record (IMP-047), so the slot keeps its files.
func RestoreUpgrade(plan *UpgradePlan) error {
	if plan == nil {
		return nil
	}
	if err := plan.restore(); err != nil {
		return river.JobCancel(errors.Join(errors.New("a replaced file could not be restored"), err))
	}
	return nil
}

// UpgradeSubject is the notification subject of an upgraded slot.
func UpgradeSubject(tv bool, itemID int64, slot string) contract.Subject {
	kind := "movie"
	if tv {
		kind = access.KindTV
	}
	return contract.Subject{Kind: kind, ID: strconv.FormatInt(itemID, 10), Slot: slot}
}
