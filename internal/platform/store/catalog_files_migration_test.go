package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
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
			pool, db, err := config.openPostgres(ctx)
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
		pending := insertLegacyTVImport(t, old.State.DB, config.IsPostgres(), fixture.first.ID, "chosen")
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
		// The movie root and profile let the legacy movie drop place the movie.
		now := time.Now().UTC()
		for _, statement := range []string{
			`INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at) VALUES ('movies', '/fixtures/movies', 'movie', '8ffdae14-4da9-402b-b2ff-039dd87783af', ?, ?)`,
			`INSERT INTO quality_profiles (name, media_kind, items, cutoff, created_at, updated_at) VALUES ('Movies', 'movie', '[]', 'fixture', ?, ?)`,
		} {
			args := []any{true, now}
			if strings.Contains(statement, "quality_profiles") {
				args = []any{now, now}
			}
			if _, err := old.State.DB.ExecContext(ctx, Bind(config.IsPostgres(), statement), args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		tables := []string{"root_folders"}
		// The drop's catch-up projection adds the movie's title and slots.
		grown := []string{"titles", "title_slots", "item_slots"}
		before := make(map[string][]string)
		for _, table := range append(tables, grown...) {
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
		for _, table := range grown {
			if after := dumpTestColumns(t, upgraded.State.DB, table, before[table][0]); len(after) <= len(before[table]) ||
				!slices.Equal(after[:len(before[table])], before[table]) {
				t.Errorf("%s changed:\n%v\nwant a prefix\n%v", table, after, before[table])
			}
		}
		movie, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
		if err != nil || movie.Title != "Synthetic Movie" || movie.RootID != "movies" {
			t.Fatalf("movie after the upgrade = %+v, %v", movie, err)
		}
		if files, err := catalogrow.MovieFilesOf(ctx, upgraded.Catalog, movie.ID); err != nil || len(files) != 1 || files[0].Path != "Synthetic Movie (2024)/movie.mkv" {
			t.Errorf("movie files after the upgrade = %+v, %v", files, err)
		}
		if n := upgraded.Catalog.CatalogFileExtra.Query().CountX(ctx); n != 1 {
			t.Errorf("movie subtitle extras after the upgrade = %d", n)
		}
		fixture.Store = upgraded
		done, file, err := fixture.completeImport(ctx, pending, 2)
		if err != nil || done.Phase != download.PhaseImported || file.Path != tvTestJournal.LibraryPath {
			t.Fatalf("pending import after the upgrade: %+v, %+v, %v", done, file, err)
		}
	})
}

// insertLegacyTVImport writes a tv_downloads row, from before TV downloads
// moved onto downloads, that is importing under tvTestJournal at version 2,
// and returns its id.
func insertLegacyTVImport(t *testing.T, db *sql.DB, postgres bool, itemSlotID int64, key string) string {
	t.Helper()
	id, now := uuid.NewString(), time.Now().UTC()
	j := tvTestJournal
	_, err := db.ExecContext(t.Context(), Bind(postgres, `INSERT INTO tv_downloads (id, created_at, updated_at, item_slot_id, active_item_slot_id,
		release_id, indexer_id, release_title, release_size_bytes, nzb_url, phase, detail, add_intent, client_id,
		root_folder_id, source_path, library_path, sha256, size_bytes, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'The.Paper.Lighthouse.S01E01.1080p.WEB-DL', ?, ?, 'importing', 'import_planned', ?, 'NZB-1', ?, ?, ?, ?, ?, 2)`),
		id, now, now, itemSlotID, itemSlotID, "managed:"+tvAcquisitionIndexer+":"+key, tvAcquisitionIndexer, tvTestRelease(key).SizeBytes,
		"http://127.0.0.1/api?t=get&id="+key, true, j.RootFolderID, j.SourcePath, j.LibraryPath, j.SHA256, j.SizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// insertLegacyTVActive writes a submitting tv_downloads row, from before TV
// downloads moved onto downloads, that holds its slot.
func insertLegacyTVActive(t *testing.T, db *sql.DB, postgres bool, itemSlotID int64, key string) {
	t.Helper()
	now := time.Now().UTC()
	_, err := db.ExecContext(t.Context(), Bind(postgres, `INSERT INTO tv_downloads (id, created_at, updated_at, item_slot_id, active_item_slot_id,
		release_id, indexer_id, release_title, nzb_url) VALUES (?, ?, ?, ?, ?, ?, ?, 'The.Paper.Lighthouse.S01E02.1080p.WEB-DL', ?)`),
		uuid.NewString(), now, now, itemSlotID, itemSlotID, "managed:"+tvAcquisitionIndexer+":"+key, tvAcquisitionIndexer, "http://127.0.0.1/api?t=get&id="+key)
	if err != nil {
		t.Fatal(err)
	}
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

func (db tvAcquisitionFixture) completeImport(ctx context.Context, id string, version int64) (row *ent.Download, file *ent.CatalogFile, err error) {
	err = db.Transact(ctx, func(tx *Tx) error {
		row, file, err = tx.CompleteTVImport(ctx, id, version, FileTransfer{})
		return err
	})
	return row, file, err
}
