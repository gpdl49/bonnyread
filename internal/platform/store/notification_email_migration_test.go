package store

import (
	"io/fs"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

// The notification_email migration rebuilds notification_targets to add the
// email settings, write-only SMTP credentials and template overrides.
// Existing targets, subscriptions and deliveries survive unchanged.
func TestNotificationEmailMigrationFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261216080000_library_scan.sql"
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
	executor, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO notification_targets (id, name, impl, owner_user_id, enabled, urls, signing_secret, script_path, script_args, script_timeout, min_severity, failures, last_error, version)
		    VALUES ('hook', 'Hook', 'webhook', '', true, '["http://127.0.0.1/hook"]', 'synthetic-signing-secret-of-32-bytes', '', '[]', 60, 'warning', 2, 'receiver_rejected', 3)`,
		`INSERT INTO notification_subscriptions (target_id, event_pattern, filter) VALUES ('hook', 'file.*', '{"slots":["1080p"]}')`,
		`INSERT INTO notification_deliveries (target_id, event_id, event_type, delivery_id, test, attempt, status, error, output, updated_at)
		    VALUES ('hook', 'event', 'file.imported', 'delivery', false, 1, 'retrying', 'receiver_rejected', '', '2026-12-16 08:00:00')`,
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
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	old = nil

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	hook, err := upgraded.Catalog.NotificationTarget.Query().WithSubscriptions().WithDeliveries().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hook.ID != "hook" || hook.Impl != notificationtarget.ImplWebhook || hook.SigningSecret != "synthetic-signing-secret-of-32-bytes" ||
		hook.Failures != 2 || hook.Version != 3 || len(hook.Urls) != 1 || hook.SMTPUsername != "" || hook.SMTPPassword != "" ||
		hook.Email.Host != "" || len(hook.Templates) != 0 || len(hook.Edges.Subscriptions) != 1 || len(hook.Edges.Deliveries) != 1 ||
		hook.Edges.Subscriptions[0].Filter.Slots[0] != "1080p" {
		t.Fatalf("webhook target changed: %+v subs=%+v deliveries=%d urls=%d", hook, hook.Edges.Subscriptions, len(hook.Edges.Deliveries), len(hook.Urls))
	}
	if err := upgraded.Catalog.NotificationTarget.Create().SetID("mail").SetName("Mail").SetImpl(notificationtarget.ImplEmail).
		SetUrls([]string{}).SetScriptArgs([]string{}).SetEmail(contract.Email{Host: "localhost", Port: 25, Security: contract.SecurityNone,
		From: "a@example.invalid", To: []string{"b@example.invalid"}}).SetSMTPPassword("synthetic").
		SetTemplates([]contract.Template{{EventType: contract.Test, Subject: "s", Text: "t"}}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	mail, err := upgraded.Catalog.NotificationTarget.Get(ctx, "mail")
	if err != nil || mail.Email.Host != "localhost" || mail.SMTPPassword != "synthetic" || len(mail.Templates) != 1 {
		t.Fatalf("email target = %+v (%v)", mail, err)
	}
	// Cascades still apply after the rebuild.
	if err := upgraded.Catalog.NotificationTarget.DeleteOneID("hook").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := upgraded.Catalog.NotificationDelivery.Query().Count(ctx); err != nil || n != 0 {
		t.Fatalf("deliveries after delete = %d (%v)", n, err)
	}
}
