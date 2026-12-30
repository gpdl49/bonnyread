package service

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

type renameGroup struct {
	root    string
	folder  RenameFolder
	entries []RenamePlanEntry
}

// Group a folder change so a conflict or seeding file defers the entire
// folder. A video staying in its folder is independent of other videos.
func automaticGroups(plan RenamePlan) []renameGroup {
	var groups []renameGroup
	type folderKey struct{ root, from string }
	index := make(map[folderKey]int)
	for _, entry := range plan.Entries {
		if entry.Status != Rename {
			continue
		}
		var folder RenameFolder
		if entry.Folder != nil {
			folder = *entry.Folder
		} else if entry.Kind == RenamePlanEntryMovie {
			from, to := path.Dir(entry.CurrentPath), path.Dir(entry.ProposedPath)
			if from != "." && from != to {
				folder = RenameFolder{From: from, To: to}
			}
		}
		if folder.From == "" {
			groups = append(groups, renameGroup{root: entry.RootId, entries: []RenamePlanEntry{entry}})
			continue
		}
		key := folderKey{entry.RootId, folder.From}
		i, exists := index[key]
		if !exists {
			i = len(groups)
			index[key] = i
			groups = append(groups, renameGroup{root: entry.RootId, folder: folder})
		}
		groups[i].entries = append(groups[i].entries, entry)
	}
	return groups
}

func (svc *Service) applyAutomaticPlan(ctx context.Context, titleID int64, prefix string, plan RenamePlan, fence importing.ImportFence) error {
	groups := automaticGroups(plan)
	if len(groups) == 0 {
		return nil
	}
	seed, err := svc.seedingFiles(ctx)
	if err != nil {
		return err
	}
	deferred := false
	for _, group := range groups {
		root := svc.openRenameRoot(ctx, group.root)
		if root == nil {
			return unavailableRenameRoot(group.root)
		}
		op, reason, err := svc.planAutomaticGroup(ctx, root, group, plan.Entries, seed)
		_ = root.Close()
		if err != nil {
			return err
		}
		if reason == "" {
			owner := prefix + strconv.Itoa(group.entries[0].MediaFileId)
			err = svc.resumeAutomaticRename(ctx, owner, op, fence)
			if renameConflict(err) {
				reason, err = "destination_conflict", nil
			}
			if err != nil {
				return err
			}
		}
		if reason != "" {
			for _, entry := range group.entries {
				if err := svc.recordRenameSkip(ctx, entry, reason, fence); err != nil {
					return err
				}
				reportRenameSkip(ctx, titleID, entry, reason)
			}
			deferred = deferred || reason == "seeding" || reason == "import_destination_pending"
		}
	}
	if deferred {
		return river.JobSnooze(time.Minute)
	}
	return nil
}

func (svc *Service) recordRenameSkip(ctx context.Context, entry RenamePlanEntry, reason string, fence importing.ImportFence) error {
	var audit *identity.AuditSink
	err := svc.store.Transact(ctx, func(tx *store.Tx) error {
		if fence != nil {
			if err := fence(ctx, tx); err != nil {
				return err
			}
		}
		id := strconv.Itoa(entry.MediaFileId)
		latest, err := tx.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("library.rename"),
			auditevent.TargetTypeEQ("media_file"), auditevent.TargetIDEQ(id)).
			Order(auditevent.ByAt(entsql.OrderDesc())).First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if latest != nil && latest.Diff["reason"] == reason &&
			latest.Diff["from"] == entry.CurrentPath && latest.Diff["to"] == entry.ProposedPath {
			return nil
		}
		audit = identity.NewAuditSink(ctx, tx, identity.AuditMeta{})
		return audit.Record(identity.AuditRecord{Action: "library.rename", System: "metadata",
			TargetType: "media_file", TargetID: id, Outcome: auditevent.OutcomeDenied,
			Diff: map[string]any{"from": entry.CurrentPath, "to": entry.ProposedPath, "reason": reason}})
	})
	if err == nil && audit != nil {
		audit.Committed()
	}
	return err
}

func (svc *Service) planAutomaticGroup(ctx context.Context, root *os.Root, group renameGroup, all []RenamePlanEntry,
	seed seedFiles) (importing.ImportOpPlan, string, error) {
	var plan importing.ImportOpPlan
	catalog := svc.store.Catalog
	catalogFiles, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(group.root)).
		Select(catalogfile.FieldID, catalogfile.FieldPath).All(ctx)
	if err != nil {
		return plan, "", err
	}
	extraPaths, err := catalog.CatalogFileExtra.Query().Where(
		catalogfileextra.HasFileWith(catalogfile.RootFolderIDEQ(group.root))).
		Select(catalogfileextra.FieldID, catalogfileextra.FieldPath).All(ctx)
	if err != nil {
		return plan, "", err
	}

	dirs := make(map[string][]fs.DirEntry)
	moving := make(map[int64]bool, len(group.entries))
	for _, entry := range group.entries {
		moving[int64(entry.MediaFileId)] = true
	}
	caseFolder := group.folder.From != "" && placement.LibraryPathKey(group.folder.From) == placement.LibraryPathKey(group.folder.To)
	diskDestination := func(proposed string) string {
		if rest, ok := strings.CutPrefix(proposed, group.folder.To+"/"); caseFolder && ok {
			return group.folder.From + "/" + rest
		}
		return proposed
	}
	for i, entry := range group.entries {
		if entry.Folder != nil && *entry.Folder != group.folder {
			return plan, "folder_conflict", nil
		}
		for _, other := range all {
			if other.MediaFileId != entry.MediaFileId && other.RootId == entry.RootId && other.Status == Rename &&
				conflictingNamingPaths(entry.ProposedPath, other.ProposedPath) {
				return plan, "destination_conflict", nil
			}
		}
		for _, other := range catalogFiles {
			if other.ID != int64(entry.MediaFileId) && (!caseFolder || !moving[other.ID]) &&
				conflictingNamingPaths(entry.ProposedPath, other.Path) {
				return plan, "destination_conflict", nil
			}
		}
		diskEntry := entry
		diskEntry.ProposedPath = diskDestination(entry.ProposedPath)
		collision, err := renameDiskCollision(ctx, root.FS(), dirs, diskEntry)
		if err != nil {
			return plan, "", err
		}
		if collision {
			return plan, "destination_conflict", nil
		}

		piece, err := svc.planRenameOperation(ctx, root, entry)
		if renameConflict(err) || errors.Is(err, fs.ErrNotExist) {
			return plan, "source_or_destination_conflict", nil
		}
		if err != nil {
			return plan, "", err
		}
		for _, move := range piece.Moves {
			info, err := root.Lstat(filepath.FromSlash(move.From))
			if err != nil {
				return plan, "", err
			}
			if seed.contains(move.FileID, info) {
				return plan, "seeding", nil
			}
			if move.ExtraID != 0 {
				extra := RenamePlanEntry{CurrentPath: move.From, ProposedPath: diskDestination(move.To)}
				collision, err := renameDiskCollision(ctx, root.FS(), dirs, extra)
				if err != nil {
					return plan, "", err
				}
				if collision {
					return plan, "destination_conflict", nil
				}
			}
		}
		if i == 0 {
			plan = piece
		} else {
			plan.Moves = append(plan.Moves, piece.Moves...)
		}
	}

	oldPaths := make([]string, 0, len(plan.Moves))
	movingExtras := make(map[int64]bool)
	for _, move := range plan.Moves {
		if move.ExtraID != 0 {
			movingExtras[move.ExtraID] = true
		}
	}
	for i, move := range plan.Moves {
		for _, prior := range plan.Moves[:i] {
			if conflictingNamingPaths(move.To, prior.To) || conflictingNamingPaths(move.From, prior.From) {
				return plan, "destination_conflict", nil
			}
		}
		for _, extra := range extraPaths {
			if extra.ID != move.ExtraID && (!caseFolder || !movingExtras[extra.ID]) &&
				conflictingNamingPaths(move.To, extra.Path) {
				return plan, "destination_conflict", nil
			}
		}
		oldPaths = append(oldPaths, move.From)
	}
	if group.folder.From != "" {
		if group.folder.SlotID != 0 {
			pending, err := catalog.Download.Query().Where(
				download.PhaseNotIn(download.PhaseImported, download.PhaseFailed, download.PhaseAbandoned),
				download.Or(
					download.HasTvPackWith(tvpackdownload.TitleSlotIDEQ(group.folder.SlotID)),
					download.HasTargetsWith(downloadtarget.HasItemSlotWith(itemslot.TitleSlotIDEQ(group.folder.SlotID)),
						downloadtarget.Or(downloadtarget.LibraryPathNotNil(), downloadtarget.HasDownloadWith(download.LibraryPathNEQ("")))),
				),
			).Exist(ctx)
			if err != nil {
				return plan, "", err
			}
			if pending {
				return plan, "import_destination_pending", nil
			}
		}
		slots, err := catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(group.root),
			titleslot.IDNEQ(group.folder.SlotID)).Select(titleslot.FieldPath).All(ctx)
		if err != nil {
			return plan, "", err
		}
		for _, slot := range slots {
			if slot.Path != "." && conflictingNamingPaths(group.folder.To, slot.Path) {
				return plan, "folder_conflict", nil
			}
		}
		// Every file in the old folder must be in this journal. Existing
		// destination folders belong to their current contents or titles.
		var collision bool
		if caseFolder {
			collision, err = placement.ExactLibraryEntry(root, group.folder.To)
		} else {
			collision, err = renameDiskCollision(ctx, root.FS(), dirs, RenamePlanEntry{
				ProposedPath: group.folder.To, CurrentPath: group.folder.From,
			})
		}
		if err != nil {
			return plan, "", err
		}
		if collision {
			return plan, "folder_conflict", nil
		}
		if err := placement.VerifyFolderContents(root, group.folder.From, oldPaths); err != nil {
			if errors.Is(err, placement.ErrConflict) {
				return plan, "unmanaged_folder_contents", nil
			}
			return plan, "", err
		}
		if caseFolder {
			plan.RenameFolderKey, err = placement.RenameFolderKey(root, group.folder.From)
			if err != nil {
				return plan, "", err
			}
			if plan.RenameFolderKey == "" {
				return plan, "folder_identity_unavailable", nil
			}
		}
		plan.RenameSlotID, plan.RenameFolderFrom, plan.RenameFolderTo = group.folder.SlotID, group.folder.From, group.folder.To
		plan.KeepDir = path.Dir(group.folder.From)
	}
	plan.EffectID = uuid.NewString()
	return plan, "", nil
}

type seedFiles struct {
	payloads []fs.FileInfo
	shared   map[int64]bool
}

func (seed seedFiles) contains(id int64, info fs.FileInfo) bool {
	if seed.shared[id] {
		return true
	}
	for _, source := range seed.payloads {
		if os.SameFile(info, source) {
			return true
		}
	}
	return false
}

func (svc *Service) seedingFiles(ctx context.Context) (seedFiles, error) {
	result := seedFiles{shared: make(map[int64]bool)}
	catalog := svc.store.Catalog
	rows, err := catalog.Download.Query().Where(download.RetentionIn(download.RetentionActive, download.RetentionSeeding)).All(ctx)
	if err != nil || len(rows) == 0 {
		return result, err
	}
	var ids []string
	var downloadRoot *os.Root
	if svc.downloadDir != "" {
		downloadRoot, err = os.OpenRoot(svc.downloadDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return result, err
		}
		if downloadRoot != nil {
			defer downloadRoot.Close()
		}
	}
	addSource := func(name string) error {
		if downloadRoot == nil || name == "" {
			return nil
		}
		info, err := downloadRoot.Stat(filepath.FromSlash(name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && info.Mode().IsRegular() {
			result.payloads = append(result.payloads, info)
		}
		return err
	}
	for _, row := range rows {
		if row.SeedObligation != nil && row.TorrentObservation != nil &&
			seeding.Met(*row.SeedObligation, row.TorrentObservation.Ratio, row.TorrentObservation.SeedingSeconds) {
			continue
		}
		ids = append(ids, row.ID)
		if err := addSource(row.SourcePath); err != nil {
			return result, err
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	files, err := catalog.CatalogFile.Query().Where(catalogfile.DownloadIDIn(ids...),
		catalogfile.TransferIn(catalogfile.TransferInPlace, catalogfile.TransferHardlink)).IDs(ctx)
	if err != nil {
		return result, err
	}
	for _, id := range files {
		result.shared[id] = true
	}
	packs, err := catalog.TVPackPlacement.Query().Where(tvpackplacement.DownloadIDIn(ids...)).All(ctx)
	if err != nil {
		return result, err
	}
	for _, file := range packs {
		if err := addSource(file.SourcePath); err != nil {
			return result, err
		}
	}
	return result, nil
}
