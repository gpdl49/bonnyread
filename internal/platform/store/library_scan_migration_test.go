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

// The library_scan migration rebuilds media_files to add the scan columns.
// Existing rows, their unique keys and their extras survive the upgrade from
// the previous schema, and every existing file starts present.
func TestLibraryScanMigrationFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261215150814_quality_profiles.sql"
	for _, file := range entries {
		if name := file.Name(); strings.HasSuffix(name, ".sql") && name <= base {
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
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (8, 'fixture:movie', 'Fixture movie', 2023, '1080p')`,
		`INSERT INTO media_files (id, movie_id, path, root_id, candidate_id, file_key, transfer, size_bytes, source) VALUES
		    (11, 7, 'Synthetic movie (2024)/Synthetic movie (2024).mkv', 'adopted', 'cand', '2a:1f', 'in_place', 1234, 'library_import')`,
		`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source) VALUES (12, 8, 'Fixture movie (2023)/Fixture movie (2023).mp4', 'library', 99, 'import')`,
		`INSERT INTO extra_files (media_file_id, path, kind, managed, language, forced, hearing_impaired) VALUES
		    (11, 'Synthetic movie (2024)/Synthetic movie (2024).en.srt', 'subtitle', true, 'en', false, false)`,
		`INSERT INTO root_folders (id, path, media_kind, marker, read_only, created_at)
			VALUES ('adopted', '/adopted', 'movie', '8ffdae14-4da9-402b-b2ff-039dd87783ae', true, '2026-12-15 10:00:00')`,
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
	// The legacy movie drop needs the library root and a profile.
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
	// The legacy rows reach the unified catalog with their scan columns.
	files, err := upgraded.Catalog.CatalogFile.Query().Order(catalogfile.ByID()).All(ctx)
	if err != nil || len(files) != 2 {
		t.Fatalf("files = %v %v", files, err)
	}
	adopted, imported := files[0], files[1]
	if adopted.RootFolderID != "adopted" || adopted.CandidateID == nil || *adopted.CandidateID != "cand" || adopted.FileKey == nil ||
		*adopted.FileKey != "2a:1f" || adopted.Transfer == nil || *adopted.Transfer != catalogfile.TransferInPlace || adopted.SizeBytes != 1234 ||
		adopted.Source == nil || *adopted.Source != catalogfile.SourceLibraryImport {
		t.Fatalf("adopted file changed: %+v", adopted)
	}
	for _, file := range files {
		if file.State != catalogfile.StatePresent || file.MissingSince != nil || file.MtimeNs != 0 {
			t.Fatalf("scan columns of %d = %s %v %d", file.ID, file.State, file.MissingSince, file.MtimeNs)
		}
	}
	if imported.RootFolderID != "library" || imported.FileKey != nil || imported.Source == nil || *imported.Source != catalogfile.SourceImport {
		t.Fatalf("imported file changed: %+v", imported)
	}
	if extras, err := upgraded.Catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(adopted.ID)).Count(ctx); err != nil || extras != 1 {
		t.Fatalf("extras = %d %v", extras, err)
	}
	// New tables exist and accept rows.
	if err := upgraded.Catalog.LibraryScan.Create().SetID("library").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.Lease.Create().SetID("watch:library").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.UnmappedFile.Create().SetRootID("library").SetPath("New (2025)/New (2025).mkv").
		SetReason("new_folder").SetSizeBytes(1).SetFirstSeenMs(1).SetLastSeenMs(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
