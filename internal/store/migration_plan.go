package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
)

// migrationPlan records whether startup must take a DEP-093 snapshot before applying schema changes.
type migrationPlan struct {
	NeedsSnapshot bool
	SnapshotLabel string
	AtlasPending  int
	RiverPending  int
}

func migrationPlanFor(ctx context.Context, db *sql.DB) (migrationPlan, error) {
	atlasFiles, err := pendingCatalogFiles(ctx, db)
	if err != nil {
		return migrationPlan{}, err
	}
	riverVersions, err := pendingRiverVersions(ctx, db)
	if err != nil {
		return migrationPlan{}, err
	}
	plan := migrationPlan{
		AtlasPending: len(atlasFiles),
		RiverPending: len(riverVersions),
	}
	if plan.AtlasPending == 0 && plan.RiverPending == 0 {
		return plan, nil
	}
	plan.NeedsSnapshot = true
	plan.SnapshotLabel = snapshotLabel(atlasFiles, riverVersions)
	return plan, nil
}

func snapshotLabel(atlasFiles []migrate.File, riverVersions []int) string {
	if len(atlasFiles) > 0 {
		return atlasFiles[0].Version()
	}
	return fmt.Sprintf("river-%05d", riverVersions[0])
}

func pendingCatalogFiles(ctx context.Context, db *sql.DB) ([]migrate.File, error) {
	dir, err := embeddedMigrationDir()
	if err != nil {
		return nil, err
	}
	driver, err := atlassqlite.Open(db)
	if err != nil {
		return nil, err
	}
	ledger := dbRevisionLedger{db: db}
	history, err := ledger.history(ctx)
	if err != nil {
		return nil, err
	}
	available, err := dir.Files()
	if err != nil {
		return nil, err
	}
	if err := checkRevisionHistory(available, history); err != nil {
		return nil, err
	}
	executor, err := migrate.NewExecutor(driver, dir, ledger)
	if err != nil {
		return nil, err
	}
	files, err := executor.Pending(ctx)
	if errors.Is(err, migrate.ErrNoPendingFiles) {
		return nil, nil
	}
	return files, err
}

func pendingRiverVersions(ctx context.Context, db *sql.DB) ([]int, error) {
	migrator, err := rivermigrate.New(riversqlite.New(db), nil)
	if err != nil {
		return nil, err
	}
	existing, err := migrator.ExistingVersions(ctx)
	if err != nil {
		return nil, err
	}
	applied := make(map[int]bool, len(existing))
	for _, migration := range existing {
		applied[migration.Version] = true
	}
	var pending []int
	for _, migration := range migrator.AllVersions() {
		if !applied[migration.Version] {
			pending = append(pending, migration.Version)
		}
	}
	return pending, nil
}

// dbRevisionLedger reads atlas revisions outside a migration transaction for Pending().
type dbRevisionLedger struct {
	db *sql.DB
}

func (ledger dbRevisionLedger) Ident() *migrate.TableIdent {
	return &migrate.TableIdent{Name: "bonnyread_atlas_revisions"}
}

func (ledger dbRevisionLedger) ReadRevisions(ctx context.Context) ([]*migrate.Revision, error) {
	history, err := ledger.history(ctx)
	return atlasRevisions(history), err
}

func (ledger dbRevisionLedger) history(ctx context.Context) ([]recordedRevision, error) {
	history, err := readRevisionHistory(ctx, ledger.db)
	if isNoSuchTable(err) {
		return nil, nil
	}
	return history, err
}

func (ledger dbRevisionLedger) ReadRevision(ctx context.Context, version string) (*migrate.Revision, error) {
	row := ledger.db.QueryRowContext(ctx, "SELECT revision FROM bonnyread_atlas_revisions WHERE version = ?", version)
	revision, err := readRevision(row)
	if isNoSuchTable(err) {
		return nil, migrate.ErrRevisionNotExist
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, migrate.ErrRevisionNotExist
	}
	return revision, err
}

func (ledger dbRevisionLedger) WriteRevision(context.Context, *migrate.Revision) error {
	return errors.New("dbRevisionLedger is read-only")
}

func (ledger dbRevisionLedger) DeleteRevision(context.Context, string) error {
	return errors.New("dbRevisionLedger is read-only")
}

func isNoSuchTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}
