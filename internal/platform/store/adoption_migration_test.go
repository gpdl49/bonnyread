package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
)

func TestUpgradeOldCatalogForAdoption(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	const initial = "20261212161723_first_live.sql"
	data, err := migrationFiles.ReadFile("migrations/" + initial)
	if err != nil {
		t.Fatal(err)
	}
	original := &migrate.MemDir{}
	if err := original.WriteFile(initial, data); err != nil {
		t.Fatal(err)
	}
	checksum, err := original.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(original, checksum); err != nil {
		t.Fatal(err)
	}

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
	executor, err := migrate.NewExecutor(driver, original, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (5, 'tmdb:5', 'Fixture Movie', 2024, '1080p')`,
		`INSERT INTO media_files (id, movie_id, path, size_bytes, source) VALUES (9, 5, 'movie.mp4', 42, 'reindex')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	riverMigrator, err := rivermigrate.New(riversqlite.New(old.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := riverMigrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	// Upgrading a first-live database needs one start of a build before the
	// legacy movie drop; it gives the root-less movie file a root.
	bootstrapLegacyMovieRoot(t, old.DB, false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	fixture, err := MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || fixture.MetadataID != "tmdb:5" || fixture.Title != "Fixture Movie" || fixture.SlotPath != "" || fixture.RootID != "library" {
		t.Fatalf("fixture movie changed: %+v (%v)", fixture, err)
	}
	files, err := MovieFilesOf(ctx, upgraded.Catalog, fixture.ID)
	if err != nil || len(files) != 1 || files[0].Path != "movie.mp4" || files[0].SizeBytes != 42 || files[0].RootFolderID != "library" {
		t.Fatalf("fixture file changed: %+v (%v)", files, err)
	}
	if files[0].Source == nil || *files[0].Source != catalogfile.SourceReindex {
		t.Fatalf("fixture file source = %v", files[0].Source)
	}
	create := func(in MovieInput) error {
		return upgraded.Transact(ctx, func(tx *Tx) error {
			_, err := CreateMovie(ctx, tx, in)
			return err
		})
	}
	if err := create(MovieInput{Title: "Movie", Year: 2025, Slot: "1080p", ExternalIDs: []string{fixture.MetadataID}}); !errors.Is(err, ErrMovieExists) {
		t.Fatalf("the fixture movie added again: %v", err)
	}
	if err := create(MovieInput{Title: "Movie", Year: 2025, Slot: "1080p", ExternalIDs: []string{"library:tmdb:111"},
		Placement: &MoviePlacement{RootID: "library", Folder: "Movie (2025)"}}); err != nil {
		t.Fatal(err)
	}
	versions, err := SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	var revisions, riverTables int
	if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM bonnyread_atlas_revisions").Scan(&revisions); err != nil || revisions != len(versions) {
		t.Fatalf("unexpected Atlas revision count: %d (%v)", revisions, err)
	}
	if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'river_job'").Scan(&riverTables); err != nil || riverTables != 1 {
		t.Fatalf("River jobs table unavailable: %d (%v)", riverTables, err)
	}
	snapshots, err := filepath.Glob(filepath.Join(dir, "backups", "pre-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected one DEP-093 pre-migration snapshot, got %v", snapshots)
	}
	if !strings.Contains(filepath.Base(snapshots[0]), dropLegacyMoviesVersion) {
		t.Fatalf("unexpected pre-migration snapshot name %q", snapshots[0])
	}
}
