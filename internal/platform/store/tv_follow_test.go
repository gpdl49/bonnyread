package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestTVFollowMigration(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		engine := dialect.SQLite
		var db *sql.DB
		if config.IsPostgres() {
			engine = dialect.Postgres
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
			if !strings.HasSuffix(file.Name(), "_tv_follows.sql") {
				continue
			}
			if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
				t.Fatal(err)
			}
			if err := migrateCatalogDialect(ctx, db, engine, files[i-1].Version()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (300,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','Before','before','before')"); err != nil {
				t.Fatal(err)
			}
			before := dumpTestTable(t, db, "entities")
			if err := migrateCatalogDialect(ctx, db, engine, file.Version()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, dumpTestTable(t, db, "entities")) || len(dumpTestTable(t, db, "follows")) != 1 {
				t.Fatal("upgrade changed catalog data or backfilled a Follow")
			}
			return
		}
		t.Fatal("missing TV Follow migration")
	})
}
