package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// olderSchema precedes the evaluation gates (movies.runtime_minutes), autograb
// tables and the library scan rebuild of media_files (state DEFAULT 'present').
const olderSchema = "20261216024346"

// olderCatalogFixture migrates a fresh SQLite catalog only up to olderSchema
// and seeds it with synthetic rows, including an egress proxy credential.
func olderCatalogFixture(t *testing.T) (*sql.DB, backup.Meta) {
	t.Helper()
	ctx := context.Background()
	state, err := store.OpenCatalogAt(ctx, t.TempDir(), olderSchema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	seedSyntheticCatalog(t, state.DB)
	if _, err := state.DB.ExecContext(ctx, `INSERT INTO egress_proxies(id,name,kind,url,username,password) VALUES('px','Synthetic proxy','http','http://proxy.invalid:3128','user',?)`, syntheticSecret+"-proxy"); err != nil {
		t.Fatal(err)
	}
	if _, err := state.DB.ExecContext(ctx, `UPDATE indexers SET proxy_id='px' WHERE id='idx'`); err != nil {
		t.Fatal(err)
	}
	// naming_assignments exists at olderSchema and a later migration drops it (D25).
	for _, statement := range []string{
		`INSERT INTO naming_schemes (id, kind, name, templates, options, created_at, updated_at)
		    VALUES ('ns_older', 'movie', 'Older', '{"containerFolder":"Older","file":"{Movie Title}"}',
		    '{"rename":true,"colonMode":"smart","illegalMode":"replace"}', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO naming_assignments (scope, scope_ref, scheme_id, updated_at) VALUES ('root_folder', 'library', 'ns_older', CURRENT_TIMESTAMP)`,
	} {
		if _, err := state.DB.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	version, err := backup.CurrentSchemaVersion(ctx, state.DB)
	if err != nil || version != olderSchema {
		t.Fatalf("fixture schema = %q (%v), want %s", version, err, olderSchema)
	}
	return state.DB, backup.Meta{AppVersion: "older-test", Node: "test", SchemaVersion: version, CreatedAt: time.Now().UTC()}
}

// exportAtOlderSchema writes the catalog with ExportLogical as a binary built
// at db's schema would: only the ent tables and columns that schema has.
func exportAtOlderSchema(t *testing.T, db *sql.DB, meta backup.Meta, sanitised bool) string {
	t.Helper()
	ctx := context.Background()
	present := map[string]map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT m.name, p.name FROM sqlite_schema m JOIN pragma_table_info(m.name) p WHERE m.type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		if present[table] == nil {
			present[table] = map[string]bool{}
		}
		present[table][column] = true
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var legacyMovies []*schema.Table
	for _, name := range []string{"movies", "media_files", "extra_files"} {
		if present[name] != nil {
			legacyMovies = append(legacyMovies, declaredTable(t, db, name))
		}
	}
	reset := backup.SetLogicalTablesHook(func(tables []*schema.Table) []*schema.Table {
		var older []*schema.Table
		for _, table := range tables {
			columns, ok := present[table.Name]
			if !ok {
				continue
			}
			copied := &schema.Table{Name: table.Name, PrimaryKey: table.PrimaryKey}
			for _, column := range table.Columns {
				switch {
				case columns[column.Name]:
					copied.Columns = append(copied.Columns, column)
				case column.Name == "item_id" && columns["movie_id"] && !columns["item_id"]:
					// Before movie_item_ids the column was movie_id.
					renamed := *column
					renamed.Name = "movie_id"
					copied.Columns = append(copied.Columns, &renamed)
				}
			}
			// The older binary still exported the Download's item column,
			// which drop_download_item removed from the current schema.
			if table.Name == "downloads" {
				for _, name := range []string{"item_id", "movie_id"} {
					if columns[name] {
						copied.Columns = append(copied.Columns, &schema.Column{Name: name, Type: field.TypeInt64})
					}
				}
			}
			// Export orders a self-referencing table by its parent column.
			for _, fk := range table.ForeignKeys {
				if fk.RefTable == table && columns[fk.Columns[0].Name] {
					copied.ForeignKeys = append(copied.ForeignKeys, &schema.ForeignKey{Symbol: fk.Symbol, Columns: fk.Columns, RefTable: copied, RefColumns: fk.RefColumns})
				}
			}
			older = append(older, copied)
		}
		// An older binary also exported tables that the current ent schema no
		// longer defines.
		older = append(legacyMovies, older...)
		if present["naming_assignments"] != nil {
			columns := []*schema.Column{
				{Name: "id", Type: field.TypeInt}, {Name: "scope", Type: field.TypeEnum}, {Name: "scope_ref", Type: field.TypeString},
				{Name: "scheme_id", Type: field.TypeString}, {Name: "updated_at", Type: field.TypeTime},
			}
			older = append(older, &schema.Table{Name: "naming_assignments", Columns: columns, PrimaryKey: columns[:1]})
		}
		return older
	})
	defer reset()
	path := filepath.Join(t.TempDir(), backup.LogicalFilename(meta.CreatedAt, sanitised, false))
	counts, err := backup.ExportLogical(ctx, db, path, backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite, Sanitised: sanitised})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := counts["library_scans"]; ok || counts["movies"] != 1 || counts["egress_proxies"] != 1 || counts["naming_assignments"] != 1 {
		t.Fatalf("older export wrote the current schema or lost rows: %v", counts)
	}
	return path
}

// declaredTable describes a table from the columns the database declares, with
// its primary key id first.
func declaredTable(t *testing.T, db *sql.DB, name string) *schema.Table {
	t.Helper()
	types := map[string]field.Type{"integer": field.TypeInt64, "text": field.TypeString, "json": field.TypeJSON,
		"datetime": field.TypeTime, "bool": field.TypeBool}
	rows, err := db.QueryContext(t.Context(), "SELECT name, type FROM pragma_table_info(?) ORDER BY pk DESC, cid", name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	table := &schema.Table{Name: name}
	for rows.Next() {
		var column, kind string
		if err := rows.Scan(&column, &kind); err != nil {
			t.Fatal(err)
		}
		typ, ok := types[strings.ToLower(kind)]
		if !ok {
			t.Fatalf("%s.%s has unexpected type %q", name, column, kind)
		}
		table.Columns = append(table.Columns, &schema.Column{Name: column, Type: typ})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	table.PrimaryKey = table.Columns[:1]
	return table
}

func openArchive(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

// applyStagedImport swaps the staged catalog in and opens it at the current schema.
func applyStagedImport(t *testing.T, stateDir string) *store.Store {
	t.Helper()
	ctx := context.Background()
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".logical-") {
			t.Fatalf("scratch catalog %s was not removed", entry.Name())
		}
	}
	if _, err := backup.ApplyPendingRestore(ctx, stateDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	catalog, err := store.Open(ctx, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	return catalog
}

func failingScratch(t *testing.T) func(context.Context, string) (*backup.LogicalScratch, error) {
	return func(context.Context, string) (*backup.LogicalScratch, error) {
		t.Error("import opened an older-schema scratch catalog")
		return nil, errors.New("unexpected scratch catalog")
	}
}

func TestLogicalImportFromOlderSchema(t *testing.T) {
	ctx := context.Background()
	db, meta := olderCatalogFixture(t)
	path := exportAtOlderSchema(t, db, meta, false)
	if member := readLogicalMember(t, openArchive(t, path)); bytes.Contains(member, []byte(`"mtime_ns"`)) {
		t.Fatal("older export contains a media_files column from a later migration")
	}
	stateDir := t.TempDir()
	manifest, counts, err := store.StageLogicalImport(ctx, stateDir, openArchive(t, path), backup.LogicalOptions{Meta: backup.Meta{AppVersion: "test", Node: "test"}}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if manifest.SchemaVersion != olderSchema || manifest.Sanitised || counts["catalog_files"] != 1 || counts["egress_proxies"] != 1 {
		t.Fatalf("manifest %+v, counts %v", manifest, counts)
	}
	if count, ok := counts["library_scans"]; !ok || count != 0 {
		t.Fatalf("upgraded import did not cover the current catalog: %v", counts)
	}
	catalog := applyStagedImport(t, stateDir)
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	if version, err := backup.CurrentSchemaVersion(ctx, catalog.State.DB); err != nil || version != versions[len(versions)-1] {
		t.Fatalf("imported schema = %q (%v)", version, err)
	}
	var (
		title, fileState, key, proxyID, password string
		runtime                                  *int64
		mtime                                    int64
		hash                                     *string
	)
	checks := []struct {
		query string
		dest  []any
	}{
		{"SELECT title, runtime_min FROM items WHERE kind='movie'", []any{&title, &runtime}},
		{"SELECT state, mtime_ns FROM catalog_files WHERE root_folder_id='library' AND path='Lanterns.mkv'", []any{&fileState, &mtime}},
		{"SELECT api_key, proxy_id FROM indexers WHERE id='idx'", []any{&key, &proxyID}},
		{"SELECT password FROM egress_proxies WHERE id='px'", []any{&password}},
		{"SELECT password_hash FROM users WHERE id='user-1'", []any{&hash}},
	}
	for _, check := range checks {
		if err := catalog.State.DB.QueryRowContext(ctx, check.query).Scan(check.dest...); err != nil {
			t.Fatalf("%s: %v", check.query, err)
		}
	}
	if title != "Lanterns" || runtime != nil {
		t.Fatalf("movie = %q runtime %v", title, runtime)
	}
	// The library scan migration's column defaults apply to imported rows.
	if fileState != "present" || mtime != 0 {
		t.Fatalf("media file state = %q, mtime_ns = %d", fileState, mtime)
	}
	if key != syntheticSecret+"-api-key" || proxyID != "px" || password != syntheticSecret+"-proxy" || hash == nil || *hash != syntheticSecret+"-password" {
		t.Fatal("upgraded import lost credentials or references")
	}
	var sessions int
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions = %d (%v)", sessions, err)
	}
	// The exported naming_assignments rows loaded at the older schema and the
	// drop migration removed the table; the scheme they referred to remains.
	if _, ok := counts["naming_assignments"]; ok {
		t.Fatalf("current-schema import counted a dropped table: %v", counts)
	}
	var dropped, schemes int
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE tbl_name='naming_assignments'").Scan(&dropped); err != nil || dropped != 0 {
		t.Fatalf("naming_assignments objects = %d (%v)", dropped, err)
	}
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM naming_schemes WHERE id='ns_older'").Scan(&schemes); err != nil || schemes != 1 {
		t.Fatalf("naming schemes = %d (%v)", schemes, err)
	}
}

func TestLogicalImportFromOlderSanitisedSchemaRequiresConfirmation(t *testing.T) {
	ctx := context.Background()
	db, meta := olderCatalogFixture(t)
	path := exportAtOlderSchema(t, db, meta, true)
	stateDir := t.TempDir()
	options := backup.LogicalOptions{Meta: backup.Meta{AppVersion: "test", Node: "test"}, OpenScratch: failingScratch(t)}
	if _, _, err := store.StageLogicalImport(ctx, stateDir, openArchive(t, path), options, false, ""); !errors.Is(err, backup.ErrSanitisedConfirmation) {
		t.Fatalf("unconfirmed older sanitised import: %v", err)
	}
	if backup.RestorePending(stateDir) {
		t.Fatal("unconfirmed import staged a restore")
	}
	options = backup.LogicalOptions{Meta: backup.Meta{AppVersion: "test", Node: "test"}, ConfirmSanitised: true}
	manifest, counts, err := store.StageLogicalImport(ctx, stateDir, openArchive(t, path), options, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.Sanitised || manifest.SchemaVersion != olderSchema || counts["sessions"] != 0 || counts["catalog_files"] != 1 {
		t.Fatalf("manifest %+v, counts %v", manifest, counts)
	}
	catalog := applyStagedImport(t, stateDir)
	var key, password string
	var hash *string
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE id='idx'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT password FROM egress_proxies WHERE id='px'").Scan(&password); err != nil {
		t.Fatal(err)
	}
	if err := catalog.State.DB.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id='user-1'").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if key != "" || password != "" || hash != nil {
		t.Fatal("sanitised older import retained credentials")
	}
}

func TestLogicalImportRefusesNewerAndUnknownSchemas(t *testing.T) {
	ctx := context.Background()
	catalog, meta := catalogFixture(t)
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		version string
		want    error
		not     error
	}{
		{"newer", "20991231235959", backup.ErrSchemaTooNew, backup.ErrSchemaUnknown},
		{"unknown before all migrations", "20200101000000", backup.ErrSchemaUnknown, backup.ErrSchemaTooNew},
		{"unknown between migrations", "20261216050000", backup.ErrSchemaUnknown, backup.ErrSchemaTooNew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if slices.Contains(versions, tc.version) {
				t.Fatalf("%s is an embedded migration", tc.version)
			}
			meta := meta
			meta.SchemaVersion = tc.version
			path := filepath.Join(t.TempDir(), "export.tar.zst")
			if _, err := backup.ExportLogical(ctx, catalog.State.DB, path, backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite}); err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir()
			options := backup.LogicalOptions{Meta: backup.Meta{AppVersion: "test", Node: "test"}, OpenScratch: failingScratch(t)}
			_, _, err := store.StageLogicalImport(ctx, stateDir, openArchive(t, path), options, false, "")
			if !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
				t.Fatalf("import error = %v, want %v", err, tc.want)
			}
			if backup.RestorePending(stateDir) {
				t.Fatal("refused import staged a restore")
			}
		})
	}
	// A shipped migration newer than the target catalog is refused as newer.
	target, err := store.OpenCatalogAt(ctx, t.TempDir(), olderSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	path := filepath.Join(t.TempDir(), "export.tar.zst")
	if _, err := backup.ExportLogical(ctx, catalog.State.DB, path, backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite}); err != nil {
		t.Fatal(err)
	}
	options := backup.LogicalOptions{Meta: backup.Meta{SchemaVersion: olderSchema}, Dialect: backup.DialectSQLite, SchemaVersions: versions, OpenScratch: failingScratch(t)}
	if _, _, err := backup.ImportLogical(ctx, target.DB, openArchive(t, path), options); !errors.Is(err, backup.ErrSchemaTooNew) {
		t.Fatalf("import into an older catalog: %v", err)
	}
}

func TestLogicalImportOlderSchemaRequiresSQLiteTarget(t *testing.T) {
	ctx := context.Background()
	db, meta := olderCatalogFixture(t)
	path := exportAtOlderSchema(t, db, meta, false)
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	options := backup.LogicalOptions{
		Meta: backup.Meta{SchemaVersion: versions[len(versions)-1]}, Dialect: backup.DialectPostgres,
		SchemaVersions: versions, OpenScratch: failingScratch(t),
	}
	// The dialect is refused before the target is touched.
	if _, _, err := backup.ImportLogical(ctx, db, openArchive(t, path), options); !errors.Is(err, backup.ErrLogicalUpgradeDialect) {
		t.Fatalf("older import into PostgreSQL: %v", err)
	}
}

func TestLogicalImportCurrentSchemaSkipsScratch(t *testing.T) {
	ctx := context.Background()
	catalog, meta := catalogFixture(t)
	path := filepath.Join(t.TempDir(), "export.tar.zst")
	exported, err := backup.ExportLogical(ctx, catalog.State.DB, path, backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite})
	if err != nil {
		t.Fatal(err)
	}
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	options := backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite, SchemaVersions: versions, OpenScratch: failingScratch(t)}
	if _, counts, err := backup.ImportLogical(ctx, target.State.DB, openArchive(t, path), options); err != nil || counts["catalog_files"] != 1 || counts["item_slots"] != exported["item_slots"] {
		t.Fatalf("current-schema import: counts %v, err %v", counts, err)
	}
	stateDir := t.TempDir()
	if _, _, err := store.StageLogicalImport(ctx, stateDir, openArchive(t, path), backup.LogicalOptions{Meta: meta, OpenScratch: failingScratch(t)}, false, ""); err != nil {
		t.Fatal(err)
	}
}
