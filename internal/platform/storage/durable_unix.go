//go:build !windows

package storage

import (
	"fmt"
	"os"
	"path/filepath"
)

// SyncDir flushes a directory's entries, so a file created, linked or renamed
// in it survives a crash.
func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}

// Publish makes a closed, synced staging file visible as destination in the
// same directory without replacing an existing file (os.ErrExist), then makes
// the new entry durable. The staging name may remain; callers remove it.
func Publish(staging, destination string) error {
	if err := os.Link(staging, destination); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(destination))
}
