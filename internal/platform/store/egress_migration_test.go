package store

import (
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
)

func TestOutboundSettingsUpgradeFromSharedBase(t *testing.T) {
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
	for _, file := range files {
		if file.Version() <= "20261215150814" {
			if err := previous.WriteFile(file.Name(), file.Bytes()); err != nil {
				t.Fatal(err)
			}
		}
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
	for _, sql := range []string{
		`INSERT INTO indexers (id, name, driver, base_url, api_key, movie_categories, tags, search_parameters, limits)
		VALUES ('legacy-indexer', 'Legacy indexer', 'newznab', 'http://127.0.0.1', 'synthetic-key', '[2000]', '[]', '{}', '{}')`,
		`INSERT INTO notification_targets (id, name, impl, urls, script_args)
		VALUES ('legacy-target', 'Legacy target', 'webhook', '["http://127.0.0.1"]', '[]')`,
	} {
		if _, err := tx.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()

	row, err := upgraded.Catalog.Indexer.Get(ctx, "legacy-indexer")
	if err != nil || row.ProxyID != nil || row.SolverID != nil || row.APIKey != "synthetic-key" || len(row.MovieCategories) != 1 {
		t.Fatalf("legacy indexer data changed: %v", err)
	}
	target, err := upgraded.Catalog.NotificationTarget.Get(ctx, "legacy-target")
	if err != nil || target.ProxyID != nil || target.Name != "Legacy target" || len(target.Urls) != 1 {
		t.Fatalf("legacy notification data changed: %v", err)
	}
	proxy, err := upgraded.Catalog.EgressProxy.Create().SetID("local-proxy").SetName("Local proxy").
		SetKind(egressproxy.KindHTTP).SetURL("http://127.0.0.1:3128").SetUsername("synthetic-user").
		SetPassword("synthetic-pass").SetIsDefault(true).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	printed := proxy.String()
	if strings.Contains(printed, "synthetic-user") || strings.Contains(printed, "synthetic-pass") {
		t.Fatal("Ent exposed proxy credentials")
	}
	if err := row.Update().SetProxyID(proxy.ID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
