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

	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store/ent"
)

// TestUpgradeToIdentityScopes applies every migration before the identity
// scopes one, adds users of three roles, then opens the store so the
// migration runs as an upgrade (RDM-001: additive tables plus a backfill).
func TestUpgradeToIdentityScopes(t *testing.T) {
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
	scopes := ""
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") || scopes != "" {
			continue
		}
		if strings.HasSuffix(name, "_identity_scopes.sql") {
			scopes = name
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
	if scopes == "" {
		t.Fatal("identity scopes migration missing")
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
	created := time.Now().UTC().Add(-time.Hour)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, kind, username, username_folded, role, password_hash, disabled, principal_version, created_at, updated_at)
			VALUES ('01937000-0000-7000-8000-000000000001', 'human', 'Owner', 'owner', 'owner', '$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$a2V5', false, 3, ?, ?)`, []any{created, created}},
		{`INSERT INTO users (id, kind, username, username_folded, role, password_hash, disabled, principal_version, created_at, updated_at)
			VALUES ('01937000-0000-7000-8000-000000000002', 'human', 'Viewer', 'viewer', 'viewer', '$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$a2V5', true, 1, ?, ?)`, []any{created, created}},
		{`INSERT INTO users (id, kind, username, username_folded, role, permissions, disabled, principal_version, created_at, updated_at)
			VALUES ('01937000-0000-7000-8000-000000000003', 'service', 'scraper', 'scraper', 'service', '["metrics:read"]', false, 2, ?, ?)`, []any{created, created}},
		{"INSERT INTO sessions (id, expires_at, user_id, principal_version) VALUES ('session-hash', ?, '01937000-0000-7000-8000-000000000001', 3)", []any{created.Add(2 * time.Hour)}},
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
	// Users, their versions and sessions are untouched: existing sign-ins
	// keep working across the upgrade.
	owner, err := upgraded.Catalog.User.Get(ctx, "01937000-0000-7000-8000-000000000001")
	if err != nil || owner.PrincipalVersion != 3 || owner.Role != "owner" {
		t.Fatalf("user changed: %v (%v)", owner, err)
	}
	if row, err := upgraded.Catalog.Session.Get(ctx, "session-hash"); err != nil || row.PrincipalVersion != 3 {
		t.Fatalf("session changed: %v (%v)", row, err)
	}
	// Each user's role became one unscoped manual assignment; only the
	// Owner's includes adult content (IAM-066).
	rows, err := upgraded.Catalog.RoleAssignment.Query().Order(ent.Asc("user_id")).All(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("assignments %v (%v)", rows, err)
	}
	want := []struct {
		user, role string
		adult      bool
	}{
		{"01937000-0000-7000-8000-000000000001", "owner", true},
		{"01937000-0000-7000-8000-000000000002", "viewer", false},
		{"01937000-0000-7000-8000-000000000003", "service", false},
	}
	for i, row := range rows {
		if row.UserID != want[i].user || string(row.Role) != want[i].role || row.Adult != want[i].adult ||
			row.Source != "manual" || len(row.Kinds) != 0 || len(row.LibraryGroups) != 0 || row.Ownership != nil ||
			row.CreatedAt.Sub(created).Abs() > time.Second {
			t.Fatalf("assignment %d: %+v", i, row)
		}
	}
	if n, err := upgraded.Catalog.LibraryGroup.Query().Count(ctx); err != nil || n != 0 {
		t.Fatalf("library groups after upgrade: %d (%v)", n, err)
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
