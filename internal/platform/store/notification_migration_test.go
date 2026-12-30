package store

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
)

func TestUpgradeCurrentSchemaToNotifications(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	state, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	current, err := embeddedMigrationDir()
	if err != nil {
		t.Fatal(err)
	}
	files, err := current.Files()
	if err != nil {
		t.Fatal(err)
	}
	previous := &migrate.MemDir{}
	found := false
	for _, file := range files {
		if strings.HasSuffix(file.Name(), "_notifications.sql") {
			found = true
			break
		}
		if err := previous.WriteFile(file.Name(), file.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if !found {
		t.Fatal("notification migration missing")
	}
	checksum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(previous, checksum); err != nil {
		t.Fatal(err)
	}

	tx, err := state.DB.BeginTx(ctx, nil)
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
		`INSERT INTO events (id, type, topic, data, created_at) VALUES (7, 'job', 'jobs', '{"type":"job"}', '2026-12-14 10:00:00')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := state.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'notification_targets'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("notification schema already exists: %d (%v)", tables, err)
	}
	queue, err := rivermigrate.New(riversqlite.New(state.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	// The legacy movie drop needs a root and a profile to place the movie.
	bootstrapLegacyMovieRoot(t, state.DB, false)
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if movie, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog); err != nil || movie.MetadataID != "tmdb:5" {
		t.Fatalf("existing movie changed: %v (%v)", movie, err)
	}
	if event, err := upgraded.Catalog.Event.Get(ctx, 7); err != nil || event.Type != "job" {
		t.Fatalf("existing outbox event changed: %v (%v)", event, err)
	}
	if err := upgraded.Catalog.NotificationTarget.Create().SetID("fixture").SetName("Fixture").
		SetImpl(notificationtarget.ImplWebhook).SetUrls([]string{"http://127.0.0.1"}).
		SetScriptArgs([]string{}).SetSigningSecret("synthetic").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.NotificationSubscription.Create().SetTargetID("fixture").SetEventPattern(contract.FileImported).
		SetFilter(contract.Filter{Slots: []string{"1080p"}}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.NotificationDelivery.Create().SetTargetID("fixture").SetEventID("event").
		SetEventType(contract.FileImported).SetDeliveryID("delivery").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Catalog.NotificationTarget.DeleteOneID("fixture").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if count, err := upgraded.Catalog.NotificationDelivery.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("delivery was not cascaded: %d (%v)", count, err)
	}
	if count, err := upgraded.Catalog.NotificationSubscription.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("subscription was not cascaded: %d (%v)", count, err)
	}
}
