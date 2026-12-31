package placement

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

func RenameFolderKey(root *os.Root, name string) (string, error) {
	dir, err := openDirectory(root, filepath.FromSlash(name), false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	handle, err := dir.Open(".")
	if err != nil {
		return "", err
	}
	defer handle.Close()
	return handleFileKey(handle)
}

// RestyleFolder changes the spelling of a directory through a journal-owned
// temporary name. A replay can find the directory at any of the three names.
func RestyleFolder(root *os.Root, from, to, id, key string) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	parent := filepath.Dir(from)
	if !safeRelative(from) || !safeRelative(to) || from == to || parent != filepath.Dir(to) ||
		LibraryPathKey(from) != LibraryPathKey(to) || key == "" || !effectID(id) {
		return ErrConflict
	}
	dir, err := openDirectory(root, parent, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	from, to = filepath.Base(from), filepath.Base(to)
	stage := folderRenameStage(id)
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	var current string
	destKey := LibraryPathKey(to)
	for _, entry := range entries {
		name := entry.Name()
		if name != stage && LibraryPathKey(name) != destKey {
			continue
		}
		if current != "" || name != from && name != to && name != stage || !entry.IsDir() {
			return ErrConflict
		}
		got, err := RenameFolderKey(dir, name)
		if err != nil {
			return err
		}
		if got != key {
			return ErrConflict
		}
		current = name
	}
	switch current {
	case to:
		return nil
	case "":
		return ErrConflict
	case from:
		if err := renameDirectoryNoReplace(dir, from, stage); err != nil {
			return err
		}
		if err := syncDirectory(dir); err != nil {
			return err
		}
	}
	if err := renameDirectoryNoReplace(dir, stage, to); err != nil {
		return err
	}
	return syncDirectory(dir)
}

// VerifyFolderContents requires that all entries other than directories are
// listed in the immutable move plan, including untracked and hidden files.
func VerifyFolderContents(root *os.Root, folder string, paths []string) error {
	known := make(map[string]bool, len(paths))
	knownDirs := map[string]bool{folder: true}
	for _, name := range paths {
		known[name] = true
		for dir := path.Dir(name); dir != "." && !knownDirs[dir]; dir = path.Dir(dir) {
			knownDirs[dir] = true
		}
	}
	return fs.WalkDir(root.FS(), folder, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && !knownDirs[name] || !entry.IsDir() && (!known[name] || !entry.Type().IsRegular()) {
			return errors.Join(ErrConflict, fs.ErrExist)
		}
		return nil
	})
}

// ExactLibraryEntry distinguishes spellings even on case-insensitive volumes.
func ExactLibraryEntry(root *os.Root, name string) (bool, error) {
	return hasExactRenameEntry(root, filepath.FromSlash(name))
}

func folderRenameStage(id string) string { return ".bonnyread-import-" + id + ".folder" }

// FolderRenameAtStage reports whether a journal's temporary directory name exists.
func FolderRenameAtStage(root *os.Root, folder, id string) (bool, error) {
	if !effectID(id) {
		return false, ErrConflict
	}
	return ExactLibraryEntry(root, path.Join(path.Dir(folder), folderRenameStage(id)))
}
