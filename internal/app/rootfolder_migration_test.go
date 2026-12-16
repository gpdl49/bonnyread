package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/gob"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/libraryadoption"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/storage"
)

func TestRootFolderUpgradeFromAB28FB1(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, true)
	legacyRootID := libraryadoption.LegacyRootID(config.AdoptionRoots[0])
	createLegacyRootCatalog(t, config.StateDir, legacyRootID)
	app, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	roots, err := app.ListRootFolders(ctx)
	if err != nil || len(roots.Roots) != 2 {
		t.Fatalf("backfilled roots = %+v, %v", roots, err)
	}
	root, err := defaultMovieRoot(ctx, app.store.Catalog)
	// naming_assignments is dropped before the root bootstrap runs (pre-release,
	// see docs/decisions.md), so the legacy selection is not carried over.
	if err != nil || root.Path != config.LibraryDir || root.DefaultNamingSchemeID != nil {
		t.Fatalf("backfilled default = %v, %v", root, err)
	}
	legacy, err := app.store.Catalog.RootFolder.Get(ctx, legacyRootID)
	if err != nil || !legacy.ReadOnly || !legacy.LegacyUnmarked || legacy.Path != config.AdoptionRoots[0] {
		t.Fatalf("backfilled adoption root = %v, %v", legacy, err)
	}
	if _, err := os.Stat(filepath.Join(legacy.Path, placement.RootMarker)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("bootstrap modified the legacy read-only root: %v", err)
	}
	for id, want := range map[int]string{1: root.ID, 2: legacyRootID} {
		file, err := app.store.Catalog.MediaFile.Get(ctx, id)
		if err != nil || file.RootID != want || file.Path != "Harbor.mkv" {
			t.Fatalf("upgraded file %d = %v, %v", id, file, err)
		}
	}
	selected, err := app.GetNamingAssignment(ctx)
	if err != nil || !selected.SchemeId.IsNull() {
		t.Fatalf("assignment after upgrade = %+v, %v", selected, err)
	}
	var tables int
	if err := app.store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE tbl_name = 'naming_assignments'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("naming_assignments objects after upgrade = %d, %v", tables, err)
	}
	if _, err := app.store.Catalog.NamingScheme.Get(ctx, "ns_legacy"); err != nil {
		t.Fatalf("legacy scheme after upgrade: %v", err)
	}
}

type fixtureAtlasLedger struct {
	migrate.NopRevisionReadWriter
	tx *sql.Tx
}

func (fixtureAtlasLedger) Ident() *migrate.TableIdent {
	return &migrate.TableIdent{Name: "bonnyread_atlas_revisions"}
}

func (ledger fixtureAtlasLedger) WriteRevision(ctx context.Context, revision *migrate.Revision) error {
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(revision); err != nil {
		return err
	}
	_, err := ledger.tx.ExecContext(ctx, "INSERT OR REPLACE INTO bonnyread_atlas_revisions VALUES (?, ?)", revision.Version, encoded.Bytes())
	return err
}

func createLegacyRootCatalog(t *testing.T, stateDir, adoptionRootID string) {
	t.Helper()
	ctx := t.Context()
	state, err := storage.Open(ctx, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	old := &migrate.MemDir{}
	// Catalog schema at ab28fb14f9eab77ca3fe64ddbc6a77353f08e3ad.
	for _, name := range []string{"20261212161723_first_live.sql", "20261212165440_library_adoption.sql", "20261214082653_naming_schemes.sql"} {
		data, err := os.ReadFile(filepath.Join("../store/migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := old.WriteFile(name, data); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := old.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(old, sum); err != nil {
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
	executor, err := migrate.NewExecutor(driver, old, fixtureAtlasLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO naming_schemes (id, kind, name, templates, options, created_at, updated_at)
		  VALUES ('ns_legacy', 'movie', 'Legacy', '{"containerFolder":"Legacy","file":"{Movie Title}"}',
			'{"rename":true,"colonMode":"smart","illegalMode":"replace"}', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO naming_assignments (scope, scope_ref, scheme_id, updated_at) VALUES ('root_folder','library','ns_legacy',CURRENT_TIMESTAMP);
		INSERT INTO movies (id, metadata_id, title, year, slot, slot_path)
		  VALUES (1,'fixture:managed','Harbor',2024,'1080p',NULL), (2,'library:adopted','Adopted',2024,'1080p','Archive');
		INSERT INTO media_files (id, movie_id, root_id, path, size_bytes, source)
		  VALUES (1,1,'','Harbor.mkv',42,'reindex'), (2,2,?,'Harbor.mkv',84,'library_import');
	`, adoptionRootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
