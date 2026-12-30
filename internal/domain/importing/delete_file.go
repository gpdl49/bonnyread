package importing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/importing/recycle"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const deleteOwnerPrefix = "delete-file:"

var ErrFileIsSeeding = errors.New("the library path is in use by a torrent")

// DeleteLibraryFile retires a mapped file and its unshared sidecars via the
// import journal. The authorizer is also checked at Record, against the
// current placement, before the catalogue changes.
func DeleteLibraryFile(ctx context.Context, db *store.Store, id int64, searchAgain bool, now time.Time,
	suppress func(string, string), authorize func(context.Context, *ent.Client, *ent.CatalogFile) error,
) error {
	owner := deleteOwnerPrefix + strconv.FormatInt(id, 10)
	plan, pending, err := LibraryMutation(ctx, db.Catalog, owner)
	if err != nil {
		return err
	}
	file, err := db.Catalog.CatalogFile.Get(ctx, id)
	if err == nil {
		if err := authorize(ctx, db.Catalog, file); err != nil {
			return err
		}
	} else {
		return err
	}
	if !pending {
		plan, err = planFileDeletion(ctx, db.Catalog, owner, file, searchAgain)
		if err != nil {
			return err
		}
	}
	return ExecuteLibraryMutation(ctx, db, owner, plan, suppress, func(tx *store.Tx) error {
		file, err := tx.Catalog.CatalogFile.Get(ctx, id)
		if ent.IsNotFound(err) {
			return errors.Join(ErrMutationRejected, err)
		}
		if err != nil {
			return err
		}
		if file.RootFolderID != plan.RootID || file.Path != plan.Moves[0].From || file.State != catalogfile.StatePresent ||
			file.TitleSlotID == nil || *file.TitleSlotID != plan.Moves[0].TitleSlotID {
			return ErrMutationRejected
		}
		if err := authorize(ctx, tx.Catalog, file); err != nil {
			return errors.Join(ErrMutationRejected, err)
		}
		if err := checkFileSeeding(ctx, tx.Catalog, file, plan.RootPath); err != nil {
			return errors.Join(ErrMutationRejected, err)
		}
		if err := recordFileDeletion(ctx, tx, file, plan.Moves[0].SearchAgain); err != nil {
			return err
		}
		for _, entry := range plan.Retire {
			if err := recordRecycleEntry(ctx, tx, entry, now); err != nil {
				return err
			}
		}
		return tx.Publish(ctx, "library", "file.deleted", map[string]any{
			"type": "file.deleted", "rootId": file.RootFolderID, "mediaFileId": strconv.FormatInt(id, 10),
			"path": file.Path, "reason": "user_delete",
		})
	})
}

func planFileDeletion(ctx context.Context, catalog *ent.Client, owner string, file *ent.CatalogFile, searchAgain bool) (ImportOpPlan, error) {
	if file.State != catalogfile.StatePresent || file.TitleSlotID == nil {
		return ImportOpPlan{}, ErrMutationRejected
	}
	root, err := catalog.RootFolder.Get(ctx, file.RootFolderID)
	if err != nil {
		return ImportOpPlan{}, err
	}
	if root.ReadOnly {
		return ImportOpPlan{}, placement.ErrConflict
	}
	if err := checkFileSeeding(ctx, catalog, file, root.Path); err != nil {
		return ImportOpPlan{}, err
	}
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return ImportOpPlan{}, err
	}
	defer dir.Close()
	if err := placement.VerifyMarker(dir, root.Marker); err != nil {
		return ImportOpPlan{}, err
	}
	effect := uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("%s:%d", owner, file.UpdatedAt.UnixNano()))).String()
	plan := ImportOpPlan{EffectID: effect, RootID: root.ID, RootPath: root.Path, RootMarker: root.Marker, KeepDir: "."}
	extras, err := retirementExtras(ctx, catalog, root, file)
	if err != nil {
		return plan, err
	}
	roots, global, err := recycleBins(ctx, catalog)
	if err != nil {
		return plan, err
	}
	bin := binFor(roots, global, root.ID)
	for _, candidate := range append([]model.RetiredFile{{RelPath: file.Path}}, extras...) {
		rel := filepath.FromSlash(candidate.RelPath)
		witness, err := placement.ReadWitness(dir, rel)
		if candidate.Extra && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return plan, err
		}
		plan.Moves = append(plan.Moves, LibraryMove{FileID: file.ID, TitleSlotID: *file.TitleSlotID, SearchAgain: searchAgain, From: candidate.RelPath,
			Fingerprint: placement.Fingerprint{Size: witness.Size}, Witness: witness})
		entry := model.RetiredFile{RootID: root.ID, RelPath: candidate.RelPath, Bin: bin.path}
		if bin.path != "" {
			entry.BinPath, err = recycle.Plan(bin.path, root.ID, rel, importOperationID(owner, effect))
			if err != nil {
				return plan, err
			}
			size, key, err := recycle.Stat(root.Path, rel)
			if err != nil {
				return plan, err
			}
			entry.RetiredSize, entry.RetiredKey = &size, key
		}
		plan.Retire = append(plan.Retire, entry)
	}
	return plan, nil
}

func checkFileSeeding(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile, rootPath string) error {
	linked := download.HasTargetsWith(downloadtarget.MediaFileIDEQ(file.ID))
	if file.DownloadID != nil {
		linked = download.Or(linked, download.IDEQ(*file.DownloadID))
	}
	active, err := catalog.Download.Query().Where(
		download.RetentionIn(download.RetentionActive, download.RetentionSeeding, download.RetentionStopped), linked,
	).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range active {
		if filepath.Clean(row.SourcePath) == filepath.Join(rootPath, filepath.FromSlash(file.Path)) || file.Transfer != nil && *file.Transfer == catalogfile.TransferInPlace {
			return ErrFileIsSeeding
		}
	}
	return nil
}

func recordFileDeletion(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, searchAgain bool) error {
	var ids []int64
	if err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).
		Select(catalogfilelink.FieldItemSlotID).Scan(ctx, &ids); err != nil {
		return err
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).All(ctx)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{Slot: slot.SlotDefinitionID, ItemIDs: []int64{slot.ItemID}}); err != nil {
			return err
		}
	}
	if err := tx.Catalog.CatalogFile.DeleteOne(file).Exec(ctx); err != nil {
		return err
	}
	present, err := catalogrow.PresentItemSlots(ctx, tx.Catalog, ids)
	if err != nil {
		return err
	}
	settings, err := tx.Catalog.RecycleBinSettings.Get(ctx, GlobalRecycleBin)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	for _, slot := range slots {
		update := slot.Update().AddVersion(1)
		last := file.State == catalogfile.StatePresent && !slices.Contains(present, slot.ID)
		unmonitor := last && !searchAgain && settings != nil && settings.UnmonitorOnDelete
		if last {
			update.SetCoverage(itemslot.CoverageNone).SetSearchHold(!searchAgain && !unmonitor)
		}
		if unmonitor {
			update.SetMonitored(false)
		}
		next, err := update.Save(ctx)
		if err != nil {
			return err
		}
		if slot.Monitored != next.Monitored {
			if err := monitoring.PublishChange(ctx, tx, next, "user_delete"); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecoverRecordedDeletions finishes the filesystem cleanup when a process
// exits after recording a deletion.
func RecoverRecordedDeletions(ctx context.Context, db *store.Store) error {
	rows, err := db.Catalog.ImportOp.Query().Where(importop.OwnerHasPrefix(deleteOwnerPrefix),
		importop.StateIn(importop.StateRecorded, importop.StateCleaned)).All(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, row := range rows {
		var plan ImportOpPlan
		if err := json.Unmarshal(row.Plan, &plan); err != nil {
			result = errors.Join(result, err)
			continue
		}
		err := ExecuteLibraryMutation(ctx, db, row.Owner, plan, func(string, string) {}, func(*store.Tx) error {
			return errors.New("recorded deletion unexpectedly requires a catalogue write")
		})
		result = errors.Join(result, err)
	}
	return result
}
