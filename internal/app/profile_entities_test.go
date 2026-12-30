package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// pcdHTTP drives the PCD entity API through a real listener with a
// synthetic profile database: a custom format, a delay profile and a
// quality profile that references both, linked with the ask strategy.
type pcdHTTP struct {
	h                         *identityHarness
	server                    *httptest.Server
	cf, delay, profile, other int64
}

type pcdResponse struct {
	status int
	etag   string
	body   string
}

func openPcdHTTP(t *testing.T) *pcdHTTP {
	t.Helper()
	h := openIdentityApp(t, nil)
	f := &pcdHTTP{h: h, server: httptest.NewServer(h.handler)}
	t.Cleanup(f.server.Close)
	ctx := t.Context()
	err := h.core.store.Transact(ctx, func(tx *store.Tx) error {
		db, err := f.h.core.pcdRepository().CreatePcdDatabase(ctx, tx, pcdstore.PcdDatabaseSpec{Name: "Synthetic", ShortName: "syn", Kind: "git", Strategy: merge.StrategyAsk})
		if err != nil {
			return err
		}
		if f.cf, err = f.h.core.pcdRepository().CreatePcdEntity(ctx, tx, db, merge.AggregateCustomFormat, pcdTestDoc(t, map[string]string{
			"name": `"HDR Formats"`, "include_in_rename": `false`,
		})); err != nil {
			return err
		}
		if f.delay, err = f.h.core.pcdRepository().CreatePcdEntity(ctx, tx, db, merge.AggregateDelayProfile, pcdTestDoc(t, map[string]string{
			"name": `"Default"`, "protocol": `{"preferred_protocol":"prefer_usenet"}`, "usenet_delay": `0`, "torrent_delay": `60`,
			"bypass": `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true,"minimum_custom_format_score":500}`,
		})); err != nil {
			return err
		}
		if f.profile, err = f.h.core.pcdRepository().CreatePcdEntity(ctx, tx, db, merge.AggregateQualityProfile, pcdTestDoc(t, f.profileDoc(nil))); err != nil {
			return err
		}
		f.other, err = f.h.core.pcdRepository().CreatePcdEntity(ctx, tx, db, merge.AggregateCustomFormat, pcdTestDoc(t, map[string]string{
			"name": `"Detached"`, "include_in_rename": `false`,
		}))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *pcdHTTP) profileDoc(changes map[string]string) map[string]string {
	doc := map[string]string{
		"name": `"WEB-1080p"`, "upgrades_allowed": `true`, "min_cf_score": `0`, "upgrade_until_score": `10000`,
		"upgrade_score_increment": `1`, "delay_profile": fmt.Sprint(f.delay),
		"items": `[{"quality":"HDTV-1080p","enabled":true,"cutoff":false},` +
			`{"group":{"name":"WEB 1080p","members":["WEBDL-1080p","WEBRip-1080p"]},"enabled":true,"cutoff":true}]`,
		merge.ScorePath(f.cf, "*").String(): `100`,
	}
	for k, v := range changes {
		if v == "" {
			delete(doc, k)
		} else {
			doc[k] = v
		}
	}
	return doc
}

func pcdTestDoc(t *testing.T, raw map[string]string) map[string]merge.Value {
	t.Helper()
	out := make(map[string]merge.Value, len(raw))
	for k, v := range raw {
		value, err := merge.ParseValue([]byte(v))
		if err != nil {
			t.Fatalf("parse %s: %v", v, err)
		}
		out[k] = value
	}
	return out
}

// docJSON is the PUT body for a raw path document.
func docJSON(doc map[string]string) string {
	parts := make([]string, 0, len(doc))
	for k, v := range doc {
		key, _ := json.Marshal(k)
		parts = append(parts, string(key)+":"+v)
	}
	return `{"doc":{` + strings.Join(parts, ",") + `}}`
}

func (f *pcdHTTP) do(t *testing.T, method, route, ifMatch, body string, session *http.Cookie) pcdResponse {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+route, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet {
		r.Header.Set("Origin", identityOrigin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		r.Header.Set("If-Match", ifMatch)
	}
	if session != nil {
		r.AddCookie(session)
	}
	resp, err := f.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return pcdResponse{status: resp.StatusCode, etag: resp.Header.Get("ETag"), body: string(raw)}
}

func (f *pcdHTTP) entityRoute(id int64, suffix string) string {
	return fmt.Sprintf("/api/v1/profile-entities/%d%s", id, suffix)
}

func expectPcd(t *testing.T, got pcdResponse, status int, code string) {
	t.Helper()
	if got.status != status || (code != "" && !strings.Contains(got.body, `"code":"`+code+`"`)) {
		t.Fatalf("got %d %s, want %d %s", got.status, got.body, status, code)
	}
}

func decodePcd[T any](t *testing.T, got pcdResponse) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(got.body), &v); err != nil {
		t.Fatalf("decode %s: %v", got.body, err)
	}
	return v
}

// entity reads the entity over HTTP and checks the ETag matches its revision.
func (f *pcdHTTP) entity(t *testing.T, id int64, session *http.Cookie) gen.ProfileEntity {
	t.Helper()
	got := f.do(t, "GET", f.entityRoute(id, ""), "", "", session)
	expectPcd(t, got, 200, "")
	body := decodePcd[gen.ProfileEntity](t, got)
	if got.etag != fmt.Sprintf(`"%d"`, body.Revision) {
		t.Fatalf("ETag %s for revision %d", got.etag, body.Revision)
	}
	return body
}

func pathOf(t *testing.T, e gen.ProfileEntity, path string) gen.ProfileEntityPath {
	t.Helper()
	for _, p := range e.Paths {
		if p.Path == path {
			return p
		}
	}
	t.Fatalf("no path %s in %+v", path, e.Paths)
	return gen.ProfileEntityPath{}
}

func raw(v any) string {
	if v == nil {
		return "<absent>"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (f *pcdHTTP) audits(t *testing.T, action string) []*ent.AuditEvent {
	t.Helper()
	return f.h.audit(action)
}

func TestProfileEntityReadAndEditOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()

	e := f.entity(t, f.profile, owner)
	if e.Revision != 1 || e.Kind != gen.ProfileAggregateQualityProfile || e.Strategy != "ask" || e.Writable || len(e.Patches) != 0 {
		t.Fatalf("seeded entity: %+v", e)
	}
	if p := pathOf(t, e, "min_cf_score"); p.State != "clean" || raw(p.Upstream) != "0" || raw(p.Effective) != "0" || p.Local != nil {
		t.Fatalf("clean provenance: %+v", p)
	}

	route := f.entityRoute(f.profile, "")
	edited := f.profileDoc(map[string]string{"min_cf_score": `50`, "upgrade_until_score": `9007199254740993`})
	// If-Match is required, must name a revision, and must be current.
	expectPcd(t, f.do(t, "PUT", route, "", docJSON(edited), owner), 400, "")
	expectPcd(t, f.do(t, "PUT", route, `W/"1"`, docJSON(edited), owner), 412, "precondition_failed")
	expectPcd(t, f.do(t, "PUT", route, `"2"`, docJSON(edited), owner), 412, "precondition_failed")
	if got := f.entity(t, f.profile, owner); got.Revision != 1 || len(got.Patches) != 0 || len(f.audits(t, "profile_entity.edited")) != 0 {
		t.Fatalf("rejected preconditions changed state: %+v", got)
	}

	got := f.do(t, "PUT", route, `"1"`, docJSON(edited), owner)
	expectPcd(t, got, 200, "")
	write := decodePcd[gen.ProfileEntityWrite](t, got)
	if got.etag != `"2"` || !write.Changed || write.Entity.Revision != 2 || len(write.Shadowed) != 0 {
		t.Fatalf("edit: %s %s", got.etag, got.body)
	}
	if !strings.Contains(got.body, `"upgrade_until_score":9007199254740993`) {
		t.Fatalf("integer literal not preserved: %s", got.body)
	}
	p := pathOf(t, write.Entity, "min_cf_score")
	if p.State != "overridden" || raw(p.Upstream) != "0" || raw(p.Effective) != "50" || p.Local == nil ||
		raw(p.Local.Base) != "0" || raw(p.Local.Value) != "50" || p.Local.Op != "set" || p.Local.State != "active" {
		t.Fatalf("overridden provenance: %+v", p)
	}
	rows := f.audits(t, "profile_entity.edited")
	if len(rows) != 1 || rows[0].TargetType != "profile_entity" || rows[0].TargetID != fmt.Sprint(f.profile) ||
		rows[0].TargetName != "WEB-1080p" || rows[0].ActorUserID == "" || rows[0].Outcome != auditevent.OutcomeOk {
		t.Fatalf("edit audit: %+v", rows)
	}
	diff, _ := json.Marshal(rows[0].Diff)
	if !strings.Contains(string(diff), `"local:min_cf_score"`) || !strings.Contains(string(diff), `"revision":{"after":2,"before":1}`) {
		t.Fatalf("edit audit diff: %s", diff)
	}
	for _, row := range f.h.core.store.Catalog.PcdPatch.Query().AllX(t.Context()) {
		if row.AuthorID == nil || *row.AuthorID != rows[0].ActorUserID {
			t.Fatalf("patch %s author %v, want %s", row.Path, row.AuthorID, rows[0].ActorUserID)
		}
	}

	// The stale ETag is now refused; the same document again changes nothing.
	expectPcd(t, f.do(t, "PUT", route, `"1"`, docJSON(edited), owner), 412, "precondition_failed")
	got = f.do(t, "PUT", route, `"2"`, docJSON(edited), owner)
	expectPcd(t, got, 200, "")
	if write := decodePcd[gen.ProfileEntityWrite](t, got); write.Changed || write.Entity.Revision != 2 || got.etag != `"2"` {
		t.Fatalf("repeat edit: %s", got.body)
	}

	// Invalid candidates are refused with per-path errors and change nothing.
	invalid := f.do(t, "PUT", route, `"2"`, docJSON(f.profileDoc(map[string]string{"min_cf_score": `50`, "upgrade_score_increment": `0`})), owner)
	expectPcd(t, invalid, 422, "invalid_profile_entity")
	if !strings.Contains(invalid.body, `"pointer":"/doc/upgrade_score_increment"`) {
		t.Fatalf("invalid edit: %s", invalid.body)
	}
	expectPcd(t, f.do(t, "PUT", route, `"2"`, docJSON(f.profileDoc(map[string]string{"no_such_field": `1`})), owner), 422, "invalid_profile_entity")
	expectPcd(t, f.do(t, "PUT", route, `"2"`, `{"doc":{},"layer":"draft"}`, owner), 400, "")
	if got := f.entity(t, f.profile, owner); got.Revision != 2 || len(got.Patches) != 2 || len(f.audits(t, "profile_entity.edited")) != 2 {
		t.Fatalf("rejected edits changed state: %+v", got)
	}

	// Concurrent writers prepared against one revision: exactly one commits.
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Go(func() {
			doc := f.profileDoc(map[string]string{"min_cf_score": fmt.Sprint(60 + i)})
			statuses[i] = f.do(t, "PUT", route, `"2"`, docJSON(doc), owner).status
		})
	}
	wg.Wait()
	won := 0
	for _, s := range statuses {
		switch s {
		case 200:
			won++
		case 412:
		default:
			t.Fatalf("concurrent statuses: %v", statuses)
		}
	}
	if won != 1 {
		t.Fatalf("concurrent statuses: %v", statuses)
	}
	if got := f.entity(t, f.profile, owner); got.Revision != 3 {
		t.Fatalf("after concurrent writes: revision %d", got.Revision)
	}
}

func TestProfileEntityDenialsOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	f.h.addUser("member", user.RoleMember)
	f.h.addUser("manager", user.RoleManager)
	member := f.h.loginAs("member")
	manager := f.h.loginAs("manager")
	route := f.entityRoute(f.profile, "")
	doc := docJSON(f.profileDoc(map[string]string{"min_cf_score": `5`}))

	expectPcd(t, f.do(t, "GET", route, "", "", nil), 401, "")
	expectPcd(t, f.do(t, "GET", route, "", "", member), 403, "forbidden")
	expectPcd(t, f.do(t, "PUT", route, `"1"`, doc, member), 403, "forbidden")
	expectPcd(t, f.do(t, "POST", f.entityRoute(f.profile, "/reset"), `"1"`, `{}`, member), 403, "forbidden")
	expectPcd(t, f.do(t, "POST", f.entityRoute(f.profile, "/conflicts/resolve"), `"1"`,
		`{"resolutions":[{"path":"min_cf_score","resolution":"keep"}]}`, member), 403, "forbidden")
	if denied := f.audits(t, "profile:read"); len(denied) != 1 || denied[0].Outcome != auditevent.OutcomeDenied ||
		denied[0].OperationID != "getProfileEntity" {
		t.Fatalf("denied read audit: %+v", denied)
	}
	if denied := f.audits(t, "profile:update"); len(denied) != 3 {
		t.Fatalf("denied write audits: %+v", denied)
	}
	// A write without the same-origin header is refused before the backend.
	r, _ := http.NewRequestWithContext(t.Context(), "PUT", f.server.URL+route, strings.NewReader(doc))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("If-Match", `"1"`)
	r.AddCookie(owner)
	resp, err := f.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin write: %d", resp.StatusCode)
	}
	if e := f.entity(t, f.profile, owner); e.Revision != 1 || len(e.Patches) != 0 {
		t.Fatalf("denied writes changed state: %+v", e)
	}

	// A manager holds profile:*; unknown and unsupported entities are refused.
	expectPcd(t, f.do(t, "PUT", route, `"1"`, doc, manager), 200, "")
	expectPcd(t, f.do(t, "GET", f.entityRoute(999999, ""), "", "", manager), 404, "not_found")
	expectPcd(t, f.do(t, "PUT", f.entityRoute(999999, ""), `"1"`, doc, manager), 404, "not_found")
	if err := f.h.core.store.Catalog.PcdEntity.UpdateOneID(f.other).SetOrigin(pcdentity.OriginDetached).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Detached entities are served and edited as the local create they
	// become (PRF-047); a tombstoned one is refused.
	expectPcd(t, f.do(t, "GET", f.entityRoute(f.other, ""), "", "", manager), 200, "")
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.other, ""), `"1"`, `{"doc":{"name":"\"Detached\""}}`, manager), 200, "")
	if e := f.entity(t, f.other, manager); e.Origin != "detached" || e.Name != `"Detached"` {
		t.Fatalf("edited detached entity = %+v", e)
	}
	if err := f.h.core.store.Catalog.PcdEntity.UpdateOneID(f.other).SetOrigin(pcdentity.OriginUpstream).SetUpstreamPresent(false).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.other, ""), `"2"`, `{"doc":{"name":"\"Again\""}}`, manager), 409, "profile_entity_unsupported")
}

func TestProfileEntityConflictResolutionAndResetOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	ctx := t.Context()
	edited := f.profileDoc(map[string]string{"min_cf_score": `50`, "upgrades_allowed": `false`})
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.profile, ""), `"1"`, docJSON(edited), owner), 200, "")

	// A pull changes both overridden paths upstream: under ask they pend and
	// the user's values stay in effect (PRF-041, PRF-042).
	pulled := f.profileDoc(map[string]string{"min_cf_score": `20`, "upgrades_allowed": `true`, "upgrade_until_score": `20000`})
	if err := f.h.core.store.Transact(ctx, func(tx *store.Tx) error {
		_, err := f.h.core.pcdRepository().UpdatePcdUpstream(ctx, tx, f.profile, pcdTestDoc(t, pulled))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e := f.entity(t, f.profile, owner)
	p := pathOf(t, e, "min_cf_score")
	if e.Revision != 3 || p.State != "pending" || raw(p.Effective) != "50" || p.Local == nil ||
		raw(p.Local.PendingUpstream) != "20" || p.Local.Conflict == nil || *p.Local.Conflict != "guard_mismatch" {
		t.Fatalf("pending provenance: revision %d %+v", e.Revision, p)
	}
	// Upstream still equals the base of the upgrades_allowed patch: clean.
	if p := pathOf(t, e, "upgrades_allowed"); p.State != "overridden" || raw(p.Effective) != "false" {
		t.Fatalf("upgrades_allowed: %+v", p)
	}
	if raw(e.Effective["upgrade_until_score"]) != "20000" {
		t.Fatalf("unpatched upstream change: %+v", e.Effective)
	}

	resolve := f.entityRoute(f.profile, "/conflicts/resolve")
	keep := `{"resolutions":[{"path":"min_cf_score","resolution":"keep"}]}`
	expectPcd(t, f.do(t, "POST", resolve, `"2"`, keep, owner), 412, "precondition_failed")
	// A batch naming a path without a pending conflict fails as a whole.
	expectPcd(t, f.do(t, "POST", resolve, `"3"`,
		`{"resolutions":[{"path":"min_cf_score","resolution":"keep"},{"path":"upgrade_until_score","resolution":"take"}]}`, owner),
		409, "conflict_not_pending")
	expectPcd(t, f.do(t, "POST", resolve, `"3"`, `{"resolutions":[]}`, owner), 400, "")
	if again := f.entity(t, f.profile, owner); again.Revision != 3 || pathOf(t, again, "min_cf_score").State != "pending" {
		t.Fatalf("failed batch changed state: %+v", pathOf(t, again, "min_cf_score"))
	}

	got := f.do(t, "POST", resolve, `"3"`, keep, owner)
	expectPcd(t, got, 200, "")
	write := decodePcd[gen.ProfileEntityWrite](t, got)
	p = pathOf(t, write.Entity, "min_cf_score")
	if got.etag != `"4"` || !write.Changed || p.State != "overridden" || raw(p.Effective) != "50" ||
		raw(p.Local.Base) != "20" || p.Local.State != "active" || p.Local.PendingUpstream != nil {
		t.Fatalf("keep: %s", got.body)
	}
	if rows := f.audits(t, "profile_entity.conflicts_resolved"); len(rows) != 1 || rows[0].TargetID != fmt.Sprint(f.profile) {
		t.Fatalf("resolve audit: %+v", rows)
	}

	// Reset restores upstream for the named path only; an empty list is a no-op.
	reset := f.entityRoute(f.profile, "/reset")
	got = f.do(t, "POST", reset, `"4"`, `{"paths":[]}`, owner)
	expectPcd(t, got, 200, "")
	if write := decodePcd[gen.ProfileEntityWrite](t, got); write.Changed || write.Entity.Revision != 4 {
		t.Fatalf("empty reset: %s", got.body)
	}
	got = f.do(t, "POST", reset, `"4"`, `{"paths":["min_cf_score"]}`, owner)
	expectPcd(t, got, 200, "")
	write = decodePcd[gen.ProfileEntityWrite](t, got)
	if p := pathOf(t, write.Entity, "min_cf_score"); !write.Changed || write.Entity.Revision != 5 || p.State != "clean" ||
		raw(p.Effective) != "20" || p.Local != nil {
		t.Fatalf("path reset: %s", got.body)
	}
	expectPcd(t, f.do(t, "POST", reset, `"4"`, `{}`, owner), 412, "precondition_failed")
	got = f.do(t, "POST", reset, `"5"`, `{}`, owner)
	expectPcd(t, got, 200, "")
	if write := decodePcd[gen.ProfileEntityWrite](t, got); write.Entity.Revision < 5 || len(write.Entity.Patches) != 0 {
		t.Fatalf("full reset: %s", got.body)
	}
	if rows := f.audits(t, "profile_entity.reset"); len(rows) != 3 {
		t.Fatalf("reset audits: %+v", rows)
	}
}

// TestProfileEntityWriteRollsBackWithItsAudit fails the audit insert after
// the store has written the patches: the request fails and neither the
// patches nor the revision bump survive.
func TestProfileEntityWriteRollsBackWithItsAudit(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	ctx := t.Context()
	if _, err := f.h.core.store.State.DB.ExecContext(ctx, `CREATE TRIGGER fixture_fail_pcd_audit BEFORE INSERT ON audit_events
		WHEN NEW.target_type = 'profile_entity' BEGIN SELECT RAISE(ABORT, 'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	route := f.entityRoute(f.profile, "")
	got := f.do(t, "PUT", route, `"1"`, docJSON(f.profileDoc(map[string]string{"min_cf_score": `50`})), owner)
	expectPcd(t, got, 500, "")
	if strings.Contains(got.body, "fixture audit failure") {
		t.Fatalf("internal error leaked: %s", got.body)
	}
	if e := f.entity(t, f.profile, owner); e.Revision != 1 || len(e.Patches) != 0 || raw(e.Effective["min_cf_score"]) != "0" {
		t.Fatalf("failed write left state: %+v", e)
	}
	if n := f.h.core.store.Catalog.PcdPatch.Query().CountX(ctx); n != 0 {
		t.Fatalf("%d patches survived the rollback", n)
	}
	if _, err := f.h.core.store.State.DB.ExecContext(ctx, `DROP TRIGGER fixture_fail_pcd_audit`); err != nil {
		t.Fatal(err)
	}
	expectPcd(t, f.do(t, "PUT", route, `"1"`, docJSON(f.profileDoc(map[string]string{"min_cf_score": `50`})), owner), 200, "")
}
