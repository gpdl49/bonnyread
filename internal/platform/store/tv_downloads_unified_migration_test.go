package store

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

const tvDownloadsUnifiedVersion = "20261228120000"

// Upgrading from the previous schema moves every TV download onto downloads
// with one target in its episode's slot, keeps its journal and provenance,
// links an imported download to its library file, and drops tv_downloads. An
// active one still blocks a new grab of its slot (D20, DLD-047, EVL-061).
func TestTVDownloadsUnifiedMigration(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeVersion(t, config, state, tvDownloadsUnifiedVersion)
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('tv-hd',?,?,'tv','HD','video','tv','HD')`, []any{at, at}},
			{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('tv-root','/library/tv','tv','00000000-0000-4000-8000-000000000001',?)`, []any{at}},
			{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'TV','tv','[]','WEBDL-1080p',?,?)`, []any{at, at}},
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (100,?,?,'series','Show','show','show')`, []any{at, at}},
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,number,parent_id) VALUES (101,?,?,'season','Season 1','season 1','season1',1,100)`, []any{at, at}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,container_id) VALUES (200,?,?,'episode','One','one',1,101)`, []any{at, at}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,container_id) VALUES (201,?,?,'episode','Two','two',2,101)`, []any{at, at}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (400,?,?,'series','tv','standard',100)`, []any{at, at}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'Show',50,400,'tv-hd','tv-root')`, []any{at, at}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (420,?,?,true,200,410,'tv-hd')`, []any{at, at}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (421,?,?,true,201,410,'tv-hd')`, []any{at, at}},
			{`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,sha256,state,root_folder_id,title_slot_id) VALUES (500,?,?,'Show/Season 1/E01.mkv',42,'ab12','present','tv-root',410)`, []any{at, at}},
			{`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (510,?,500,420)`, []any{at}},
			{`INSERT INTO tv_downloads (id,created_at,updated_at,item_slot_id,active_item_slot_id,release_id,indexer_id,release_title,release_size_bytes,nzb_url,phase,detail,add_intent,client_id,root_folder_id,source_path,library_path,sha256,size_bytes,version)
				VALUES ('tv-imported',?,?,420,NULL,'managed:idx:a','idx','Show.S01E01',4242,'https://indexer.invalid/a','imported','library_file_recorded',?,'NZB-1','tv-root','done/a.mkv','Show/Season 1/E01.mkv','ab12',42,5)`, []any{at, at, true}},
			{`INSERT INTO tv_downloads (id,created_at,updated_at,item_slot_id,active_item_slot_id,release_id,indexer_id,release_title,nzb_url)
				VALUES ('tv-active',?,?,421,421,'managed:idx:b','idx','Show.S01E02','https://indexer.invalid/b')`, []any{at, at}},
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
		if tableExists(t, upgraded.State.DB, postgres, "tv_downloads") {
			t.Error("tv_downloads still exists")
		}
		imported := c.Download.GetX(ctx, "tv-imported")
		if items, err := downloadrow.DownloadItemIDs(ctx, c, imported.ID); err != nil || len(items) != 1 || items[0] != 200 {
			t.Errorf("imported download items = %v, %v", items, err)
		}
		if imported.Phase != download.PhaseImported || imported.Version != 5 || !imported.AddIntent ||
			imported.IndexerID == nil || *imported.IndexerID != "idx" || imported.ReleaseSizeBytes == nil || *imported.ReleaseSizeBytes != 4242 ||
			imported.RootFolderID == nil || *imported.RootFolderID != "tv-root" || imported.LibraryPath != "Show/Season 1/E01.mkv" ||
			imported.SourcePath != "done/a.mkv" || imported.Sha256 != "ab12" || imported.SizeBytes != 42 || imported.ClientID != "NZB-1" ||
			imported.CreatedAt == nil || !imported.CreatedAt.Equal(at) {
			t.Errorf("imported download = %+v", imported)
		}
		targets := c.DownloadTarget.Query().Order(downloadtarget.ByDownloadID()).AllX(ctx)
		if len(targets) != 2 {
			t.Fatalf("targets = %+v", targets)
		}
		if got := targets[0]; got.DownloadID != "tv-active" || got.ItemSlotID != 421 || got.ItemID != 201 ||
			got.SlotDefinitionID != "tv-hd" || got.Outcome != downloadtarget.OutcomePending || got.MediaFileID != nil {
			t.Errorf("active target = %+v", got)
		}
		if got := targets[1]; got.DownloadID != "tv-imported" || got.ItemSlotID != 420 || got.Outcome != downloadtarget.OutcomeImported ||
			got.MediaFileID == nil || *got.MediaFileID != 500 {
			t.Errorf("imported target = %+v", got)
		}
		if f := c.CatalogFile.GetX(ctx, 500); f.DownloadID == nil || *f.DownloadID != "tv-imported" {
			t.Errorf("file download = %v", f.DownloadID)
		}
		if n := c.DownloadTarget.Query().Where(downloadrow.InFlightTargets(420, 421)).CountX(ctx); n != 1 {
			t.Errorf("in-flight targets = %d, want the active download only", n)
		}
	})
}
