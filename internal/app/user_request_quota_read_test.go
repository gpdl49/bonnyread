package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
)

func TestDraftRequestQuotaRead(t *testing.T) {
	checkPlatformEngines(t, testDraftRequestQuotaRead)
}

func testDraftRequestQuotaRead(t *testing.T, db store.DatabaseConfig) {
	ctx := t.Context()
	f := newTVImportFixture(t, db)
	app, c := f.app, f.app.store.Catalog
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	app.credentials.SetClockForTest(func() time.Time { return now })
	for _, id := range []string{"alice", "bob"} {
		c.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("owner").SaveX(ctx)
		c.RoleAssignment.Create().SetUserID(id).SetRole("requester").SetSource("manual").SaveX(ctx)
	}
	series := c.Entity.Query().Where(entity.KindEQ(entity.KindSeries)).FirstIDX(ctx)
	charge := func(id string, age time.Duration, units int64, bypass bool) {
		c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy(id).SetEntityID(series).SetTargetKey(library.EntityTargetKey(series)).SetSlotDefinitionID(tvMonitoringSlotID).SetIncludeSpecials(false).SetQuotaUnits(int(units)).SetStatus("pending").SetIgnoreQuota(bypass).SetCreatedAt(now.Add(-age)).SaveX(ctx)
	}
	charge("alice", 24*time.Hour, 3, false)
	charge("alice", 7*24*time.Hour, 4, false)
	charge("alice", 3*time.Hour, 5, true)
	charge("bob", time.Hour, 9, false)
	alice := access.Principal{UserID: "alice", CredentialKind: access.CredentialSession}
	self := httpapi.WithPrincipal(ctx, alice)
	read := func() gen.RequestQuotas {
		t.Helper()
		q, err := app.GetMyRequestQuota(self)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	q := read()
	readOnly := alice
	readOnly.CredentialKind = access.CredentialAPIKey
	readOnly.Cap = []string{"request:read"}
	own, err := app.GetMyRequestQuota(httpapi.WithPrincipal(ctx, readOnly))
	if err != nil || own["tv"].Limit.MustGet() != 10 {
		t.Fatalf("authenticated self quota: %+v %v", own, err)
	}
	if len(q) != 5 || q["movie"].Limit.MustGet() != 10 || q["tv"].Limit.MustGet() != 10 || q["tv"].Days != 7 || q["tv"].Used != 3 || q["tv"].Remaining.MustGet() != 7 || !q["tv"].ResetsAt.MustGet().Equal(now.Add(6*24*time.Hour)) || !q["movie"].ResetsAt.IsNull() {
		t.Fatalf("built-in quota and window: %+v", q)
	}
	if _, ok := q["adult"]; ok {
		t.Fatal("removed kind in quota response")
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := app.store.State.DB.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO request_quota (default_subject,user_id,media_kind,days,unit_limit) VALUES ('global',NULL,'book',28,8), ('requester',NULL,'tv',2,4), (NULL,'alice','movie',31,0), (NULL,'alice','tv',5,NULL)")
	q = read()
	if q["movie"].Limit.MustGet() != 0 || q["movie"].Remaining.MustGet() != 0 || q["book"].Limit.MustGet() != 8 || q["book"].Days != 28 || !q["tv"].Limit.IsNull() || !q["tv"].Remaining.IsNull() || q["tv"].Used != 3 || !q["tv"].ResetsAt.MustGet().Equal(now.Add(4*24*time.Hour)) {
		t.Fatalf("configured quota: %+v", q)
	}
	exec("DELETE FROM request_quota WHERE user_id='alice' AND media_kind='tv'")
	if tv := read()["tv"]; tv.Limit.MustGet() != 4 || tv.Days != 2 || tv.Remaining.MustGet() != 1 {
		t.Fatalf("role inheritance: %+v", tv)
	}

	// The inspecting credential may read user quotas but cannot create requests.
	reader := access.Principal{UserID: "bob", CredentialKind: access.CredentialAPIKey, Grants: []string{"*"}, Cap: []string{"user:read"}, Assignments: []access.Assignment{{Role: "admin", Grants: []string{"user:read"}, Kinds: []string{"tv"}}}}
	get := func(p access.Principal, id string) (gen.RequestQuotas, error) {
		return app.GetUserRequestQuota(httpapi.WithPrincipal(ctx, p), id)
	}
	q, err = get(reader, "alice")
	if err != nil || len(q) != 1 || q["tv"].Limit.MustGet() != 4 || q["tv"].Used != 3 {
		t.Fatalf("named read: %+v %v", q, err)
	}
	denied := func(p access.Principal, id, code string) {
		t.Helper()
		got, err := get(p, id)
		if got != nil || requestProblemCode(t, err) != code {
			t.Fatalf("expected %s: %+v %v", code, got, err)
		}
	}
	denied(alice, "alice", "forbidden") // explicit-ID operation always requires user:read
	denied(alice, "missing", "forbidden")
	denied(reader, "missing", "not_found")
	capped := reader
	capped.Cap = []string{"request:read"}
	denied(capped, "alice", "forbidden")
	groupReader := reader
	groupReader.Assignments = []access.Assignment{{Role: "admin", Grants: []string{"user:read"}, LibraryGroups: []string{"A"}}, {Role: "viewer", Grants: []string{"request:read"}}}
	denied(groupReader, "alice", "forbidden")
	denied(groupReader, "missing", "forbidden")
	ownsOnly := reader
	ownsOnly.Assignments = []access.Assignment{{Grants: []string{"user:read"}, Ownership: access.OwnershipOwn}}
	denied(ownsOnly, "alice", "forbidden")
	denied(access.Principal{}, "alice", "unauthenticated")
	if got, err := app.GetMyRequestQuota(ctx); got != nil || requestProblemCode(t, err) != "unauthenticated" {
		t.Fatal(got, err)
	}
	alice.TOTPEnrolmentRequired = true
	if got, err := app.GetMyRequestQuota(httpapi.WithPrincipal(ctx, alice)); got != nil || requestProblemCode(t, err) != "totp_enrolment_required" {
		t.Fatal(got, err)
	}
	c.RoleAssignment.Create().SetUserID("alice").SetRole("member").SetSource("manual").SaveX(ctx)
	exec("INSERT INTO request_quota (default_subject,media_kind,days,unit_limit) VALUES ('member','tv',30,20)")
	if partial, err := app.GetMyRequestQuota(self); err == nil || partial != nil {
		t.Fatalf("ambiguous windows returned %+v, %v", partial, err)
	}
}

func TestRequestQuotaContract(t *testing.T) {
	doc, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for path, perm := range map[string]string{"/api/v1/users/me/quota": "authenticated", "/api/v1/users/{id}/quota": "user:read"} {
		op := doc.Paths.Value(path).Get
		if op.Extensions["x-permission"] != perm {
			t.Fatalf("unexpected route or permission %s", path)
		}
	}
	got := gen.RequestQuotas{"tv": {Days: 7, Limit: quotaNullable[int64](nil), Remaining: quotaNullable[int64](nil), ResetsAt: quotaNullable[time.Time](nil)}}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := doc.Components.Schemas["RequestQuotas"].Value.VisitJSON(value); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
}
