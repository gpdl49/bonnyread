package app_test

import (
	"encoding/json"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestRequestPolicyAdministrationOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestPolicyAdministration(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestPolicyAdministration(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestPolicyAdministration(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	owner := s.login("owner")
	s.must(s.db.QueryRowContext(t.Context(), "SELECT id FROM users WHERE username = 'owner'").Scan(&owner.id))
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.must(spec.Validate(t.Context()))
	s.spec = spec
	alice := s.user(owner, "alice", "requester", "")
	admin := s.user(owner, "admin", "admin", "")
	member := s.user(owner, "member", "member", "")
	managerUser := s.user(owner, "manager", "manager", "")
	viewer := s.user(owner, "viewer", "viewer", "")
	group := s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"TV","rootFolderIds":["tv-library"]}`))
	scoped := s.user(owner, "scoped", "admin", group)
	key := s.apiKey(owner, `"user:read","library:read"`)

	const (
		defaults  = "/api/v1/request-quota-defaults/"
		requester = defaults + "requester/tv"
		manager   = defaults + "manager/tv"
		global    = defaults + "global/music"
		globalTV  = defaults + "global/tv"
		slot      = "/api/v1/slot-definitions/tv-hd/request-rights"
		mine      = "/api/v1/users/me/quota"
		requests  = "/api/v1/requests"
		inherited = `{"configured":null}`
	)
	override := "/api/v1/users/" + alice.id + "/quota-overrides/tv"
	check := func(who caller, method, path, body string, status int, want string) reply {
		t.Helper()
		got := s.send(who, method, path, body)
		if got.StatusCode != status || (want != "" && !sameJSON(got.body, []byte(want))) {
			t.Fatalf("%s %s: got %d %s, want %d %s", method, path, got.StatusCode, got.body, status, want)
		}
		return got
	}
	assertQuotaFor := func(who caller, path, kind string, days int, limit string) {
		t.Helper()
		res := check(who, "GET", path, "", 200, "")
		var quotas gen.RequestQuotas
		s.must(json.Unmarshal(res.body, &quotas))
		actual, err := json.Marshal(quotas[kind].Limit)
		s.must(err)
		if quotas[kind].Days != days || string(actual) != limit {
			t.Fatalf("%s quota: %s", kind, res.body)
		}
	}
	assertQuota := func(kind string, days int, limit string) {
		t.Helper()
		assertQuotaFor(alice, mine, kind, days, limit)
	}
	audit := func(res reply, operation, action, target, outcome string) json.RawMessage {
		t.Helper()
		var op, perm, result string
		var id *string
		var diff []byte
		const query = "SELECT operation_id, action, target_id, outcome, diff FROM audit_events WHERE request_id = ?"
		s.must(s.db.QueryRowContext(t.Context(), store.Bind(s.pg, query), res.Header.Get("X-Request-Id")).Scan(&op, &perm, &id, &result, &diff))
		if op != operation || perm != action || (id == nil && target != "") || (id != nil && *id != target) || result != outcome ||
			s.count("SELECT COUNT(*) FROM audit_events WHERE request_id = ?", res.Header.Get("X-Request-Id")) != 1 {
			t.Fatalf("audit for %s: %s %s %v %s %s", operation, op, perm, id, result, diff)
		}
		return diff
	}

	assertQuota("tv", 7, "null")
	for _, who := range []caller{alice, member, managerUser, admin, owner} {
		assertQuotaFor(who, mine, "tv", 7, "null")
		assertQuotaFor(owner, "/api/v1/users/"+who.id+"/quota", "movie", 7, "null")
	}
	check(viewer, "GET", mine, "", 200, "{}")
	// A whole eleven-season series exceeds the old Requester default.
	check(alice, "POST", requests, target(s.series[3][0]), 201, "")
	check(admin, "PUT", globalTV, `{"days":2,"limit":0}`, 200, "")
	for _, who := range []caller{alice, member, owner} {
		assertQuotaFor(who, mine, "tv", 2, "0")
		assertQuotaFor(owner, "/api/v1/users/"+who.id+"/quota", "tv", 2, "0")
		s.fails(s.send(who, "POST", requests, target(s.series[4][1])), 403, "quota_exceeded")
	}
	check(owner, "POST", requests, target(s.series[4][1], `,"bypassQuota":true`), 201, "")
	check(admin, "PUT", defaults+"member/tv", `{"days":3,"limit":null}`, 200, "")
	assertQuotaFor(member, mine, "tv", 3, "null")
	check(member, "POST", requests, target(s.series[5][1]), 201, "")
	check(admin, "DELETE", defaults+"member/tv", "", 204, "")
	check(admin, "DELETE", globalTV, "", 204, "")
	check(owner, "GET", requester, "", 200, inherited)
	check(key, "GET", override, "", 200, inherited)
	denial := s.send(key, "PUT", override, `{"days":7,"limit":0}`)
	s.fails(denial, 403, "forbidden")
	audit(denial, "putUserQuotaOverride", "user:update", "", "denied")
	denial = s.send(scoped, "PUT", global, `{"days":1,"limit":2}`)
	s.fails(denial, 403, "forbidden")
	audit(denial, "putRequestQuotaDefault", "user:update", "", "denied")
	denial = s.send(admin, "PUT", defaults+"owner/tv", `{"days":7,"limit":0}`)
	s.fails(denial, 403, "forbidden")
	audit(denial, "putRequestQuotaDefault", "user:update", "", "denied")
	s.fails(s.send(admin, "GET", defaults+"global/adult", ""), 400, "validation_failed")
	s.fails(s.send(scoped, "GET", slot, ""), 404, "not_found")
	s.fails(s.send(owner, "GET", "/api/v1/users/00000000-0000-0000-0000-000000000001/quota-overrides/tv", ""), 404, "not_found")
	s.fails(s.send(alice, "GET", override, ""), 403, "forbidden")

	for _, body := range []string{`{"days":7}`, `{"days":0,"limit":null}`, `{"days":106752,"limit":0}`, `{"days":7,"limit":-1}`, `{"days":7,"limit":1,"extra":true}`} {
		s.fails(s.send(owner, "PUT", override, body), 400, "validation_failed")
	}
	for _, body := range []string{`{"autoApproveFor":null}`, `{"requestableBy":["requester","requester"],"autoApproveFor":null}`, `{"requestableBy":["unknown"],"autoApproveFor":[]}`} {
		s.fails(s.send(owner, "PUT", slot, body), 400, "validation_failed")
	}
	check(owner, "GET", override, "", 200, inherited)

	check(admin, "PUT", global, `{"days":2,"limit":8}`, 200, `{"configured":{"days":2,"limit":8}}`)
	assertQuota("music", 2, "8")
	check(admin, "DELETE", global, "", 204, "")
	assertQuota("music", 7, "null")

	check(admin, "PUT", requester, `{"days":7,"limit":10}`, 200, "")
	conflict := s.send(admin, "PUT", manager, `{"days":3,"limit":5}`)
	s.fails(conflict, 409, "conflict")
	check(admin, "GET", manager, "", 200, inherited)
	if s.count("SELECT COUNT(*) FROM audit_events WHERE request_id = ? AND outcome = 'ok'", conflict.Header.Get("X-Request-Id")) != 0 {
		t.Fatal("rejected policy write left a success audit")
	}
	// Explicitly unlimited roles still need a common reporting window.
	check(admin, "PUT", requester, `{"days":7,"limit":null}`, 200, "")
	s.fails(s.send(admin, "PUT", manager, `{"days":3,"limit":null}`), 409, "conflict")
	check(admin, "PUT", requester, `{"days":7,"limit":4}`, 200, `{"configured":{"days":7,"limit":4}}`)
	check(admin, "PUT", manager, `{"days":3,"limit":5}`, 200, "")
	assertQuota("tv", 7, "4")
	check(admin, "DELETE", requester, "", 204, "")
	check(admin, "GET", requester, "", 200, inherited)
	assertQuota("tv", 7, "null")
	check(admin, "DELETE", manager, "", 204, "")

	res := check(admin, "PUT", override, `{"days":1,"limit":0}`, 200, `{"configured":{"days":1,"limit":0}}`)
	diff := audit(res, "putUserQuotaOverride", "user:update", alice.id, "ok")
	if !sameJSON(diff, []byte(`{"kind":"tv","before":{"configured":null},"after":{"configured":{"days":1,"limit":0}}}`)) {
		t.Fatalf("quota audit diff: %s", diff)
	}
	assertQuota("tv", 1, "0")
	s.fails(s.send(alice, "POST", requests, target(s.series[0][1])), 403, "quota_exceeded")
	check(admin, "PUT", override, `{"days":1,"limit":null}`, 200, `{"configured":{"days":1,"limit":null}}`)
	check(key, "GET", override, "", 200, `{"configured":{"days":1,"limit":null}}`)
	assertQuota("tv", 1, "null")
	check(alice, "POST", requests, target(s.series[6][1]), 201, "")
	res = check(admin, "DELETE", override, "", 204, "")
	audit(res, "deleteUserQuotaOverride", "user:update", alice.id, "ok")
	assertQuota("tv", 7, "null")

	const reset = `{"requestableBy":null,"autoApproveFor":null}`
	const defaultRights = `{"configured":` + reset + `,"effective":{"requestableBy":["owner","admin","manager","member","requester"],"autoApproveFor":["owner","admin","manager","member"]}}`
	check(owner, "GET", slot, "", 200, defaultRights)
	res = check(owner, "PUT", slot, `{"requestableBy":[],"autoApproveFor":null}`, 200,
		`{"configured":{"requestableBy":[],"autoApproveFor":null},"effective":{"requestableBy":[],"autoApproveFor":["owner","admin","manager","member"]}}`)
	diff = audit(res, "putSlotRequestRights", "library:update", "tv-hd", "ok")
	if !sameJSON(diff, []byte(`{"before":`+reset+`,"after":{"requestableBy":[],"autoApproveFor":null}}`)) {
		t.Fatalf("slot audit diff: %s", diff)
	}
	s.fails(s.send(alice, "POST", requests, target(s.series[0][1])), 403, "slot_not_requestable")
	check(owner, "PUT", slot, `{"requestableBy":["requester"],"autoApproveFor":["requester"]}`, 200, "")
	if created := s.ok(s.send(alice, "POST", requests, target(s.series[0][1])), 201); created.Status != gen.UserRequestStatusApproved {
		t.Fatalf("expected auto-approval, got %s", created.Status)
	}
	check(owner, "PUT", slot, reset, 200, defaultRights)
	check(key, "GET", slot, "", 200, defaultRights)
	if created := s.ok(s.send(alice, "POST", requests, target(s.series[1][1])), 201); created.Status != gen.UserRequestStatusPending {
		t.Fatalf("expected default pending status, got %s", created.Status)
	}
}

func sameJSON(got, want []byte) bool {
	var a, b any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal(want, &b) != nil {
		return false
	}
	normalizedA, _ := json.Marshal(a)
	normalizedB, _ := json.Marshal(b)
	return string(normalizedA) == string(normalizedB)
}
