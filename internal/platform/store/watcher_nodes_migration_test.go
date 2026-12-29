package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestWatcherNodesMigrationUpgrade(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		t.Run(engine, func(t *testing.T) {
			ctx := t.Context()
			var db *sql.DB
			if engine == dialect.Postgres {
				config := PostgreSQL(storetest.PostgresDSN(t))
				var err error
				var closeDB func()
				db, closeDB, err = config.OpenPostgresDB(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer closeDB()
			} else {
				state, err := storage.Open(ctx, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer state.Close()
				db = state.DB
			}
			dir, err := catalogMigrationDir(engine)
			if err != nil {
				t.Fatal(err)
			}
			files, err := dir.Files()
			if err != nil {
				t.Fatal(err)
			}
			for i, file := range files {
				if strings.HasSuffix(file.Name(), "_watcher_nodes.sql") {
					checkWatcherNodesUpgrade(t, ctx, db, engine, files[i-1].Version())
					return
				}
			}
			t.Fatal("watcher node migration missing")
		})
	}
}

func checkWatcherNodesUpgrade(t *testing.T, ctx context.Context, db *sql.DB, engine, previous string) {
	t.Helper()
	if err := migrateCatalogDialect(ctx, db, engine, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE quality_profiles SET name = 'existing-profile'"); err != nil {
		t.Fatal(err)
	}
	if err := migrateCatalogDialect(ctx, db, engine, ""); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRowContext(ctx, "SELECT name FROM quality_profiles").Scan(&name); err != nil || name != "existing-profile" {
		t.Fatalf("existing profile after upgrade = %q, %v", name, err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO watcher_nodes (id, heartbeat_at_ms) VALUES ('fixture', 0)"); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteStartupWithNewerMigration(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir()
	node, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := catalogMigrationDir(dialect.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	addSyntheticMigration(t, dir, "20990101000000_next.sql", "ALTER TABLE quality_profiles ADD COLUMN rollout_probe text;")
	if err := migrateCatalogDir(ctx, node.State.DB, dialect.SQLite, "", dir); err != nil {
		t.Fatal(err)
	}
	if err := node.Close(); err != nil {
		t.Fatal(err)
	}
	node, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if n, err := node.Catalog.QualityProfile.Query().Count(ctx); err != nil || n != 1 {
		t.Fatalf("catalog count=%d, err=%v", n, err)
	}
	plan, err := migrationPlanFor(ctx, node.State.DB)
	if err != nil || plan.NeedsSnapshot {
		t.Fatalf("snapshot plan after compatible upgrade: %+v, %v", plan, err)
	}
}
