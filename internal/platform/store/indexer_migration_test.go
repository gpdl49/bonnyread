package store

import (
	"io/fs"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestIndexerMigrationFromSharedBase(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261215082400_login_throttles.sql"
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
	migrations, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (7, 'fixture:movie', 'Synthetic movie', 2024, '1080p')`,
		`INSERT INTO searches (id, movie_id, state, releases, created_at) VALUES ('old-search', 7, 'succeeded',
		    '[{"id":"fixture-guid","title":"Synthetic release","nzbUrl":"http://fixture.invalid/get/one","accepted":true,"reasons":[]}]',
		    '2026-12-15 08:00:00')`,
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
	// The legacy movie drop needs a root and a profile to place the movie.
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
	search, err := upgraded.Catalog.Search.Get(ctx, "old-search")
	if err != nil || search.ItemID != 7 || len(search.Releases) != 1 || search.Releases[0].ID != "fixture-guid" || !search.Releases[0].Accepted {
		t.Fatalf("legacy search changed: %v %v", search, err)
	}
	id := "01937000-0000-7000-8000-000000000001"
	if err := upgraded.Catalog.Indexer.Create().SetID(id).SetName("Upgrade test").SetDriver("newznab").
		SetBaseURL("http://fixture.invalid").SetMovieCategories([]int{2000}).SetTags([]string{}).
		SetSearchParameters(map[string][]string{}).SetLimits(acquisition.Limits{}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.IndexerState.Create().SetIndexerID(id).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.Indexer.DeleteOneID(id).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if count, err := upgraded.Catalog.IndexerState.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("indexer state survived deletion: %d %v", count, err)
	}
}
