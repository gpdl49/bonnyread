package store

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestAutograbMigrationFromQualityProfiles(t *testing.T) {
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
	migrations, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (7, 'fixture:movie', 'Synthetic movie', 2024, '1080p')`,
		`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url, phase, detail) VALUES
		    ('old-download', 7, 'Synthetic release', 'fixture-guid', 'http://fixture.invalid/get/one', 'downloading', 'add_acknowledged')`,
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
	// The upgrade is additive: existing rows are untouched and nothing is
	// backfilled; no slot has a delay until one is chosen.
	if row, err := upgraded.Catalog.Download.Get(ctx, "old-download"); err != nil || row.Phase != "downloading" {
		t.Fatalf("download changed: %+v %v", row, err)
	}
	for name, count := range map[string]func(context.Context) (int, error){
		"delay profiles": upgraded.Catalog.DelayProfile.Query().Count,
		"delay slots":    upgraded.Catalog.DelaySlot.Query().Count,
		"pending grabs":  upgraded.Catalog.PendingGrab.Query().Count,
		"decisions":      upgraded.Catalog.GrabDecision.Query().Count,
	} {
		if n, err := count(ctx); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", name, n, err)
		}
	}
	profile, err := upgraded.Catalog.DelayProfile.Create().SetName("One hour").SetUsenetDelaySeconds(3600).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.DelaySlot.Create().SetMediaKind("movie").SetSlot("1080p").SetDelayProfileID(profile.ID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	// A slot link restricts deleting its delay profile.
	if err := upgraded.Catalog.DelayProfile.DeleteOneID(profile.ID).Exec(ctx); err == nil {
		t.Fatal("deleting a linked delay profile succeeded")
	}
	now := time.Now().UTC()
	// The movie item ids migration gave the fixture movie a movie item.
	fixture, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || fixture.Title != "Synthetic movie" {
		t.Fatalf("fixture movie = %+v, %v", fixture, err)
	}
	if err := upgraded.Catalog.PendingGrab.Create().SetItemID(fixture.ID).SetSlot("1080p").SetReleaseKey("managed:x:y").SetIndexerID("x").
		SetTitle("Synthetic release").SetRelease(model.IndexerRelease{Title: "Synthetic release"}).SetSource("rss").SetReason("delay").
		SetFirstSeenAt(now).SetWindowStart(now).SetDueAt(now.Add(time.Hour)).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	// One hold per (movie, slot, release) (EVL-077).
	if err := upgraded.Catalog.PendingGrab.Create().SetItemID(fixture.ID).SetSlot("1080p").SetReleaseKey("managed:x:y").SetIndexerID("x").
		SetTitle("Synthetic release").SetRelease(model.IndexerRelease{}).SetSource("rss").SetReason("delay").
		SetFirstSeenAt(now).SetWindowStart(now).SetDueAt(now).Exec(ctx); err == nil {
		t.Fatal("a duplicate hold was stored")
	}
}
