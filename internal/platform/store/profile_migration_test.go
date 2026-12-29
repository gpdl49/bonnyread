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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
)

func TestQualityProfileMigrationFromSharedBase(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261215100553_identity_scopes.sql"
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
		    ('old-download', 7, 'Synthetic release', 'fixture-guid', 'http://fixture.invalid/get/one', 'failed', 'add_rejected')`,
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
	if err != nil || len(search.Releases) != 1 || search.Releases[0].Evaluation != nil || !search.Releases[0].Accepted {
		t.Fatalf("legacy search changed: %v %v", search, err)
	}
	// The seed reproduces the pre-profile fixture behaviour: only
	// WEBDL-1080p, with H.264 preferred, linked to the movie 1080p slot.
	link, err := upgraded.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie),
		slotprofile.SlotEQ("1080p")).WithQualityProfile().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	profile := link.Edges.QualityProfile
	var allowed []string
	for _, item := range profile.Items {
		if item.Allowed {
			allowed = append(allowed, item.Qualities...)
		}
	}
	if profile.Cutoff != "WEBDL-1080p" || len(allowed) != 1 || allowed[0] != "WEBDL-1080p" || profile.CreatedAt.IsZero() {
		t.Fatalf("seeded profile: %+v", profile)
	}
	scores, err := upgraded.Catalog.ProfileScore.Query().WithCustomFormat().All(ctx)
	if err != nil || len(scores) != 1 || scores[0].Score != 10 || scores[0].Domain != "*" || scores[0].Edges.CustomFormat.Name != "H.264" {
		t.Fatalf("seeded scores: %+v %v", scores, err)
	}
	conditions, err := upgraded.Catalog.CustomFormatCondition.Query().All(ctx)
	if err != nil || len(conditions) != 1 || conditions[0].Type != "codec" || len(conditions[0].Payload.Values) != 1 {
		t.Fatalf("seeded conditions: %+v %v", conditions, err)
	}
	// Downloads that failed before the blocklist existed are not backfilled.
	if count, err := upgraded.Catalog.Blocklist.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("blocklist backfilled: %d %v", count, err)
	}
	// A linked profile cannot be deleted under the slot link (restrict).
	if err := upgraded.Catalog.QualityProfile.DeleteOneID(profile.ID).Exec(ctx); err == nil {
		t.Fatal("deleting a linked profile succeeded")
	}
}
