package housekeeping

import (
	"context"
	"database/sql"
	"errors"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// scratchMinAge keeps scratch that may belong to an import or upload still in
// progress on this node; only entries older than this are removed.
const scratchMinAge = 24 * time.Hour

// ScratchCleanup removes stale node-local scratch under the state directory
// (PLT-108). Upload spools still referenced by pending backup jobs are kept.
func ScratchCleanup(ctx context.Context, stateDir string, db *sql.DB, backupKind string, now time.Time) (Result, error) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return Result{}, err
	}
	var deleted int
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(stateDir, name)
		if !strings.HasPrefix(name, ".logical-import-") && !strings.HasPrefix(name, ".backup-upload-") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Result{}, err
		}
		if now.Sub(info.ModTime()) < scratchMinAge {
			continue
		}
		switch {
		case strings.HasPrefix(name, ".logical-import-"):
			if err := os.RemoveAll(path); err != nil {
				return Result{}, err
			}
			deleted++
		case strings.HasPrefix(name, ".backup-upload-"):
			var queued bool
			query := `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=? AND json_extract(args,'$.upload')=?
				AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			if store.IsPostgresDB(db) {
				query = `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=$1 AND args->>'upload'=$2
					AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			}
			if err := db.QueryRowContext(ctx, query, backupKind, name).Scan(&queued); err != nil {
				return Result{}, err
			}
			if !queued {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return Result{}, err
				}
				deleted++
			}
		}
	}
	return Result{Deleted: deleted}, nil
}
