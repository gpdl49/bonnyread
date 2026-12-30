package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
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

// renameMove is one file moved by a rename: the media file or an extra.
type renameMove struct{ from, to string }

// ApplyRenamePlan renames the files the plan lists as `rename` (IMP-068).
// It plans again under rootMu, so the plan it applies is the current one,
// and then renames one file per transaction: the conditional path update
// fences the catalog row, the disk renames happen inside the transaction
// and are undone if it fails. Files are never moved across roots or over an
// existing path, and extras move with their file (IMP-073). It runs
// synchronously instead of as a lib:title job (IMP-093): the conditional
// update on the file row serialises it with imports and scans of the same
// file, and a file whose row changed is skipped.
func (app *App) ApplyRenamePlan(ctx context.Context, input gen.RenamePlanApplyRequest) (gen.RenamePlanApplyResult, error) {
	result := gen.RenamePlanApplyResult{Renamed: []gen.RenamedFile{}, Skipped: []gen.RenameSkip{}}
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	plan, err := app.renamePlan(ctx)
	if err != nil {
		return result, err
	}
	visible, err := renameScope(ctx, app.store.Catalog)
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
		if entry.Status != gen.Rename {
			if requested != nil {
				result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: entry.MediaFileId, Reason: gen.RenameSkipNotPlanned})
			}
			continue
		}
		rootID := entry.RootId
		root, ok := roots[rootID]
		if !ok {
			root = app.openRenameRoot(ctx, rootID)
			roots[rootID] = root
		}
		if root == nil {
			result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: entry.MediaFileId, Reason: gen.RenameSkipRootUnavailable})
			continue
		}
		extras, err := app.applyRename(ctx, root, entry)
		switch {
		case err == nil:
			result.Renamed = append(result.Renamed, gen.RenamedFile{MediaFileId: entry.MediaFileId, RootId: rootID,
				From: entry.CurrentPath, To: entry.ProposedPath, Extras: extras})
		case errors.Is(err, errRenameChanged):
			result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: entry.MediaFileId, Reason: gen.RenameSkipChanged})
		case errors.Is(err, errRenameOccupied):
			result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: entry.MediaFileId, Reason: gen.RenameSkipOccupied})
		case ctx.Err() != nil:
			return result, ctx.Err()
		default:
			slog.Warn("Could not rename a library file", "root", rootID, "path", entry.CurrentPath, "error", err)
			result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: entry.MediaFileId, Reason: gen.RenameSkipFailed})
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
			result.Skipped = append(result.Skipped, gen.RenameSkip{MediaFileId: id, Reason: gen.RenameSkipNotPlanned})
		}
	}
	return result, nil
}

// openRenameRoot opens a writable root with a matching marker, or returns nil.
func (app *App) openRenameRoot(ctx context.Context, rootID string) *os.Root {
	row, err := app.store.Catalog.RootFolder.Get(ctx, rootID)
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

// applyRename renames one planned file and its extras and records the new
// paths. It returns the number of extras moved.
func (app *App) applyRename(ctx context.Context, root *os.Root, entry renamePlanEntry) (int, error) {
	rootID, from, to := entry.RootId, entry.CurrentPath, entry.ProposedPath
	var done []renameMove
	var stops []renameMove // directories left behind, with where to stop removing
	extrasMoved := 0
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		done, stops, extrasMoved = nil, nil, 0
		file, err := tx.Catalog.CatalogFile.Get(ctx, int64(entry.MediaFileId))
		if ent.IsNotFound(err) {
			return errRenameChanged
		}
		if err != nil {
			return err
		}
		if file.RootFolderID != rootID {
			return errRenameChanged
		}
		taken, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(to)).Exist(ctx)
		if err != nil {
			return err
		}
		if taken {
			return errRenameOccupied
		}
		// The conditional update fences the row and locks it for this Tx.
		n, err := tx.Catalog.CatalogFile.Update().Where(catalogfile.IDEQ(file.ID), catalogfile.PathEQ(from),
			catalogfile.StateEQ(catalogfile.StatePresent)).SetPath(to).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return errRenameChanged
		}
		stop := "."
		if file.TitleSlotID != nil && entry.Kind == gen.RenamePlanEntryTV {
			// A TV file stays below its series folder, which is kept.
			if slot, err := tx.Catalog.TitleSlot.Get(ctx, *file.TitleSlotID); err == nil {
				stop = slot.Path
			}
		}
		extras, err := tx.Catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(file.ID)).All(ctx)
		if err != nil {
			return err
		}
		app.SuppressWatch(rootID, from)
		app.SuppressWatch(rootID, to)
		if err := renameOnDisk(root, from, to); err != nil {
			return err
		}
		done = append(done, renameMove{from, to})
		stops = append(stops, renameMove{from, stop})
		moved := 0
		for _, extra := range extras {
			target := extraDestination(extra.Path, from, to)
			if target == extra.Path {
				continue
			}
			app.SuppressWatch(rootID, extra.Path)
			app.SuppressWatch(rootID, target)
			switch err := renameOnDisk(root, extra.Path, target); {
			case errors.Is(err, fs.ErrNotExist):
				// The sidecar is gone; the next scan forgets it.
				continue
			case err != nil:
				return err
			}
			done = append(done, renameMove{extra.Path, target})
			stops = append(stops, renameMove{extra.Path, stop})
			if err := extra.Update().SetPath(target).Exec(ctx); err != nil {
				return err
			}
			// The shared subtitle record of a subtitle sidecar keeps its path too.
			if _, err := tx.Catalog.CatalogExtraFile.Update().Where(catalogextrafile.PathEQ(extra.Path),
				catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDEQ(file.ID))).SetPath(target).Save(ctx); err != nil {
				return err
			}
			extrasMoved++
			moved++
		}
		if err := importing.NotifyFileRenamed(ctx, tx, file, from, to, moved); err != nil {
			return err
		}
		id := strconv.Itoa(entry.MediaFileId)
		event := gen.LibraryEvent{Type: gen.FileMovedEvent, RootId: rootID, MediaFileId: &id, From: &from, To: &to}
		if entry.MovieId != 0 {
			movie := strconv.Itoa(entry.MovieId)
			event.ItemId = &movie
		}
		if err := tx.Publish(ctx, "library", string(gen.FileMovedEvent), event); err != nil {
			return err
		}
		if entry.MovieId != 0 {
			// The monitored movie's placement follows its first file's folder.
			return publishFiles(ctx, tx, int64(entry.MovieId))
		}
		return nil
	})
	if err != nil {
		// Put back what was moved; the catalog was rolled back.
		for i := len(done) - 1; i >= 0; i-- {
			if undo := placement.RenameNoReplace(root, done[i].to, done[i].from); undo != nil {
				slog.Error("Could not undo a library rename; a rescan will reconcile it",
					"root", rootID, "from", done[i].from, "to", done[i].to, "error", undo)
			}
		}
		return 0, err
	}
	for _, left := range stops {
		placement.RemoveEmptyParents(root, left.from, left.to)
	}
	return extrasMoved, nil
}

func renameOnDisk(root *os.Root, from, to string) error {
	err := placement.RenameNoReplace(root, from, to)
	if errors.Is(err, fs.ErrExist) {
		return errRenameOccupied
	}
	return err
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
