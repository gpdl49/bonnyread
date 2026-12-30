package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestPcdPinMigrationPreservesPopulatedCatalog(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		engine := dialect.SQLite
		var db *sql.DB
		if config.IsPostgres() {
			engine = dialect.Postgres
			opened, closeDB, err := config.OpenPostgresDB(ctx)
			pcdCheck(t, err)
			defer closeDB()
			db = opened
		} else {
			opened, err := storage.Open(ctx, t.TempDir())
			pcdCheck(t, err)
			defer opened.Close()
			db = opened.DB
		}
		dir, err := catalogMigrationDir(engine)
		pcdCheck(t, err)
		files, err := dir.Files()
		pcdCheck(t, err)
		pins := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), "_pcd_pins.sql") })
		if pins <= 0 {
			t.Fatal("missing pin migration or predecessor")
		}
		pcdCheck(t, LintCatalogMigration(files[pins].Name(), files[pins].Bytes(), false))
		pcdCheck(t, migrateCatalogDialect(ctx, db, engine, files[pins-1].Version()))
		for _, statement := range []string{
			`INSERT INTO pcd_databases (id, created_at, updated_at, name, short_name, kind) VALUES (8, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'Fixture', 'fx', 'git')`,
			`INSERT INTO pcd_entities (id, created_at, updated_at, database_id, name, name_fold, kind, upstream_doc, revision) VALUES (9, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 8, 'HDR', 'hdr', 'custom_format', '{"name":"HDR"}', 3)`,
			`INSERT INTO pcd_patches (id, entity_id, layer, path, op, base, value, updated_at) VALUES (10, 9, 'local', 'name', 'set', '"HDR"', '"Personal HDR"', CURRENT_TIMESTAMP)`,
		} {
			_, err := db.ExecContext(ctx, statement)
			pcdCheck(t, err)
		}
		pcdCheck(t, migrateCatalogDialect(ctx, db, engine, ""))
		var count int
		err = db.QueryRowContext(ctx, `SELECT COUNT(*)
			FROM pcd_databases d JOIN pcd_entities e ON d.id = e.database_id JOIN pcd_patches p ON e.id = p.entity_id
			WHERE d.id = 8 AND d.pinned_commit IS NULL AND d.applied_ops IS NULL AND d.pin_revision = 1
				AND e.id = 9 AND e.revision = 3 AND e.upstream_doc = '{"name":"HDR"}'
				AND p.id = 10 AND p.base = '"HDR"' AND p.value = '"Personal HDR"'`).Scan(&count)
		pcdCheck(t, err)
		if count != 1 {
			t.Fatalf("preserved PCD rows = %d", count)
		}
	})
}

func pcdCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
