package service

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// GetRenamePlan renders the effective scheme for every movie and TV episode
// file and diffs it against the current path (IMP-068). It never writes.
func (svc *Service) GetRenamePlan(ctx context.Context) (RenamePlan, error) {
	svc.rootReadLock.Lock()
	defer svc.rootReadLock.Unlock()
	plan, err := svc.renamePlan(ctx)
	if err != nil {
		return RenamePlan{}, err
	}
	// Collisions are judged against every file; the caller then sees only
	// entries in its library:read scope (IAM-064).
	visible, err := svc.renameScope(ctx, svc.store.Catalog)
	if err != nil {
		return RenamePlan{}, err
	}
	plan.Entries = slices.DeleteFunc(plan.Entries, func(entry RenamePlanEntry) bool { return !visible(entry) })
	return plan, nil
}

// renamePlan computes the whole plan, unscoped. The caller holds rootMu.
func (svc *Service) renamePlan(ctx context.Context) (RenamePlan, error) {
	roots := make(map[string]*ent.RootFolder)
	plan := RenamePlan{Entries: []RenamePlanEntry{}}
	err := svc.store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			roots[row.ID] = row
		}
		if plan.SchemeId, err = svc.movie.RenameEntries(ctx, tx, &plan, nil); err != nil {
			return err
		}
		return svc.tv.RenameEntries(ctx, tx, &plan, nil)
	})
	if err != nil {
		return RenamePlan{}, err
	}
	slices.SortStableFunc(plan.Entries, func(a, b RenamePlanEntry) int {
		return cmp.Or(strings.Compare(a.CurrentPath, b.CurrentPath), cmp.Compare(a.MediaFileId, b.MediaFileId))
	})

	opened := make(map[string]*os.Root)
	defer func() {
		for _, root := range opened {
			_ = root.Close()
		}
	}()
	directories := make(map[string]renameDirectories)
	for index := range plan.Entries {
		entry := &plan.Entries[index]
		if entry.Status != Rename {
			continue
		}
		if renameCatalogCollision(*entry, plan.Entries) {
			BlockRename(entry, Collision)
			continue
		}
		rootID := entry.RootId
		root, ok := opened[rootID]
		if !ok {
			row := roots[rootID]
			if row == nil {
				return RenamePlan{}, problem(503, "source_unavailable", "A library root is unavailable.")
			}
			root, err = placement.OpenLibrary(row.Path)
			if err != nil || placement.VerifyMarker(root, row.Marker) != nil {
				if root != nil {
					_ = root.Close()
				}
				return RenamePlan{}, problem(503, "source_unavailable", "The library root "+rootID+" is unavailable.")
			}
			opened[rootID] = root
			directories[rootID] = make(renameDirectories)
		}
		collision, err := renameDiskCollision(ctx, root.FS(), directories[rootID], *entry)
		if err != nil {
			return RenamePlan{}, err
		}
		if collision {
			BlockRename(entry, Collision)
		}
	}
	return plan, nil
}

func SetProposed(entry *RenamePlanEntry, proposed string) {
	entry.ProposedPath = proposed
	switch proposed {
	case "":
		BlockRename(entry, EmptyPath)
	case entry.CurrentPath:
		entry.Status = Unchanged
	default:
		entry.Status = Rename
	}
}

// renameScope returns whether the caller may see an entry: movies in its
// library:read scope, TV files in a root of its TV library groups.
func ImportedNamingDownloads(catalog *ent.Client) *ent.DownloadQuery {
	return catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported), download.LibraryPathNEQ(""), download.SourcePathNEQ(""), downloadrow.NotTVDownload()).
		Order(ent.Desc(download.FieldID))
}

func NamingDownloadInputs(row *ent.Download) (string, string) {
	return filepath.Base(row.SourcePath), row.ReleaseTitle
}

func BlockRename(entry *RenamePlanEntry, reason RenamePlanEntryReason) {
	entry.Status, entry.Reason = Blocked, &reason
}

// renameCatalogCollision reports a proposed path that collides with another
// file's current or proposed path in the same root.
func renameCatalogCollision(entry RenamePlanEntry, entries []RenamePlanEntry) bool {
	for _, other := range entries {
		if entry.MediaFileId == other.MediaFileId || entry.RootId != other.RootId ||
			other.Reason != nil && *other.Reason == AdoptedReadOnly {
			continue
		}
		if conflictingNamingPaths(entry.ProposedPath, other.CurrentPath) ||
			other.ProposedPath != "" && conflictingNamingPaths(entry.ProposedPath, other.ProposedPath) {
			return true
		}
	}
	return false
}

func conflictingNamingPaths(left, right string) bool {
	// A file and directory cannot share the same key. Check ancestors too:
	// two desired paths cannot create differently spelled aliases of a folder.
	a, b := strings.Split(left, "/"), strings.Split(right, "/")
	for index := range min(len(a), len(b)) {
		if placement.LibraryPathKey(a[index]) != placement.LibraryPathKey(b[index]) {
			return false
		}
		if a[index] != b[index] {
			return true
		}
	}
	return true
}

func renameDiskCollision(ctx context.Context, tree fs.FS, directories renameDirectories, entry RenamePlanEntry) (bool, error) {
	parts := strings.Split(entry.ProposedPath, "/")
	parent := "."
	for index, part := range parts {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, cached := directories[parent]
		if !cached {
			listing, err := fs.ReadDir(tree, parent)
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			entries = make(map[string][]renameDirEntry, len(listing))
			for _, disk := range listing {
				key := placement.LibraryPathKey(disk.Name())
				entries[key] = append(entries[key], renameDirEntry{name: disk.Name(), mode: disk.Type()})
			}
			directories[parent] = entries
		}
		key := placement.LibraryPathKey(part)
		found := false
		for _, existing := range entries[key] {
			if index == len(parts)-1 {
				if !existing.mode.IsRegular() || filepath.ToSlash(filepath.Join(parent, existing.name)) != entry.CurrentPath {
					return true, nil
				}
			} else if existing.name != part || !existing.mode.IsDir() {
				return true, nil
			}
			found = true
		}
		if !found {
			return false, nil
		}
		parent = path.Join(parent, part)
	}
	return false, nil
}
