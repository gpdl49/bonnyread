package store

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

const downloadTargetsVersion = "20261228020000"

// openBeforeVersion opens an empty database migrated to the migration right
// before version, with River's tables.
func openBeforeVersion(t *testing.T, config DatabaseConfig, state, version string) (*sql.DB, func() error) {
	t.Helper()
	ctx := t.Context()
	engine := dialect.SQLite
	var db *sql.DB
	var closeDB func() error
	if config.IsPostgres() {
		engine = dialect.Postgres
		pool, pg, err := config.openPostgres(ctx)
		if err != nil {
			t.Fatal(err)
		}
		db, closeDB = pg, func() error { err := pg.Close(); pool.Close(); return err }
	} else {
		lite, err := storage.Open(ctx, state)
		if err != nil {
			t.Fatal(err)
		}
		db, closeDB = lite.DB, lite.Close
	}
	dir, err := catalogMigrationDir(engine)
	if err != nil {
		t.Fatal(err)
	}
	files, err := dir.Files()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(files, func(file migrate.File) bool { return file.Version() == version })
	if at < 1 {
		t.Fatalf("missing migration %s", version)
	}
	if err := migrateCatalogDialect(ctx, db, engine, files[at-1].Version()); err != nil {
		t.Fatal(err)
	}
	if err := migrateTestRiver(ctx, db, config.IsPostgres()); err != nil {
		t.Fatal(err)
	}
	return db, closeDB
}

// Upgrading from the previous schema gives every movie Download one target:
// its movie item in the ItemSlot's slot, imported with the journaled library
// file when the Download imported, else pending (D20, DLD-047).
func TestDownloadTargetsMigrationBackfillsMovieDownloads(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeVersion(t, config, state, downloadTargetsVersion)
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		now := time.Now().UTC()
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('movie-hd',?,?,'movie','HD','video','movie','HD')`, []any{now, now}},
			{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('movies','/library/movies','movie','00000000-0000-4000-8000-000000000001',?)`, []any{now}},
			{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'Movies','movie','[]','WEBDL-1080p',?,?)`, []any{now, now}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (500,?,?,'movie','One','one','unknown',0,'stub')`, []any{now, now}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (501,?,?,'movie','Two','two','unknown',0,'stub')`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (400,?,?,'movie','movie',500)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (401,?,?,'movie','movie',501)`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'One (2001)',50,400,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (411,?,?,'Two (2002)',50,401,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (420,?,?,true,500,410,'movie-hd')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (421,?,?,true,501,411,'movie-hd')`, []any{now, now}},
			{`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,state,root_folder_id,title_slot_id) VALUES (600,?,?,'One (2001)/one.mkv',42,'present','movies',410)`, []any{now, now}},
			{`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,state,root_folder_id,title_slot_id) VALUES (601,?,?,'One (2001)/other.mkv',43,'present','movies',410)`, []any{now, now}},
			{`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (610,?,600,420)`, []any{now}},
			{`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (611,?,601,420)`, []any{now}},
			{`INSERT INTO downloads (id,item_id,item_slot_id,release_title,release_id,nzb_url,phase,library_path) VALUES ('imported',500,420,'One','r1','https://indexer.invalid/1','imported','One (2001)/one.mkv')`, nil},
			{`INSERT INTO downloads (id,item_id,release_title,release_id,nzb_url,phase) VALUES ('failed',500,'One','r2','https://indexer.invalid/2','failed')`, nil},
			{`INSERT INTO downloads (id,item_id,item_slot_id,release_title,release_id,nzb_url,phase) VALUES ('active',501,421,'Two','r3','https://indexer.invalid/3','downloading')`, nil},
		} {
			if _, err := db.ExecContext(ctx, Bind(postgres, statement.query), statement.args...); err != nil {
				t.Fatalf("%s: %v", statement.query, err)
			}
		}
		open = false
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		c := upgraded.Catalog
		targets := c.DownloadTarget.Query().Order(downloadtarget.ByDownloadID()).AllX(ctx)
		if len(targets) != 3 {
			t.Fatalf("targets = %+v", targets)
		}
		want := []struct {
			download string
			item     int64
			outcome  downloadtarget.Outcome
			file     int64
		}{
			{"active", 501, downloadtarget.OutcomePending, 0},
			{"failed", 500, downloadtarget.OutcomePending, 0},
			{"imported", 500, downloadtarget.OutcomeImported, 600},
		}
		for i, w := range want {
			got := targets[i]
			var file int64
			if got.MediaFileID != nil {
				file = *got.MediaFileID
			}
			if got.DownloadID != w.download || got.ItemID != w.item || got.ItemSlotID != w.item-80 || got.SlotDefinitionID != "movie-hd" || got.Outcome != w.outcome || file != w.file {
				t.Errorf("target %d = %+v, want %+v", i, got, w)
			}
		}
		if f := c.CatalogFile.GetX(ctx, 600); f.DownloadID == nil || *f.DownloadID != "imported" {
			t.Errorf("imported file download = %v", f.DownloadID)
		}
		if f := c.CatalogFile.GetX(ctx, 601); f.DownloadID != nil {
			t.Errorf("other file download = %v", *f.DownloadID)
		}
	})
}

// Dropping downloads.item_id first gives a Download that still has no target
// one on its item's first slot, and keeps the targets it already has
// (D20, DLD-047).
func TestDropDownloadItemMigrationKeepsEveryItem(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeVersion(t, config, state, "20261229140000")
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		now := time.Now().UTC()
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('movie-hd',?,?,'movie','HD','video','movie','HD')`, []any{now, now}},
			{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('movies','/library/movies','movie','00000000-0000-4000-8000-000000000001',?)`, []any{now}},
			{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'Movies','movie','[]','WEBDL-1080p',?,?)`, []any{now, now}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (500,?,?,'movie','One','one','unknown',0,'stub')`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (400,?,?,'movie','movie',500)`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'One (2001)',50,400,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (420,?,?,true,500,410,'movie-hd')`, []any{now, now}},
			{`INSERT INTO downloads (id,item_id,release_title,release_id,nzb_url,phase) VALUES ('untargeted',500,'One','r1','https://indexer.invalid/1','downloading')`, nil},
			{`INSERT INTO downloads (id,item_id,release_title,release_id,nzb_url,phase) VALUES ('targeted',500,'One','r2','https://indexer.invalid/2','failed')`, nil},
			{`INSERT INTO download_targets (download_id,item_id,slot_definition_id,item_slot_id,outcome,created_at) VALUES ('targeted',500,'movie-hd',420,'skipped',?)`, []any{now}},
		} {
			if _, err := db.ExecContext(ctx, Bind(postgres, statement.query), statement.args...); err != nil {
				t.Fatalf("%s: %v", statement.query, err)
			}
		}
		open = false
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		c := upgraded.Catalog
		targets := c.DownloadTarget.Query().Order(downloadtarget.ByDownloadID()).AllX(ctx)
		if len(targets) != 2 || targets[0].DownloadID != "targeted" || targets[0].Outcome != downloadtarget.OutcomeSkipped ||
			targets[1].DownloadID != "untargeted" || targets[1].ItemSlotID != 420 || targets[1].Outcome != downloadtarget.OutcomePending {
			t.Fatalf("targets = %+v", targets)
		}
		if item, err := downloadrow.DownloadItemID(ctx, c, "untargeted"); err != nil || item != 500 {
			t.Errorf("untargeted item = %d, %v", item, err)
		}
	})
}
