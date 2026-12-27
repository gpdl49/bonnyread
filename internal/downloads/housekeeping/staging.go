package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CleanStaging deletes the staging directories under root of Downloads in a
// terminal phase, or without a Download row, once nothing in them changed for
// DefaultStagingAge (DLD-108). A staging directory is named by its Download
// id, with ".partial" while an attempt runs (extract.Staging); anything else
// is left alone. live reports whether a Download still
// needs its directory; an error from it keeps the directory.
//
// Nothing calls it yet: the app does not run extraction, so it has no staging
// root.
func CleanStaging(ctx context.Context, root string, libraries []string, live func(context.Context, string) (bool, error), now time.Time) (int, error) {
	root, err := safeDirectory(root, libraries)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	deleted := 0
	var failures []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return deleted, errors.Join(append(failures, err)...)
		}
		name := strings.TrimSuffix(entry.Name(), ".partial")
		id, err := uuid.Parse(name)
		if err != nil || id.String() != name || !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name())
		_, newest, err := measure(path)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if now.Sub(newest) < DefaultStagingAge {
			continue
		}
		needed, err := live(ctx, name)
		if err != nil {
			failures = append(failures, fmt.Errorf("staging %q: %w", path, err))
			continue
		}
		if needed {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			failures = append(failures, err)
			continue
		}
		deleted++
	}
	return deleted, errors.Join(failures...)
}
