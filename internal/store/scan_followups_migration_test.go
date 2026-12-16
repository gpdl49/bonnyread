package store

import (
	"io/fs"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store/ent/extrafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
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
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	old = nil

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	file, err := upgraded.Catalog.MediaFile.Get(ctx, 11)
	if err != nil {
		t.Fatal(err)
	}
	if file.MovieID != 7 || file.FileKey != "2a:1f" || file.MtimeNs != 99 || file.State != mediafile.StatePresent || file.Quality != "" {
		t.Fatalf("media file after upgrade = %+v", file)
	}
	extras, err := upgraded.Catalog.ExtraFile.Query().Where(extrafile.MediaFileIDEQ(11)).Count(ctx)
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
	// The new columns are writable and the mutable slot path can follow a move.
	if err := upgraded.Catalog.MediaFile.UpdateOneID(11).SetQuality("Bluray-720p").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.Movie.UpdateOneID(7).SetSlotPath("/adopted/Moved").Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
