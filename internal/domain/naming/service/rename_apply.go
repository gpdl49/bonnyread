package service

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
)

// Reasons an applied rename entry was skipped.
var (
	errRenameChanged  = errors.New("the file or its catalog row changed since the plan")
	errRenameOccupied = errors.New("the rename destination exists")
)

const renameOwnerPrefix = "rename:"

// ApplyRenamePlan rerenders names under the root configuration lock and
// executes each selected media file and its extras through ImportOp.
func (svc *Service) ApplyRenamePlan(ctx context.Context, input RenamePlanApplyRequest) (RenamePlanApplyResult, error) {
	result := RenamePlanApplyResult{Renamed: []RenamedFile{}, Skipped: []RenameSkip{}}
	svc.rootWriteLock.Lock()
	defer svc.rootWriteLock.Unlock()
	plan, err := svc.renamePlan(ctx)
	if err != nil {
		return result, err
	}
	visible, err := svc.renameScope(ctx, svc.store.Catalog)
	if err != nil {
		return result, err
	}
	var requested map[int]bool
	if input.MediaFileIds != nil {
		requested = make(map[int]bool, len(*input.MediaFileIds))
		for _, id := range *input.MediaFileIds {
			requested[id] = true
		}
	}
	roots := make(map[string]*os.Root)
	defer func() {
		for _, root := range roots {
			if root != nil {
				_ = root.Close()
			}
		}
	}()
	seen := make(map[int]bool)
	for _, entry := range plan.Entries {
		if requested != nil && !requested[entry.MediaFileId] || !visible(entry) {
			continue
		}
		seen[entry.MediaFileId] = true
		pending, hasPending, err := importing.LibraryMutation(ctx, svc.store.Catalog, renameOwnerPrefix+strconv.Itoa(entry.MediaFileId))
		if err != nil {
			return result, err
		}
		if hasPending && len(pending.Moves) > 0 {
			entry.Status = Rename
			entry.CurrentPath, entry.ProposedPath = pending.Moves[0].From, pending.Moves[0].To
		}
		if entry.Status != Rename {
			if requested != nil {
				result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: entry.MediaFileId, Reason: RenameSkipNotPlanned})
			}
			continue
		}
		rootID := entry.RootId
		root, ok := roots[rootID]
		if !ok {
			root = svc.openRenameRoot(ctx, rootID)
			roots[rootID] = root
		}
		if root == nil {
			result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: entry.MediaFileId, Reason: RenameSkipRootUnavailable})
			continue
		}
		extras, err := svc.applyRename(ctx, root, entry)
		switch {
		case err == nil:
			result.Renamed = append(result.Renamed, RenamedFile{MediaFileId: entry.MediaFileId, RootId: rootID,
				From: entry.CurrentPath, To: entry.ProposedPath, Extras: extras})
		case errors.Is(err, errRenameChanged):
			result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: entry.MediaFileId, Reason: RenameSkipChanged})
		case errors.Is(err, errRenameOccupied):
			result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: entry.MediaFileId, Reason: RenameSkipOccupied})
		case ctx.Err() != nil:
			return result, ctx.Err()
		default:
			slog.Warn("Could not rename a library file", "root", rootID, "path", entry.CurrentPath, "error", err)
			result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: entry.MediaFileId, Reason: RenameSkipFailed})
		}
	}
	if requested != nil {
		ids := make([]int, 0, len(requested))
		for id := range requested {
			if !seen[id] {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			result.Skipped = append(result.Skipped, RenameSkip{MediaFileId: id, Reason: RenameSkipNotPlanned})
		}
	}
	return result, nil
}

// openRenameRoot opens a writable root with a matching marker, or returns nil.
func (svc *Service) openRenameRoot(ctx context.Context, rootID string) *os.Root {
	row, err := svc.store.Catalog.RootFolder.Get(ctx, rootID)
	if err != nil || row.ReadOnly {
		return nil
	}
	root, err := placement.OpenLibrary(row.Path)
	if err != nil {
		return nil
	}
	if placement.VerifyMarker(root, row.Marker) != nil {
		_ = root.Close()
		return nil
	}
	return root
}

// RecoverRenames resumes plans authorised and written before shutdown.
func (svc *Service) RecoverRenames(ctx context.Context) error {
	svc.rootReadLock.Lock()
	defer svc.rootReadLock.Unlock()
	return svc.recoverRenames(ctx)
}

func (svc *Service) recoverRenames(ctx context.Context) error {
	owners, err := importing.LibraryMutationOwners(ctx, svc.store.Catalog, renameOwnerPrefix)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		plan, found, err := importing.LibraryMutation(ctx, svc.store.Catalog, owner)
		if err == nil && found {
			if strings.HasPrefix(owner, importing.AutomaticRenameOwner) {
				err = svc.recoverAutomaticRename(ctx, owner, plan)
			} else {
				err = svc.executeRename(ctx, owner, plan)
			}
		}
		if err != nil {
			slog.WarnContext(ctx, "Library rename remains pending", "operation", owner, "error", err)
		}
	}
	return nil
}

func (svc *Service) recoverAutomaticRename(ctx context.Context, owner string, plan importing.ImportOpPlan) error {
	id, _, _ := strings.Cut(strings.TrimPrefix(owner, importing.AutomaticRenameOwner), ":")
	titleID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	keys, ctx := jobkey.NewRing(ctx, svc.store.State.DB, "rename-recovery:"+uuid.NewString())
	defer keys.Close(ctx)
	taken, err := keys.TryAcquire(ctx, jobkey.Title(titleID), 1)
	if err != nil || !taken {
		return err
	}
	return svc.resumeAutomaticRename(ctx, owner, plan, func(ctx context.Context, tx *store.Tx) error {
		return keys.Check(ctx, tx.SQL)
	})
}

func (svc *Service) applyRename(ctx context.Context, root *os.Root, entry RenamePlanEntry) (int, error) {
	catalog := svc.store.Catalog
	owner := renameOwnerPrefix + strconv.Itoa(entry.MediaFileId)
	plan, pending, err := importing.LibraryMutation(ctx, catalog, owner)
	if err != nil {
		return 0, err
	}
	if !pending {
		plan, err = svc.planRenameOperation(ctx, root, entry)
		if err != nil {
			return 0, err
		}
	}
	if err := svc.executeRename(ctx, owner, plan); err != nil {
		return 0, err
	}
	return len(plan.Moves) - 1, nil
}

func (svc *Service) planRenameOperation(ctx context.Context, root *os.Root, entry RenamePlanEntry) (importing.ImportOpPlan, error) {
	catalog := svc.store.Catalog
	file, err := catalog.CatalogFile.Get(ctx, int64(entry.MediaFileId))
	if ent.IsNotFound(err) {
		return importing.ImportOpPlan{}, errRenameChanged
	}
	if err != nil {
		return importing.ImportOpPlan{}, err
	}
	if file.RootFolderID != entry.RootId || file.Path != entry.CurrentPath || file.State != catalogfile.StatePresent {
		return importing.ImportOpPlan{}, errRenameChanged
	}
	rootRow, err := catalog.RootFolder.Get(ctx, file.RootFolderID)
	if err != nil {
		return importing.ImportOpPlan{}, err
	}
	plan := importing.ImportOpPlan{
		EffectID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(entry.CurrentPath+"\x00"+entry.ProposedPath+"\x00"+
			strconv.FormatInt(file.UpdatedAt.UnixNano(), 10))).String(),
		RootID: rootRow.ID, RootPath: rootRow.Path, RootMarker: rootRow.Marker,
		MovieID: int64(entry.MovieId), KeepDir: ".",
	}
	if file.TitleSlotID != nil && entry.Kind == RenamePlanEntryTV {
		slot, err := catalog.TitleSlot.Get(ctx, *file.TitleSlotID)
		if err != nil {
			return importing.ImportOpPlan{}, err
		}
		plan.KeepDir = slot.Path
	}
	video, err := renameMovePlan(root, file.ID, 0, file.Path, entry.ProposedPath)
	if err != nil {
		return importing.ImportOpPlan{}, err
	}
	plan.Moves = append(plan.Moves, video)
	extras, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(file.ID)).Order(catalogfileextra.ByID()).All(ctx)
	if err != nil {
		return importing.ImportOpPlan{}, err
	}
	for _, extra := range extras {
		target := extraDestination(extra.Path, video.From, video.To)
		if target == extra.Path {
			continue
		}
		move, err := renameMovePlan(root, file.ID, extra.ID, extra.Path, target)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return importing.ImportOpPlan{}, err
		}
		plan.Moves = append(plan.Moves, move)
	}
	return plan, nil
}

func renameMovePlan(root *os.Root, fileID, extraID int64, from, to string) (importing.LibraryMove, error) {
	if target, err := root.Lstat(filepath.FromSlash(to)); err == nil {
		original, err := root.Lstat(filepath.FromSlash(from))
		if err != nil || placement.LibraryPathKey(from) != placement.LibraryPathKey(to) || !os.SameFile(original, target) {
			return importing.LibraryMove{}, errRenameOccupied
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return importing.LibraryMove{}, err
	}
	evidence, err := placement.ReadWitness(root, filepath.FromSlash(from))
	return importing.LibraryMove{FileID: fileID, ExtraID: extraID, From: from, To: to, Fingerprint: placement.Fingerprint{Size: evidence.Size}, Witness: evidence}, err
}

func (svc *Service) executeRename(ctx context.Context, owner string, plan importing.ImportOpPlan) error {
	return svc.executeRenameFenced(ctx, owner, plan, nil)
}

func (svc *Service) executeRenameFenced(ctx context.Context, owner string, plan importing.ImportOpPlan, fence importing.ImportFence) error {
	if len(plan.Moves) == 0 {
		return errors.Join(importing.ErrMutationRejected, errRenameChanged)
	}
	automatic := strings.HasPrefix(owner, importing.AutomaticRenameOwner)
	var audit *identity.AuditSink
	err := importing.ExecuteLibraryMutationFenced(ctx, svc.store, owner, plan, svc.suppressWatch, fence, func(tx *store.Tx) error {
		if plan.RenameSlotID != 0 {
			slots, err := tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(plan.RootID),
				titleslot.IDNEQ(plan.RenameSlotID)).Select(titleslot.FieldPath).All(ctx)
			if err != nil {
				return err
			}
			for _, slot := range slots {
				if slot.Path != "." && conflictingNamingPaths(plan.RenameFolderTo, slot.Path) {
					return errors.Join(importing.ErrMutationRejected, errRenameOccupied)
				}
			}
			n, err := tx.Catalog.TitleSlot.Update().Where(titleslot.IDEQ(plan.RenameSlotID),
				titleslot.PathEQ(plan.RenameFolderFrom)).SetPath(plan.RenameFolderTo).Save(ctx)
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.Join(importing.ErrMutationRejected, errRenameChanged)
			}
		}
		if automatic {
			audit = identity.NewAuditSink(ctx, tx, identity.AuditMeta{})
		}
		for start := 0; start < len(plan.Moves); {
			video := plan.Moves[start]
			end := start + 1
			for end < len(plan.Moves) && plan.Moves[end].ExtraID != 0 {
				end++
			}
			if err := svc.recordRename(ctx, tx, plan, video, plan.Moves[start+1:end]); err != nil {
				return err
			}
			if audit != nil {
				if err := audit.Record(identity.AuditRecord{Action: "library.rename", System: "metadata",
					TargetType: "media_file", TargetID: strconv.FormatInt(video.FileID, 10), Outcome: auditevent.OutcomeOk,
					Diff: map[string]any{"from": video.From, "to": video.To}}); err != nil {
					return err
				}
			}
			start = end
		}
		return nil
	})
	if err == nil && audit != nil {
		audit.Committed()
	}
	return err
}

func (svc *Service) recordRename(ctx context.Context, tx *store.Tx, plan importing.ImportOpPlan, video importing.LibraryMove, extras []importing.LibraryMove) error {
	file, err := tx.Catalog.CatalogFile.Get(ctx, video.FileID)
	if ent.IsNotFound(err) {
		return errors.Join(importing.ErrMutationRejected, errRenameChanged)
	}
	if err != nil {
		return err
	}
	if file.RootFolderID != plan.RootID {
		return errors.Join(importing.ErrMutationRejected, errRenameChanged)
	}
	taken, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(plan.RootID),
		catalogfile.PathEQ(video.To), catalogfile.IDNEQ(file.ID)).Exist(ctx)
	if err != nil {
		return err
	}
	if taken {
		return errors.Join(importing.ErrMutationRejected, errRenameOccupied)
	}
	n, err := tx.Catalog.CatalogFile.Update().Where(catalogfile.IDEQ(file.ID), catalogfile.PathEQ(video.From),
		catalogfile.StateEQ(catalogfile.StatePresent)).SetPath(video.To).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.Join(importing.ErrMutationRejected, errRenameChanged)
	}
	for _, move := range extras {
		n, err := tx.Catalog.CatalogFileExtra.Update().Where(catalogfileextra.IDEQ(move.ExtraID),
			catalogfileextra.FileIDEQ(file.ID), catalogfileextra.PathEQ(move.From)).SetPath(move.To).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.Join(importing.ErrMutationRejected, errRenameChanged)
		}
		if err := tx.Catalog.CatalogExtraFile.Update().Where(catalogextrafile.PathEQ(move.From),
			catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDEQ(file.ID))).SetPath(move.To).Exec(ctx); err != nil {
			return err
		}
	}
	if err := importing.NotifyFileRenamed(ctx, tx, file, video.From, video.To, len(extras)); err != nil {
		return err
	}
	id := strconv.FormatInt(file.ID, 10)
	event := fileMoveEvent{Type: FileMovedEvent, RootId: plan.RootID, MediaFileId: &id, From: &video.From, To: &video.To}
	if plan.MovieID != 0 {
		movie := strconv.FormatInt(plan.MovieID, 10)
		event.ItemId = &movie
	}
	if err := tx.Publish(ctx, "library", string(FileMovedEvent), event); err != nil {
		return err
	}
	if plan.MovieID != 0 {
		return svc.movie.PublishFiles(ctx, tx, plan.MovieID)
	}
	return nil
}

// extraDestination returns where an extra goes when its media file moves
// from oldMedia to newMedia: into the new folder, keeping any sub-folder
// such as Subs/, with a leading old file stem replaced by the new one
// ("<stem>.en.srt", "<stem>-poster.jpg"). An extra outside the old folder
// stays where it is.
func extraDestination(extra, oldMedia, newMedia string) string {
	oldDir, newDir := path.Dir(oldMedia), path.Dir(newMedia)
	relative := extra
	if oldDir != "." {
		var ok bool
		if relative, ok = strings.CutPrefix(extra, oldDir+"/"); !ok {
			return extra
		}
	}
	sub, base := path.Split(relative)
	oldStem := strings.TrimSuffix(path.Base(oldMedia), path.Ext(oldMedia))
	newStem := strings.TrimSuffix(path.Base(newMedia), path.Ext(newMedia))
	if rest, ok := strings.CutPrefix(base, oldStem); ok && (rest == "" || rest[0] == '.' || rest[0] == '-') {
		base = newStem + rest
	}
	return path.Join(newDir, sub, base)
}

const FileMovedEvent = "file.moved"

type fileMoveEvent struct {
	From        *string `json:"from,omitempty"`
	ItemId      *string `json:"itemId,omitempty"`
	MediaFileId *string `json:"mediaFileId,omitempty"`
	RootId      string  `json:"rootId"`
	To          *string `json:"to,omitempty"`
	Type        string  `json:"type"`
}
