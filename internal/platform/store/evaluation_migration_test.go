package store

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestEvaluationUpgradeFrom6a2d30e(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261215150814_quality_profiles.sql"
	for _, file := range entries {
		name := file.Name()
		if !strings.HasSuffix(name, ".sql") || name > base {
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
	sum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if got := sum.Sum(); got != "fL/2O990X3+DTkj2yr1Z0tNznbQlKM+uLtw3lSnAiVE=" {
		t.Fatalf("shared base migration checksum is %q", got)
	}
	if err := migrate.WriteSumFile(previous, sum); err != nil {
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
	migrations, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (7, 'tmdb:7', 'Synthetic Movie', 2024, '1080p')`,
		`INSERT INTO searches (id, movie_id, state, releases, created_at) VALUES ('old-search', 7, 'succeeded',
			'[{"id":"old-release","title":"Synthetic Movie","nzbUrl":"http://fixture.invalid/get/old","accepted":true,"reasons":["SizeUnknown"]}]',
			'2026-12-15 08:00:00')`,
		`INSERT INTO blocklists (id, protocol, indexer_id, release_key, title, reason, movie_id, created_at)
			VALUES (12, 'usenet', 'fixture', 'other-release', 'Synthetic Movie', 'add_rejected', 7, '2026-12-15 08:00:00')`,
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
	movie, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || movie.RuntimeMinutes != nil || movie.MetadataID != "tmdb:7" {
		t.Fatalf("existing movie changed: %+v", movie)
	}
	search := upgraded.Catalog.Search.GetX(ctx, "old-search")
	if len(search.Releases) != 1 || !search.Releases[0].Accepted || search.Releases[0].SizeBytes != 0 {
		t.Fatalf("existing verdict changed: %+v", search.Releases)
	}
	entry := upgraded.Catalog.Blocklist.GetX(ctx, 12)
	if entry.ExpiresAt != nil || entry.ReleaseKey != "other-release" {
		t.Fatalf("existing blocklist entry changed: %+v", entry)
	}
	if err := upgraded.Transact(ctx, func(tx *Tx) error { return tx.Catalog.Item.UpdateOneID(movie.ID).SetRuntimeMin(120).Exec(ctx) }); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.QualitySize.Create().SetID("WEBDL-1080p").SetMinMBPerMinute(0).SetPreferredMBPerMinute(0).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.EvaluationSettings.Create().SetID("movie").SetMinimumFreeBytes(1024).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.ReleaseDecision.Create().SetReleaseKey("new-release").SetIndexerID("fixture").SetTitle("Synthetic").
		SetTargetKind(releasedecision.TargetKindSlot).SetItemID(7).SetSlot("1080p").SetItemIds([]int{7}).SetGainItemIds([]int{}).
		SetVerdict(releasedecision.VerdictReject).SetCodes([]string{"SizeOutOfRange"}).SetParams([]model.EvaluationFinding{}).
		SetProfileGen(1).SetLibraryGen(0).SetSource(releasedecision.SourceSearch).Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
