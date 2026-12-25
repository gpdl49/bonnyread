package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvdownload"
)

const catalogFilesMigration = "_catalog_files.sql"

// The migration must stay expand-only without a D25 exception, so that older
// PostgreSQL nodes keep running beside it.
func TestCatalogFilesMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		if _, err := schemaVersions(engine); err != nil { // validates atlas.sum
			t.Fatalf("%s: %v", engine, err)
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range files {
			if strings.HasSuffix(file.Name(), catalogFilesMigration) {
				found = true
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the catalog files migration", engine)
		}
	}
}

// An import that was journaled before the upgrade completes after it.
func TestCatalogFilesUpgradeKeepsRowsAndPendingImport(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state, engine := t.Context(), t.TempDir(), dialect.SQLite
		if config.IsPostgres() {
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
		at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), catalogFilesMigration) })
		if at < 1 {
			t.Fatal("missing the catalog files migration or its predecessors")
		}

		old := &Store{}
		if config.IsPostgres() {
			pool, db, err := openPostgres(ctx, config.dsn)
			if err != nil {
				t.Fatal(err)
			}
			old.postgres = pool
			old.State = &State{DB: db, close: func() error { err := db.Close(); pool.Close(); return err }}
		} else {
			db, err := storage.Open(ctx, state)
			if err != nil {
				t.Fatal(err)
			}
			old.State = &State{DB: db.DB, close: db.Close}
		}
		open := true
		defer func() {
			if open {
				_ = old.Close()
			}
		}()
		old.Catalog = ent.NewClient(ent.Driver(entsql.OpenDB(engine, old.State.DB)))
		if err := migrateCatalogDialect(ctx, old.State.DB, engine, files[at-1].Version()); err != nil {
			t.Fatal(err)
		}
		if err := migrateTestRiver(ctx, old.State.DB, config.IsPostgres()); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"catalog_files", "tv_pack_grab_targets"} {
			if _, err := old.State.DB.ExecContext(ctx, "SELECT 1 FROM "+table); err == nil {
				t.Fatalf("%s exists before its migration", table)
			}
		}
		// The fixture uses today's client, which also reads slot columns that a
		// later migration adds. They exist only while it runs.
		later := func(change string) {
			t.Helper()
			for _, column := range []string{"requestable_by", "auto_approve_for"} {
				if _, err := old.State.DB.ExecContext(ctx, "ALTER TABLE slot_definitions "+strings.ReplaceAll(change, "?", column)); err != nil {
					t.Fatal(err)
				}
			}
		}
		later("ADD COLUMN ? json")
		dropItemSlotColumns := addLaterItemSlotColumns(t, old.State.DB)
		fixture := seedTVAcquisition(t, old)
		// Seed the historical grab row directly. Today's grab command also
		// consults the pack reservation tables added later.
		const key = "chosen"
		grab := fixture.download(fixture.first, key).SetReleaseSizeBytes(tvTestRelease(key).SizeBytes).SaveX(ctx)
		intent, err := fixture.claimIntent(ctx, grab.ID, grab.Version)
		if err != nil {
			t.Fatal(err)
		}
		pending := fixture.mustObserve(t, intent, TVObservation{Phase: tvdownload.PhaseImporting, Journal: &tvTestJournal})
		later("DROP COLUMN ?")
		dropItemSlotColumns()
		for _, statement := range []string{
			`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (1, 'tmdb:7', 'Synthetic Movie', 2024, '1080p')`,
			`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source)
				VALUES (3, 1, 'Synthetic Movie (2024)/movie.mkv', 'movies', 42, 'import')`,
			`INSERT INTO extra_files (id, media_file_id, path, kind, managed) VALUES (4, 3, 'Synthetic Movie (2024)/movie.en.srt', 'subtitle', true)`,
		} {
			if _, err := old.State.DB.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		tables := []string{"movies", "media_files", "extra_files", "root_folders", "titles", "title_slots", "item_slots", "tv_downloads"}
		before := make(map[string][]string)
		for _, table := range tables {
			if before[table] = dumpTestTable(t, old.State.DB, table); len(before[table]) < 2 {
				t.Fatalf("%s has no fixture rows", table)
			}
		}
		open = false
		if err := old.Close(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		for _, table := range tables {
			if after := dumpTestColumns(t, upgraded.State.DB, table, before[table][0]); !slices.Equal(after, before[table]) {
				t.Errorf("%s changed:\n%v\nwant\n%v", table, after, before[table])
			}
		}
		for _, table := range []string{"catalog_files", "catalog_file_links"} {
			if rows := dumpTestTable(t, upgraded.State.DB, table); len(rows) != 1 {
				t.Errorf("%s has rows after the upgrade: %v", table, rows)
			}
		}
		fixture.Store = upgraded
		done, file, err := fixture.completeImport(ctx, pending.ID, pending.Version)
		if err != nil || done.Phase != tvdownload.PhaseImported || file.Path != tvTestJournal.LibraryPath {
			t.Fatalf("pending import after the upgrade: %+v, %+v, %v", done, file, err)
		}
	})
}

// addLaterItemSlotColumns lets today's client use item_slots on an older
// schema. The returned function removes the columns again.
func addLaterItemSlotColumns(t *testing.T, db *sql.DB) (drop func()) {
	t.Helper()
	alter := func(changes ...string) {
		t.Helper()
		for _, change := range changes {
			if _, err := db.ExecContext(t.Context(), "ALTER TABLE item_slots "+change); err != nil {
				t.Fatal(err)
			}
		}
	}
	alter("ADD COLUMN target_edition_id bigint", "ADD COLUMN edition_locked boolean NOT NULL DEFAULT false")
	return func() {
		t.Helper()
		alter("DROP COLUMN target_edition_id", "DROP COLUMN edition_locked")
	}
}
