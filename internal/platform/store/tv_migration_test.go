package store

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

func TestTVUpgradeFromD8D47D0(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	// Pin the pre-TV migration set and checksum to d8d47d0. Future
	// migrations can be applied by Open without changing this fixture.
	const lastBeforeTV = "20261214153523_health_issues.sql"
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") || name > lastBeforeTV {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := previous.WriteFile(name, data); err != nil {
			t.Fatal(err)
		}
	}
	hashes, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if got := hashes.Sum(); got != "UUTWKUfGZ3RfKqK9hIXliWuidto4DTF4Ly1+5BEXKl0=" {
		t.Fatalf("pre-upgrade schema checksum %q differs from d8d47d0", got)
	}
	if err := migrate.WriteSumFile(previous, hashes); err != nil {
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
	executor, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot, slot_path, external_ids)
			VALUES (5, 'fixture:movie', 'Fixture Movie', 2024, '1080p', 'Fixture Movie', '["imdb:tt000001"]')`,
		`INSERT INTO events (id, type, topic, data, created_at)
			VALUES (7, 'job', 'jobs', '{"type":"job","id":"1","state":"queued"}', '2026-12-14 10:00:00')`,
		`INSERT INTO root_folders (id, path, media_kind, marker, created_at)
			VALUES ('old-root', '/fixtures/movies', 'movie', '8ffdae14-4da9-402b-b2ff-039dd87783ad', '2026-12-14 10:00:00')`,
		`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source) VALUES (1, 5, 'Fixture Movie/movie.mkv', 'old-root', 1, 'library_import')`,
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
	var count int
	if err := old.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'episode_infos'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("episode table before upgrade: %d (%v)", count, err)
	}
	// The legacy movie drop needs a root and a profile to place the movie.
	bootstrapLegacyMovieRoot(t, old.DB, false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	movies, err := catalogrow.AllMovies(ctx, upgraded.Catalog)
	if err != nil || len(movies) != 1 {
		t.Fatalf("movies = %+v (%v)", movies, err)
	}
	movie := movies[0]
	if movie.MetadataID != "library:fixture:movie" || movie.Title != "Fixture Movie" || movie.SlotPath != "/fixtures/movies/Fixture Movie" ||
		movie.Monitored || !slices.Equal(movie.ExternalIds, []string{"fixture:movie", "imdb:tt000001"}) {
		t.Fatalf("movie changed: %v (%v)", movie, err)
	}
	if root, err := upgraded.Catalog.RootFolder.Get(ctx, "old-root"); err != nil || root.Path != "/fixtures/movies" {
		t.Fatalf("movie root changed: %v (%v)", root, err)
	}
	if event, err := upgraded.Catalog.Event.Get(ctx, 7); err != nil || event.Type != "job" {
		t.Fatalf("event changed: %v (%v)", event, err)
	}
	series := createTVTestSeries(t, upgraded, 100)
	season := createTVTestSeason(t, upgraded, series.ID, 200, 0)
	day := "2026-06-08"
	release := time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC)
	episode, err := upgraded.CreateTVEpisode(ctx, TVEpisodeInput{
		SeasonID: season.ID, TVDBID: 300, Title: "Signal Special", EpisodeNumber: 1, AirDate: &day, ReleaseAt: &release,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := upgraded.TVEpisodeByTVDBID(ctx, 300)
	if err != nil || got.ID != episode.ID || got.SeasonNumber != 0 || got.AirDate == nil || *got.AirDate != day {
		t.Fatalf("episode after upgrade: %v (%v)", got, err)
	}
	if err := upgraded.Catalog.ExternalID.Create().SetProvider("tvdb").SetNamespace("episode").SetValue("300").
		SetState(externalid.StateDeleted).SetItemID(episode.ID).Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("upgrade did not enforce global provider identity: %v", err)
	}
	versions, err := SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM bonnyread_atlas_revisions").Scan(&count); err != nil || count != len(versions) {
		t.Fatalf("catalog ledger has %d revisions (%v), want %d", count, err, len(versions))
	}
}
