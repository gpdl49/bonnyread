package store

import (
	"path/filepath"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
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
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (5, 'fixture:movie', 'Fixture Movie', 2024, '1080p')`,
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
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	fixture, err := upgraded.Catalog.Movie.Get(ctx, 5)
	if err != nil || fixture.MetadataID != "fixture:movie" || fixture.SlotPath != "" {
		t.Fatalf("fixture movie changed: %v (%v)", fixture, err)
	}
	oldFile, err := upgraded.Catalog.MediaFile.Get(ctx, 9)
	if err != nil || oldFile.Path != "movie.mp4" || oldFile.SizeBytes != 42 || oldFile.Source != mediafile.SourceReindex || oldFile.RootID != "" {
		t.Fatalf("fixture file changed: %v (%v)", oldFile, err)
	}
	movie := func(id string) *ent.MovieCreate {
		return upgraded.Catalog.Movie.Create().SetMetadataID(id).SetTitle("Movie").SetYear(2025).SetSlot("1080p")
	}
	if err := movie("fixture:second").Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("second fixture movie should be blocked: %v", err)
	}
	adopted, err := movie("library:tmdb:111").SetSlotPath("/existing").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.MediaFile.Create().SetMovieID(adopted.ID).SetPath(oldFile.Path).SetRootID("read-only-root").
		SetFileKey("1:2").SetSizeBytes(10).SetSource(mediafile.SourceLibraryImport).SetTransfer(mediafile.TransferInPlace).Exec(ctx); err != nil {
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
	if !strings.Contains(filepath.Base(snapshots[0]), "20261212165440") {
		t.Fatalf("unexpected pre-migration snapshot name %q", snapshots[0])
	}
}
