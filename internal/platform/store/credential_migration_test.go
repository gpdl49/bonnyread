package store

import (
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
)

func TestCredentialUpgradeFromPreviousSchema(t *testing.T) {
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
		return strings.HasSuffix(file.Name(), "_metadata_credentials.sql")
	})
	if previous <= 0 {
		t.Fatal("missing the metadata credentials migration or its predecessors")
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO torrent_clients (id, url, mode, username, secret)
		VALUES ('movie', 'http://127.0.0.1:8080', 'cookie', 'u', 'synthetic-existing-secret')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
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
	if existing, err := upgraded.Catalog.TorrentClient.Get(ctx, "movie"); err != nil || existing.Secret != "synthetic-existing-secret" {
		t.Fatalf("existing settings did not survive migration: %v", err)
	}
	if count, err := upgraded.Catalog.Credential.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("new credential count = %d (%v)", count, err)
	}
	row, err := upgraded.Catalog.Credential.Create().SetSource("tvdb").SetOrigin(credential.OriginUser).
		SetKind(credential.KindAPIKey).SetSecret("synthetic-write-only-key").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != credential.StatusUnknown || row.ExpiresAt != nil || row.LastValidatedAt != nil {
		t.Fatalf("defaults: status=%s", row.Status)
	}
	if shown := row.String(); strings.Contains(shown, row.Secret) {
		t.Fatal("ent exposed the credential secret")
	}
	// One row per (source, origin, kind).
	err = upgraded.Catalog.Credential.Create().SetSource("tvdb").SetOrigin(credential.OriginUser).
		SetKind(credential.KindAPIKey).SetSecret("synthetic-duplicate").Exec(ctx)
	if !ent.IsConstraintError(err) {
		t.Fatalf("duplicate credential: err = %v", err != nil)
	}
	if err := upgraded.Catalog.Credential.Create().SetSource("tvdb").SetOrigin(credential.OriginProject).
		SetKind(credential.KindToken).SetSecret("synthetic-token").Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
