package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

const tvPackDownloadsVersion = "20261229420000"

// Upgrading moves every season pack grab onto a Download under the same ID
// (its NZBFast marker), maps its phase (D30), keeps only its gain claims as
// targets, derives a finished import's targets from its journal, re-points
// the journal at the Download and drops the pack tables. The migrated rows
// then take part in the Download compare-and-swap and InFlight rules.
func TestTVPackDownloadsMigration(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeVersion(t, config, state, tvPackDownloadsVersion)
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, Bind(postgres, query), args...); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		exec(`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('tv-hd',?,?,'tv','HD','video','tv','HD')`, at, at)
		exec(`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('tv-root','/library/tv','tv','00000000-0000-4000-8000-000000000001',?)`, at)
		exec(`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'TV','tv','[]','WEBDL-1080p',?,?)`, at, at)
		exec(`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (100,?,?,'series','Show','show','show')`, at, at)
		exec(`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,number,parent_id) VALUES (101,?,?,'season','Season 1','season 1','season1',1,100)`, at, at)
		exec(`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (400,?,?,'series','tv','standard',100)`, at, at)
		exec(`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'Show',50,400,'tv-hd','tv-root')`, at, at)
		// Episode n is item 200+n-1 in ItemSlot 420+n-1.
		for n := 1; n <= 8; n++ {
			exec(`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,container_id) VALUES (?,?,?,'episode',?,?,?,101)`,
				199+n, at, at, fmt.Sprintf("E%d", n), fmt.Sprintf("e%d", n), n)
			exec(`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (?,?,?,true,?,410,'tv-hd')`,
				419+n, at, at, 199+n)
		}
		// A recorded single-episode file for the partly placed pack, and one
		// multi-episode file for the finished pack.
		exec(`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,sha256,state,root_folder_id,title_slot_id) VALUES (500,?,?,'Show/Season 1/E03.mkv',42,'ab03','present','tv-root',410)`, at, at)
		exec(`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,sha256,state,root_folder_id,title_slot_id) VALUES (501,?,?,'Show/Season 1/E05-E06.mkv',84,'ab56','present','tv-root',410)`, at, at)
		exec(`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (510,?,500,422)`, at)
		exec(`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (511,?,501,424)`, at)
		exec(`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (512,?,501,425)`, at)

		offer := func(targets string) string {
			return `{"TitleSlotID":410,"SeasonID":101,"SeasonNumber":1,"RootID":"tv-root","Path":"Show","SlotDefinitionID":"tv-hd","QualityProfileID":50,"FullSeason":true,"Targets":[` + targets + `]}`
		}
		type grab struct {
			id, phase, detail, client string
			intent                    bool
			version                   int64
			size                      int64
		}
		grabs := []grab{
			{id: "00000000-0000-7000-8000-00000000000a", phase: "prepared", version: 1, size: 9000},
			{id: "00000000-0000-7000-8000-00000000000b", phase: "payload_ready", detail: "history_settled", client: "NZB-b", intent: true, version: 6, size: 9000},
			{id: "00000000-0000-7000-8000-00000000000c", phase: "imported", detail: "library_files_recorded", client: "NZB-c", intent: true, version: 9, size: 0},
			{id: "00000000-0000-7000-8000-00000000000d", phase: "payload_blocked", detail: "unpack_blocked", client: "NZB-d", intent: true, version: 4, size: 9000},
			{id: "00000000-0000-7000-8000-00000000000e", phase: "failed", detail: "add_rejected", intent: true, version: 3, size: 9000},
		}
		offers := map[string]string{
			grabs[0].id: offer(`{"ItemSlotID":420,"Episode":1,"Gain":true},{"ItemSlotID":421,"Episode":2,"Gain":false}`),
			grabs[1].id: offer(`{"ItemSlotID":422,"Episode":3,"Gain":true},{"ItemSlotID":423,"Episode":4,"Gain":true}`),
			grabs[2].id: offer(`{"ItemSlotID":424,"Episode":5,"Gain":true},{"ItemSlotID":425,"Episode":6,"Gain":true}`),
			grabs[3].id: offer(`{"ItemSlotID":426,"Episode":7,"Gain":true}`),
			grabs[4].id: offer(`{"ItemSlotID":427,"Episode":8,"Gain":true}`),
		}
		for i, g := range grabs {
			exec(`INSERT INTO tv_pack_grabs (id,created_at,search_job_id,search_created_at,requester_id,placement_path,release_id,indexer_id,release_title,release_size_bytes,nzb_url,full_season,title_slot_id,season_id,root_folder_id,offer_snapshot,phase,add_intent,version,client_id,held_client_id,detail)
				VALUES (?,?,?,?,'user-1','Show',?,'idx','Show.S01.1080p',?,?,?,410,101,'tv-root',?,?,?,?,?,'',?)`,
				g.id, at, 40+i, at, fmt.Sprintf("managed:idx:pack-%d", i), g.size, "https://indexer.invalid/pack", true,
				offers[g.id], g.phase, g.intent, g.version, g.client, g.detail)
		}
		claim := func(grab string, slot int64, episode int, gain bool) {
			exec(`INSERT INTO tv_pack_grab_targets (grab_id,item_slot_id,episode,gain) VALUES (?,?,?,?)`, grab, slot, episode, gain)
		}
		claim(grabs[0].id, 420, 1, true)
		claim(grabs[0].id, 421, 2, false)
		claim(grabs[1].id, 422, 3, true)
		claim(grabs[1].id, 423, 4, true)
		claim(grabs[3].id, 426, 7, true)
		claim(grabs[4].id, 427, 8, true)
		// The finished pack released its claims; its journal remains.
		exec(`INSERT INTO tv_pack_placements (id,grab_id,ordinal,root_marker,source_path,library_path,sha256,size_bytes,item_slot_ids,file_id,cleaned)
			VALUES ('10000000-0000-4000-8000-000000000001',?,0,'00000000-0000-4000-8000-000000000001','tv/b/E03.mkv','Show/Season 1/E03.mkv','ab03',42,'[422]',500,true)`, grabs[1].id)
		exec(`INSERT INTO tv_pack_placements (id,grab_id,ordinal,root_marker,source_path,library_path,sha256,size_bytes,item_slot_ids,file_id,cleaned)
			VALUES ('10000000-0000-4000-8000-000000000002',?,1,'00000000-0000-4000-8000-000000000001','tv/b/E04.mkv','Show/Season 1/E04.mkv','ab04',42,'[423]',NULL,false)`, grabs[1].id)
		exec(`INSERT INTO tv_pack_placements (id,grab_id,ordinal,root_marker,source_path,library_path,sha256,size_bytes,item_slot_ids,file_id,cleaned)
			VALUES ('10000000-0000-4000-8000-000000000003',?,0,'00000000-0000-4000-8000-000000000001','tv/c/E05-E06.mkv','Show/Season 1/E05-E06.mkv','ab56',84,'[424,425]',501,true)`, grabs[2].id)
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
		for _, table := range []string{"tv_pack_grabs", "tv_pack_grab_targets"} {
			if tableExists(t, upgraded.State.DB, postgres, table) {
				t.Errorf("%s still exists", table)
			}
		}

		wantPhase := []download.Phase{download.PhaseSubmitting, download.PhaseImporting, download.PhaseImported, download.PhaseImportBlocked, download.PhaseFailed}
		wantTargets := [][]int64{{420}, {422, 423}, {424, 425}, {426}, {427}}
		for i, g := range grabs {
			row, err := downloadrow.ReadTVPack(ctx, c, g.id)
			if err != nil {
				t.Fatalf("pack %s: %v", g.id, err)
			}
			pack := row.Edges.TvPack
			if row.Phase != wantPhase[i] || row.Version != g.version || row.AddIntent != g.intent || row.ClientID != g.client ||
				row.Detail != g.detail || row.ReleaseTitle != "Show.S01.1080p" || row.NzbURL != "https://indexer.invalid/pack" ||
				valueOf(row.IndexerID) != "idx" || row.RootFolderID != nil || row.CreatedAt == nil || !row.CreatedAt.Equal(at) {
				t.Errorf("pack %d Download = %+v", i, row)
			}
			if g.size == 0 && row.ReleaseSizeBytes != nil || g.size > 0 && valueOf(row.ReleaseSizeBytes) != g.size {
				t.Errorf("pack %d size = %v", i, row.ReleaseSizeBytes)
			}
			if valueOf(pack.RequesterID) != "user-1" || valueOf(pack.SearchJobID) != int64(40+i) || !valueOf(pack.SearchCreatedAt).Equal(at) || pack.TitleSlotID != 410 ||
				pack.SeasonID != 101 || pack.RootFolderID != "tv-root" || pack.PlacementPath != "Show" || !pack.FullSeason ||
				pack.ReleaseID != row.ReleaseID || pack.OfferSnapshot == nil || pack.OfferSnapshot.TitleSlotID != 410 {
				t.Errorf("pack %d provenance = %+v", i, pack)
			}
			var slots []int64
			for _, target := range row.Edges.Targets {
				slots = append(slots, target.ItemSlotID)
				wantOutcome := downloadtarget.OutcomePending
				if row.Phase == download.PhaseImported {
					wantOutcome = downloadtarget.OutcomeImported
				}
				if target.Outcome != wantOutcome || target.ItemID != target.ItemSlotID-220 || target.SlotDefinitionID != "tv-hd" {
					t.Errorf("pack %d target = %+v", i, target)
				}
				if wantOutcome == downloadtarget.OutcomeImported && valueOf(target.MediaFileID) != 501 {
					t.Errorf("imported target %d file = %v", target.ItemSlotID, target.MediaFileID)
				}
			}
			if !slices.Equal(slots, wantTargets[i]) {
				t.Errorf("pack %d targets = %v, want %v", i, slots, wantTargets[i])
			}
		}
		// The journal follows the Download.
		placed := c.TVPackPlacement.Query().Order(tvpackplacement.ByID()).AllX(ctx)
		if len(placed) != 3 || placed[0].DownloadID != grabs[1].id || placed[1].FileID != nil || placed[2].DownloadID != grabs[2].id ||
			!slices.Equal(placed[2].ItemSlotIds, []int64{424, 425}) {
			t.Errorf("placements = %+v", placed)
		}
		for file, want := range map[int64]string{500: grabs[1].id, 501: grabs[2].id} {
			if got := c.CatalogFile.GetX(ctx, file).DownloadID; valueOf(got) != want {
				t.Errorf("file %d download = %v, want %s", file, got, want)
			}
		}

		// Only a live pack's gain targets are InFlight (EVL-061, D30).
		for slot, want := range map[int64]bool{420: true, 421: false, 422: true, 423: true, 424: false, 426: true, 427: false} {
			if got := c.DownloadTarget.Query().Where(downloadrow.InFlightTargets(slot)).ExistX(ctx); got != want {
				t.Errorf("slot %d in flight = %v, want %v", slot, got, want)
			}
		}
		// Migrated rows move only through the compare-and-swap (DLD-043).
		blocked, err := downloadrow.ReadTVPack(ctx, c, grabs[3].id)
		if err != nil {
			t.Fatal(err)
		}
		err = upgraded.Transact(ctx, func(tx *Tx) error {
			if _, err := downloadrow.ChangeDownload(ctx, tx.Catalog, blocked.ID, blocked.Version-1, blocked.Phase, download.PhaseFailed, nil); err != downloadrow.ErrDownloadMoved {
				return fmt.Errorf("stale CAS = %v", err)
			}
			return downloadrow.TransitionDownload(ctx, tx.Catalog, blocked.ID, blocked.Version, blocked.Phase, download.PhaseFailed, "user_failed")
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Download.GetX(ctx, blocked.ID); got.Phase != download.PhaseFailed || got.Version != blocked.Version+1 {
			t.Errorf("failed pack = %+v", got)
		}
		if c.DownloadTarget.Query().Where(downloadrow.InFlightTargets(426)).ExistX(ctx) {
			t.Error("failed pack still in flight")
		}
		if _, err := downloadrow.ReadTVPack(ctx, c, "missing"); !ent.IsNotFound(err) {
			t.Errorf("missing pack = %v", err)
		}
	})
}

func valueOf[T any](value *T) T {
	var zero T
	if value == nil {
		return zero
	}
	return *value
}
