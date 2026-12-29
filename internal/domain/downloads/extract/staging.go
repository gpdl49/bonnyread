package extract

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// StagingDirName is the staging root's name inside the directory it serves.
// It is a hidden entry, so library scans skip it.
const StagingDirName = ".bonnyread-staging"

// Staging is a bonnyread-owned staging root (DLD-069). Each download owns
// <Root>/<id> and, while an attempt runs, <Root>/<id>.partial.
type Staging struct{ Root string }

// Dir is the download's final staging directory.
func (s Staging) Dir(id string) string { return filepath.Join(s.Root, id) }

// Partial is the download's in-progress directory.
func (s Staging) Partial(id string) string { return filepath.Join(s.Root, id+".partial") }

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id && filepath.IsLocal(id)
}

// Prepare deletes any previous output for the download and creates an empty
// partial directory (DLD-070).
func (s Staging) Prepare(id string) (string, error) {
	if !validID(id) {
		return "", fmt.Errorf("invalid staging id %q", id)
	}
	if err := os.MkdirAll(s.Root, 0o750); err != nil {
		return "", err
	}
	if err := s.Remove(id); err != nil {
		return "", err
	}
	partial := s.Partial(id)
	return partial, os.Mkdir(partial, 0o750)
}

// Commit renames the partial directory to the final one.
func (s Staging) Commit(id string) (string, error) {
	dir := s.Dir(id)
	return dir, os.Rename(s.Partial(id), dir)
}

// Remove deletes the download's staging and partial directories.
func (s Staging) Remove(id string) error {
	if !validID(id) {
		return fmt.Errorf("invalid staging id %q", id)
	}
	return errors.Join(os.RemoveAll(s.Dir(id)), os.RemoveAll(s.Partial(id)))
}

// Exists reports whether the download has a committed staging directory.
func (s Staging) Exists(id string) bool {
	if !validID(id) {
		return false
	}
	info, err := os.Lstat(s.Dir(id))
	return err == nil && info.IsDir()
}

// Entries lists the download ids with a staging or partial directory, for
// housekeeping.
func (s Staging) Entries() ([]string, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if ext := filepath.Ext(name); ext == ".partial" {
			name = name[:len(name)-len(ext)]
		}
		if validID(name) && !seen[name] {
			seen[name] = true
			ids = append(ids, name)
		}
	}
	return ids, nil
}
