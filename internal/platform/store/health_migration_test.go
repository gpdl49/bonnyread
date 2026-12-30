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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

// TestUpgradeNamingSchemaToHealthIssues applies every migration before the
// health one, adds data, then opens the store so the health migration runs
// as an upgrade. The migration only adds a table, so existing rows survive.
func TestUpgradeNamingSchemaToHealthIssues(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	previous := &migrate.MemDir{}
	health := ""
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_health_issues.sql") {
			health = entry.Name()
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		// The old catalog holds only the migrations that precede the health
		// migration; later ones apply during the upgrade under test.
		if !strings.HasSuffix(name, ".sql") || health == "" || name >= health {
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
	if health == "" {
		t.Fatal("health migration missing")
	}
	checksum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(previous, checksum); err != nil {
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
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (5, 'tmdb:5', 'Fixture Movie', 2024, '1080p')`,
		`INSERT INTO events (id, type, topic, data, created_at) VALUES (7, 'job', 'jobs', '{"type":"job","id":"1","state":"queued"}', '2026-12-14 10:00:00')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := old.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'health_issues'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("health table exists before the upgrade: %d (%v)", tables, err)
	}
	riverMigrator, err := rivermigrate.New(riversqlite.New(old.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := riverMigrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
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
	if err != nil || movie.MetadataID != "tmdb:5" {
		t.Fatalf("movie changed: %v (%v)", movie, err)
	}
	if event, err := upgraded.Catalog.Event.Get(ctx, 7); err != nil || event.Type != "job" {
		t.Fatalf("event changed: %v (%v)", event, err)
	}
	now := time.Now().UTC()
	create := func() error {
		return upgraded.Catalog.HealthIssue.Create().SetCheckID("jobs").SetCode("platform.job_backlog").SetSubject("queue").
			SetSeverity(healthissue.SeverityWarning).SetFirstSeen(now).SetLastSeen(now).Exec(ctx)
	}
	if err := create(); err != nil {
		t.Fatal(err)
	}
	if err := create(); !ent.IsConstraintError(err) {
		t.Fatalf("second active cluster issue allowed: %v", err)
	}
	if _, err := upgraded.Catalog.HealthIssue.Update().SetResolvedAt(now).Save(ctx); err != nil {
		t.Fatal(err)
	}
	if err := create(); err != nil {
		t.Fatalf("issue cannot be raised again after resolution: %v", err)
	}
	versions, err := SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	var revisions int
	if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM bonnyread_atlas_revisions").Scan(&revisions); err != nil || revisions != len(versions) {
		t.Fatalf("revisions %d (%v), want %d", revisions, err, len(versions))
	}
	if !slices.Contains(versions, strings.TrimSuffix(health, "_health_issues.sql")) {
		t.Fatalf("health migration %s is not among the applied versions %v", health, versions)
	}
}
