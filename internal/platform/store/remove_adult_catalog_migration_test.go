package store

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

func TestRemoveAdultCatalogUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, removeAdultCatalogVersion)
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		engine := dialect.SQLite
		if config.IsPostgres() {
			engine = dialect.Postgres
		}
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), query), args...); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		at := time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC)
		exec(`INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at)
			VALUES ('viewer','human','Viewer','viewer','viewer',?,?)`, at, at)
		exec(`INSERT INTO role_assignments (id,user_id,role,source,kinds,adult,library_groups,ownership,source_provider_id,source_rule_id,created_at)
			VALUES (11,'viewer','viewer','oidc_group','["movie"]',true,'["group-a"]','own','oidc','oidc-rule',?)`, at)
		const scope = `{"kinds":["movie"],"adult":true,"libraryGroups":["group-a"],"ownership":"own"}`
		exec(`INSERT INTO oidc_providers (id,slug,display_name,issuer,client_id,scopes,claim_map,default_role,default_scope,created_at,updated_at)
			VALUES ('oidc','oidc','Fixture OIDC','https://oidc.invalid','client','[]','{}','viewer',?, ?, ?)`, scope, at, at)
		exec(`INSERT INTO group_mapping_rules (id,provider,oidc_provider_id,position,claim_value,role,scope)
			VALUES ('oidc-rule','oidc','oidc',1,'viewers','viewer',?), ('forward-rule','forward_auth',NULL,1,'viewers','viewer',?)`, scope, scope)
		exec(`INSERT INTO forward_auth_settings (id,default_role,default_scope) VALUES ('fixture','viewer',?)`, scope)
		exec(`INSERT INTO media_servers (id,kind,name,url,default_scope,created_at,updated_at)
			VALUES ('media','plex','Fixture Plex','https://plex.invalid',?, ?, ?)`, scope, at, at)
		exec(`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key)
			VALUES (12,?,?,'movie','Fixture Movie','fixturemovie',1)`, at, at)
		exec(`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id)
			VALUES (13,?,?,'movie','movie',12)`, at, at)
		exec(`INSERT INTO external_ids (id,created_at,updated_at,provider,namespace,value,item_id)
			VALUES (15,?,?,'tmdb','movie','45',12)`, at, at)
		exec(`INSERT INTO request_quota (id,media_kind,days,unit_limit,user_id) VALUES (16,'movie',7,4,'viewer')`)
		exec(`UPDATE titles SET media_kind = 'adult', kind = 'adult_movie' WHERE id = 13`)

		if err := migrateCatalogDialect(ctx, db, engine, ""); err == nil || !strings.Contains(err.Error(), "D34: removed adult catalog data exists") {
			t.Fatalf("expected the upgrade to reject unsupported rows, got %v", err)
		}
		var kind string
		if err := db.QueryRowContext(ctx, "SELECT media_kind FROM titles WHERE id = 13").Scan(&kind); err != nil || kind != "adult" {
			t.Fatalf("rejected upgrade changed the title: %q, %v", kind, err)
		}
		var adult bool
		if err := db.QueryRowContext(ctx, "SELECT adult FROM role_assignments WHERE id = 11").Scan(&adult); err != nil || !adult {
			t.Fatalf("rejected upgrade changed the assignment: %t, %v", adult, err)
		}
		exec(`UPDATE titles SET media_kind = 'movie', kind = 'movie' WHERE id = 13`)

		open = false
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}
		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		assignment, err := upgraded.Catalog.RoleAssignment.Get(ctx, 11)
		if err != nil {
			t.Fatal(err)
		}
		if assignment.UserID != "viewer" || assignment.Role != "viewer" || assignment.Source != "oidc_group" ||
			!reflect.DeepEqual(assignment.Kinds, []string{"movie"}) || !reflect.DeepEqual(assignment.LibraryGroups, []string{"group-a"}) ||
			assignment.Ownership == nil || *assignment.Ownership != "own" ||
			assignment.SourceProviderID != "oidc" || assignment.SourceRuleID != "oidc-rule" || !assignment.CreatedAt.Equal(at) {
			t.Fatalf("upgrade changed the assignment's remaining access: %+v", assignment)
		}
		for _, query := range []string{
			"SELECT default_scope FROM oidc_providers WHERE id = 'oidc'",
			"SELECT scope FROM group_mapping_rules ORDER BY id",
			"SELECT default_scope FROM forward_auth_settings WHERE id = 'fixture'",
			"SELECT default_scope FROM media_servers WHERE id = 'media'",
		} {
			rows, err := upgraded.State.DB.QueryContext(ctx, query)
			if err != nil {
				t.Fatal(err)
			}
			checkMigratedScope(t, rows, query)
		}
		dependent, err := upgraded.Catalog.ExternalID.Get(ctx, 15)
		if err != nil || dependent.ItemID == nil || *dependent.ItemID != 12 || dependent.Value != "45" {
			t.Fatalf("upgrade lost item dependency: %v, %v", dependent, err)
		}
		title, err := upgraded.Catalog.Title.Get(ctx, 13)
		if err != nil || title.MediaKind != "movie" || title.ItemID == nil || *title.ItemID != 12 {
			t.Fatalf("upgrade changed the title: %v, %v", title, err)
		}
		quota, err := upgraded.Catalog.RequestQuota.Get(ctx, 16)
		if err != nil || quota.MediaKind != "movie" || quota.Days != 7 || quota.UnitLimit == nil || *quota.UnitLimit != 4 {
			t.Fatalf("upgrade changed request quota: %v, %v", quota, err)
		}
	})
}

func checkMigratedScope(t *testing.T, rows *sql.Rows, query string) {
	t.Helper()
	defer rows.Close()
	want := schema.AssignmentScope{Kinds: []string{"movie"}, LibraryGroups: []string{"group-a"}, Ownership: "own"}
	count := 0
	for rows.Next() {
		count++
		var raw []byte
		var scope schema.AssignmentScope
		var fields map[string]json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &scope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if _, exists := fields["adult"]; exists || !reflect.DeepEqual(scope, want) {
			t.Fatalf("unexpected scope for %s: %s", query, raw)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantCount := 1
	if strings.Contains(query, "group_mapping_rules") {
		wantCount = 2
	}
	if count != wantCount {
		t.Fatalf("%s returned %d rows, want %d", query, count, wantCount)
	}
}
