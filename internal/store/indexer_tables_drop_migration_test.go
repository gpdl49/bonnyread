package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/storage"
)

const indexerTablesDropMigration = "_drop_indexer_schedules_usages.sql"

// The drop needs the pre-release D25 exception and must be refused after
// the first release.
func TestIndexerTablesDropIsPrereleaseException(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), indexerTablesDropMigration) })
		if at < 0 {
			t.Fatalf("%s: missing the indexer tables drop", engine)
		}
		file := files[at]
		if err := LintCatalogMigration(file.Name(), file.Bytes(), true); err != nil {
			t.Errorf("%s: %v", engine, err)
		}
		if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err == nil {
			t.Errorf("%s: accepted after the first release", engine)
		}
	}
}

// TestIndexerTablesDropUpgrade upgrades a populated catalog from the schema
// before the drop: the legacy RSS schedule and usage rows go with their
// tables, and the indexer survives (D25).
func TestIndexerTablesDropUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state, engine := t.Context(), t.TempDir(), dialect.SQLite
		postgres := config.IsPostgres()
		if postgres {
			engine = dialect.Postgres
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), indexerTablesDropMigration) })
		if at < 1 {
			t.Fatal("missing the indexer tables drop or its predecessors")
		}
		var db *sql.DB
		var closeOld func() error
		if postgres {
			pool, pg, err := openPostgres(ctx, config.dsn)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = pg, func() error { err := pg.Close(); pool.Close(); return err }
		} else {
			lite, err := storage.Open(ctx, state)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = lite.DB, lite.Close
		}
		if err := migrateCatalogDialect(ctx, db, engine, files[at-1].Version()); err != nil {
			_ = closeOld()
			t.Fatal(err)
		}
		if err := migrateTestRiver(ctx, db, postgres); err != nil {
			_ = closeOld()
			t.Fatal(err)
		}
		for _, statement := range []string{
			`INSERT INTO indexers (id, name, driver, base_url, enable_rss, movie_categories, tags, search_parameters, limits)
				VALUES ('idx', 'Synthetic', 'newznab', 'https://indexer.invalid', true, '[2000]', '[]', '{}', '{}')`,
			`INSERT INTO indexer_schedules (next_at, indexer_id) VALUES (?, 'idx')`,
			`INSERT INTO indexer_usages (kind, window_seconds, bucket, used, non_rss_used, indexer_id) VALUES ('query', 3600, 7, 3, 1, 'idx')`,
		} {
			var args []any
			if strings.Contains(statement, "?") {
				args = append(args, time.Now().UTC())
			}
			if _, err := db.ExecContext(ctx, Bind(postgres, statement), args...); err != nil {
				_ = closeOld()
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := closeOld(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		if got := upgraded.Catalog.Indexer.GetX(ctx, "idx"); !got.EnableRss {
			t.Fatalf("indexer after upgrade = %+v", got)
		}
		for _, table := range []string{"indexer_schedules", "indexer_usages"} {
			query := "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?"
			if postgres {
				query = "SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = $1"
			}
			var n int
			if err := upgraded.State.DB.QueryRowContext(ctx, query, table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("%s still exists after the upgrade", table)
			}
		}
	})
}
