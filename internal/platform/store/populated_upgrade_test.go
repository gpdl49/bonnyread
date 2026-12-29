package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/schema/field"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	catalogschema "github.com/gpdl49/bonnyread/internal/platform/store/ent/migrate"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// populatedBaseVersion is the first catalog schema that holds TV, subtitle and
// request tables together. Every later migration runs over populated rows.
const populatedBaseVersion = "20261222045000"

// populatedDomainTables must hold rows in every populated fixture, so that a
// comparison of an empty table cannot pass for evidence.
var populatedDomainTables = []string{
	"entities", "series_infos", "items", "episode_infos", "external_ids", "alt_titles",
	"titles", "title_slots", "item_slots", "tv_searches", "downloads", "download_targets",
	"catalog_files", "catalog_file_links", "subtitles",
	"users", "intents", "intent_scope_entities",
}

// populatedHeadTables are written after the upgrade, because their tables or
// columns are newer than populatedBaseVersion.
var populatedHeadTables = []string{"request_quota", "follows", "catalog_extra_files", "pcd_databases", "pcd_entities", "pcd_patches"}

var populatedAt = time.Date(2026, 12, 21, 18, 4, 5, 123456000, time.FixedZone("IST", 5*3600+1800))

// seedPopulatedBase writes TV, subtitle and request rows at populatedBaseVersion
// with the column list of that schema. The values exercise cross-engine
// encodings: NULLs, booleans, JSON with integers beyond float precision,
// non-ASCII text, large integers, reals, UUIDs and zoned timestamps.
func seedPopulatedBase(t *testing.T, ctx context.Context, db *sql.DB, postgres bool) {
	t.Helper()
	at, later := populatedAt, populatedAt.Add(36*time.Hour+time.Microsecond)
	marker := uuid.MustParse("0d4f5a8e-2b7c-4c1e-9f3a-6b5d4c3b2a19")
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id,kind,username,username_folded,role,permissions,password_hash,disabled,principal_version,created_by,created_at,updated_at,last_login_at)
			VALUES ('u-admin','human','Ädmin','ädmin','admin','["requests.approve","library.edit"]','synthetic-hash',false,3,NULL,?,?,?)`, []any{at, later, later}},
		{`INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at,disabled)
			VALUES ('u-req','human','requester','requester','requester',?,?,true)`, []any{at, at}},
		{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,position,quality_family,score_domain,discriminator,default_for_requests,prefer_indexer_flags,season_folder)
			VALUES ('tv-hd',?,?,'tv','HD',2,'video','tv','HD',true,false,NULL)`, []any{at, at}},
		{`INSERT INTO root_folders (id,path,media_kind,slot_definition_id,marker,auto_add,read_only,default_import,import_method,verify_hash,version,created_at)
			VALUES ('tv-root','/synthetic/tv','tv','tv-hd',?,true,false,true,'hardlink',false,4,?)`, []any{marker, at}},
		{`INSERT INTO quality_profiles (id,created_at,updated_at,name,description,media_kind,family,items,cutoff,upgrades_allowed,min_cf_score,upgrade_until_score,language)
			VALUES (50,?,?,'TV 1080p','Fixture «profile»','tv','video','[{"quality":"WEBDL-1080p","allowed":true,"weight":9007199254740993}]','WEBDL-1080p',true,-25,1500,'ja')`, []any{at, later}},
		{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,status,year,attrs,catalog_state,refreshed_at)
			VALUES (100,?,?,'series','Shōgun Fixture','shogun fixture','shogunfixture','continuing',2024,'{"network":"Synthetic","tvdb_rank":9007199254740993,"genres":["Drama"]}','complete',?)`, []any{at, later, later}},
		{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,number,parent_id)
			VALUES (101,?,?,'season','Season 1','season 1','season1',1,100)`, []any{at, at}},
		{`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,number,parent_id)
			VALUES (102,?,?,'season','Specials','specials','specials',0,100)`, []any{at, at}},
		{`INSERT INTO series_infos (id,created_at,updated_at,original_language,suggested_series_type,suggested_series_type_origin)
			VALUES (100,?,?,'ja','anime',NULL)`, []any{at, at}},
		{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_at,release_precision,runtime_min,sort_key,catalog_state,container_id)
			VALUES (200,?,?,'episode','Anjin','anjin',?,'day',58,1.5,'complete',101)`, []any{at, at, at}},
		{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,container_id)
			VALUES (201,?,?,'episode','Servants of Two Masters','servantsoftwomasters',2,101)`, []any{at, at}},
		{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,container_id)
			VALUES (202,?,?,'episode','Making Of','makingof',0.25,102)`, []any{at, at}},
		{`INSERT INTO episode_infos (id,created_at,updated_at,season_number,episode_number,absolute_number,scene_season,scene_episode,scene_absolute,unverified_scene,air_date,finale,season_id)
			VALUES (200,?,?,1,1,1,1,1,1,true,'2024-02-27',NULL,101)`, []any{at, at}},
		{`INSERT INTO episode_infos (id,created_at,updated_at,season_number,episode_number,finale,season_id)
			VALUES (201,?,?,1,2,'season',101)`, []any{at, at}},
		{`INSERT INTO episode_infos (id,created_at,updated_at,season_number,episode_number,aired_before_season,aired_before_episode,season_id)
			VALUES (202,?,?,0,1,1,2,102)`, []any{at, at}},
		{`INSERT INTO external_ids (id,created_at,updated_at,provider,namespace,value,state,confirmed_at,entity_id)
			VALUES (300,?,?,'tvdb','series','392573','active',?,100)`, []any{at, at, later}},
		{`INSERT INTO external_ids (id,created_at,updated_at,provider,namespace,value,state,merged_into_value,item_id)
			VALUES (301,?,?,'tvdb','episode','9000001','merged','9000002',200)`, []any{at, at}},
		{`INSERT INTO alt_titles (id,created_at,updated_at,title,clean_title,language,source,usage,season_scope,entity_id)
			VALUES (310,?,?,'将軍','将軍','ja','xem','all',1,100)`, []any{at, at}},
		{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,use_scene_numbering,include_specials,entity_id)
			VALUES (400,?,?,'series','tv','anime',true,true,100)`, []any{at, at}},
		{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,monitored,season_folder,pack_policy_override,title_id,slot_definition_id,root_folder_id)
			VALUES (410,?,?,'Shōgun Fixture (2024)',50,true,false,'{"policy":"threshold","percent":75}',400,'tv-hd','tv-root')`, []any{at, at}},
		{`INSERT INTO item_slots (id,created_at,updated_at,monitored,coverage,version,item_id,title_slot_id,slot_definition_id)
			VALUES (420,?,?,true,'full',3,200,410,'tv-hd')`, []any{at, later}},
		{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id)
			VALUES (421,?,?,true,201,410,'tv-hd')`, []any{at, at}},
		{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id)
			VALUES (422,?,?,false,202,410,'tv-hd')`, []any{at, at}},
		{`INSERT INTO tv_searches (id,state,created_at,item_slot_id) VALUES ('search-1','succeeded',?,420)`, []any{at}},
		{`INSERT INTO tv_searches (id,created_at,item_slot_id) VALUES ('search-2',?,421)`, []any{later}},
		{`INSERT INTO tv_downloads (id,created_at,updated_at,active_item_slot_id,release_id,indexer_id,release_title,release_size_bytes,nzb_url,phase,detail,add_intent,client_id,source_path,library_path,sha256,size_bytes,version,item_slot_id,root_folder_id)
			VALUES ('dl-imported',?,?,NULL,'managed:idx-1:guid-a','idx-1','Shogun.2024.S01E01.1080p.WEB-DL',5368709120123,'https://indexer.invalid/nzb/a','imported','done',true,'client-1','/downloads/a.mkv','Shōgun Fixture (2024)/Season 01/E01.mkv','ab12',5368709120123,5,420,'tv-root')`, []any{at, later}},
		{`INSERT INTO tv_downloads (id,created_at,updated_at,active_item_slot_id,release_id,indexer_id,release_title,nzb_url,item_slot_id)
			VALUES ('dl-pending',?,?,421,'managed:idx-1:guid-b','idx-1','Shogun.2024.S01E02.1080p.WEB-DL','https://indexer.invalid/nzb/b',421)`, []any{at, at}},
		{`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,sha256,state,root_folder_id,title_slot_id)
			VALUES (500,?,?,'Shōgun Fixture (2024)/Season 01/E01.mkv',5368709120123,'ab12','present','tv-root',410)`, []any{at, at}},
		{`INSERT INTO catalog_files (id,created_at,updated_at,path,size_bytes,state,missing_since,root_folder_id)
			VALUES (501,?,?,'orphan.mkv',0,'missing',?,'tv-root')`, []any{at, later, later}},
		{`INSERT INTO catalog_file_links (id,created_at,file_id,item_slot_id) VALUES (510,?,500,420)`, []any{at}},
		{`INSERT INTO subtitles (id,origin,language,hi,forced,is_default,format,stream_index,media_file_id)
			VALUES (520,'embedded','en',false,true,true,'ass',3,500)`, nil},
		{`INSERT INTO subtitles (id,origin,language,hi,format,provider,provider_sub_id,release_info,uploader,score,score_max,matches,sync,mods,media_file_id)
			VALUES (521,'downloaded','pt-BR',true,'srt','opensubtitles','9007199254740993','Shogun.S01E01.WEB','tradutor',351,360,'["series","season","episode"]','{"offset_ms":-1250,"tool":"alass","framerate":23.976}','["remove_HI","OCR_fixes"]',500)`, nil},
		{`INSERT INTO user_requests (id,created_at,updated_at,include_specials,quota_units,status,requested_by,slot_id,entity_id)
			VALUES (600,?,?,true,2,'pending','u-req','tv-hd',100)`, []any{at, at}},
		{`INSERT INTO user_requests (id,created_at,updated_at,include_specials,quota_units,status,decided_at,requested_by,slot_id,entity_id,decided_by)
			VALUES (601,?,?,false,1,'approved',?,'u-req','tv-hd',101,'u-admin')`, []any{at, later, later}},
		{`INSERT INTO user_requests (id,created_at,updated_at,include_specials,quota_units,status,decided_at,requested_by,slot_id,entity_id,decided_by)
			VALUES (602,?,?,false,1,'declined',?,'u-req','tv-hd',102,'u-admin')`, []any{at, later, later}},
		{`INSERT INTO user_requests (id,created_at,updated_at,include_specials,quota_units,status,withdrawn_at,requested_by,slot_id,item_id,withdrawn_by)
			VALUES (603,?,?,false,0,'withdrawn',?,'u-req','tv-hd',200,'u-req')`, []any{at, later, later}},
		// Deleted below, so a copy must carry the SQLite sequence high-water mark.
		{`INSERT INTO user_requests (id,created_at,updated_at,include_specials,quota_units,status,requested_by,slot_id,entity_id)
			VALUES (650,?,?,false,1,'pending','u-req','tv-hd',100)`, []any{at, at}},
		{`INSERT INTO request_children (id,request_id,entity_id) VALUES (610,600,101)`, nil},
		{`INSERT INTO request_children (id,request_id,entity_id) VALUES (611,600,102)`, nil},
		{`DELETE FROM user_requests WHERE id = 650`, nil},
	}
	for _, statement := range statements {
		query := statement.sql
		if postgres {
			query = rebindPostgres(query)
		}
		if _, err := db.ExecContext(ctx, query, statement.args...); err != nil {
			t.Fatalf("seed %.60q: %v", strings.Join(strings.Fields(statement.sql), " "), err)
		}
	}
}

// seedPopulatedHead writes the rows that need tables or columns newer than
// populatedBaseVersion, through the current ent client.
func seedPopulatedHead(t *testing.T, ctx context.Context, catalog *ent.Client) {
	t.Helper()
	at := populatedAt.Add(72 * time.Hour)
	catalog.RequestQuota.Create().SetMediaKind("tv").SetUserID("u-req").SetDays(7).SetUnitLimit(4).ExecX(ctx)
	catalog.RequestQuota.Create().SetMediaKind("tv").SetDefaultSubject("requester").SetDays(30).ExecX(ctx)
	catalog.Follow.Create().SetEntityID(100).SetSlotDefinitionID("tv-hd").SetAdmission("all").SetMonitor("none").
		SetSearchOnAdd(true).SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	catalog.CatalogExtraFile.Create().SetSubtitleID(521).SetPath("Shōgun Fixture (2024)/Season 01/E01.pt-BR.hi.srt").
		SetKind("subtitle").SetManaged(true).ExecX(ctx)
	// Explicit IDs: the base seed's explicit keys do not advance PostgreSQL
	// identity sequences, unlike SQLite's AUTOINCREMENT.
	catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetID(700).SetRequestedBy("u-req").SetSlotDefinitionID("tv-hd").SetEntityID(100).SetTargetKey("e:100").SetIncludeSpecials(false).
		SetQuotaUnits(3).SetIgnoreQuota(true).SetPreset("all").SetSearchOnFulfil(true).SetStatus("declined").
		SetDecidedBy("u-admin").SetDecidedAt(at).SetDeclineReason("Already in the «library»").
		SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	// The highest request ID is deleted, so a copy must carry SQLite's
	// sequence high-water mark rather than MAX(id).
	catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetID(750).SetRequestedBy("u-req").SetSlotDefinitionID("tv-hd").SetEntityID(101).SetTargetKey("e:101").
		SetIncludeSpecials(false).SetQuotaUnits(1).SetStatus("pending").SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	catalog.Intent.DeleteOneID(750).ExecX(ctx)
	catalog.Intent.UpdateOneID(601).SetFulfilledAt(at).SetFulfilmentRootID("tv-root").SetUpdatedAt(at).ExecX(ctx)
	// PCD patches keep canonical JSON as text: key order, integers beyond
	// float precision, non-ASCII, and JSON null distinct from absent (NULL).
	catalog.PcdDatabase.Create().SetID(30).SetName("Synthetic «PCD»").SetShortName("syn").SetKind("git").
		SetConflictStrategy("ask").SetWritable(true).SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	catalog.PcdEntity.Create().SetID(31).SetDatabaseID(30).SetKind("quality_profile").SetName("Ünïcode 1080p").
		SetNameFold("ünïcode 1080p").SetRevision(9007199254740993).
		SetUpstreamDoc(`{"min_cf_score":0,"name":"Ünïcode 1080p","scores[32][*]":9007199254740993}`).
		SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	catalog.PcdEntity.Create().SetID(32).SetDatabaseID(30).SetKind("custom_format").SetName("HDR").SetNameFold("hdr").
		SetOrigin("detached").SetUpstreamPresent(false).SetCreatedAt(at).SetUpdatedAt(at).ExecX(ctx)
	catalog.PcdPatch.Create().SetID(33).SetEntityID(31).SetLayer("local").SetOp("set").SetPath("scores[32][*]").
		SetBase(`9007199254740993`).SetValue(`-9007199254740993`).SetState("pending").SetConflictReason("guard_mismatch").
		SetPendingUpstream(`{"a":[1,2],"b":"«x»"}`).SetAuthorID("u-req").SetUpdatedAt(at).ExecX(ctx)
	catalog.PcdPatch.Create().SetID(34).SetEntityID(31).SetLayer("draft").SetOp("set").SetPath("language").
		SetValue(`null`).SetLocalOnly(true).SetUpdatedAt(at).ExecX(ctx)
}

func rebindPostgres(query string) string {
	var out strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			out.WriteString("$" + strconv.Itoa(n))
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// catalogSnapshot reads every ent catalog table in primary-key order and
// renders each row in an engine-neutral form. It deliberately does not reuse
// the backup package's row reader, so it checks the copy independently.
// Timestamps compare at PostgreSQL's microsecond precision.
func catalogSnapshot(t *testing.T, ctx context.Context, db *sql.DB) map[string][]string {
	t.Helper()
	snapshot := make(map[string][]string, len(catalogschema.Tables))
	for _, table := range catalogschema.Tables {
		columns := make([]string, len(table.Columns))
		for i, column := range table.Columns {
			columns[i] = `"` + column.Name + `"`
		}
		var order []string
		for _, column := range table.PrimaryKey {
			order = append(order, `"`+column.Name+`"`)
		}
		if len(order) == 0 {
			order = columns
		}
		query := "SELECT " + strings.Join(columns, ",") + ` FROM "` + table.Name + `" ORDER BY ` + strings.Join(order, ",")
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("read %s: %v", table.Name, err)
		}
		values, pointers := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		for rows.Next() {
			if err := rows.Scan(pointers...); err != nil {
				t.Fatalf("scan %s: %v", table.Name, err)
			}
			row := make(map[string]any, len(columns))
			for i, column := range table.Columns {
				value, err := neutralValue(column.Type, values[i])
				if err != nil {
					t.Fatalf("%s.%s: %v", table.Name, column.Name, err)
				}
				row[column.Name] = value
			}
			encoded, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			snapshot[table.Name] = append(snapshot[table.Name], string(encoded))
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", table.Name, err)
		}
	}
	return snapshot
}

func neutralValue(kind field.Type, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch kind {
	case field.TypeTime:
		switch v := value.(type) {
		case time.Time:
			return v.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), nil
		default:
			return nil, fmt.Errorf("timestamp scanned as %T", value)
		}
	case field.TypeBool:
		switch v := value.(type) {
		case bool:
			return v, nil
		case int64:
			if v != 0 && v != 1 {
				return nil, fmt.Errorf("boolean stored as %d", v)
			}
			return v == 1, nil
		}
	case field.TypeJSON:
		var raw []byte
		switch v := value.(type) {
		case string:
			raw = []byte(v)
		case []byte:
			raw = v
		}
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		var canonical any
		if err := decoder.Decode(&canonical); err != nil {
			return nil, err
		}
		return canonical, nil
	case field.TypeUUID:
		var id uuid.UUID
		if err := id.Scan(value); err != nil {
			return nil, err
		}
		return id.String(), nil
	case field.TypeBytes:
		if v, ok := value.([]byte); ok {
			return hex.EncodeToString(v), nil
		}
	case field.TypeInt, field.TypeInt8, field.TypeInt16, field.TypeInt32, field.TypeInt64,
		field.TypeUint, field.TypeUint8, field.TypeUint16, field.TypeUint32, field.TypeUint64:
		if v, ok := value.(int64); ok {
			return v, nil
		}
	case field.TypeFloat32, field.TypeFloat64:
		switch v := value.(type) {
		case float64:
			return v, nil
		case int64:
			return float64(v), nil
		}
	default:
		switch v := value.(type) {
		case string:
			return v, nil
		case []byte:
			return string(v), nil
		}
	}
	return nil, fmt.Errorf("%s scanned as %T", kind, value)
}

// compareSnapshots fails on any table whose rows differ. ignore names columns
// whose values legitimately differ between the two databases.
func compareSnapshots(t *testing.T, label string, want, got map[string][]string, ignore map[string][]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(want)) {
		wantRows, gotRows := dropColumns(t, want[table], ignore[table]), dropColumns(t, got[table], ignore[table])
		if !slices.Equal(wantRows, gotRows) {
			t.Errorf("%s: table %s differs\nwant %d rows: %s\ngot  %d rows: %s", label, table,
				len(wantRows), strings.Join(wantRows, "\n  "), len(gotRows), strings.Join(gotRows, "\n  "))
		}
	}
	for table := range got {
		if _, ok := want[table]; !ok {
			t.Errorf("%s: unexpected table %s", label, table)
		}
	}
}

func dropColumns(t *testing.T, rows, columns []string) []string {
	t.Helper()
	if len(columns) == 0 {
		return rows
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal([]byte(row), &decoded); err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			delete(decoded, column)
		}
		encoded, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(encoded)
	}
	return out
}

func requirePopulated(t *testing.T, label string, snapshot map[string][]string, tables []string) {
	t.Helper()
	for _, table := range tables {
		if len(snapshot[table]) == 0 {
			t.Errorf("%s: %s has no rows, so the comparison is vacuous", label, table)
		}
	}
}

// snapshotSQLite copies a closed SQLite catalog into a new state directory.
func snapshotSQLite(t *testing.T, ctx context.Context, from string) string {
	t.Helper()
	source, err := sql.Open("sqlite", "file:"+filepath.Join(from, storage.DatabaseName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	to := t.TempDir()
	if _, err := source.ExecContext(ctx, "VACUUM INTO ?", filepath.Join(to, storage.DatabaseName)); err != nil {
		t.Fatal(err)
	}
	return to
}

func migratedPostgres(t *testing.T, ctx context.Context) DatabaseConfig {
	t.Helper()
	config := PostgreSQL(storetest.PostgresDSN(t))
	if err := config.MigratePostgres(ctx); err != nil {
		t.Fatal(err)
	}
	return config
}

func postgresDB(t *testing.T, ctx context.Context, config DatabaseConfig) *sql.DB {
	t.Helper()
	db, closeDB, err := config.OpenPostgresDB(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeDB)
	return db
}

// E1.6 and RDM-001 evidence for the current TV, subtitle and request schema:
// one populated history, upgraded on SQLite and on PostgreSQL and copied from
// SQLite at an older and at the current schema, yields identical catalogs.
func TestPopulatedTVSubtitleRequestUpgradeAndCopyAcrossEngines(t *testing.T) {
	ctx := t.Context()
	// Skips without BONNYREAD_TEST_POSTGRES_DSN before any SQLite work.
	olderTarget := migratedPostgres(t, ctx)

	// SQLite install stopped at the base schema with populated rows.
	base := t.TempDir()
	state, err := OpenCatalogAt(ctx, base, populatedBaseVersion)
	if err != nil {
		t.Fatal(err)
	}
	seedPopulatedBase(t, ctx, state.DB, false)
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(base, storage.DatabaseName)

	// 1. db copy from the older populated snapshot. The copy upgrades a
	// scratch snapshot; the reference is the same file upgraded in place.
	counts, err := CopySQLiteToPostgres(ctx, basePath, olderTarget)
	if err != nil {
		t.Fatalf("copy from %s: %v", populatedBaseVersion, err)
	}
	for _, table := range populatedDomainTables {
		if counts[table] == 0 {
			t.Errorf("copy from %s reported no %s rows: %v", populatedBaseVersion, table, counts)
		}
	}
	referenceDir := snapshotSQLite(t, ctx, base)
	reference, err := Open(ctx, referenceDir)
	if err != nil {
		t.Fatalf("upgrade populated SQLite: %v", err)
	}
	upgraded := catalogSnapshot(t, ctx, reference.State.DB)
	requirePopulated(t, "upgraded SQLite", upgraded, populatedDomainTables)
	olderDB := postgresDB(t, ctx, olderTarget)
	// The copy upgrades its own scratch snapshot, so rows that migrations
	// after the base seed carry that run's clock.
	seededClock := migrationSeedClockColumns()
	compareSnapshots(t, "copy from older SQLite", upgraded, catalogSnapshot(t, ctx, olderDB), seededClock)
	var nextRequest int64
	if err := olderDB.QueryRowContext(ctx, "SELECT nextval(pg_get_serial_sequence('intents', 'id'))").Scan(&nextRequest); err != nil || nextRequest <= 650 {
		t.Fatalf("next request ID after copy from %s = %d (%v), want above the deleted 650", populatedBaseVersion, nextRequest, err)
	}

	// 2. The same history migrated on PostgreSQL matches SQLite, apart from
	// the timestamps each migration seeds with its own clock.
	migrated := PostgreSQL(storetest.PostgresDSN(t))
	migratedDB := postgresDB(t, ctx, migrated)
	if err := migrateCatalogDialect(ctx, migratedDB, dialect.Postgres, populatedBaseVersion); err != nil {
		t.Fatal(err)
	}
	seedPopulatedBase(t, ctx, migratedDB, true)
	if err := migrateCatalogDialect(ctx, migratedDB, dialect.Postgres, ""); err != nil {
		t.Fatalf("upgrade populated PostgreSQL: %v", err)
	}
	compareSnapshots(t, "PostgreSQL upgrade", upgraded, catalogSnapshot(t, ctx, migratedDB), seededClock)

	// 3. Rows that need newer tables and columns, then db copy at the
	// current schema.
	seedPopulatedHead(t, ctx, reference.Catalog)
	seedPopulatedHead(t, ctx, ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, migratedDB))))
	current := catalogSnapshot(t, ctx, reference.State.DB)
	requirePopulated(t, "current SQLite", current, append(slices.Clone(populatedDomainTables), populatedHeadTables...))
	compareSnapshots(t, "PostgreSQL after current writes", current, catalogSnapshot(t, ctx, migratedDB), seededClock)
	if err := reference.Close(); err != nil {
		t.Fatal(err)
	}
	currentTarget := migratedPostgres(t, ctx)
	if _, err := CopySQLiteToPostgres(ctx, filepath.Join(referenceDir, storage.DatabaseName), currentTarget); err != nil {
		t.Fatalf("copy at the current schema: %v", err)
	}
	compareSnapshots(t, "copy at the current schema", current, catalogSnapshot(t, ctx, postgresDB(t, ctx, currentTarget)), nil)

	// 4. The application reads and extends the copied catalog. New rows take
	// IDs above the SQLite high-water mark, including the deleted request.
	node, err := OpenConfigured(ctx, t.TempDir(), currentTarget, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	requests := node.Catalog.Intent.Query().WithScope().WithDecider().Order(ent.Asc(intent.FieldID)).AllX(ctx)
	if len(requests) != 5 || len(requests[0].Edges.Scope) != 2 || requests[1].Edges.Decider == nil ||
		requests[1].FulfilmentRootID == nil || *requests[1].FulfilmentRootID != "tv-root" {
		t.Fatalf("copied requests = %+v", requests)
	}
	track := node.Catalog.Subtitle.Query().WithMediaFile().WithExtraFile().Order(ent.Desc("id")).FirstX(ctx)
	if track.ID != 521 || track.Edges.MediaFile == nil || track.Edges.ExtraFile == nil || len(track.Mods) != 2 {
		t.Fatalf("copied subtitle = %+v", track)
	}
	next := node.Catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("u-req").SetSlotDefinitionID("tv-hd").SetEntityID(101).SetTargetKey("e:101").
		SetIncludeSpecials(false).SetQuotaUnits(1).SetStatus("pending").SaveX(ctx)
	if next.ID <= 750 {
		t.Fatalf("PostgreSQL reused request ID %d at or below the SQLite high-water mark 750", next.ID)
	}
}

// migrationSeededTables mirrors the backup package's list of tables that
// catalog migrations seed.
var migrationSeededTables = []string{
	"quality_profiles", "custom_formats", "custom_format_conditions", "profile_scores", "slot_profiles", "backlog_rules",
	"download_policies", "download_policy_settings", "file_content_policies",
}

// migrationSeedClockColumns lists the timestamp columns of tables that
// migrations seed, which carry each database's own migration time.
func migrationSeedClockColumns() map[string][]string {
	ignore := make(map[string][]string)
	for _, table := range catalogschema.Tables {
		if !slices.Contains(migrationSeededTables, table.Name) {
			continue
		}
		for _, column := range table.Columns {
			if column.Type == field.TypeTime {
				ignore[table.Name] = append(ignore[table.Name], column.Name)
			}
		}
	}
	return ignore
}
