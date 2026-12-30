package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
)

func TestTorrentClientUpgradeFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	migrations, err := embeddedMigrationDir()
	if err != nil {
		t.Fatal(err)
	}
	files, err := migrations.Files()
	if err != nil {
		t.Fatal(err)
	}
	previous := slices.IndexFunc(files, func(file migrate.File) bool {
		return strings.HasSuffix(file.Name(), "_torrent_client.sql")
	})
	if previous <= 0 {
		t.Fatal("missing the torrent client migration or its predecessors")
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
	executor, err := migrate.NewExecutor(driver, migrations, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO movies (id, metadata_id, title, year, slot)
		VALUES (1, 'tmdb:7', 'Synthetic movie', 2024, '1080p')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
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
	movie, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || movie.Title != "Synthetic movie" {
		t.Fatalf("existing movie did not survive migration: %v", err)
	}
	if count, err := upgraded.Catalog.TorrentClient.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("new settings count = %d (%v)", count, err)
	}
	row, err := upgraded.Catalog.TorrentClient.Create().SetID("movie").SetURL("http://127.0.0.1:8080").
		SetMode(torrentclient.ModeCookie).SetUsername("synthetic-write-only-user").SetSecret("synthetic-write-only-password").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if shown := row.String(); strings.Contains(shown, row.Username) || strings.Contains(shown, row.Secret) {
		t.Fatal("ent exposed torrent credentials")
	}
}
