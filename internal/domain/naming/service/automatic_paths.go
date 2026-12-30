package service

import (
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type namingPrefix struct {
	paths int
	files int
}

// namingPaths indexes both folded and exact prefixes. A shared folder may
// have many children, but its spelling must agree for every path using it.
type namingPaths struct {
	folded map[string]namingPrefix
	exact  map[string]int
}

func newNamingPaths() namingPaths {
	return namingPaths{folded: make(map[string]namingPrefix), exact: make(map[string]int)}
}

func (paths namingPaths) change(name string, delta int) {
	for offset := range namingPrefixes(name) {
		raw := name[:offset]
		key := placement.LibraryPathKey(raw)
		prefix := paths.folded[key]
		prefix.paths += delta
		if offset == len(name) {
			prefix.files += delta
		}
		if prefix.paths == 0 {
			delete(paths.folded, key)
		} else {
			paths.folded[key] = prefix
		}
		if count := paths.exact[raw] + delta; count == 0 {
			delete(paths.exact, raw)
		} else {
			paths.exact[raw] = count
		}
	}
}

func namingPrefixes(name string) func(yield func(int) bool) {
	return func(yield func(int) bool) {
		offset := 0
		for {
			next := strings.IndexByte(name[offset:], '/')
			if next == -1 {
				yield(len(name))
				return
			}
			offset += next
			if !yield(offset) {
				return
			}
			offset++
		}
	}
}

func (paths namingPaths) conflicts(name string) bool {
	for offset := range namingPrefixes(name) {
		raw := name[:offset]
		prefix := paths.folded[placement.LibraryPathKey(raw)]
		if prefix.paths == 0 {
			return false
		}
		if offset == len(name) || prefix.files != 0 || prefix.paths != paths.exact[raw] {
			return true
		}
	}
	return false
}

type namedFiles struct {
	paths namingPaths
	byID  map[int64]string
}

func newNamedFiles() namedFiles {
	return namedFiles{paths: newNamingPaths(), byID: make(map[int64]string)}
}

func (files namedFiles) set(id int64, name string) {
	if prior, ok := files.byID[id]; ok {
		files.paths.change(prior, -1)
	}
	if name == "" {
		delete(files.byID, id)
	} else {
		files.paths.change(name, 1)
		files.byID[id] = name
	}
}

func (files namedFiles) hide(id int64) func() {
	name, ok := files.byID[id]
	if !ok {
		return func() {}
	}
	files.paths.change(name, -1)
	return func() { files.paths.change(name, 1) }
}

func (files namedFiles) conflicts(name string, except int64) bool {
	restore := files.hide(except)
	defer restore()
	return files.paths.conflicts(name)
}

type automaticRoot struct {
	root                 *os.Root
	files, extras, wants namedFiles
	dirs                 renameDirectories
	slots                namedFiles
}

func (svc *Service) loadAutomaticRoot(ctx context.Context, rootID string, plan RenamePlan) (*automaticRoot, error) {
	root := svc.openRenameRoot(ctx, rootID)
	if root == nil {
		return nil, unavailableRenameRoot(rootID)
	}
	loaded, err := svc.indexAutomaticRoot(ctx, root, rootID, plan)
	if err != nil {
		_ = root.Close()
	}
	return loaded, err
}

func (svc *Service) indexAutomaticRoot(ctx context.Context, root *os.Root, rootID string, plan RenamePlan) (*automaticRoot, error) {
	result := &automaticRoot{root: root, files: newNamedFiles(), extras: newNamedFiles(), wants: newNamedFiles(), dirs: make(renameDirectories)}
	catalog := svc.store.Catalog
	files, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID)).
		Select(catalogfile.FieldID, catalogfile.FieldPath).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		result.files.set(file.ID, file.Path)
	}
	extras, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.HasFileWith(catalogfile.RootFolderIDEQ(rootID))).
		Select(catalogfileextra.FieldID, catalogfileextra.FieldPath).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, extra := range extras {
		result.extras.set(extra.ID, extra.Path)
	}
	for _, entry := range plan.Entries {
		if entry.RootId == rootID && entry.Status == Rename {
			result.wants.set(int64(entry.MediaFileId), entry.ProposedPath)
		}
	}
	return result, nil
}

func (svc *Service) automaticFolderCollision(ctx context.Context, root *automaticRoot, group renameGroup) (bool, error) {
	if root.slots.byID == nil {
		slots, err := svc.store.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(group.root),
			titleslot.PathNEQ(".")).Select(titleslot.FieldID, titleslot.FieldPath).All(ctx)
		if err != nil {
			return false, err
		}
		root.slots = newNamedFiles()
		for _, slot := range slots {
			root.slots.set(slot.ID, slot.Path)
		}
	}
	return root.slots.conflicts(group.folder.To, group.folder.SlotID), nil
}

func (root *automaticRoot) applyMoves(plan importing.ImportOpPlan, committed bool) {
	if committed && plan.RenameSlotID != 0 {
		root.slots.set(plan.RenameSlotID, plan.RenameFolderTo)
	}
	sameDirectories := committed && plan.RenameFolderFrom == ""
	for _, move := range plan.Moves {
		if path.Dir(move.From) != path.Dir(move.To) {
			sameDirectories = false
		}
		if committed {
			if move.ExtraID == 0 {
				root.files.set(move.FileID, move.To)
			} else {
				root.extras.set(move.ExtraID, move.To)
			}
		}
	}
	if plan.RenameFolderKey != "" {
		old := placement.LibraryPathKey(plan.RenameFolderFrom)
		for dir := range root.dirs {
			key := placement.LibraryPathKey(dir)
			if key == old || strings.HasPrefix(key, old+"/") {
				delete(root.dirs, dir)
			}
		}
	}
	for _, move := range plan.Moves {
		if sameDirectories {
			root.dirs.moveFile(move.From, move.To)
			continue
		}
		root.dirs.invalidate(move.From)
		root.dirs.invalidate(move.To)
	}
}

type renameDirEntry struct {
	name string
	mode fs.FileMode
}

type renameDirectories map[string]map[string][]renameDirEntry

func (dirs renameDirectories) moveFile(from, to string) {
	dir := dirs[path.Dir(from)]
	if dir == nil {
		return
	}
	oldName, newName := path.Base(from), path.Base(to)
	oldKey, newKey := placement.LibraryPathKey(oldName), placement.LibraryPathKey(newName)
	dir[oldKey] = slices.DeleteFunc(dir[oldKey], func(entry renameDirEntry) bool { return entry.name == oldName })
	dir[newKey] = append(dir[newKey], renameDirEntry{name: newName})
}

func (dirs renameDirectories) invalidate(file string) {
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		delete(dirs, dir)
		if dir == "." || dir == "/" {
			return
		}
	}
}
