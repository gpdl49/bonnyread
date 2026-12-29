package store

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// TestUpgradeToLoginThrottles applies every migration before the login
// throttle one, adds identity rows, then opens the store so the migration
// runs as an upgrade. It only adds a table, so existing rows survive.
func TestUpgradeToLoginThrottles(t *testing.T) {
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
	throttles := ""
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") || throttles != "" {
			continue
		}
		if strings.HasSuffix(name, "_login_throttles.sql") {
			throttles = name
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
	if throttles == "" {
		t.Fatal("login throttle migration missing")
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
	expires := time.Now().UTC().Add(time.Hour)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, kind, username, username_folded, role, password_hash, disabled, principal_version, created_at, updated_at)
			VALUES ('01937000-0000-7000-8000-000000000001', 'human', 'Owner', 'owner', 'owner', '$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$a2V5', false, 3, ?, ?)`, []any{expires, expires}},
		{"INSERT INTO sessions (id, expires_at, user_id, principal_version) VALUES ('session-hash', ?, '01937000-0000-7000-8000-000000000001', 3)", []any{expires}},
	} {
		if _, err := tx.ExecContext(ctx, statement.sql, statement.args...); err != nil {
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
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	owner, err := upgraded.Catalog.User.Get(ctx, "01937000-0000-7000-8000-000000000001")
	if err != nil || owner.PrincipalVersion != 3 || owner.Username != "Owner" {
		t.Fatalf("user changed: %v (%v)", owner, err)
	}
	if row, err := upgraded.Catalog.Session.Get(ctx, "session-hash"); err != nil || row.PrincipalVersion != 3 {
		t.Fatalf("session changed: %v (%v)", row, err)
	}
	if n, err := upgraded.Catalog.LoginThrottle.Query().Count(ctx); err != nil || n != 0 {
		t.Fatalf("throttle rows after upgrade: %d (%v)", n, err)
	}
	now := time.Now().UTC()
	create := func() error {
		return upgraded.Catalog.LoginThrottle.Create().SetID("hashed-key").SetFailures(1).SetWindowStart(now).Exec(ctx)
	}
	if err := create(); err != nil {
		t.Fatal(err)
	}
	if err := create(); !ent.IsConstraintError(err) {
		t.Fatalf("duplicate throttle key allowed: %v", err)
	}
	versions, err := SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	var revisions int
	if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM bonnyread_atlas_revisions").Scan(&revisions); err != nil || revisions != len(versions) {
		t.Fatalf("revisions %d (%v), want %d", revisions, err, len(versions))
	}
}
