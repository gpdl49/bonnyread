package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/backup"
)

// uncleanMarker exists in STATE_DIR while a SQLite node runs, and stays after
// a shutdown that did not complete (PLT-024, PLT-026).
const uncleanMarker = ".unclean-shutdown"

// checkUncleanShutdown runs quick_check when the previous process left its
// marker behind.
func (app *App) checkUncleanShutdown(ctx context.Context, stateDir string) error {
	if app.store.IsPostgres() || stateDir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(stateDir, uncleanMarker)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := backup.QuickCheck(ctx, app.store.State.DB); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Error("SQLite quick_check failed after an unclean shutdown", "error", err)
		app.integrityFailed = true
	}
	return nil
}

func (app *App) markRunning() error {
	// Without a state directory (some tests build the App directly) there is
	// nowhere to keep the marker; never write it to the working directory.
	if app.store.IsPostgres() || app.stateDir == "" {
		return nil
	}
	path := filepath.Join(app.stateDir, uncleanMarker)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	app.marker = path
	return nil
}

// markStopped removes the marker. After a failed quick_check it stays, so the
// next start checks again instead of forgetting the failure.
func (app *App) markStopped() {
	if app.marker == "" || app.integrityFailed {
		return
	}
	if err := os.Remove(app.marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("Could not remove the unclean-shutdown marker", "error", err)
	}
	app.marker = ""
}
