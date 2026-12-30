package app

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// databaseID returns the database of the synthetic fixture.
func (f *pcdHTTP) databaseID(t *testing.T) int64 {
	t.Helper()
	row, err := f.h.core.store.Catalog.PcdEntity.Get(t.Context(), f.cf)
	if err != nil {
		t.Fatal(err)
	}
	return row.DatabaseID
}

func (f *pcdHTTP) listRoute(db int64, list, query string) string {
	route := fmt.Sprintf("/api/v1/profile-databases/%d/%s", db, list)
	if query != "" {
		route += "?" + query
	}
	return route
}

// walk follows nextCursor from the first page and returns every page.
func walk[T any](t *testing.T, f *pcdHTTP, route string, session *http.Cookie, items func(T) int, next func(T) (string, bool)) []T {
	t.Helper()
	var pages []T
	url := route
	for range 20 {
		got := f.do(t, "GET", url, "", "", session)
		expectPcd(t, got, 200, "")
		page := decodePcd[T](t, got)
		pages = append(pages, page)
		cursor, ok := next(page)
		if !ok {
			return pages
		}
		if items(page) == 0 {
			t.Fatalf("empty page with a next cursor at %s", url)
		}
		sep := "?"
		if strings.Contains(route, "?") {
			sep = "&"
		}
		url = route + sep + "cursor=" + cursor
	}
	t.Fatalf("no last page for %s", route)
	return nil
}

func nextOf(c interface {
	Get() (string, error)
	IsSpecified() bool
	IsNull() bool
}) (string, bool) {
	if !c.IsSpecified() || c.IsNull() {
		return "", false
	}
	v, _ := c.Get()
	return v, true
}

func entityPages(t *testing.T, f *pcdHTTP, route string, session *http.Cookie) []int64 {
	t.Helper()
	var ids []int64
	for _, p := range walk(t, f, route, session,
		func(p gen.ProfileEntitySummaryPage) int { return len(p.Items) },
		func(p gen.ProfileEntitySummaryPage) (string, bool) { return nextOf(p.NextCursor) }) {
		for _, e := range p.Items {
			ids = append(ids, e.Id)
		}
	}
	return ids
}

func TestProfileListingsAuthorisationOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	f.h.addUser("member", user.RoleMember)
	f.h.addUser("manager", user.RoleManager)
	member := f.h.loginAs("member")
	manager := f.h.loginAs("manager")
	db := f.databaseID(t)
	routes := []string{"/api/v1/profile-databases", f.listRoute(db, "entities", ""), f.listRoute(db, "conflicts", "")}

	for _, route := range routes {
		expectPcd(t, f.do(t, "GET", route, "", "", nil), 401, "")
		expectPcd(t, f.do(t, "GET", route, "", "", member), 403, "forbidden")
		expectPcd(t, f.do(t, "GET", route, "", "", manager), 200, "")
		expectPcd(t, f.do(t, "GET", route, "", "", owner), 200, "")
	}
	var ops []string
	for _, row := range f.audits(t, "profile:read") {
		if row.Outcome != auditevent.OutcomeDenied {
			t.Fatalf("listing audit: %+v", row)
		}
		ops = append(ops, row.OperationID)
	}
	slices.Sort(ops)
	if want := []string{"listProfileDatabaseConflicts", "listProfileDatabaseEntities", "listProfileDatabases"}; !slices.Equal(ops, want) {
		t.Fatalf("denied listing audits %v, want %v", ops, want)
	}

	// An API key is capped by its permissions (IAM-054).
	keyFor := func(permission string) string {
		w := f.h.send("POST", "/api/v1/api-keys", `{"name":"`+permission+`","permissions":["`+permission+`"]}`, cookieCredential(owner))
		f.h.expect(w, 201, "")
		return decode[struct{ Secret string }](t, w).Secret
	}
	library, profile := keyFor("library:read"), keyFor("profile:read")
	for _, route := range routes {
		f.h.expect(f.h.send("GET", route, "", keyCredential("X-Api-Key", library)), 403, "forbidden")
		f.h.expect(f.h.send("GET", route, "", keyCredential("X-Api-Key", profile)), 200, "")
	}

	// An unknown database is 404 for both per-database lists.
	expectPcd(t, f.do(t, "GET", f.listRoute(999999, "entities", ""), "", "", owner), 404, "not_found")
	expectPcd(t, f.do(t, "GET", f.listRoute(999999, "conflicts", ""), "", "", owner), 404, "not_found")
}

func TestProfileDatabaseAndEntityListingsOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	ctx := t.Context()
	db := f.databaseID(t)
	var second, secondCF int64
	if err := f.h.core.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		if second, err = f.h.core.pcdRepository().CreatePcdDatabase(ctx, tx, pcdstore.PcdDatabaseSpec{Name: "Second", ShortName: "two", Kind: "local", Writable: true}); err != nil {
			return err
		}
		secondCF, err = f.h.core.pcdRepository().CreatePcdEntity(ctx, tx, second, merge.AggregateCustomFormat, pcdTestDoc(t, map[string]string{
			"name": `"HDR Formats"`, "include_in_rename": `true`,
		}))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Databases page by id with the cursor bound to the list.
	pages := walk(t, f, "/api/v1/profile-databases?limit=1", owner,
		func(p gen.ProfileDatabasePage) int { return len(p.Items) },
		func(p gen.ProfileDatabasePage) (string, bool) { return nextOf(p.NextCursor) })
	if len(pages) != 2 || pages[0].Items[0].Id != db || pages[1].Items[0].Id != second {
		t.Fatalf("database pages: %+v", pages)
	}
	first, two := pages[0].Items[0], pages[1].Items[0]
	if first.Name != "Synthetic" || first.ShortName != "syn" || first.Kind != "git" || first.Strategy != "ask" ||
		first.Writable || first.EntityCount != 4 || first.PendingConflicts != 0 || first.CreatedAt.IsZero() {
		t.Fatalf("first database: %+v", first)
	}
	if two.Kind != "local" || two.Strategy != "override" || !two.Writable || two.EntityCount != 1 {
		t.Fatalf("second database: %+v", two)
	}

	// Entities page by id, never by name, so a rename cannot move a row.
	if ids := entityPages(t, f, f.listRoute(db, "entities", "limit=3"), owner); !slices.Equal(ids, []int64{f.cf, f.delay, f.profile, f.other}) {
		t.Fatalf("entity ids %v", ids)
	}
	if ids := entityPages(t, f, f.listRoute(second, "entities", ""), owner); !slices.Equal(ids, []int64{secondCF}) {
		t.Fatalf("second database entities %v", ids)
	}
	// Repeated kind means OR; the order of kinds does not change the cursor.
	got := f.do(t, "GET", f.listRoute(db, "entities", "kind=delay_profile&kind=custom_format&limit=1"), "", "", owner)
	expectPcd(t, got, 200, "")
	page := decodePcd[gen.ProfileEntitySummaryPage](t, got)
	cursor, ok := nextOf(page.NextCursor)
	if !ok || len(page.Items) != 1 || page.Items[0].Id != f.cf {
		t.Fatalf("filtered first page: %s", got.body)
	}
	got = f.do(t, "GET", f.listRoute(db, "entities", "kind=custom_format&kind=delay_profile&kind=custom_format&limit=2&cursor="+cursor), "", "", owner)
	expectPcd(t, got, 200, "")
	if rest := decodePcd[gen.ProfileEntitySummaryPage](t, got); len(rest.Items) != 2 || rest.Items[0].Id != f.delay ||
		rest.Items[1].Id != f.other || !rest.NextCursor.IsNull() {
		t.Fatalf("filtered rest: %s", got.body)
	}
	if ids := entityPages(t, f, f.listRoute(db, "entities", "kind=custom_format&kind=delay_profile&limit=1"), owner); !slices.Equal(ids, []int64{f.cf, f.delay, f.other}) {
		t.Fatalf("filtered walk %v", ids)
	}
	// A cursor is bound to its list, database and kind set (API-025).
	for _, route := range []string{
		f.listRoute(db, "entities", "cursor="+cursor),
		f.listRoute(db, "entities", "kind=custom_format&cursor="+cursor),
		f.listRoute(second, "entities", "kind=custom_format&kind=delay_profile&cursor="+cursor),
		f.listRoute(db, "conflicts", "kind=custom_format&kind=delay_profile&cursor="+cursor),
		"/api/v1/profile-databases?cursor=" + cursor,
		f.listRoute(db, "entities", "cursor=not-a-cursor"),
		f.listRoute(db, "entities", "cursor="+base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("pcd-entities/%d//0", db)))),
		f.listRoute(db, "entities", "cursor="+base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("pcd-entities/%d//+1", db)))),
	} {
		got := f.do(t, "GET", route, "", "", owner)
		expectPcd(t, got, 400, "cursor_mismatch")
		if strings.Contains(got.body, cursor) {
			t.Fatalf("problem echoes the cursor: %s", got.body)
		}
	}
	expectPcd(t, f.do(t, "GET", f.listRoute(db, "entities", "kind=quality"), "", "", owner), 400, "")
	expectPcd(t, f.do(t, "GET", f.listRoute(db, "entities", "limit=501"), "", "", owner), 400, "")
	expectPcd(t, f.do(t, "GET", f.listRoute(db, "entities", "limit=0"), "", "", owner), 400, "")
	// A cursor past the last row is an empty last page.
	past := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("pcd-entities/%d//%d", db, f.other)))
	got = f.do(t, "GET", f.listRoute(db, "entities", "cursor="+past), "", "", owner)
	expectPcd(t, got, 200, "")
	if got.body != `{"items":[],"nextCursor":null}`+"\n" && got.body != `{"items":[],"nextCursor":null}` {
		t.Fatalf("empty page: %q", got.body)
	}

	// Summaries count overrides, pending conflicts and drafts per entity,
	// and show entities the entity routes refuse.
	edited := f.profileDoc(map[string]string{"min_cf_score": `50`, "upgrades_allowed": `false`})
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.profile, ""), `"1"`, docJSON(edited), owner), 200, "")
	if err := f.h.core.store.Transact(ctx, func(tx *store.Tx) error {
		_, err := f.h.core.pcdRepository().UpdatePcdUpstream(ctx, tx, f.profile, pcdTestDoc(t, f.profileDoc(map[string]string{"min_cf_score": `20`})))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.core.store.Catalog.PcdEntity.UpdateOneID(f.other).SetOrigin(pcdentity.OriginDetached).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	got = f.do(t, "GET", f.listRoute(db, "entities", "kind=quality_profile&kind=custom_format"), "", "", owner)
	expectPcd(t, got, 200, "")
	page = decodePcd[gen.ProfileEntitySummaryPage](t, got)
	if len(page.Items) != 3 {
		t.Fatalf("summaries: %s", got.body)
	}
	profile, detached := page.Items[1], page.Items[2]
	if profile.Id != f.profile || profile.Kind != "quality_profile" || profile.Name != "WEB-1080p" || profile.Revision != 3 ||
		profile.OverriddenPaths != 1 || profile.PendingConflicts != 1 || profile.DraftPatches != 0 ||
		profile.Origin != "upstream" || !profile.UpstreamPresent {
		t.Fatalf("profile summary: %+v", profile)
	}
	if detached.Id != f.other || detached.Origin != "detached" {
		t.Fatalf("detached summary: %+v", detached)
	}
	for _, field := range []string{"upstreamDoc", "nameFold", "localOnly", "author", "effective", `"paths"`} {
		if strings.Contains(got.body, field) {
			t.Fatalf("summary exposes %s: %s", field, got.body)
		}
	}
	got = f.do(t, "GET", "/api/v1/profile-databases", "", "", owner)
	if dbs := decodePcd[gen.ProfileDatabasePage](t, got); dbs.Items[0].PendingConflicts != 1 || dbs.Items[1].PendingConflicts != 0 {
		t.Fatalf("pending counts: %s", got.body)
	}
	// Identical requests return identical bodies.
	again := f.do(t, "GET", "/api/v1/profile-databases", "", "", owner)
	if again.body != got.body {
		t.Fatalf("listing is not deterministic:\n%s\n%s", got.body, again.body)
	}
}

func TestProfileConflictListingOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	ctx := t.Context()
	db := f.databaseID(t)
	route := f.listRoute(db, "conflicts", "")

	got := f.do(t, "GET", route, "", "", owner)
	expectPcd(t, got, 200, "")
	if page := decodePcd[gen.ProfileConflictPage](t, got); len(page.Items) != 0 || page.NextCursor.IsSpecified() && !page.NextCursor.IsNull() {
		t.Fatalf("no conflicts yet: %s", got.body)
	}

	// Override two paths of the profile and one of the custom format, then
	// pull upstream changes to all three: under ask each pends (PRF-041).
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.profile, ""), `"1"`,
		docJSON(f.profileDoc(map[string]string{"min_cf_score": `50`, "upgrade_until_score": `9000`})), owner), 200, "")
	expectPcd(t, f.do(t, "PUT", f.entityRoute(f.cf, ""), `"1"`,
		`{"doc":{"name":"\"HDR Formats\"","include_in_rename":true}}`, owner), 200, "")
	if err := f.h.core.store.Transact(ctx, func(tx *store.Tx) error {
		if _, err := f.h.core.pcdRepository().UpdatePcdUpstream(ctx, tx, f.profile, pcdTestDoc(t, f.profileDoc(map[string]string{
			"min_cf_score": `20`, "upgrade_until_score": `15000`,
		}))); err != nil {
			return err
		}
		_, err := f.h.core.pcdRepository().UpdatePcdUpstream(ctx, tx, f.cf, pcdTestDoc(t, map[string]string{"name": `"HDR Formats"`, "include_in_rename": `null`}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := f.h.core.store.Catalog.PcdPatch.Query().Where(pcdpatch.StateEQ(pcdpatch.StatePending)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 3 {
		t.Fatalf("pending patches: %d", len(pending))
	}
	var want []int64
	for _, p := range pending {
		want = append(want, p.ID)
		if p.AuthorID == nil || *p.AuthorID == "" {
			t.Fatalf("patch %d has no author", p.ID)
		}
	}
	slices.Sort(want)

	// Paging by patch id, limit 2.
	var items []gen.ProfileConflict
	var bodies []string
	for _, p := range walk(t, f, f.listRoute(db, "conflicts", "limit=2"), owner,
		func(p gen.ProfileConflictPage) int { return len(p.Items) },
		func(p gen.ProfileConflictPage) (string, bool) { return nextOf(p.NextCursor) }) {
		items = append(items, p.Items...)
	}
	var ids []int64
	for _, c := range items {
		ids = append(ids, c.PatchId)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("conflict ids %v, want %v", ids, want)
	}
	byPath := map[string]gen.ProfileConflict{}
	for _, c := range items {
		byPath[c.Path] = c
	}
	profile := f.entity(t, f.profile, owner)
	min := byPath["min_cf_score"]
	if min.EntityId != f.profile || min.EntityKind != "quality_profile" || min.EntityName != "WEB-1080p" ||
		min.EntityRevision != profile.Revision || min.Layer != "local" || min.Op != "set" ||
		min.Conflict == nil || *min.Conflict != "guard_mismatch" ||
		raw(min.Base) != "0" || raw(min.Value) != "50" || raw(min.PendingUpstream) != "20" {
		t.Fatalf("min_cf_score conflict: %+v", min)
	}
	if until := byPath["upgrade_until_score"]; raw(until.Base) != "10000" || raw(until.PendingUpstream) != "15000" || raw(until.Value) != "9000" {
		t.Fatalf("upgrade_until_score conflict: %+v", until)
	}
	if cf := byPath["include_in_rename"]; cf.EntityId != f.cf || cf.EntityKind != "custom_format" {
		t.Fatalf("custom format conflict: %+v", cf)
	}

	// The kind filter narrows to the custom format.
	got = f.do(t, "GET", f.listRoute(db, "conflicts", "kind=custom_format"), "", "", owner)
	expectPcd(t, got, 200, "")
	if page := decodePcd[gen.ProfileConflictPage](t, got); len(page.Items) != 1 || page.Items[0].EntityId != f.cf {
		t.Fatalf("filtered conflicts: %s", got.body)
	}

	// Redaction: no patch author, no upstream document, no internal column.
	got = f.do(t, "GET", route, "", "", owner)
	expectPcd(t, got, 200, "")
	bodies = append(bodies, got.body)
	for _, field := range []string{*pending[0].AuthorID, "author", "upstreamDoc", "localOnly", "nameFold", "HDTV-1080p"} {
		if strings.Contains(got.body, field) {
			t.Fatalf("conflict listing exposes %q: %s", field, got.body)
		}
	}

	// The listed revision is a valid If-Match for the resolution, after
	// which the conflict leaves the list.
	resolve := `{"resolutions":[{"path":"min_cf_score","resolution":"take"}]}`
	expectPcd(t, f.do(t, "POST", f.entityRoute(f.profile, "/conflicts/resolve"), fmt.Sprintf(`"%d"`, min.EntityRevision), resolve, owner), 200, "")
	got = f.do(t, "GET", route, "", "", owner)
	expectPcd(t, got, 200, "")
	page := decodePcd[gen.ProfileConflictPage](t, got)
	if len(page.Items) != 2 || slices.ContainsFunc(page.Items, func(c gen.ProfileConflict) bool { return c.Path == "min_cf_score" }) {
		t.Fatalf("after resolve: %s", got.body)
	}
	if page.Items[0].EntityId == f.profile && page.Items[0].EntityRevision != min.EntityRevision+1 {
		t.Fatalf("revision after resolve: %+v", page.Items[0])
	}
	if bodies[0] == got.body {
		t.Fatal("resolution did not change the listing")
	}
}
