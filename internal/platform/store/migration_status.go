package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// PendingMigrations reports why a BONNYREAD_MIGRATE=off node cannot open the database
// yet (DEP-092): a non-empty reason while migrations this binary needs are
// missing. It never migrates. On SQLite it briefly takes the state-directory
// writer lock. An error means the schema cannot be checked or is unusable by
// this binary (DEP-091).
func (config DatabaseConfig) PendingMigrations(ctx context.Context, stateDir string) (string, error) {
	if !config.IsPostgres() {
		state, err := storage.Open(ctx, stateDir)
		if errors.Is(err, storage.ErrWriterActive) {
			// `bonnyread migrate up` may be migrating right now.
			return "another process holds the SQLite writer lock", nil
		}
		if err != nil {
			return "", err
		}
		defer state.Close()
		return sqlitePending(ctx, state.DB)
	}
	pool, db, err := config.openPostgres(ctx)
	if err != nil {
		return "", err
	}
	defer pool.Close()
	defer db.Close()
	return postgresPending(ctx, db)
}

func sqlitePending(ctx context.Context, db *sql.DB) (string, error) {
	plan, err := migrationPlanFor(ctx, db)
	if err != nil {
		return "", err
	}
	return pendingReason(plan.AtlasPending, plan.RiverPending), nil
}

func postgresPending(ctx context.Context, db *sql.DB) (string, error) {
	dir, err := catalogMigrationDir(dialect.Postgres)
	if err != nil {
		return "", err
	}
	files, err := dir.Files()
	if err != nil {
		return "", err
	}
	history, err := readRevisionHistory(ctx, db)
	if err != nil && !strings.Contains(err.Error(), "does not exist") {
		return "", fmt.Errorf("read PostgreSQL migration history: %w", err)
	}
	if err := checkRevisionHistory(files, history); err != nil {
		return "", err
	}
	catalog := 0
	for _, file := range files {
		if !slices.ContainsFunc(history, func(applied recordedRevision) bool {
			return applied.Version == file.Version() && applied.Applied == applied.Total && applied.Error == ""
		}) {
			catalog++
		}
	}
	migrator, err := rivermigrate.New(riverdatabasesql.New(db), nil)
	if err != nil {
		return "", err
	}
	existing, err := migrator.ExistingVersions(ctx)
	if err != nil {
		return "", fmt.Errorf("read River migration history: %w", err)
	}
	applied := map[int]bool{}
	for _, migration := range existing {
		applied[migration.Version] = true
	}
	river := 0
	for _, migration := range migrator.AllVersions() {
		if !applied[migration.Version] {
			river++
		}
	}
	return pendingReason(catalog, river), nil
}

func pendingReason(catalog, river int) string {
	if catalog == 0 && river == 0 {
		return ""
	}
	return fmt.Sprintf("%d catalog and %d River migrations are pending; run `bonnyread migrate up` (the Helm hook does)", catalog, river)
}

// IsMigrationsPending reports ErrMigrationsPending.
func IsMigrationsPending(err error) bool { return errors.Is(err, ErrMigrationsPending) }
