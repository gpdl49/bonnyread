package catalog

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"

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
	if err := store.MigrateCatalogTo(ctx, old.DB, "20261212161723"); err != nil {
		t.Fatal(err)
	}

	tx, err := old.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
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
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	const dropLegacyMoviesVersion = "20261227230000"
	previous := slices.Index(versions, dropLegacyMoviesVersion) - 1
	if previous < 0 {
		t.Fatal("legacy movie drop has no predecessor")
	}
	if err := store.MigrateCatalogTo(ctx, old.DB, versions[previous]); err != nil {
		t.Fatal(err)
	}
	storetest.SeedLegacyMovieRoot(t, old.DB, false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	fixture, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || fixture.MetadataID != "tmdb:5" || fixture.Title != "Fixture Movie" || fixture.SlotPath != "" || fixture.RootID != "library" {
		t.Fatalf("fixture movie changed: %+v (%v)", fixture, err)
	}
	files, err := catalogrow.MovieFilesOf(ctx, upgraded.Catalog, fixture.ID)
	if err != nil || len(files) != 1 || files[0].Path != "movie.mp4" || files[0].SizeBytes != 42 || files[0].RootFolderID != "library" {
		t.Fatalf("fixture file changed: %+v (%v)", files, err)
	}
	if files[0].Source == nil || *files[0].Source != catalogfile.SourceReindex {
		t.Fatalf("fixture file source = %v", files[0].Source)
	}
	create := func(in MovieInput) error {
		return upgraded.Transact(ctx, func(tx *store.Tx) error {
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
