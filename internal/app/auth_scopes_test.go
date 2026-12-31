package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// scopeFixture is an identity harness with two extra movie roots (A, B), a
// library group per root and adopted movies in each:
//
//	root-a: "Alpha One", "Alpha Two"   group A
//	root-b: "Bravo One", "Bravo Two"   group B
//	library (default import root): the monitored fixture movie   group L
type scopeFixture struct {
	*identityHarness
	owner  *http.Cookie
	groups map[string]string // A, B, L → id
	movies map[string]string // title → id
}

func openScopeFixture(t *testing.T) *scopeFixture {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login(), groups: map[string]string{}, movies: map[string]string{}}
	ctx := t.Context()
	catalog := h.core.store.Catalog
	base := filepath.Dir(h.config.LibraryDir)
	for _, root := range []string{"root-a", "root-b"} {
		if err := catalog.RootFolder.Create().SetID(root).SetPath(filepath.Join(base, root)).
			SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).SetReadOnly(true).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i, title := range []string{"Alpha One", "Bravo One", "Alpha Two", "Bravo Two"} {
		root := "root-a"
		if strings.HasPrefix(title, "Bravo") {
			root = "root-b"
		}
		m := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: title, Year: 2001 + i, ExternalIDs: []string{fmt.Sprintf("tmdb:%d", 100+i)},
			Placement: &moviecatalog.MoviePlacement{RootID: root, Folder: title}})
		addTestMovieFile(t, h.core.store, m.ID, root, title+"/movie.mkv", 1, catalogfile.SourceLibraryImport)
		f.movies[title] = m.APIID()
	}
	monitored := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2010})
	f.movies["Lantern Harbor"] = monitored.APIID()
	library, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	if err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"A": "root-a", "B": "root-b", "L": library.ID} {
		w := f.call("POST", "/api/v1/library-groups", fmt.Sprintf(`{"name":"Group %s","rootFolderIds":[%q]}`, name, root), f.owner)
		h.expect(w, 201, "")
		f.groups[name] = decode[struct{ ID string }](t, w).ID
	}
	return f
}

// call sends a request with an Idempotency-Key, which the workflow commands
// require and the others ignore.
func (f *scopeFixture) call(method, route, body string, cookie *http.Cookie, headers ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, route, strings.NewReader(body))
	f.requests++
	r.RemoteAddr = fmt.Sprintf("127.1.%d.%d:50000", f.requests/250, f.requests%250+1)
	if method != http.MethodGet {
		r.Header.Set("Origin", identityOrigin)
		r.Header.Set("Idempotency-Key", uuid.NewString())
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

type assignmentReply struct {
	ID              string
	Role            string
	Kinds           []string
	LibraryGroupIds []string
}

// newUser creates a human user with role through the API and returns its id
// and default assignment.
func (f *scopeFixture) newUser(name, role string) (string, string) {
	f.t.Helper()
	w := f.call("POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, name, identityPassword, role), f.owner)
	f.expect(w, 201, "")
	created := decode[struct {
		ID          string
		Assignments []assignmentReply
	}](f.t, w)
	if len(created.Assignments) != 1 || created.Assignments[0].Role != role || len(created.Assignments[0].Kinds) != 0 ||
		len(created.Assignments[0].LibraryGroupIds) != 0 {
		f.t.Fatalf("default assignment: %+v", created.Assignments)
	}
	return created.ID, created.Assignments[0].ID
}

func (f *scopeFixture) assign(userID, body string, cookie *http.Cookie) assignmentReply {
	f.t.Helper()
	w := f.call("POST", "/api/v1/users/"+userID+"/role-assignments", body, cookie)
	f.expect(w, 201, "")
	return decode[assignmentReply](f.t, w)
}

// scopedUser creates a user whose only assignments are the given bodies.
func (f *scopeFixture) scopedUser(name string, bodies ...string) (string, *http.Cookie) {
	f.t.Helper()
	id, initial := f.newUser(name, "viewer")
	for _, body := range bodies {
		f.assign(id, body, f.owner)
	}
	f.expect(f.call("DELETE", "/api/v1/users/"+id+"/role-assignments/"+initial, "", f.owner), 204, "")
	return id, f.loginAs(name)
}

func (f *scopeFixture) titles(cookie *http.Cookie, limit int) []string {
	f.t.Helper()
	var titles []string
	cursor := ""
	for range 10 {
		route := "/api/v1/items?limit=" + strconv.Itoa(limit)
		if cursor != "" {
			route += "&cursor=" + url.QueryEscape(cursor)
		}
		w := f.call("GET", route, "", cookie)
		f.expect(w, 200, "")
		page := decode[struct {
			Items      []struct{ Title string }
			NextCursor *string
		}](f.t, w)
		if len(page.Items) > limit {
			f.t.Fatalf("page of %d items exceeds limit %d", len(page.Items), limit)
		}
		for _, item := range page.Items {
			titles = append(titles, item.Title)
		}
		if page.NextCursor == nil {
			return titles
		}
		cursor = *page.NextCursor
	}
	f.t.Fatal("too many pages")
	return nil
}

func TestScopedListsAndCursors(t *testing.T) {
	f := openScopeFixture(t)
	all := []string{"Alpha One", "Bravo One", "Alpha Two", "Bravo Two", "Lantern Harbor"}
	if got := f.titles(f.owner, 2); !slices.Equal(got, all) {
		t.Fatalf("owner sees %v", got)
	}
	cases := []struct {
		name   string
		bodies []string
		want   []string
	}{
		{"group-only", []string{fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"])},
			[]string{"Alpha One", "Alpha Two"}},
		{"kind-only movie", []string{`{"role":"viewer","kinds":["movie"]}`}, all},
		{"kind-only other kind", []string{`{"role":"viewer","kinds":["music"]}`}, nil},
		{"both dimensions", []string{fmt.Sprintf(`{"role":"viewer","kinds":["movie"],"libraryGroupIds":[%q]}`, f.groups["B"])},
			[]string{"Bravo One", "Bravo Two"}},
		{"both dimensions, kind mismatch", []string{fmt.Sprintf(`{"role":"viewer","kinds":["book"],"libraryGroupIds":[%q]}`, f.groups["B"])}, nil},
		{"union of assignments", []string{
			fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]),
			fmt.Sprintf(`{"role":"viewer","kinds":["movie"],"libraryGroupIds":[%q]}`, f.groups["L"]),
		}, []string{"Alpha One", "Alpha Two", "Lantern Harbor"}},
		{"assignment without library:read adds nothing", []string{
			fmt.Sprintf(`{"role":"requester","libraryGroupIds":[%q]}`, f.groups["A"]),
			fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["B"]),
		}, []string{"Bravo One", "Bravo Two"}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cookie := f.scopedUser(fmt.Sprintf("scoped-%d", i), tc.bodies...)
			// One item per page: the cursor walks the filtered list only.
			if got := f.titles(cookie, 1); !slices.Equal(got, tc.want) {
				t.Fatalf("items %v, want %v", got, tc.want)
			}
		})
	}

	// Activity is scoped by kind only (IAM-062).
	movieID, _ := strconv.ParseInt(f.movies["Bravo One"], 10, 64)
	if err := f.core.store.Transact(t.Context(), func(tx *store.Tx) error {
		movie, err := catalogrow.MovieByID(t.Context(), tx.Catalog, movieID)
		if err != nil {
			return err
		}
		row, err := tx.Catalog.Download.Create().SetID(uuid.NewString()).SetReleaseID("r1").
			SetReleaseTitle("Bravo.One.2002").SetNzbURL("http://127.0.0.1:1/nzb").Save(t.Context())
		if err != nil {
			return err
		}
		_, err = downloadrow.AddDownloadTargets(t.Context(), tx.Catalog, row.ID, movie.ItemSlotID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	downloads := func(cookie *http.Cookie) int {
		w := f.call("GET", "/api/v1/activity", "", cookie)
		f.expect(w, 200, "")
		return len(decode[struct{ Items []any }](t, w).Items)
	}
	_, alpha := f.scopedUser("activity-a", fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]))
	_, music := f.scopedUser("activity-music", `{"role":"viewer","kinds":["music"]}`)
	if got := downloads(alpha); got != 1 {
		t.Fatalf("movie-kind viewer sees %d downloads", got)
	}
	if got := downloads(music); got != 0 {
		t.Fatalf("music-only viewer sees %d downloads", got)
	}

	// A scoped Manager's rename plan lists only movies in scope.
	_, manager := f.scopedUser("plan-manager", fmt.Sprintf(`{"role":"manager","libraryGroupIds":[%q]}`, f.groups["B"]))
	for _, cookie := range []*http.Cookie{f.owner, manager} {
		w := f.call("GET", "/api/v1/naming/rename-plan", "", cookie)
		f.expect(w, 200, "")
		var movies []string
		for _, entry := range decode[struct{ Entries []struct{ MovieId int } }](t, w).Entries {
			movies = append(movies, strconv.Itoa(entry.MovieId))
		}
		want := []string{f.movies["Alpha One"], f.movies["Bravo One"], f.movies["Alpha Two"], f.movies["Bravo Two"]}
		if cookie == manager {
			want = []string{f.movies["Bravo One"], f.movies["Bravo Two"]}
		}
		slices.Sort(movies)
		slices.Sort(want)
		if !slices.Equal(movies, want) {
			t.Fatalf("rename plan movies %v, want %v", movies, want)
		}
	}
	// Applying renames needs media_management:update, which a Manager lacks.
	f.expect(f.call("POST", "/api/v1/naming/rename-plan/apply", "{}", manager), 403, "forbidden")
}

func TestCrossScopeOperationsAreHiddenOrDenied(t *testing.T) {
	f := openScopeFixture(t)
	// Member (may search) in group A; Viewer in group B; nothing in L.
	_, cookie := f.scopedUser("mixed",
		fmt.Sprintf(`{"role":"member","libraryGroupIds":[%q]}`, f.groups["A"]),
		fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["B"]))
	search := func(title string) *httptest.ResponseRecorder {
		return f.call("POST", "/api/v1/searches", `{"itemId":"`+f.movies[title]+`"}`, cookie)
	}
	// In scope: authorised; the adopted movie itself is read-only.
	f.expect(search("Alpha One"), 409, "conflict")
	before := len(f.audit("library:execute:search"))
	// Visible through the Viewer assignment, not searchable there.
	f.expect(search("Bravo One"), 403, "forbidden")
	denied := f.audit("library:execute:search")
	if len(denied) != before+1 || denied[len(denied)-1].Outcome != auditevent.OutcomeDenied ||
		denied[len(denied)-1].OperationID != "createSearch" {
		t.Fatalf("denied search audit: %+v", denied)
	}
	// Outside every assignment: 404, like an unknown item (API-021).
	f.expect(search("Lantern Harbor"), 404, "not_found")
	f.expect(f.call("POST", "/api/v1/library/reindex", "", cookie), 403, "forbidden") // no library:execute:import at all
	// Monitoring imports into the default root, which is out of scope.
	f.expect(f.call("POST", "/api/v1/items", `{"metadataId":"fixture:lantern-harbor"}`, cookie), 403, "forbidden")

	// A Manager scoped to L can search and reindex the monitored movie but
	// not see A or B.
	_, manager := f.scopedUser("library-manager", fmt.Sprintf(`{"role":"manager","libraryGroupIds":[%q]}`, f.groups["L"]))
	f.expect(f.call("POST", "/api/v1/searches", `{"itemId":"`+f.movies["Bravo One"]+`"}`, manager), 404, "not_found")
	w := f.call("POST", "/api/v1/searches", `{"itemId":"`+f.movies["Lantern Harbor"]+`"}`, manager)
	f.expect(w, 202, "")
	searchID := decode[struct{ SearchID string }](t, w).SearchID
	f.expect(f.call("GET", "/api/v1/searches/"+searchID+"/results", "", cookie), 404, "not_found")
	_, groupA := f.scopedUser("search-a", fmt.Sprintf(`{"role":"manager","libraryGroupIds":[%q]}`, f.groups["A"]))
	f.expect(f.call("POST", "/api/v1/searches/"+searchID+"/results/x/grab", "", groupA), 404, "not_found")
	f.expect(f.call("POST", "/api/v1/library/reindex", "", groupA), 404, "not_found")
	f.expect(f.call("POST", "/api/v1/library/reindex", "", manager), 202, "")
}

func TestEventStreamHidesOutOfScopeItems(t *testing.T) {
	f := openScopeFixture(t)
	ctx := t.Context()
	alphaID, _ := f.scopedUser("events-a", fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]))
	u, err := f.core.store.Catalog.User.Get(ctx, alphaID)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := f.core.credentials.PrincipalFor(ctx, u, access.CredentialSession, "s")
	if err != nil {
		t.Fatal(err)
	}
	event := func(resource, id string) httpapi.Event {
		data, _ := json.Marshal(map[string]string{"type": "resource.changed", "resource": resource, "id": id})
		return httpapi.Event{Type: "resource.changed", Data: data}
	}
	for _, tc := range []struct {
		event httpapi.Event
		want  bool
	}{
		{event("item", f.movies["Alpha One"]), true},
		{event("item", f.movies["Bravo One"]), false},
		{event("item", f.movies["Lantern Harbor"]), false},
		{event("item", "999999"), false},
		{event("download", "d1"), true},
		{event("tv_download", "t1"), true},
		{event("root_folder", "root-b"), true},
		{httpapi.Event{Type: "job", Data: []byte(`{}`)}, true},
	} {
		got, err := f.core.EventVisible(ctx, principal, tc.event)
		if err != nil || got != tc.want {
			t.Fatalf("%s: visible=%v (%v), want %v", tc.event.Data, got, err, tc.want)
		}
	}
}

func TestRoleAssignmentRulesAuditAndPrincipalVersion(t *testing.T) {
	f := openScopeFixture(t)
	ctx := t.Context()
	userID, initial := f.newUser("scope-target", "viewer")
	target := f.loginAs("scope-target")
	version := func() int64 {
		u, err := f.core.store.Catalog.User.Get(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		return u.PrincipalVersion
	}
	v0 := version()
	assigned := len(f.audit("role.assigned"))
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", `{"role":"member","kinds":["movie","movie"]}`, f.owner), 400, "validation_failed")
	if version() != v0 {
		t.Fatal("a rejected assignment bumped principal_version")
	}
	scopedRow := f.assign(userID, fmt.Sprintf(`{"role":"member","kinds":["movie"],"libraryGroupIds":[%q,%q]}`, f.groups["B"], f.groups["A"]), f.owner)
	if scopedRow.Role != "member" || !slices.Equal(scopedRow.Kinds, []string{"movie"}) || len(scopedRow.LibraryGroupIds) != 2 {
		t.Fatalf("assignment %+v", scopedRow)
	}
	if v := version(); v != v0+1 {
		t.Fatalf("principal_version %d after assignment, want %d", v, v0+1)
	}
	records := f.audit("role.assigned")
	if len(records) != assigned+1 || records[len(records)-1].TargetID != userID {
		t.Fatalf("role.assigned audit: %d rows", len(records))
	}
	if after, _ := records[len(records)-1].Diff["after"].(map[string]any); after["assignmentId"] != scopedRow.ID || after["role"] != "member" {
		t.Fatalf("role.assigned diff: %v", records[len(records)-1].Diff)
	}
	// The target's other session keeps working (F2 step 5).
	f.expect(f.call("GET", "/api/v1/items", "", target), 200, "")
	// The displayed role is the highest assignment.
	u, err := f.core.store.Catalog.User.Get(ctx, userID)
	if err != nil || u.Role != user.RoleMember {
		t.Fatalf("role %v (%v)", u.Role, err)
	}

	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", fmt.Sprintf(`{"role":"member","kinds":["movie"],"libraryGroupIds":[%q,%q]}`, f.groups["A"], f.groups["B"]), f.owner), 409, "conflict")
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", `{"role":"viewer","libraryGroupIds":["`+uuid.NewString()+`"]}`, f.owner), 422, "validation_failed")
	for _, input := range []string{`{"role":"viewer","kinds":["adult"]}`, `{"role":"viewer","adult":true}`} {
		f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", input, f.owner), 400, "validation_failed")
	}
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", `{"role":"service"}`, f.owner), 422, "validation_failed")
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", fmt.Sprintf(`{"role":"owner","libraryGroupIds":[%q]}`, f.groups["A"]), f.owner), 422, "validation_failed")
	f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/999", "", f.owner), 404, "not_found")

	// Admins may not assign Admin (IAM-073); the denial is audited.
	adminID, _ := f.newUser("scope-admin", "admin")
	admin := f.loginAs("scope-admin")
	deniedBefore := len(f.audit("user:update"))
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/role-assignments", `{"role":"admin"}`, admin), 403, "forbidden")
	if got := f.audit("user:update"); len(got) != deniedBefore+1 || got[len(got)-1].Outcome != auditevent.OutcomeDenied {
		t.Fatal("denied assignment not audited")
	}
	// ...or change an Owner's assignments.
	ownerID := f.ownerID()
	f.expect(f.call("POST", "/api/v1/users/"+ownerID+"/role-assignments", `{"role":"viewer"}`, admin), 403, "forbidden")
	// An Admin may scope a Viewer.
	f.assign(userID, fmt.Sprintf(`{"role":"viewer","ownership":"own","libraryGroupIds":[%q]}`, f.groups["L"]), admin)
	_ = adminID

	// Removing assignments: role.unassigned, bump, last-assignment and
	// last-owner rules.
	v1 := version()
	unassigned := len(f.audit("role.unassigned"))
	f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/"+initial, "", f.owner), 204, "")
	if version() != v1+1 || len(f.audit("role.unassigned")) != unassigned+1 {
		t.Fatal("unassignment did not bump principal_version or record role.unassigned")
	}
	w := f.call("GET", "/api/v1/users/"+userID+"/role-assignments", "", f.owner)
	f.expect(w, 200, "")
	for _, row := range decode[struct{ Items []assignmentReply }](t, w).Items {
		if row.ID == initial {
			t.Fatal("removed assignment still listed")
		}
		if row.ID != scopedRow.ID {
			f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/"+row.ID, "", f.owner), 204, "")
		}
	}
	f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/"+scopedRow.ID, "", f.owner), 422, "validation_failed")

	owner := f.assignments(ownerID)
	extra := f.assign(ownerID, `{"role":"viewer"}`, f.owner)
	f.expect(f.call("DELETE", "/api/v1/users/"+ownerID+"/role-assignments/"+owner[0].ID, "", f.owner), 409, "last_owner")
	f.expect(f.call("DELETE", "/api/v1/users/"+ownerID+"/role-assignments/"+extra.ID, "", f.owner), 204, "")

	// PUT /role replaces the manual assignments with one unscoped one.
	f.expect(f.call("PUT", "/api/v1/users/"+userID+"/role", `{"role":"viewer"}`, f.owner), 200, "")
	rows := f.assignments(userID)
	if len(rows) != 1 || rows[0].Role != "viewer" || len(rows[0].Kinds)+len(rows[0].LibraryGroupIds) != 0 {
		t.Fatalf("after setUserRole: %+v", rows)
	}

	// Library groups named by an assignment cannot be deleted.
	g := f.assign(userID, fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["B"]), f.owner)
	w = f.call("GET", "/api/v1/library-groups/"+f.groups["B"], "", f.owner)
	f.expect(w, 200, "")
	tag := w.Header().Get("ETag")
	f.expect(f.call("DELETE", "/api/v1/library-groups/"+f.groups["B"], "", f.owner, "If-Match", tag), 409, "conflict")
	f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/"+g.ID, "", f.owner), 204, "")
	f.expect(f.call("DELETE", "/api/v1/library-groups/"+f.groups["B"], "", f.owner, "If-Match", `"9"`), 412, "precondition_failed")
	f.expect(f.call("DELETE", "/api/v1/library-groups/"+f.groups["B"], "", f.owner, "If-Match", tag), 204, "")
	if len(f.audit("library_group.deleted")) != 1 || len(f.audit("library_group.created")) != 3 {
		t.Fatal("library group audit rows missing")
	}
}

func (f *scopeFixture) ownerID() string {
	f.t.Helper()
	owner, err := f.core.store.Catalog.User.Query().Where(user.UsernameEQ("fixture-owner")).Only(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return owner.ID
}

func (f *scopeFixture) assignments(userID string) []assignmentReply {
	f.t.Helper()
	w := f.call("GET", "/api/v1/users/"+userID+"/role-assignments", "", f.owner)
	f.expect(w, 200, "")
	return decode[struct{ Items []assignmentReply }](f.t, w).Items
}

func TestLibraryGroupCRUD(t *testing.T) {
	f := openScopeFixture(t)
	w := f.call("GET", "/api/v1/library-groups", "", f.owner)
	f.expect(w, 200, "")
	list := decode[struct {
		Items []struct {
			ID, Name      string
			RootFolderIds []string
			Version       int
		}
	}](t, w).Items
	if len(list) != 3 || list[0].Name != "Group A" || !slices.Equal(list[0].RootFolderIds, []string{"root-a"}) {
		t.Fatalf("groups %+v", list)
	}
	f.expect(f.call("POST", "/api/v1/library-groups", `{"name":"group a","rootFolderIds":[]}`, f.owner), 409, "conflict")
	f.expect(f.call("POST", "/api/v1/library-groups", `{"name":"Missing","rootFolderIds":["nope"]}`, f.owner), 422, "validation_failed")
	f.expect(f.call("POST", "/api/v1/library-groups", `{"name":" padded","rootFolderIds":[]}`, f.owner), 422, "validation_failed")
	f.expect(f.call("PUT", "/api/v1/library-groups/"+f.groups["A"], `{"name":"Both","rootFolderIds":["root-a","root-b"]}`, f.owner, "If-Match", `"2"`), 412, "precondition_failed")
	w = f.call("PUT", "/api/v1/library-groups/"+f.groups["A"], `{"name":"Both","rootFolderIds":["root-b","root-a"]}`, f.owner, "If-Match", `"1"`)
	f.expect(w, 200, "")
	if w.Header().Get("ETag") != `"2"` {
		t.Fatalf("ETag %q", w.Header().Get("ETag"))
	}
	updated := decode[struct {
		Name          string
		RootFolderIds []string
	}](t, w)
	if updated.Name != "Both" || !slices.Equal(updated.RootFolderIds, []string{"root-a", "root-b"}) {
		t.Fatalf("updated %+v", updated)
	}
	if rows := f.audit("library_group.updated"); len(rows) != 1 || rows[0].TargetID != f.groups["A"] {
		t.Fatal("library_group.updated not recorded")
	}
	// Membership is resolved per request: a viewer scoped to the group sees
	// the new root at once, without signing in again.
	_, cookie := f.scopedUser("group-viewer", fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]))
	if got := f.titles(cookie, 50); len(got) != 4 {
		t.Fatalf("viewer of the widened group sees %v", got)
	}
	f.expect(f.call("PUT", "/api/v1/library-groups/"+f.groups["A"], `{"name":"Both","rootFolderIds":["root-b"]}`, f.owner, "If-Match", `"2"`), 200, "")
	if got := f.titles(cookie, 50); !slices.Equal(got, []string{"Bravo One", "Bravo Two"}) {
		t.Fatalf("viewer of the narrowed group sees %v", got)
	}
	// Deleting a root folder removes its memberships (FK cascade). Catalog
	// files and title slots restrict the delete, so clear them first.
	f.core.store.Catalog.CatalogFile.Delete().Where(catalogfile.RootFolderIDEQ("root-b")).ExecX(t.Context())
	f.core.store.Catalog.TitleSlot.Delete().Where(titleslot.RootFolderIDEQ("root-b")).ExecX(t.Context())
	if err := f.core.store.Catalog.RootFolder.DeleteOneID("root-b").Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	w = f.call("GET", "/api/v1/library-groups/"+f.groups["B"], "", f.owner)
	f.expect(w, 200, "")
	if roots := decode[struct{ RootFolderIds []string }](t, w).RootFolderIds; len(roots) != 0 {
		t.Fatalf("roots after delete %v", roots)
	}
	// Managers read groups but may not change them (media_management:read).
	_, manager := f.scopedUser("group-manager", `{"role":"manager"}`)
	f.expect(f.call("GET", "/api/v1/library-groups", "", manager), 200, "")
	f.expect(f.call("POST", "/api/v1/library-groups", `{"name":"Nope","rootFolderIds":[]}`, manager), 403, "forbidden")
	f.expect(f.call("GET", "/api/v1/library-groups/"+uuid.NewString(), "", f.owner), 404, "not_found")
}

func TestPermissionCacheKeyedByPrincipalVersion(t *testing.T) {
	f := openScopeFixture(t)
	ctx := t.Context()
	userID, _ := f.newUser("cache-user", "viewer")
	load := func() (*ent.User, access.Principal) {
		t.Helper()
		u, err := f.core.store.Catalog.User.Get(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := f.core.credentials.PrincipalFor(ctx, u, access.CredentialSession, "s")
		if err != nil {
			t.Fatal(err)
		}
		return u, p
	}
	start := f.core.credentials.PermissionLoads()
	_, p := load()
	load()
	if got := f.core.credentials.PermissionLoads() - start; got != 1 || len(p.Assignments) != 1 {
		t.Fatalf("two lookups at one principal_version loaded %d times (%d assignments)", got, len(p.Assignments))
	}
	// An assignment change bumps principal_version, so the next lookup misses.
	f.assign(userID, `{"role":"member","kinds":["movie"]}`, f.owner)
	_, p = load()
	if got := f.core.credentials.PermissionLoads() - start; got != 2 || len(p.Assignments) != 2 || !slices.Contains(p.Grants, "library:execute:search") {
		t.Fatalf("after assignment: %d loads, %+v", got, p.Assignments)
	}
	// Entries expire after 5 seconds even without a bump (IAM-016).
	f.advance(4 * time.Second)
	load()
	if got := f.core.credentials.PermissionLoads() - start; got != 2 {
		t.Fatalf("within TTL: %d loads", got)
	}
	f.advance(2 * time.Second)
	load()
	if got := f.core.credentials.PermissionLoads() - start; got != 3 {
		t.Fatalf("after TTL: %d loads", got)
	}
	// A stale entry for an older version is never served: simulate another
	// node changing the assignments and bumping the version.
	u, _ := load()
	if err := f.core.store.Catalog.RoleAssignment.Create().SetUserID(userID).SetRole("manager").SetSource("manual").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.core.store.Catalog.User.UpdateOne(u).AddPrincipalVersion(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, p = load(); len(p.Assignments) != 3 {
		t.Fatalf("after external bump: %d assignments", len(p.Assignments))
	}
}

func TestServiceAccountKeyExpiryHealthIssue(t *testing.T) {
	f := openScopeFixture(t)
	ctx := t.Context()
	soon := time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339)
	later := time.Now().UTC().Add(60 * 24 * time.Hour).Format(time.RFC3339)
	for _, body := range []string{
		`{"name":"scraper","preset":"metrics","serviceAccount":true,"expiresAt":"` + soon + `"}`,
		`{"name":"automation","preset":"metrics","serviceAccount":true,"expiresAt":"` + later + `"}`,
		`{"name":"forever","preset":"metrics","serviceAccount":true,"neverExpires":true}`,
		`{"name":"personal","preset":"metrics","expiresAt":"` + soon + `"}`,
	} {
		f.expect(f.call("POST", "/api/v1/api-keys", body, f.owner), 201, "")
	}
	check := health.CredentialExpiryCheck{List: f.core.credentials.ExpiringServiceKeys}
	issues, err := check.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Code != health.CodeCredentialExpiring || issues[0].Severity != health.SeverityWarning ||
		issues[0].Args["name"] != "scraper" || issues[0].Args["owner"] != "scraper" {
		t.Fatalf("issues %+v", issues)
	}
	check.Now = func() time.Time { return time.Now().Add(11 * 24 * time.Hour) }
	issues, err = check.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Code != health.CodeCredentialExpired || issues[0].Severity != health.SeverityError {
		t.Fatalf("expired issues %+v", issues)
	}
	// Revoked keys are not reported.
	id, _ := issues[0].Args["credentialId"].(string)
	f.expect(f.call("DELETE", "/api/v1/api-keys/"+id, "", f.owner), 204, "")
	if issues, err = check.Run(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("after revoke: %+v (%v)", issues, err)
	}
	// The check is registered with the health service.
	if !slices.Contains(f.core.observability.health.CheckIDs(), "credentials") {
		t.Fatal("credentials check not registered")
	}
}

// TestServiceAccountScopeWithinCreator: a new service account has no scope,
// and an assignment given to it must lie within the assigning user's own
// scope (IAM-071, IAM-074).
func TestServiceAccountScopeWithinCreator(t *testing.T) {
	f := openScopeFixture(t)
	adminID, admin := f.scopedUser("scoped-admin", fmt.Sprintf(`{"role":"admin","libraryGroupIds":[%q]}`, f.groups["A"]))
	_ = adminID
	// A scoped Admin may create a service account with a scoped permission:
	// it starts with no assignment and its key is authorised for nothing.
	w := f.call("POST", "/api/v1/api-keys", `{"name":"bot","permissions":["library:read"],"serviceAccount":true}`, admin)
	f.expect(w, 201, "")
	bot := decode[struct {
		Secret string
		ApiKey struct{ Owner struct{ Id string } }
	}](t, w)
	account := bot.ApiKey.Owner.Id
	if rows := f.assignments(account); len(rows) != 0 {
		t.Fatalf("new service account assignments %+v", rows)
	}
	keyTitles := func(secret string) (int, []string) {
		t.Helper()
		w := f.call("GET", "/api/v1/items?limit=50", "", nil, "X-Api-Key", secret)
		if w.Code != 200 {
			return w.Code, nil
		}
		var titles []string
		for _, item := range decode[struct{ Items []struct{ Title string } }](t, w).Items {
			titles = append(titles, item.Title)
		}
		return 200, titles
	}
	if code, _ := keyTitles(bot.Secret); code != 403 {
		t.Fatalf("unassigned service key: %d", code)
	}
	// The Admin cannot give it more than its own scope; each denial is audited.
	denied := len(f.audit("user:update"))
	for _, body := range []string{
		`{"role":"service"}`,
		fmt.Sprintf(`{"role":"service","libraryGroupIds":[%q,%q]}`, f.groups["A"], f.groups["B"]),
	} {
		f.expect(f.call("POST", "/api/v1/users/"+account+"/role-assignments", body, admin), 403, "forbidden")
	}
	f.expect(f.call("PUT", "/api/v1/users/"+account+"/role", `{"role":"service"}`, admin), 403, "forbidden")
	if got := f.audit("user:update"); len(got) != denied+3 {
		t.Fatalf("denied service assignments audited %d times, want 3", len(got)-denied)
	}
	// Within the Admin's scope is fine, and the key now sees only group A.
	scopedRow := f.assign(account, fmt.Sprintf(`{"role":"service","kinds":["movie"],"libraryGroupIds":[%q]}`, f.groups["A"]), admin)
	if code, titles := keyTitles(bot.Secret); code != 200 || !slices.Equal(titles, []string{"Alpha One", "Alpha Two"}) {
		t.Fatalf("scoped service key: %d %v", code, titles)
	}
	// Removing its last assignment returns it to no scope.
	f.expect(f.call("DELETE", "/api/v1/users/"+account+"/role-assignments/"+scopedRow.ID, "", admin), 204, "")
	if code, _ := keyTitles(bot.Secret); code != 403 {
		t.Fatalf("service key after unassignment: %d", code)
	}
	// The Owner may give it every library group.
	f.assign(account, `{"role":"service"}`, f.owner)
	if code, titles := keyTitles(bot.Secret); code != 200 || len(titles) != 5 {
		t.Fatalf("unscoped service key: %d %v", code, titles)
	}

	// Unscoped resources and the admin's own scoped keys are fine.
	f.expect(f.call("POST", "/api/v1/api-keys", `{"name":"scraper","preset":"metrics","serviceAccount":true}`, admin), 201, "")
	w = f.call("POST", "/api/v1/api-keys", `{"name":"mine","permissions":["library:read"]}`, admin)
	f.expect(w, 201, "")
	// The admin's own key resolves through the admin's scoped assignment.
	if code, titles := keyTitles(decode[struct{ Secret string }](t, w).Secret); code != 200 || !slices.Equal(titles, []string{"Alpha One", "Alpha Two"}) {
		t.Fatalf("scoped key sees %d %v", code, titles)
	}
}

// TestAssignmentChangeKeepsSessionsWithNewRights: per F2 step 5 an
// assignment change does not sign the user out. Its session and API key keep
// working with the narrower or wider rights from the next request, and its
// open event stream gets `principal.changed` and closes. Credentials already
// stale stay stale, and disabling the user still revokes everything.
func TestAssignmentChangeKeepsSessionsWithNewRights(t *testing.T) {
	f := openScopeFixture(t)
	userID, initial := f.newUser("live-viewer", "viewer")
	session := f.loginAs("live-viewer")
	w := f.call("POST", "/api/v1/api-keys", `{"name":"live key","permissions":["library:read"]}`, session)
	f.expect(w, 201, "")
	key := decode[struct{ Secret string }](t, w).Secret
	all := f.titles(f.owner, 50)
	if got := f.titles(session, 50); !slices.Equal(got, all) {
		t.Fatalf("unscoped viewer sees %v, want %v", got, all)
	}
	keyTitles := func() []string {
		t.Helper()
		w := f.call("GET", "/api/v1/items?limit=50", "", nil, "X-Api-Key", key)
		f.expect(w, 200, "")
		var titles []string
		for _, item := range decode[struct{ Items []struct{ Title string } }](t, w).Items {
			titles = append(titles, item.Title)
		}
		return titles
	}
	permissions := func() []string {
		t.Helper()
		w := f.call("GET", "/api/v1/auth/me", "", session)
		f.expect(w, 200, "")
		return decode[struct{ Permissions []string }](t, w).Permissions
	}

	// Narrower: limit the Viewer to group A. Its stream closes on the first
	// change; the session and key then see only group A at once.
	lines := openEventStream(t, f.handler, session)
	started := time.Now()
	f.assign(userID, fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]), f.owner)
	f.expect(f.call("DELETE", "/api/v1/users/"+userID+"/role-assignments/"+initial, "", f.owner), 204, "")
	alpha := []string{"Alpha One", "Alpha Two"}
	if got := f.titles(session, 1); !slices.Equal(got, alpha) {
		t.Fatalf("narrowed session sees %v", got)
	}
	if got := keyTitles(); !slices.Equal(got, alpha) {
		t.Fatalf("narrowed key sees %v", got)
	}
	expectStreamClosedByPrincipalChanged(t, lines, userID, started)

	// Wider: an unscoped Member assignment. The same session gains Member
	// rights and every row; the key stays capped at library:read.
	lines = openEventStream(t, f.handler, session)
	started = time.Now()
	if slices.Contains(permissions(), "library:execute:search") {
		t.Fatal("viewer already holds library:execute:search")
	}
	f.assign(userID, `{"role":"member"}`, f.owner)
	if !slices.Contains(permissions(), "library:execute:search") {
		t.Fatalf("widened session permissions %v", permissions())
	}
	if got := f.titles(session, 2); !slices.Equal(got, all) {
		t.Fatalf("widened session sees %v", got)
	}
	if got := keyTitles(); !slices.Equal(got, all) {
		t.Fatalf("widened key sees %v", got)
	}
	expectStreamClosedByPrincipalChanged(t, lines, userID, started)

	// A credential made stale by a password reset stays stale after a later
	// assignment change.
	f.expect(f.call("PUT", "/api/v1/users/"+userID+"/password", fmt.Sprintf(`{"password":%q}`, identityPassword+"-new"), f.owner), 204, "")
	f.expect(f.call("GET", "/api/v1/items", "", nil, "X-Api-Key", key), 401, "credential_revoked")
	f.assign(userID, `{"role":"requester"}`, f.owner)
	f.expect(f.call("GET", "/api/v1/items", "", nil, "X-Api-Key", key), 401, "credential_revoked")
	f.expect(f.call("GET", "/api/v1/items", "", session), 401, "")

	// Disabling still revokes everything (IAM-015).
	w = f.call("POST", "/api/v1/auth/login", loginBody("live-viewer", identityPassword+"-new"), nil)
	if len(w.Result().Cookies()) != 2 {
		t.Fatalf("login with the new password: %d %s", w.Code, w.Body)
	}
	fresh := w.Result().Cookies()[0]
	f.expect(f.call("GET", "/api/v1/items", "", fresh), 200, "")
	f.expect(f.call("POST", "/api/v1/users/"+userID+"/disable", "", f.owner), 200, "")
	f.expect(f.call("GET", "/api/v1/items", "", fresh), 401, "")
}
