package store

import (
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
)

// The seeding columns are additive. Rows written before the migration keep
// their values and gain the defaults; nothing is rebuilt or cascaded.
func TestTorrentSeedingUpgradeKeepsPopulatedRows(t *testing.T) {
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
		return strings.HasSuffix(file.Name(), "_torrent_seeding.sql")
	})
	if previous <= 0 {
		t.Fatal("missing the torrent seeding migration or its predecessors")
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
	for _, statement := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (1, 'tmdb:7', 'Synthetic movie', 2024, '1080p')`,
		`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url, phase, detail, add_intent, client_id, version)
			VALUES ('0190d3c0-0000-7000-8000-000000000001', 1, 'Synthetic.Movie.2024', 'managed:idx:key', 'magnet:?xt=urn:btih:x', 'imported', 'library_file_recorded', true, 'abc', 4)`,
		`INSERT INTO blocklists (protocol, indexer_id, release_key, title, reason, download_id, movie_id, created_at)
			VALUES ('torrent', 'idx', 'other', 'Other.Movie.2024', 'add_rejected', '0190d3c0-0000-7000-8000-000000000001', 1, CURRENT_TIMESTAMP)`,
		`INSERT INTO torrent_clients (id, url, mode, username, secret) VALUES ('movie', 'http://127.0.0.1:8080', 'cookie', 'u', 's')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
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
	row, err := upgraded.Catalog.Download.Get(ctx, "0190d3c0-0000-7000-8000-000000000001")
	if err != nil || row.Version != 4 || row.ClientID != "abc" || row.Retention != download.RetentionNone ||
		row.SeedObligation != nil || row.Private != nil || row.Removal != nil || row.DataDeleted {
		t.Fatalf("download did not survive with defaults: %+v (%v)", row, err)
	}
	if count, err := upgraded.Catalog.Blocklist.Query().Count(ctx); err != nil || count != 1 {
		t.Fatalf("blocklist rows = %d (%v)", count, err)
	}
	client, err := upgraded.Catalog.TorrentClient.Get(ctx, "movie")
	if err != nil || client.Secret != "s" || client.Removal != torrentclient.RemovalRemove || client.RemoveLinkedData ||
		client.SeedMode != torrentclient.SeedModeRatioOrTime || client.SeedRatio != 1 || client.SeedSeconds != 259200 ||
		client.StallPublicSeconds != 21600 || client.StallPrivateSeconds != 86400 {
		t.Fatalf("torrent client did not survive with defaults: %v", err)
	}
}
