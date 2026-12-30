package app

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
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

const retireCleanAction = "retire_clean"

// upgradePlan is a journaled retire set.
type upgradePlan struct {
	target *ent.DownloadTarget
	opID   string
	files  []model.RetiredFile
	roots  map[string]*ent.RootFolder
}

// replaces reports whether rel in rootID is a file of the retire set.
func (plan *upgradePlan) replaces(rootID, rel string) bool {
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
func (plan *upgradePlan) retire(rootID, destination string, published bool) error {
	if plan == nil {
		return nil
	}
	key := placement.LibraryPathKey(destination)
	for _, f := range plan.files {
		if published && f.RootID == rootID && placement.LibraryPathKey(f.RelPath) == key {
			continue
		}
		root := plan.roots[f.RootID]
		if root == nil {
			return errors.New("a replaced file's root folder no longer exists")
		}
		err := placement.Retire(root.Path, root.Marker, filepath.FromSlash(f.RelPath), plan.opID)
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
func (plan *upgradePlan) restore() error {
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

// apply sets the effect's retire hook.
func (plan *upgradePlan) apply(rootID string, effect *placement.Effect) {
	if plan == nil {
		return
	}
	destination := effect.Destination
	effect.Replaces = plan.replaces(rootID, destination)
	effect.BeforePublish = func(published bool) error { return plan.retire(rootID, destination, published) }
}

// planUpgrade decides and journals the retire set of the Download's first
// target. It returns a nil plan when the slot has no present file or the
// Download has no targets (from before targets), and a rejection code when
// the payload does not upgrade the slot. opID is the placement's effect id.
func (work attempt) planUpgrade(ctx context.Context, row *ent.Download, itemSlotID int64, opID string) (*upgradePlan, importpipeline.Code, error) {
	catalog := work.app.store.Catalog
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
		code, err := upgradeRejection(ctx, work.app.releaseParser, catalog, itemSlotID, row.ReleaseTitle, files)
		if err != nil || code != "" {
			return nil, code, err
		}
		set := make([]model.RetiredFile, 0, len(files))
		for _, f := range files {
			set = append(set, model.RetiredFile{FileID: f.ID, RootID: f.RootFolderID, RelPath: filepath.ToSlash(f.Path), SizeBytes: f.SizeBytes})
		}
		err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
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
	plan := &upgradePlan{target: target, opID: opID, files: target.Retire, roots: map[string]*ent.RootFolder{}}
	for _, f := range plan.files {
		if _, ok := plan.roots[f.RootID]; ok {
			continue
		}
		root, err := catalog.RootFolder.Get(ctx, f.RootID)
		if err != nil && !ent.IsNotFound(err) {
			return nil, "", err
		}
		plan.roots[f.RootID] = root
	}
	return plan, "", nil
}

// slotFiles returns the present library files of an ItemSlot.
func slotFiles(ctx context.Context, catalog *ent.Client, itemSlotID int64) ([]*ent.CatalogFile, error) {
	return catalog.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
		catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(itemSlotID))).Order(ent.Asc(catalogfile.FieldID)).All(ctx)
}

// tvFileEvidenceName follows the imported file ID so a rename never hides
// the original release name or associates it with a different file.
func tvFileEvidenceName(ctx context.Context, client *ent.Client, fileID int64, filePath string) (string, error) {
	imported, err := client.Download.Query().Where(download.PhaseEQ(download.PhaseImported),
		download.ReleaseTitleNEQ(""), download.HasTargetsWith(downloadtarget.MediaFileIDEQ(fileID))).
		Order(ent.Desc(download.FieldID)).First(ctx)
	if err == nil {
		return imported.ReleaseTitle, nil
	}
	if !ent.IsNotFound(err) {
		return "", err
	}
	name := path.Base(filepath.ToSlash(filePath))
	return strings.TrimSuffix(name, path.Ext(name)), nil
}

// fileHolder uses the same release-name and probe evidence as a TV rescan.
func fileHolder(ctx context.Context, engine releaseparser.Engine, client *ent.Client, f *ent.CatalogFile, mediaKind string) (evaluate.Incumbent, error) {
	id := strconv.FormatInt(f.ID, 10)
	if mediaKind == "tv" {
		name, err := tvFileEvidenceName(ctx, client, f.ID, f.Path)
		if err != nil {
			return evaluate.Incumbent{}, err
		}
		holder := evaluate.NewIncumbent(engine, mediaKind, evaluate.File, id, name, f.CreatedAt, facts.Item{})
		info := withProbe(ctx, client, f, &holder)
		applyTVFileQuality(&holder, f.Quality, info)
		return holder, nil
	}

	name := strings.TrimSuffix(path.Base(filepath.ToSlash(f.Path)), path.Ext(f.Path))
	holder := evaluate.NewIncumbent(engine, mediaKind, evaluate.File, id, name, time.Time{}, facts.Item{})
	if f.Quality != "" {
		holder.Quality.Quality = f.Quality
		holder.Facts.Quality = cond.Is(f.Quality)
	}
	withProbe(ctx, client, f, &holder)
	return holder, nil
}

// applyTVFileQuality uses the named release's source and modifier when
// present. Sonarr's defaults (for example 1080p alone implies HDTV) are
// weaker evidence than a stored quality. A probe wins for resolution.
func applyTVFileQuality(holder *evaluate.Incumbent, stored string, info *libraryscan.MediaInfo) {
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
func upgradeRejection(ctx context.Context, engine releaseparser.Engine, client *ent.Client, itemSlotID int64, releaseTitle string, files []*ent.CatalogFile) (importpipeline.Code, error) {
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
	candidate := quality(evaluate.NewIncumbent(engine, mediaKind, evaluate.InFlight, "", releaseTitle, time.Time{}, facts.Item{}))
	for _, f := range files {
		holder, err := fileHolder(ctx, engine, client, f, mediaKind)
		if err != nil {
			return "", err
		}
		if r, rejected := importpipeline.UpgradeRejection(quality(holder), candidate); rejected {
			return r.Code, nil
		}
	}
	return "", nil
}

// retiredRecord is one replaced file as file.upgraded reports it.
type retiredRecord struct {
	file    *ent.CatalogFile
	binPath string
}

// recordRetired is the Record step of the retire set, in the import's
// Record Tx and before the new file is recorded: it deletes the replaced
// MediaFiles (their links, extras and subtitles cascade), publishes
// file.deleted(upgrade) for each, and plans each retired file's recycle-bin
// path with its recycle_entries row. It returns the affected ItemSlots.
func recordRetired(ctx context.Context, tx *store.Tx, plan *upgradePlan, tv bool, owner int64, now time.Time) ([]retiredRecord, []int64, error) {
	if plan == nil {
		return nil, nil, nil
	}
	roots, global, err := recycleBins(ctx, tx.Catalog)
	if err != nil {
		return nil, nil, err
	}
	var out []retiredRecord
	var slots []int64
	journal := make([]model.RetiredFile, len(plan.files))
	copy(journal, plan.files)
	for i, f := range journal {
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
		notice, err := fileDeletedNotice(ctx, tx, row, tv, owner, contract.FileDeletedUpgrade)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Catalog.CatalogFile.DeleteOne(row).Exec(ctx); err != nil {
			return nil, nil, err
		}
		if err := notice(); err != nil {
			return nil, nil, err
		}
		record := retiredRecord{file: row}
		root := plan.roots[f.RootID]
		bin := binFor(roots, global, f.RootID)
		if root != nil && bin.path != "" && f.BinPath == "" {
			retired := placement.RetiredName(filepath.FromSlash(f.RelPath), plan.opID)
			size, key, err := recycle.Stat(root.Path, retired)
			if err == nil {
				target, err := recycle.Plan(bin.path, root.ID, filepath.FromSlash(f.RelPath), plan.opID)
				if err != nil {
					return nil, nil, err
				}
				if err := tx.Catalog.RecycleEntry.Create().SetRootFolderID(root.ID).SetRelPath(f.RelPath).SetBin(bin.path).
					SetBinPath(target).SetSizeBytes(size).SetContentKey(key).SetRetiredAt(now.UTC()).Exec(ctx); err != nil {
					return nil, nil, err
				}
				journal[i].Bin, journal[i].BinPath = bin.path, target
			}
		}
		record.binPath = journal[i].BinPath
		out = append(out, record)
	}
	if err := tx.Catalog.DownloadTarget.UpdateOneID(plan.target.ID).SetRetire(journal).Exec(ctx); err != nil {
		return nil, nil, err
	}
	plan.files = journal
	return out, slots, nil
}

// notifyUpgraded publishes file.upgraded (IMP-095) for a recorded upgrade.
func notifyUpgraded(ctx context.Context, tx *store.Tx, subject contract.Subject, row *ent.Download, owner string, file *ent.CatalogFile, retired []retiredRecord) error {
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

// enqueueRetireClean schedules Clean in the Record Tx. A TV download's job
// carries no item, like client_cleanup.
func (work attempt) enqueueRetireClean(ctx context.Context, tx *store.Tx, plan *upgradePlan, itemID int64, downloadID string) error {
	if plan == nil || len(plan.files) == 0 {
		return nil
	}
	_, err := work.app.enqueue(ctx, tx, workArgs{Action: retireCleanAction, ItemID: itemID, Target: downloadID, Owner: work.job.Args.Owner}, 0)
	return err
}

// cleanRetired is the Clean step of an upgrade: each retired file goes to
// its planned recycle-bin path, or is deleted when its root has no bin.
// Files already cleaned are skipped, so the job is replay-safe.
func (work attempt) cleanRetired(ctx context.Context) error {
	if work.job.Args.ItemID != 0 {
		// A movie root must not change meanwhile.
		work.app.rootMu.RLock()
		defer work.app.rootMu.RUnlock()
	}
	catalog := work.app.store.Catalog
	row, err := catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseImported {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported), downloadtarget.RetireNotNil()).All(ctx)
	if err != nil {
		return err
	}
	for _, target := range targets {
		opID := row.ID
		if target.LibraryPath != nil {
			opID = targetEffectID(row.ID, target.ID)
		}
		for _, f := range target.Retire {
			root, err := catalog.RootFolder.Get(ctx, f.RootID)
			if ent.IsNotFound(err) {
				continue // the root is gone; nothing is left to clean there
			}
			if err != nil {
				return err
			}
			rel := filepath.FromSlash(f.RelPath)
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
	}
	return work.complete(ctx, func(*store.Tx) error { return nil })
}

// restoreUpgrade compensates a journaled retire set when the import stops
// before Record (IMP-047), so the slot keeps its files.
func (work attempt) restoreUpgrade(plan *upgradePlan) error {
	if plan == nil {
		return nil
	}
	if err := plan.restore(); err != nil {
		return river.JobCancel(errors.Join(errors.New("a replaced file could not be restored"), err))
	}
	return nil
}

// upgradeSubject is the notification subject of an upgraded slot.
func upgradeSubject(tv bool, itemID int64, slot string) contract.Subject {
	kind := "movie"
	if tv {
		kind = access.KindTV
	}
	return contract.Subject{Kind: kind, ID: strconv.FormatInt(itemID, 10), Slot: slot}
}
