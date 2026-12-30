package service

import (
	"context"
	"errors"
	"io/fs"
	"math"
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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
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
	roots := make(map[string]*automaticRoot)
	defer func() {
		for _, root := range roots {
			_ = root.root.Close()
		}
	}()
	var retry time.Duration
	for _, group := range groups {
		root := roots[group.root]
		if root == nil {
			root, err = svc.loadAutomaticRoot(ctx, group.root, plan)
			if err != nil {
				return err
			}
			roots[group.root] = root
		}
		op, reason, wait, err := svc.planAutomaticGroup(ctx, root, group, seed)
		if err != nil {
			return err
		}
		if reason == "" {
			owner := prefix + strconv.Itoa(group.entries[0].MediaFileId)
			err = svc.resumeAutomaticRename(ctx, owner, op, fence)
			root.applyMoves(op, err == nil)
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
			if wait > 0 && (retry == 0 || wait < retry) {
				retry = wait
			}
		}
	}
	if retry > 0 {
		return river.JobSnooze(retry)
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

func (svc *Service) planAutomaticGroup(ctx context.Context, indexed *automaticRoot, group renameGroup,
	seed seedFiles) (importing.ImportOpPlan, string, time.Duration, error) {
	var plan importing.ImportOpPlan
	catalog := svc.store.Catalog
	root, dirs := indexed.root, indexed.dirs
	caseFolder := group.folder.From != "" && placement.LibraryPathKey(group.folder.From) == placement.LibraryPathKey(group.folder.To)
	if caseFolder {
		for _, entry := range group.entries {
			defer indexed.files.hide(int64(entry.MediaFileId))()
		}
	}
	diskDestination := func(proposed string) string {
		if rest, ok := strings.CutPrefix(proposed, group.folder.To+"/"); caseFolder && ok {
			return group.folder.From + "/" + rest
		}
		return proposed
	}
	var retry time.Duration
	for i, entry := range group.entries {
		if entry.Folder != nil && *entry.Folder != group.folder {
			return plan, "folder_conflict", 0, nil
		}
		id := int64(entry.MediaFileId)
		except := id
		if caseFolder {
			except = 0 // The group's current paths are already hidden.
		}
		if indexed.files.conflicts(entry.ProposedPath, except) || indexed.wants.conflicts(entry.ProposedPath, id) {
			return plan, "destination_conflict", 0, nil
		}
		diskEntry := entry
		diskEntry.ProposedPath = diskDestination(entry.ProposedPath)
		collision, err := renameDiskCollision(ctx, root.FS(), dirs, diskEntry)
		if err != nil {
			return plan, "", 0, err
		}
		if collision {
			return plan, "destination_conflict", 0, nil
		}

		piece, err := svc.planRenameOperation(ctx, root, entry)
		if renameConflict(err) || errors.Is(err, fs.ErrNotExist) {
			return plan, "source_or_destination_conflict", 0, nil
		}
		if err != nil {
			return plan, "", 0, err
		}
		for _, move := range piece.Moves {
			info, err := root.Lstat(filepath.FromSlash(move.From))
			if err != nil {
				return plan, "", 0, err
			}
			retry = max(retry, seed.retryAfter(move.FileID, info))
			if move.ExtraID != 0 {
				extra := RenamePlanEntry{CurrentPath: move.From, ProposedPath: diskDestination(move.To)}
				collision, err := renameDiskCollision(ctx, root.FS(), dirs, extra)
				if err != nil {
					return plan, "", 0, err
				}
				if collision {
					return plan, "destination_conflict", 0, nil
				}
			}
		}
		if i == 0 {
			plan = piece
		} else {
			plan.Moves = append(plan.Moves, piece.Moves...)
		}
	}

	if retry > 0 {
		return plan, "seeding", retry, nil
	}

	oldPaths := make([]string, 0, len(plan.Moves))
	if caseFolder {
		for _, move := range plan.Moves {
			if move.ExtraID != 0 {
				defer indexed.extras.hide(move.ExtraID)()
			}
		}
	}
	from, to := newNamingPaths(), newNamingPaths()
	for _, move := range plan.Moves {
		except := move.ExtraID
		if caseFolder {
			except = 0
		}
		if from.conflicts(move.From) || to.conflicts(move.To) || indexed.extras.conflicts(move.To, except) {
			return plan, "destination_conflict", 0, nil
		}
		from.change(move.From, 1)
		to.change(move.To, 1)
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
				return plan, "", 0, err
			}
			if pending {
				return plan, "import_destination_pending", time.Minute, nil
			}
		}
		folderTaken, err := svc.automaticFolderCollision(ctx, indexed, group)
		if err != nil {
			return plan, "", 0, err
		}
		if folderTaken {
			return plan, "folder_conflict", 0, nil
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
			return plan, "", 0, err
		}
		if collision {
			return plan, "folder_conflict", 0, nil
		}
		if err := placement.VerifyFolderContents(root, group.folder.From, oldPaths); err != nil {
			if errors.Is(err, placement.ErrConflict) {
				return plan, "unmanaged_folder_contents", 0, nil
			}
			return plan, "", 0, err
		}
		if caseFolder {
			plan.RenameFolderKey, err = placement.RenameFolderKey(root, group.folder.From)
			if err != nil {
				return plan, "", 0, err
			}
			if plan.RenameFolderKey == "" {
				return plan, "folder_identity_unavailable", 0, nil
			}
		}
		plan.RenameSlotID, plan.RenameFolderFrom, plan.RenameFolderTo = group.folder.SlotID, group.folder.From, group.folder.To
		plan.KeepDir = path.Dir(group.folder.From)
	}
	plan.EffectID = uuid.NewString()
	return plan, "", 0, nil
}

type seedPayload struct {
	info fs.FileInfo
	wait time.Duration
}

type seedFiles struct {
	payloads []seedPayload
	shared   map[int64]time.Duration
}

func (seed seedFiles) retryAfter(id int64, info fs.FileInfo) time.Duration {
	wait := seed.shared[id]
	for _, source := range seed.payloads {
		if os.SameFile(info, source.info) {
			wait = max(wait, source.wait)
		}
	}
	return wait
}

func seedingRetry(row *ent.Download) time.Duration {
	if obligation := row.SeedObligation; obligation != nil {
		observed := value(row.TorrentObservation)
		if row.TorrentObservation != nil && seeding.Met(*obligation, observed.Ratio, observed.SeedingSeconds) {
			return 0
		}
		left := seeding.Remain(*obligation, observed.Ratio, observed.SeedingSeconds)
		if left.Seconds > 0 {
			return time.Duration(min(left.Seconds, int64(math.MaxInt64)/int64(time.Second))) * time.Second
		}
	}
	return time.Hour
}

func (svc *Service) seedingFiles(ctx context.Context) (seedFiles, error) {
	result := seedFiles{shared: make(map[int64]time.Duration)}
	catalog := svc.store.Catalog
	rows, err := catalog.Download.Query().Where(download.RetentionIn(download.RetentionActive, download.RetentionSeeding)).All(ctx)
	if err != nil || len(rows) == 0 {
		return result, err
	}
	var ids []string
	waits := make(map[string]time.Duration, len(rows))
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
	addSource := func(name string, wait time.Duration) error {
		if downloadRoot == nil || name == "" {
			return nil
		}
		info, err := downloadRoot.Stat(filepath.FromSlash(name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && info.Mode().IsRegular() {
			result.payloads = append(result.payloads, seedPayload{info: info, wait: wait})
		}
		return err
	}
	for _, row := range rows {
		wait := seedingRetry(row)
		if wait == 0 {
			continue
		}
		waits[row.ID] = wait
		ids = append(ids, row.ID)
		if err := addSource(row.SourcePath, wait); err != nil {
			return result, err
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	files, err := catalog.CatalogFile.Query().Where(catalogfile.DownloadIDIn(ids...),
		catalogfile.TransferIn(catalogfile.TransferInPlace, catalogfile.TransferHardlink)).
		Select(catalogfile.FieldID, catalogfile.FieldDownloadID).All(ctx)
	if err != nil {
		return result, err
	}
	for _, file := range files {
		result.shared[file.ID] = waits[*file.DownloadID]
	}
	packs, err := catalog.TVPackPlacement.Query().Where(tvpackplacement.DownloadIDIn(ids...)).All(ctx)
	if err != nil {
		return result, err
	}
	for _, file := range packs {
		if err := addSource(file.SourcePath, waits[file.DownloadID]); err != nil {
			return result, err
		}
	}
	return result, nil
}
