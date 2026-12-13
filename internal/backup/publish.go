package backup

import (
	"fmt"
	"os"
	"path/filepath"
)

const stagingPrefix = ".bonnyread-archive-"

// publishAtomic writes stagingPath to destination with a same-directory hard link.
// An existing destination is never replaced.
func publishAtomic(stagingPath, destination string) error {
	if err := os.Link(stagingPath, destination); err != nil {
		return fmt.Errorf("publish backup archive: %w", err)
	}
	parent, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return fmt.Errorf("open backup directory: %w", err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync backup directory: %w", err)
	}
	return nil
}
