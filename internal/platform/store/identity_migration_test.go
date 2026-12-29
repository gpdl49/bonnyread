package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
)

// TestUpgradeNamingCatalogForIdentity applies the identity migration to a
// catalog at the previous schema (naming schemes) with an Owner and a live
// session. Existing rows survive; the old session has no user, so the
// application refuses it until the Owner signs in again.
func TestUpgradeNamingCatalogForIdentity(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	previous := &migrate.MemDir{}
	for _, name := range []string{"20261212161723_first_live.sql", "20261212165440_library_adoption.sql", "20261214082653_naming_schemes.sql"} {
		data, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := previous.WriteFile(name, data); err != nil {
			t.Fatal(err)
		}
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
		{"INSERT INTO servers (instance_id, owner_name, owner_hash, owner_salt) VALUES ('instance', 'owner', x'01', x'02')", nil},
		{"INSERT INTO sessions (id, expires_at) VALUES ('old-session-hash', ?)", []any{expires}},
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
	server, err := upgraded.Catalog.Server.Query().Only(ctx)
	if err != nil || server.OwnerName != "owner" || string(server.OwnerHash) != "\x01" {
		t.Fatalf("server row changed: %v (%v)", server, err)
	}
	row, err := upgraded.Catalog.Session.Query().Where(session.IDEQ("old-session-hash")).Only(ctx)
	if err != nil || row.UserID != "" || row.PrincipalVersion != 0 || !row.ExpiresAt.Equal(expires.Truncate(time.Second)) && !row.ExpiresAt.Equal(expires) {
		t.Fatalf("session row changed: %+v (%v)", row, err)
	}
	for _, table := range []string{"users", "api_keys", "audit_events", "login_challenges", "totp_secrets", "totp_recovery_codes"} {
		var count int
		if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("table %s: %d rows (%v)", table, count, err)
		}
	}
	snapshots, err := filepath.Glob(filepath.Join(dir, "backups", "pre-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	// The snapshot is named after the first migration pending on the old
	// catalog, which is not necessarily the identity migration.
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	firstPending := ""
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".sql") && name > "20261214082653_naming_schemes.sql" {
			firstPending = strings.SplitN(name, "_", 2)[0]
			break
		}
	}
	if len(snapshots) != 1 || firstPending == "" || !strings.Contains(filepath.Base(snapshots[0]), "pre-"+firstPending+"-") {
		t.Fatalf("expected one pre-migration snapshot for migration %s, got %v", firstPending, snapshots)
	}
}
