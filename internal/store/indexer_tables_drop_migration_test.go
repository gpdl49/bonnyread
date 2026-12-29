package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

const (
	indexerTablesDropMigration   = "_drop_indexer_schedules_usages.sql"
	indexerNextSlotDropMigration = "_drop_indexer_next_slot.sql"
)

// The drops need the pre-release D25 exception and must be refused after
// the first release.
func TestIndexerTablesDropIsPrereleaseException(t *testing.T) {
	for _, suffix := range []string{indexerTablesDropMigration, indexerNextSlotDropMigration} {
		for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
			dir, err := catalogMigrationDir(engine)
			if err != nil {
				t.Fatal(err)
			}
			files, err := dir.Files()
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), suffix) })
			if at < 0 {
				t.Fatalf("%s: missing %s", engine, suffix)
			}
			file := files[at]
			if err := LintCatalogMigration(file.Name(), file.Bytes(), true); err != nil {
				t.Errorf("%s: %v", engine, err)
			}
			if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err == nil {
				t.Errorf("%s %s: accepted after the first release", engine, suffix)
			}
		}
	}
}

// upgradeAcross migrates a catalog to the version before the migration named
// by suffix, runs seed on it and opens it as the current build does.
func upgradeAcross(t *testing.T, config DatabaseConfig, suffix string, seed func(exec func(string, ...any))) *Store {
	t.Helper()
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
	at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), suffix) })
	if at < 1 {
		t.Fatalf("missing %s or its predecessors", suffix)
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
	seed(func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, Bind(postgres, statement), args...); err != nil {
			_ = closeOld()
			t.Fatalf("%s: %v", statement, err)
		}
	})
	if err := closeOld(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	return upgraded
}

const seedIndexer = `INSERT INTO indexers (id, name, driver, base_url, enable_rss, movie_categories, tags, search_parameters, limits)
	VALUES ('idx', 'Synthetic', 'newznab', 'https://indexer.invalid', true, '[2000]', '[]', '{}', '{}')`

// TestIndexerTablesDropUpgrade upgrades a populated catalog from the schema
// before the drop: the legacy RSS schedule and usage rows go with their
// tables, and the indexer survives (D25).
func TestIndexerTablesDropUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		upgraded := upgradeAcross(t, config, indexerTablesDropMigration, func(exec func(string, ...any)) {
			exec(seedIndexer)
			exec(`INSERT INTO indexer_schedules (next_at, indexer_id) VALUES (?, 'idx')`, time.Now().UTC())
			exec(`INSERT INTO indexer_usages (kind, window_seconds, bucket, used, non_rss_used, indexer_id) VALUES ('query', 3600, 7, 3, 1, 'idx')`)
		})
		if got := upgraded.Catalog.Indexer.GetX(ctx, "idx"); !got.EnableRss {
			t.Fatalf("indexer after upgrade = %+v", got)
		}
		for _, table := range []string{"indexer_schedules", "indexer_usages"} {
			query := "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?"
			if config.IsPostgres() {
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

// TestIndexerNextSlotDropUpgrade upgrades a populated indexer state across
// the next_slot_ms drop: the other columns keep their values (D25).
func TestIndexerNextSlotDropUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		upgraded := upgradeAcross(t, config, indexerNextSlotDropMigration, func(exec func(string, ...any)) {
			exec(seedIndexer)
			exec(`INSERT INTO indexer_states (indexer_id, next_slot_ms, cooldown_ms, rss_guid, rss_gap, facets)
				VALUES ('idx', 1767225600000, 1767229200000, 'guid-Ünicode', true, '{"irc":{"state":"ok"}}')`)
		})
		state := upgraded.Catalog.IndexerState.Query().OnlyX(ctx)
		if state.IndexerID != "idx" || state.CooldownMs != 1767229200000 || state.RssGUID != "guid-Ünicode" ||
			!state.RssGap || state.Facets["irc"].State != "ok" {
			t.Fatalf("indexer state after upgrade = %+v", state)
		}
	})
}
