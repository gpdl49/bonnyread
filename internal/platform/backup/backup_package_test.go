package backup_test

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"

	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/migrate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const syntheticSecret = "local-synthetic-credential"

func catalogFixture(t *testing.T) (*store.Store, backup.Meta) {
	t.Helper()
	ctx := context.Background()
	catalog, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	seedSyntheticCatalog(t, catalog.State.DB)
	version, err := backup.CurrentSchemaVersion(ctx, catalog.State.DB)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, backup.Meta{AppVersion: "test", Node: "test", SchemaVersion: version, CreatedAt: time.Now().UTC()}
}

// seedSyntheticCatalog inserts rows that every catalog schema since the
// outbound HTTP settings migration accepts.
func seedSyntheticCatalog(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	commands := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO servers(id, instance_id, owner_name, owner_hash, owner_salt) VALUES(2,'synthetic-instance','owner',?,?)`, []any{[]byte(syntheticSecret + "-hash"), []byte(syntheticSecret + "-salt")}},
		{`INSERT INTO users(id,kind,username,username_folded,role,password_hash,created_at,updated_at)
			VALUES('user-1','human','owner','owner','owner',?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`, []any{syntheticSecret + "-password"}},
		{`INSERT INTO sessions(id,user_id,expires_at) VALUES(?,'user-1',CURRENT_TIMESTAMP)`, []any{syntheticSecret + "-session"}},
		{`INSERT INTO totp_secrets(user_id,secret,created_at) VALUES('user-1',?,CURRENT_TIMESTAMP)`, []any{[]byte(syntheticSecret + "-totp")}},
		{`INSERT INTO indexers(id,name,driver,base_url,api_key,movie_categories,tags,search_parameters,limits)
			VALUES('idx','Synthetic','newznab', ?, ?, '[2000]','[]','{}','{}')`, []any{"https://synthetic.invalid/" + syntheticSecret + "-path", syntheticSecret + "-api-key"}},
		{`INSERT INTO root_folders(id,path,media_kind,marker,default_import,created_at)
			VALUES('library','/fixtures/movies','movie','00000000-0000-4000-8000-000000000010',true,CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO downloads(id,item_id,release_title,release_id,nzb_url) VALUES('d1',20,'Lanterns.2025','release-1',?)`, []any{"https://synthetic.invalid/nzb?apikey=" + syntheticSecret + "-url"}},
		{`INSERT INTO events(type,topic,data,created_at) VALUES('fixture','fixture',?,CURRENT_TIMESTAMP)`, []any{`{"opaque":"` + syntheticSecret + `-event"}`}},
	}
	type command = struct {
		sql  string
		args []any
	}
	// Schemas before drop_legacy_movies hold the movie in movies and
	// media_files. The current schema holds it in the unified catalog.
	var legacy int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'movies'`).Scan(&legacy); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	if legacy == 1 {
		for i := range commands {
			if strings.HasPrefix(commands[i].sql, "INSERT INTO downloads(") {
				commands[i].sql = strings.Replace(strings.Replace(commands[i].sql, "item_id", "movie_id", 1), "VALUES('d1',20,", "VALUES('d1',10,", 1)
			}
		}
		commands = append([]command{
			{`INSERT INTO movies(id,metadata_id,title,year,slot) VALUES(10,'synthetic:42','Lanterns',2025,'1080p')`, nil},
			{`INSERT INTO media_files(movie_id,root_id,path,size_bytes,source) VALUES(10,'library','Lanterns.mkv',42,'reindex')`, nil},
		}, commands...)
	} else {
		commands = append([]command{{`INSERT INTO items(id,created_at,updated_at,kind,title,clean_title,sort_key,catalog_state)
			VALUES(20,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','Lanterns','lanterns',0,'complete')`, nil}}, commands...)
		commands = append(commands, []command{
			{`INSERT INTO slot_definitions(id,created_at,updated_at,media_kind,name,position,quality_family,score_domain,discriminator,default_for_requests,prefer_indexer_flags)
				VALUES('synthetic-movie-hd',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','1080p',0,'video','movie','1080p',false,false)`, nil},
			{`INSERT INTO titles(id,created_at,updated_at,kind,media_kind,include_specials,item_id)
				VALUES(30,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','movie',false,20)`, nil},
			{`INSERT INTO title_slots(id,created_at,updated_at,path,quality_profile_id,monitored,title_id,slot_definition_id,root_folder_id)
				VALUES(40,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'Lanterns (2025)',1,true,30,'synthetic-movie-hd','library')`, nil},
			{`INSERT INTO item_slots(id,created_at,updated_at,monitored,coverage,version,item_id,title_slot_id,slot_definition_id,edition_locked)
				VALUES(50,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,true,'complete',1,20,40,'synthetic-movie-hd',false)`, nil},
			{`INSERT INTO catalog_files(id,created_at,updated_at,path,size_bytes,state,root_folder_id,title_slot_id,mtime_ns,quality,source)
				VALUES(60,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'Lanterns (2025)/Lanterns.mkv',42,'present','library',40,0,'','reindex')`, nil},
			{`INSERT INTO catalog_file_links(created_at,file_id,item_slot_id) VALUES(CURRENT_TIMESTAMP,60,50)`, nil},
		}...)
		// After drop_download_item the Download's item is its target's item.
		var itemColumn int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('downloads') WHERE name = 'item_id'`).Scan(&itemColumn); err != nil {
			t.Fatalf("seed catalog: %v", err)
		}
		if itemColumn == 0 {
			for i := range commands {
				if strings.HasPrefix(commands[i].sql, "INSERT INTO downloads(") {
					commands[i].sql = strings.Replace(strings.Replace(commands[i].sql, "id,item_id,", "id,", 1), "VALUES('d1',20,", "VALUES('d1',", 1)
				}
			}
			commands = append(commands, command{`INSERT INTO download_targets(download_id,item_id,slot_definition_id,item_slot_id,outcome,created_at)
				VALUES('d1',20,'synthetic-movie-hd',50,'pending',CURRENT_TIMESTAMP)`, nil})
		}
	}
	// Older-schema fixtures predate the torrent client table.
	var torrentClients int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'torrent_clients'`).Scan(&torrentClients); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	if torrentClients == 1 {
		commands = append(commands, struct {
			sql  string
			args []any
		}{`INSERT INTO torrent_clients(id,url,mode,username,secret)
			VALUES('movie','http://127.0.0.1:8080','cookie',?,?)`, []any{syntheticSecret + "-torrent-user", syntheticSecret + "-torrent-password"}})
	}
	// Cardigann settings hold tracker credentials (write-only in the API).
	var settingsColumn int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('indexers') WHERE name = 'settings'`).Scan(&settingsColumn); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	if settingsColumn == 1 {
		commands = append(commands, struct {
			sql  string
			args []any
		}{`INSERT INTO indexers(id,name,driver,base_url,api_key,movie_categories,tags,search_parameters,limits,definition_id,settings)
			VALUES('cardigann','Synthetic Cardigann','cardigann','https://cardigann.invalid/','','[2000]','[]','{}','{}','sandpiper',?)`,
			[]any{`{"username":"ana","password":"` + syntheticSecret + `-tracker-password"}`}})
	}
	for _, command := range commands {
		if _, err := db.ExecContext(ctx, command.sql, command.args...); err != nil {
			t.Fatalf("seed catalog: %v", err)
		}
	}
}

func seedTVDownloads(t *testing.T, catalog *store.Store) []*ent.Download {
	t.Helper()
	ctx := t.Context()
	var series *ent.Entity
	err := catalog.Transact(ctx, func(tx *store.Tx) (err error) {
		series, err = storetest.SeedTVSeries(t, ctx, tx.Catalog, model.TVCatalogSeries{
			TVDBID: 900, Title: "Synthetic Series",
			Seasons: []model.TVCatalogSeason{{
				TVDBID: 910, Number: 1,
				Episodes: []model.TVCatalogEpisode{{TVDBID: 930, Number: 1, Title: "Pilot"}},
			}},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	episode, err := catalog.TVEpisodeByTVDBID(ctx, 930)
	if err != nil {
		t.Fatal(err)
	}
	const slotID, rootID = "synthetic-tv-hd", "synthetic-tv-root"
	catalog.Catalog.SlotDefinition.Create().SetID(slotID).SetName("TV HD").
		SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
		SetScoreDomain("tv").SetDiscriminator("HD").ExecX(ctx)
	catalog.Catalog.RootFolder.Create().SetID(rootID).SetPath("/fixtures/tv").
		SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).SetSlotDefinitionID(slotID).ExecX(ctx)
	profile := catalog.Catalog.QualityProfile.Create().SetName("TV HD").SetMediaKind(qualityprofile.MediaKindTv).
		SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").SaveX(ctx)
	var slot *ent.ItemSlot
	if err := catalog.Transact(ctx, func(tx *store.Tx) error {
		var err error
		slot, err = storetest.SeedTVItemSlot(ctx, tx.Catalog, series.ID, episode.ID, profile.ID, rootID, slotID, "tvdb-900", true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	target := func(id string) {
		catalog.Catalog.DownloadTarget.Create().SetDownloadID(id).SetItemID(slot.ItemID).
			SetSlotDefinitionID(slot.SlotDefinitionID).SetItemSlotID(slot.ID).ExecX(ctx)
	}
	create := func(id string) *ent.DownloadCreate {
		return catalog.Catalog.Download.Create().SetID(id).
			SetIndexerID("idx").SetReleaseID("managed:idx:" + id).SetReleaseTitle("Synthetic.Series.S01E01").
			SetNzbURL("https://synthetic.invalid/nzb?apikey=" + syntheticSecret + "-" + id + "-url").
			SetDetail("upstream error echoed " + syntheticSecret + "-" + id + "-detail")
	}
	create("tv-submitting").ExecX(ctx)
	create("tv-imported").SetPhase(download.PhaseImported).SetAddIntent(true).SetVersion(4).
		SetRootFolderID(rootID).SetSourcePath("completed/episode.mkv").SetLibraryPath("tvdb-900/Season 1/episode.mkv").
		SetSha256("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa").SetSizeBytes(42).ExecX(ctx)
	target("tv-submitting")
	target("tv-imported")
	return catalog.Catalog.Download.Query().Where(downloadrow.TargetsItemKind(item.KindEpisode)).Order(ent.Asc(download.FieldID)).AllX(ctx)
}

func TestLogicalExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	source, meta := catalogFixture(t)
	tvDownloads := seedTVDownloads(t, source)
	// PCD patches are profile content, not credentials: both exports keep
	// them byte for byte, with NULL (absent) distinct from JSON null.
	source.Catalog.PcdDatabase.Create().SetID(5).SetName("Synthetic").SetShortName("syn").SetKind("git").ExecX(ctx)
	source.Catalog.PcdEntity.Create().SetID(6).SetDatabaseID(5).SetKind("delay_profile").SetName("Default").SetNameFold("default").
		SetUpstreamDoc(`{"name":"Default","torrent_delay":60}`).SetRevision(4).ExecX(ctx)
	source.Catalog.PcdPatch.Create().SetID(7).SetEntityID(6).SetLayer("local").SetOp("set").SetPath("torrent_delay").
		SetBase(`60`).SetValue(`9007199254740993`).SetState("pending").SetConflictReason("guard_mismatch").
		SetPendingUpstream(`{"«k»":null}`).SetAuthorID("user-1").ExecX(ctx)
	pcdRows := func(db *sql.DB) string {
		t.Helper()
		var out string
		if err := db.QueryRowContext(ctx, `SELECT e.upstream_doc || '|' || e.revision || '|' || p.path || '|' || p.base || '|' || p.value
			|| '|' || p.state || '|' || p.conflict_reason || '|' || p.pending_upstream || '|' || p.author_id || '|' || COALESCE(p.local_only, false)
			FROM pcd_patches p JOIN pcd_entities e ON e.id = p.entity_id`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	wantPcd := pcdRows(source.State.DB)
	if _, err := source.State.DB.ExecContext(ctx, `INSERT INTO operations(id,request_hash,status,response,created_at)
		VALUES('synthetic-op','request-hash',202,?,CURRENT_TIMESTAMP)`, `{"marker":"`+syntheticSecret+`-operation"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.State.DB.ExecContext(ctx, `INSERT INTO river_job(args,kind,max_attempts,queue,state)
		VALUES(?, 'first_live', 12, 'default', 'available')`, `{"action":"submit","movieId":10,"target":"d1","owner":"`+syntheticSecret+`-job"}`); err != nil {
		t.Fatal(err)
	}
	for _, sanitised := range []bool{false, true} {
		name := "full"
		if sanitised {
			name = "sanitised"
		}
		t.Run(name, func(t *testing.T) {
			target, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			path := filepath.Join(t.TempDir(), backup.LogicalFilename(meta.CreatedAt, sanitised, false))
			options := backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite, Sanitised: sanitised}
			counts, err := backup.ExportLogical(ctx, source.State.DB, path, options)
			if err != nil {
				t.Fatal(err)
			}
			if len(counts) != len(migrate.Tables) || counts["catalog_files"] != 1 || counts["indexers"] < 1 {
				t.Fatalf("missing catalog tables or fixture rows: %v", counts)
			}
			wantOperations := int64(1)
			if sanitised {
				wantOperations = 0
			}
			if _, hasJobs := counts["river_job"]; hasJobs || counts["operations"] != wantOperations || counts["download_targets"] != 3 {
				t.Fatalf("export counted %d download targets (2 TV, 1 movie), %d operations, River jobs present: %t", counts["download_targets"], counts["operations"], hasJobs)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if sanitised {
				content := readLogicalMember(t, file)
				if bytes.Contains(content, []byte(syntheticSecret)) {
					t.Fatal("sanitised export contains plaintext credentials")
				}
				for _, suffix := range []string{"-hash", "-salt", "-totp"} {
					if bytes.Contains(content, []byte(base64.StdEncoding.EncodeToString([]byte(syntheticSecret+suffix)))) {
						t.Fatal("sanitised export contains base64 credentials")
					}
				}
				_, _ = file.Seek(0, io.SeekStart)
				if _, _, err := backup.ImportLogical(ctx, target.State.DB, file, options); !errors.Is(err, backup.ErrSanitisedConfirmation) {
					t.Fatalf("unconfirmed import: %v", err)
				}
				options.ConfirmSanitised = true
				_, _ = file.Seek(0, io.SeekStart)
			}
			manifest, imported, err := backup.ImportLogical(ctx, target.State.DB, file, options)
			if err != nil {
				t.Fatal(err)
			}
			var total int64
			for _, count := range imported {
				total += count
			}
			t.Logf("compared counts across %d tables, %d imported rows", len(imported), total)
			if manifest.Sanitised != sanitised || !reflect.DeepEqual(imported, counts) {
				t.Fatalf("manifest or counts differ: %+v %v", manifest, imported)
			}
			for _, table := range migrate.Tables {
				var actual int64
				if err := target.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table.Name).Scan(&actual); err != nil || actual != counts[table.Name] {
					t.Fatalf("target %s count = %d, want %d (%v)", table.Name, actual, counts[table.Name], err)
				}
			}
			if got := pcdRows(target.State.DB); got != wantPcd {
				t.Fatalf("PCD rows after import = %s, want %s", got, wantPcd)
			}
			var jobs int
			if err := target.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM river_job").Scan(&jobs); err != nil || jobs != 0 {
				t.Fatalf("target has %d River jobs (%v)", jobs, err)
			}
			for _, original := range tvDownloads {
				want := *original
				if sanitised {
					want.NzbURL, want.Detail = "", "credentials_removed"
				}
				got := target.Catalog.Download.GetX(ctx, want.ID)
				wantJSON, err := json.Marshal(&want)
				if err != nil {
					t.Fatal(err)
				}
				gotJSON, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(gotJSON, wantJSON) {
					t.Errorf("TV download %s differs after import:\n got %s\nwant %s", want.ID, gotJSON, wantJSON)
				}
			}
			var key string
			var password *string
			if err := target.State.DB.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE id='idx'").Scan(&key); err != nil {
				t.Fatal(err)
			}
			if err := target.State.DB.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id='user-1'").Scan(&password); err != nil {
				t.Fatal(err)
			}
			var torrentUser, torrentPassword string
			if err := target.State.DB.QueryRowContext(ctx, "SELECT username,secret FROM torrent_clients WHERE id='movie'").Scan(&torrentUser, &torrentPassword); err != nil {
				t.Fatal(err)
			}
			if sanitised && (torrentUser != "" || torrentPassword != "") {
				t.Fatal("sanitised import retained torrent credentials")
			}
			if !sanitised && (torrentUser != syntheticSecret+"-torrent-user" || torrentPassword != syntheticSecret+"-torrent-password") {
				t.Fatal("full import lost torrent credentials")
			}
			var settings *string
			err = target.State.DB.QueryRowContext(ctx, "SELECT settings FROM indexers WHERE id='cardigann'").Scan(&settings)
			switch {
			case errors.Is(err, sql.ErrNoRows): // older-schema fixture without Cardigann settings
			case err != nil:
				t.Fatal(err)
			case sanitised && settings != nil:
				t.Fatalf("sanitised import retained Cardigann settings: %s", *settings)
			case !sanitised && (settings == nil || !strings.Contains(*settings, syntheticSecret+"-tracker-password")):
				t.Fatal("full import lost Cardigann settings")
			}
			if sanitised && (key != "" || password != nil || counts["sessions"] != 0 || counts["totp_secrets"] != 0) {
				t.Fatal("sanitised import retained credentials")
			}
			if !sanitised && (key != syntheticSecret+"-api-key" || password == nil || *password != syntheticSecret+"-password") {
				t.Fatal("full import lost fields")
			}
		})
	}
}

func readLogicalMember(t *testing.T, file *os.File) []byte {
	t.Helper()
	decoder, err := zstd.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	reader := tar.NewReader(decoder)
	for {
		header, err := reader.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == backup.LogicalMemberName {
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
	}
}

func TestEncryptedBackupRestoreAndLogicalImport(t *testing.T) {
	ctx := context.Background()
	catalog, meta := catalogFixture(t)
	meta.Passphrase = "local test archive password"
	archive := filepath.Join(t.TempDir(), "encrypted.tar.zst.age")
	if err := backup.CreatePhysicalSQLite(ctx, catalog.State.DB, archive, meta); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(archive)
	if err != nil || !bytes.HasPrefix(ciphertext, []byte("age-encryption.org/")) || bytes.Contains(ciphertext, []byte("manifest.json")) {
		t.Fatalf("expected an age envelope with a hidden manifest: %v", err)
	}
	if _, err := backup.Open(archive); !errors.Is(err, backup.ErrEncryptedArchive) {
		t.Fatalf("opened encrypted manifest without credentials: %v", err)
	}
	versions, err := store.SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	options := backup.StageOptions{StateDir: directory, Archive: archive, SchemaVersions: versions, Passphrase: "wrong test passphrase"}
	if _, err := backup.StageRestore(ctx, options); !errors.Is(err, backup.ErrEncryptedArchive) || backup.RestorePending(directory) {
		t.Fatalf("wrong credentials staged an archive: %v", err)
	}
	options.Passphrase = meta.Passphrase
	if staged, err := backup.StageRestore(ctx, options); err != nil || !staged.Manifest.Encrypted {
		t.Fatalf("stage encrypted restore: %v", err)
	}
	if _, err := backup.ApplyPendingRestore(ctx, directory, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if count, err := store.MovieCount(ctx, restored.Catalog); err != nil || count != 1 {
		t.Fatalf("restored movie count = %d: %v", count, err)
	}

	logical := filepath.Join(t.TempDir(), "logical.tar.zst.age")
	logicalOptions := backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite}
	if _, err := backup.ExportLogical(ctx, catalog.State.DB, logical, logicalOptions); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(logical)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, counts, err := store.StageLogicalImport(ctx, t.TempDir(), file, logicalOptions, false, "")
	if err != nil || !manifest.Encrypted || counts["catalog_files"] != 1 {
		t.Fatalf("stage encrypted logical archive: manifest %+v, counts %v, err %v", manifest, counts, err)
	}
}

func TestBackupRetentionKeepsNewestWithinKind(t *testing.T) {
	directory := t.TempDir()
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	for week := range 9 {
		at := start.Add(time.Duration(week) * backup.DefaultInterval)
		for _, name := range []string{
			backup.ManagedFilename("scheduled", at, "", week%2 == 0),
			backup.PreMigrationFilename("20261215100553", at),
			backup.ArchiveFilename("test", at),
		} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte("synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	previousLive := filepath.Join(directory, backup.PreRestoreFilename(start))
	if err := os.WriteFile(previousLive, []byte("synthetic prior live database"), 0600); err != nil {
		t.Fatal(err)
	}
	for kind, keep := range map[backup.Kind]int{backup.KindScheduled: backup.ScheduledRetention, backup.KindPreMigration: backup.PreMigrationRetention} {
		if err := backup.Prune(directory, kind, keep); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := backup.List(directory)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[backup.Kind]int{}
	for _, entry := range entries {
		counts[entry.Kind]++
		if entry.Kind == backup.KindPreMigration && entry.CreatedAt.Before(start.Add(6*backup.DefaultInterval)) ||
			entry.Kind == backup.KindScheduled && entry.CreatedAt.Before(start.Add(2*backup.DefaultInterval)) {
			t.Fatalf("old archive remained: %+v", entry)
		}
	}
	if counts[backup.KindManual] != 9 || counts[backup.KindScheduled] != 7 || counts[backup.KindPreMigration] != 3 {
		t.Fatalf("incorrect retention counts: %v", counts)
	}
	if _, err := os.Stat(previousLive); err != nil {
		t.Fatalf("pruning touched the previous live database: %v", err)
	}
	if got := backup.BackupSlot(start.Add(6*24*time.Hour), backup.DefaultInterval); got != start {
		t.Fatalf("weekly slot = %v, want %v", got, start)
	}
}

func TestBackupAgeIgnoresLogicalExports(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	put := func(name string, when time.Time) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, when, when); err != nil {
			t.Fatal(err)
		}
	}
	for _, sanitised := range []bool{true, false} {
		put(backup.LogicalFilename(now, sanitised, true), now)
	}
	if latest, err := backup.NewestPhysical(dir); err != nil || !latest.IsZero() {
		t.Fatalf("logical exports satisfy backup age: %s (%v)", latest, err)
	}
	at := now.Add(-time.Hour).Truncate(time.Second)
	put(backup.ManagedFilename("scheduled", at, "", true), at)
	if latest, err := backup.NewestPhysical(dir); err != nil || !latest.Equal(at) {
		t.Fatalf("encrypted scheduled backup age %s, want %s (%v)", latest, at, err)
	}
}
