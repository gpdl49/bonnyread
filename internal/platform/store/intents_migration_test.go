package store

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

const intentsVersion = "20261228110000"

// Upgrading gives every existing Title an approved Intent per TitleSlot, or
// one in the kind's default slot when it has no TitleSlot (DOM-052). Adopted
// movies (no monitored ItemSlot) are disk_import; a Title that an active user
// request covers keeps that request as its Intent.
func TestIntentsMigrationBackfillsTitles(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeVersion(t, config, state, intentsVersion)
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
			{`INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at) VALUES ('alice','human','alice','alice','requester',?,?)`, []any{now, now}},
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('movie-hd',?,?,'movie','HD','video','movie','HD')`, []any{now, now}},
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator,position) VALUES ('tv-a',?,?,'tv','A','video','tv','A',1)`, []any{now, now}},
			{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator,position,default_for_requests) VALUES ('tv-b',?,?,'tv','B','video','tv','B',2,true)`, []any{now, now}},
			{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('movies','/library/movies','movie','00000000-0000-4000-8000-000000000001',?)`, []any{now}},
			{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('tv','/library/tv','tv','00000000-0000-4000-8000-000000000002',?)`, []any{now}},
			{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'Movies','movie','[]','WEBDL-1080p',?,?)`, []any{now, now}},
			{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (51,'TV','tv','[]','WEBDL-1080p',?,?)`, []any{now, now}},
			// 500 monitored movie, 501 adopted movie, 502 requested movie.
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (500,?,?,'movie','One','one','unknown',0,'stub')`, []any{now, now}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (501,?,?,'movie','Two','two','unknown',0,'stub')`, []any{now, now}},
			{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (502,?,?,'movie','Three','three','unknown',0,'stub')`, []any{now, now}},
			// 700 placed series, 701 series with only a series type, 702 series with a season request.
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (700,?,?,'series','S','s','s')`, []any{now, now}},
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (701,?,?,'series','T','t','t')`, []any{now, now}},
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (702,?,?,'series','U','u','u')`, []any{now, now}},
			{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,number,parent_id) VALUES (703,?,?,'season','U1','u1','u1',1,702)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (400,?,?,'movie','movie',500)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (401,?,?,'movie','movie',501)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (402,?,?,'movie','movie',502)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id,include_specials) VALUES (403,?,?,'series','tv','standard',700,true)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (404,?,?,'series','tv','daily',701)`, []any{now, now}},
			{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (405,?,?,'series','tv','standard',702)`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'One',50,400,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (411,?,?,'Two',50,401,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (412,?,?,'Three',50,402,'movie-hd','movies')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (413,?,?,'S',51,403,'tv-a','tv')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (414,?,?,'S',51,403,'tv-b','tv')`, []any{now, now}},
			{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (415,?,?,'U',51,405,'tv-a','tv')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (420,?,?,true,500,410,'movie-hd')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (421,?,?,false,501,411,'movie-hd')`, []any{now, now}},
			{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (422,?,?,true,502,412,'movie-hd')`, []any{now, now}},
			{`INSERT INTO user_requests (id,created_at,updated_at,requested_by,slot_id,item_id,include_specials,quota_units,status,decided_by,decided_at) VALUES (1,?,?,'alice','movie-hd',502,false,1,'approved','alice',?)`, []any{now, now, now}},
			{`INSERT INTO user_requests (id,created_at,updated_at,requested_by,slot_id,entity_id,include_specials,quota_units,status) VALUES (2,?,?,'alice','tv-a',703,false,1,'pending')`, []any{now, now}},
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
		// The requests moved into intents with their IDs (DOM-065), and the
		// backfilled intents were renumbered above them.
		requests := upgraded.Catalog.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).Order(intent.ByID()).AllX(ctx)
		if len(requests) != 2 || requests[0].ID != 1 || requests[0].TargetKey != "i:502" || requests[0].Status != intent.StatusApproved ||
			requests[1].ID != 2 || requests[1].TargetKey != "e:703" || requests[1].Status != intent.StatusPending || requests[1].TitleID != nil {
			t.Fatalf("requests = %+v", requests)
		}
		rows := upgraded.Catalog.Intent.Query().Where(intent.OriginNEQ(intent.OriginUserRequest)).Order(intent.ByTitleID(), intent.BySlotDefinitionID()).AllX(ctx)
		type got struct {
			title    int64
			slot     string
			origin   intent.Origin
			key      string
			specials bool
		}
		want := []got{
			{400, "movie-hd", intent.OriginManual, "i:500", false},
			{401, "movie-hd", intent.OriginDiskImport, "i:501", false},
			{403, "tv-a", intent.OriginManual, "e:700", true},
			{403, "tv-b", intent.OriginManual, "e:700", true},
			{404, "tv-b", intent.OriginManual, "e:701", false},
		}
		if len(rows) != len(want) {
			t.Fatalf("intents = %+v", rows)
		}
		for i, w := range want {
			r := rows[i]
			if r.ID <= 2 || r.TitleID == nil || *r.TitleID != w.title || r.SlotDefinitionID != w.slot || r.Origin != w.origin || r.TargetKey != w.key ||
				r.IncludeSpecials != w.specials || r.Status != intent.StatusApproved || r.DecidedAt == nil {
				t.Errorf("intent %d = %+v, want %+v", i, r, w)
			}
		}
		ids, err := catalogrow.TitlesWithoutActiveIntent(ctx, upgraded.State.DB)
		if err != nil || len(ids) != 0 {
			t.Errorf("titles without an active intent = %v %v", ids, err)
		}
	})
}
