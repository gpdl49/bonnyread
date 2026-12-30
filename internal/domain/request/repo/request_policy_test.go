package repo

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestRequestPolicyStorage(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		exec := func(stmt string) {
			t.Helper()
			if _, err := s.State.DB.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"alice", "bob"} {
			s.Catalog.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("requester").SaveX(ctx)
		}
		s.Catalog.SlotDefinition.Create().SetID("sd").SetName("SD").SetMediaKind("movie").SetQualityFamily("video").SetScoreDomain("movie").SetDiscriminator("sd").SetDefaultForRequests(true).SaveX(ctx)
		err = s.Transact(ctx, func(tx *store.Tx) error {
			q, err := LoadRequestQuotas(ctx, tx, "alice", "movie", nil)
			if err != nil || !reflect.DeepEqual(q, RequestQuotaOverrides{}) {
				t.Fatalf("missing quota rows: %+v %v", q, err)
			}
			p, err := LoadRequestSlotPolicy(ctx, tx, "sd", "movie")
			if err != nil || !p.DefaultForRequests || p.RequestableBy != nil || p.AutoApproveFor != nil {
				t.Fatalf("unconfigured slot: %+v %v", p, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		const insert = "INSERT INTO request_quota (media_kind,default_subject,user_id,days,unit_limit) VALUES "
		exec(insert + "('movie','global',NULL,30,20),('movie','requester',NULL,5,NULL),('movie',NULL,'alice',7,0),('movie',NULL,'bob',1,1),('movie','member',NULL,2,2),('tv','global',NULL,3,3)")
		exec(`UPDATE slot_definitions SET requestable_by = '[]', auto_approve_for = '["member"]' WHERE id='sd'`)
		err = s.Transact(ctx, func(tx *store.Tx) error {
			q, err := LoadRequestQuotas(ctx, tx, "alice", "movie", []string{"requester"})
			want := RequestQuotaOverrides{User: &request.Quota{Days: 7, Limit: new(int64(0))}, Global: &request.Quota{Days: 30, Limit: new(int64(20))}, Roles: map[string]request.Quota{"requester": {Days: 5}}}
			if err != nil || !reflect.DeepEqual(q, want) {
				t.Fatalf("scoped overrides: %+v %v", q, err)
			}
			p, err := LoadRequestSlotPolicy(ctx, tx, "sd", "movie")
			if err != nil || !reflect.DeepEqual(p, RequestSlotPolicy{DefaultForRequests: true, RequestableBy: []string{}, AutoApproveFor: []string{"member"}}) {
				t.Fatalf("configured slot: %+v %v", p, err)
			}
			for _, tc := range []struct{ id, kind string }{{"missing", "movie"}, {"sd", "tv"}} {
				if _, err := LoadRequestSlotPolicy(ctx, tx, tc.id, slotdefinition.MediaKind(tc.kind)); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("slot %v: %v", tc, err)
				}
			}
			if _, err := LoadRequestQuotas(ctx, tx, "missing", "movie", nil); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("missing user: %v", err)
			}
			if _, err := LoadRequestQuotas(ctx, tx, "alice", "movie", []string{"removed"}); err == nil {
				t.Fatal("accepted missing role")
			}
			if _, err := LoadRequestQuotas(ctx, tx, "alice", "bogus", nil); err == nil {
				t.Fatal("accepted invalid kind")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{
			"('movie','global',NULL,1,1)", "('movie','requester',NULL,1,1)", "('movie',NULL,'alice',1,1)",
			"('tv','member','alice',1,1)", "('book',NULL,NULL,1,1)", "('book',NULL,'missing',1,1)", "('book','removed',NULL,1,1)",
			"('book','global',NULL,0,1)", "('book','global',NULL,106752,1)", "('book','global',NULL,1,-1)", "('bad','global',NULL,1,1)",
		} {
			if _, err := s.State.DB.ExecContext(ctx, insert+bad); err == nil {
				t.Fatalf("accepted invalid config %s", bad)
			}
		}
		for _, column := range []string{"requestable_by", "auto_approve_for"} {
			for _, bad := range []string{`["removed"]`, `null`, `{}`} {
				exec("UPDATE slot_definitions SET " + column + " = '" + bad + "' WHERE id='sd'")
				err = s.Transact(ctx, func(tx *store.Tx) error { _, err := LoadRequestSlotPolicy(ctx, tx, "sd", "movie"); return err })
				if err == nil {
					t.Fatalf("accepted %s = %s", column, bad)
				}
			}
			exec("UPDATE slot_definitions SET " + column + " = NULL WHERE id='sd'")
		}
		exec("DELETE FROM users WHERE id='alice'")
		var count int
		if err := s.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM request_quota WHERE user_id = 'alice'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("stale user policy: count %d, %v", count, err)
		}
	})
}
