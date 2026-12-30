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
	"strings"
	"testing"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// The legacy movie tables are dropped only when every movie has a root folder
// to move to, so a catalog from ab28fb1 upgrades after an earlier build
// created its root folders (RDM-005, D25).
func TestRootFolderUpgradeFromAB28FB1(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, true)
	legacyRootID := libraryadoption.LegacyRootID(config.AdoptionRoots[0])
	createLegacyRootCatalog(t, config, legacyRootID, true)
	app, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	roots, err := app.ListRootFolders(ctx)
	if err != nil || len(roots.Roots) != 2 {
		t.Fatalf("backfilled roots = %+v, %v", roots, err)
	}
	root, err := libraryroots.DefaultMovieRoot(ctx, app.store.Catalog)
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
	sizes := map[string]int64{}
	for _, file := range testMovieFiles(t, app.store, 0) {
		if file.Path != "Harbor.mkv" {
			t.Fatalf("upgraded file = %v", file)
		}
		sizes[file.RootFolderID] = file.SizeBytes
	}
	if len(sizes) != 2 || sizes[root.ID] != 42 || sizes[legacyRootID] != 84 {
		t.Fatalf("upgraded files by root = %v", sizes)
	}
	selected, err := app.GetNamingAssignment(ctx, "")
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

// Without a root folder the movies cannot be moved, so the upgrade is refused
// and nothing changes.
func TestUpgradeFromAB28FB1WithoutRootFoldersIsRefused(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, true)
	createLegacyRootCatalog(t, config, libraryadoption.LegacyRootID(config.AdoptionRoots[0]), false)
	app, err := Open(ctx, config)
	if err == nil {
		_ = app.Close()
		t.Fatal("upgrade succeeded")
	}
	for _, want := range []string{"2 legacy movies cannot be moved", `"Harbor"`, `"Adopted"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal lacks %q: %v", want, err)
		}
	}
	state, err := storage.Open(ctx, config.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	var movies, files int
	if err := state.DB.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM movies), (SELECT count(*) FROM media_files)").Scan(&movies, &files); err != nil ||
		movies != 2 || files != 2 {
		t.Fatalf("legacy rows after refusal = %d movies, %d files, %v", movies, files, err)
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

// createLegacyRootCatalog writes an ab28fb1 catalog with a managed and an
// adopted movie. With rootFolders it also has the root folder tables and rows
// that a later build created for them.
func createLegacyRootCatalog(t *testing.T, config Config, adoptionRootID string, rootFolders bool) {
	t.Helper()
	ctx := t.Context()
	state, err := storage.Open(ctx, config.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	old := &migrate.MemDir{}
	// Catalog schema at ab28fb14f9eab77ca3fe64ddbc6a77353f08e3ad.
	names := []string{"20261212161723_first_live.sql", "20261212165440_library_adoption.sql", "20261214082653_naming_schemes.sql"}
	if rootFolders {
		names = append(names, "20261214151948_root_folders.sql")
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join("../platform/store/migrations", name))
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
	if rootFolders {
		// One statement per call: SQLite numbers the placeholders per statement.
		_, err = tx.ExecContext(ctx, `
			INSERT INTO root_folders (id, path, media_kind, marker, default_import, read_only, legacy_unmarked, created_at)
			  VALUES (?, ?, 'movie', ?, true, false, false, CURRENT_TIMESTAMP), (?, ?, 'movie', ?, false, true, true, CURRENT_TIMESTAMP)`,
			libraryroots.LegacyLibraryRootID, config.LibraryDir, uuid.NewString(), adoptionRootID, config.AdoptionRoots[0], uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE media_files SET root_id = ? WHERE root_id = ''", libraryroots.LegacyLibraryRootID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO root_folder_bootstraps (id) VALUES (?)", libraryroots.RootFolderBootstrapID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
