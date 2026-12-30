package catalog

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// An import that was journaled before the upgrade completes after it.
func TestCatalogFilesUpgradeKeepsRowsAndPendingImport(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		old, err := store.OpenTestCatalogBefore(ctx, state, config, "_catalog_files.sql")
		if err != nil {
			t.Fatal(err)
		}
		open := true
		defer func() {
			if open {
				_ = old.Close()
			}
		}()
		if err := storetest.MigrateRiver(ctx, old.State.DB, config.IsPostgres()); err != nil {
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
		dropItemSlotColumns := storetest.AddLaterItemSlotColumns(t, old.State.DB)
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
			if _, err := old.State.DB.ExecContext(ctx, store.Bind(config.IsPostgres(), statement), args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		tables := []string{"root_folders"}
		// The drop's catch-up projection adds the movie's title and slots.
		grown := []string{"titles", "title_slots", "item_slots"}
		before := make(map[string][]string)
		for _, table := range append(tables, grown...) {
			if before[table] = storetest.DumpTable(t, old.State.DB, table); len(before[table]) < 2 {
				t.Fatalf("%s has no fixture rows", table)
			}
		}
		open = false
		if err := old.Close(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := store.OpenConfigured(ctx, state, config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		for _, table := range tables {
			if after := storetest.DumpColumns(t, upgraded.State.DB, table, before[table][0]); !slices.Equal(after, before[table]) {
				t.Errorf("%s changed:\n%v\nwant\n%v", table, after, before[table])
			}
		}
		for _, table := range grown {
			if after := storetest.DumpColumns(t, upgraded.State.DB, table, before[table][0]); len(after) <= len(before[table]) ||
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
	_, err := db.ExecContext(t.Context(), store.Bind(postgres, `INSERT INTO tv_downloads (id, created_at, updated_at, item_slot_id, active_item_slot_id,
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
