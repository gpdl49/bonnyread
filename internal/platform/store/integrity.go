package store

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// uncleanMarker exists in STATE_DIR while a SQLite node runs, and stays after
// a shutdown that did not complete (PLT-024, PLT-026).
const uncleanMarker = ".unclean-shutdown"

// Integrity owns the SQLite unclean-shutdown marker.
type Integrity struct {
	marker string
	failed bool
}

// NewIntegrity checks SQLite when the previous process left its marker behind.
// Pass a nil check on PostgreSQL, which does not use the marker.
func NewIntegrity(ctx context.Context, stateDir string, quickCheck func(context.Context) error) (*Integrity, error) {
	if quickCheck == nil {
		return nil, nil
	}
	integrity := &Integrity{}
	if stateDir == "" {
		return integrity, nil
	}
	if _, err := os.Stat(filepath.Join(stateDir, uncleanMarker)); errors.Is(err, fs.ErrNotExist) {
		return integrity, nil
	} else if err != nil {
		return nil, err
	}
	if err := quickCheck(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.Error("SQLite quick_check failed after an unclean shutdown", "error", err)
		integrity.failed = true
	}
	return integrity, nil
}

// MarkRunning writes the marker before the node starts.
func (i *Integrity) MarkRunning(stateDir string) error {
	// Without a state directory (some tests build the App directly) there is
	// nowhere to keep the marker; never write it to the working directory.
	if i == nil || stateDir == "" {
		return nil
	}
	path := filepath.Join(stateDir, uncleanMarker)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	i.marker = path
	return nil
}

// MarkStopped removes the marker. After a failed quick_check it stays, so the
// next start checks again instead of forgetting the failure.
func (i *Integrity) MarkStopped() {
	if i == nil || i.marker == "" || i.failed {
		return
	}
	if err := os.Remove(i.marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("Could not remove the unclean-shutdown marker", "error", err)
	}
	i.marker = ""
}

// Failed reports whether the startup integrity check failed.
func (i *Integrity) Failed() bool { return i != nil && i.failed }
