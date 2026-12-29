package store

import (
	"io/fs"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
)

// The scan_followups migration adds media_files.quality and
// library_scans.light_interval_s with ALTER TABLE ADD COLUMN, so media files,
// their extras and the scan settings survive the upgrade unchanged.
func TestScanFollowupsMigrationFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const migration = "20261216170000_scan_followups.sql"
	for _, file := range entries {
		if name := file.Name(); strings.HasSuffix(name, ".sql") && name < migration {
			data, err := migrationFiles.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := previous.WriteFile(name, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	sum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(previous, sum); err != nil {
		t.Fatal(err)
	}
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if old != nil {
			_ = old.Close()
		}
	}()
	tx, err := old.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	driver, err := atlassqlite.Open(tx)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot, slot_path) VALUES (7, 'tmdb:7', 'Synthetic movie', 2024, '1080p', '/adopted/Synthetic movie (2024)')`,
		`INSERT INTO media_files (id, movie_id, path, root_id, candidate_id, file_key, transfer, size_bytes, source, state, mtime_ns) VALUES
		    (11, 7, 'Synthetic movie (2024)/Synthetic movie (2024).mkv', 'adopted', 'cand', '2a:1f', 'in_place', 1234, 'library_import', 'present', 99)`,
		`INSERT INTO extra_files (media_file_id, path, kind, managed, language, forced, hearing_impaired) VALUES
		    (11, 'Synthetic movie (2024)/Synthetic movie (2024).en.srt', 'subtitle', true, 'en', false, false)`,
		`INSERT INTO root_folders (id, path, media_kind, marker, read_only, created_at)
			VALUES ('adopted', '/adopted', 'movie', '8ffdae14-4da9-402b-b2ff-039dd87783ae', true, '2026-12-16 10:00:00')`,
		`INSERT INTO library_scans (id, status, mode, "trigger", watch, interval_s, version) VALUES ('adopted', 'completed', 'full', 'manual', false, 7200, 4)`,
	} {
		if _, err := tx.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	river, err := rivermigrate.New(riversqlite.New(old.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := river.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	// The legacy movie drop needs a movie profile.
	bootstrapLegacyMovieRoot(t, old.DB, false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	old = nil

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	file, err := upgraded.Catalog.CatalogFile.Query().Where(catalogfile.PathEQ("Synthetic movie (2024)/Synthetic movie (2024).mkv")).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if file.FileKey == nil || *file.FileKey != "2a:1f" || file.MtimeNs != 99 || file.State != catalogfile.StatePresent || file.Quality != "" {
		t.Fatalf("movie file after upgrade = %+v", file)
	}
	extras, err := upgraded.Catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(file.ID)).Count(ctx)
	if err != nil || extras != 1 {
		t.Fatalf("extras after upgrade = %d (%v)", extras, err)
	}
	scan, err := upgraded.Catalog.LibraryScan.Get(ctx, "adopted")
	if err != nil {
		t.Fatal(err)
	}
	if scan.Watch || scan.IntervalS != 7200 || scan.LightIntervalS != 3600 || scan.Version != 4 {
		t.Fatalf("scan settings after upgrade = %+v", scan)
	}
	// The new columns are writable.
	if err := upgraded.Catalog.CatalogFile.UpdateOneID(file.ID).SetQuality("Bluray-720p").Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
