package housekeeping

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"os"
	"path/filepath"
	"time"
)

const vacuumMarker = ".housekeeping-sqlite-vacuum"

// SQLiteMaintenance runs PRAGMA optimize and wal_checkpoint(TRUNCATE) daily, and
// VACUUM weekly when the free-page ratio exceeds 20% (PLT-108).
func SQLiteMaintenance(ctx context.Context, db *sql.DB, stateDir string, now time.Time) (Result, error) {
	if store.IsPostgresDB(db) {
		// PostgreSQL autovacuum handles maintenance (PLT-108).
		return Result{}, nil
	}
	if _, err := db.ExecContext(ctx, "PRAGMA optimize"); err != nil {
		return Result{}, fmt.Errorf("pragma optimize: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return Result{}, fmt.Errorf("wal checkpoint: %w", err)
	}
	var free, total int64
	if err := db.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free); err != nil {
		return Result{}, err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&total); err != nil {
		return Result{}, err
	}
	if total == 0 || float64(free)/float64(total) <= 0.2 {
		return Result{}, nil
	}
	marker := filepath.Join(stateDir, vacuumMarker)
	if last, err := readVacuumMarker(marker); err != nil {
		return Result{}, err
	} else if now.Sub(last) < 7*24*time.Hour {
		return Result{}, nil
	}
	if _, err := db.ExecContext(ctx, "VACUUM"); err != nil {
		return Result{}, fmt.Errorf("vacuum: %w", err)
	}
	if err := os.WriteFile(marker, []byte(now.UTC().Format(time.RFC3339)), 0600); err != nil {
		return Result{}, err
	}
	return Result{Deleted: 1}, nil
}

func readVacuumMarker(path string) (time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	when, err := time.Parse(time.RFC3339, string(data))
	if err != nil {
		return time.Time{}, nil
	}
	return when, nil
}
