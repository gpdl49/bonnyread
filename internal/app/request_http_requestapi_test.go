package app_test

import (
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	requestMount    = "/media"
	requestPassword = "synthetic request harness password"
)

// requestServer is a whole instance over TCP: a real database and queue, the
// composition of cmd/bonnyread, and users, credentials and library groups made
// through the live API.
type requestServer struct {
	*testing.T
	core    *app.App
	http    *httptest.Server
	spec    *openapi3.T
	db      *sql.DB // A second connection, to read audit rows and move jobs on.
	pg      bool
	library string
	keys    int
	// series holds the entity ID of each series, then those of its seasons.
	series [][]string
}

// caller is one credential. A cookie also sends the browser's Origin.
type caller struct{ cookie, key, id string }

type reply struct {
	*http.Response
	body []byte
}

func newRequestServer(t *testing.T, database store.DatabaseConfig, configure ...func(*app.Config)) *requestServer {
	t.Helper()
	ctx := t.Context()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &requestServer{T: t, library: filepath.Join(base, "television"), pg: database.IsPostgres()}
	state := filepath.Join(base, "state")
	for _, dir := range []string{"downloads", "movies", "television"} {
		s.must(os.Mkdir(filepath.Join(base, dir), 0755))
	}
	s.must(os.WriteFile(filepath.Join(base, "owner"), []byte(requestPassword), 0600))

	// The catalog is stored before the server starts.
	seed, err := store.OpenConfigured(ctx, state, database, store.BackupOptions{})
	s.must(err)
	aired := "2020-01-01"
	for n, seasons := range []int{2, 2, 2, 11, 2, 2, 2} {
		id := int64(900 + n)
		input := model.TVCatalogSeries{TVDBID: id, Title: fmt.Sprintf("Series %d", n), Airing: metadatarepo.TVDBAiring{OriginalCountry: "usa"}}
		for number := 1; number <= seasons; number++ {
			season := id*1000 + int64(number)*10
			input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: season, Number: number,
				Episodes: []model.TVCatalogEpisode{{TVDBID: season + 1, Number: 1, AirDate: &aired}, {TVDBID: season + 2, Number: 2, AirDate: &aired}}})
		}
		row, _, err := tvcatalog.IngestTVSeries(ctx, seed, input)
		s.must(err)
		ids := []string{strconv.FormatInt(row.ID, 10)}
		for _, season := range seed.Catalog.Entity.Query().Where(entity.ParentIDEQ(row.ID)).Order(entity.ByNumber()).IDsX(ctx) {
			ids = append(ids, strconv.FormatInt(season, 10))
		}
		s.series = append(s.series, ids)
	}
	s.must(seed.Close())

	s.http = httptest.NewUnstartedServer(nil)
	address := s.http.Listener.Addr().String()
	config := app.Config{
		Database: database, StateDir: state, DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "movies"), TVLibraryDir: s.library,
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture", NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture",
		OwnerName: "owner", OwnerPasswordFile: filepath.Join(base, "owner"), NodeID: "request-http",
		ListenAddress: address, PublicOrigin: "http://" + address, MountPath: requestMount,
	}
	for _, change := range configure {
		change(&config)
	}
	s.core, err = app.Open(ctx, config)
	s.must(err)
	t.Cleanup(func() { _ = s.core.Close() })
	api, err := requestapi.New(s.core, "http://"+address, s.core.RequestAPI(), s.core, s.core, s.core, s.core, s.core)
	s.must(err)
	s.http.Config.Handler = mounted(api)
	s.http.Start()
	t.Cleanup(s.http.Close)

	if s.pg {
		db, closeDB, err := database.OpenPostgresDB(ctx)
		s.must(err)
		t.Cleanup(closeDB)
		s.db = db
	} else {
		dsn := url.URL{Scheme: "file", Path: filepath.Join(state, storage.DatabaseName), RawQuery: "_pragma=busy_timeout(5000)&_txlock=immediate"}
		s.db, err = sql.Open("sqlite", dsn.String())
		s.must(err)
		t.Cleanup(func() { _ = s.db.Close() })
	}
	s.must(s.core.Start(context.WithoutCancel(ctx)))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.core.Stop(stop); err != nil {
			t.Error(err)
		}
	})
	return s
}

// mounted is the outer routing of cmd/bonnyread with a mount path.
func mounted(api http.Handler) http.Handler {
	surface, mux := http.NewServeMux(), http.NewServeMux()
	surface.Handle("/api/v1/", api)
	mux.Handle(requestMount+"/", http.StripPrefix(requestMount, httpapi.AtMount(surface, requestMount)))
	return mux
}

func (s *requestServer) must(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

// send makes one request and checks every reply of a draft operation against
// the contract. Headers come in pairs and replace the defaults; an empty value
// removes one.
func (s *requestServer) send(who caller, method, path, body string, headers ...string) reply {
	s.Helper()
	r, err := http.NewRequestWithContext(s.Context(), method, s.http.URL+requestMount+path, strings.NewReader(body))
	s.must(err)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		s.keys++
		r.Header.Set("Idempotency-Key", fmt.Sprint("submission-", s.keys))
	}
	if who.cookie != "" {
		r.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: who.cookie})
	}
	if who.key != "" {
		r.Header.Set("X-Api-Key", who.key)
	} else if method != http.MethodGet {
		r.Header.Set("Origin", s.http.URL)
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	res, err := s.http.Client().Do(r)
	s.must(err)
	defer res.Body.Close()
	out := reply{Response: res}
	out.body, err = io.ReadAll(res.Body)
	s.must(err)
	s.conforms(r, out, path)
	return out
}

func (s *requestServer) conforms(r *http.Request, res reply, path string) {
	s.Helper()
	path, _, _ = strings.Cut(path, "?")
	discover := strings.HasPrefix(path, "/api/v1/discover/")
	def := strings.HasPrefix(path, "/api/v1/request-quota-defaults/")
	override := strings.Contains(path, "/quota-overrides/")
	rights := strings.HasSuffix(path, "/request-rights")
	if !strings.HasPrefix(path, "/api/v1/requests") && !strings.HasSuffix(path, "/quota") && !discover && !def && !override && !rights {
		return
	}
	params := map[string]string{}
	parts := strings.Split(path, "/")
	switch {
	case def:
		params["subject"], parts[4] = parts[4], "{subject}"
		params["kind"], parts[5] = parts[5], "{kind}"
	case override:
		params["id"], parts[4] = parts[4], "{id}"
		params["kind"], parts[6] = parts[6], "{kind}"
	case discover && parts[4] == "lists" && len(parts) == 7:
		params["list"], parts[6] = parts[6], "{list}"
	case discover && len(parts) == 8 && parts[6] == "related":
		params["tmdbId"], parts[5] = parts[5], "{tmdbId}"
		params["relation"], parts[7] = parts[7], "{relation}"
	case discover && len(parts) == 7:
		params["tmdbId"], parts[5] = parts[5], "{tmdbId}"
	case !discover && len(parts) > 4 && parts[4] != "me":
		params["id"], parts[4] = parts[4], "{id}"
	}
	path = strings.Join(parts, "/")
	item := s.spec.Paths.Value(path)
	if item == nil {
		s.Fatalf("no draft operation at %s", path)
	}
	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params,
			Route: &routers.Route{Spec: s.spec, Path: path, PathItem: item, Method: r.Method, Operation: item.GetOperation(r.Method)}},
		Status: res.StatusCode, Header: res.Header, Body: io.NopCloser(bytes.NewReader(res.body)),
	}
	if err := openapi3filter.ValidateResponse(s.Context(), input); err != nil {
		s.Fatalf("%s %s: %d %s does not match the contract: %v", r.Method, path, res.StatusCode, res.body, err)
	}
}

func (s *requestServer) fails(res reply, status int, code string) map[string]any {
	s.Helper()
	var body map[string]any
	if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != status || body["code"] != code ||
		res.Header.Get("Content-Type") != "application/problem+json" || body["instance"] != res.Header.Get("X-Request-Id") {
		s.Fatalf("got %d %s, want %d %s", res.StatusCode, res.body, status, code)
	}
	return body
}

func (s *requestServer) ok(res reply, status int) gen.UserRequest {
	s.Helper()
	var body gen.UserRequest
	if res.StatusCode != status {
		s.Fatalf("got %d %s, want %d", res.StatusCode, res.body, status)
	}
	s.must(json.Unmarshal(res.body, &body))
	if res.Header.Get("ETag") == "" || res.Header.Get("Cache-Control") != "no-store" {
		s.Fatalf("headers: %v", res.Header)
	}
	return body
}

func (s *requestServer) login(name string) caller {
	s.Helper()
	res := s.send(caller{}, "POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, name, requestPassword))
	if res.StatusCode != 204 || len(res.Cookies()) != 2 || res.Cookies()[0].Path != "/" || res.Cookies()[1].Path != requestMount+"/" {
		s.Fatalf("login %s: %d %s %v", name, res.StatusCode, res.body, res.Cookies())
	}
	return caller{cookie: res.Cookies()[0].Value}
}

func (s *requestServer) created(res reply) string {
	s.Helper()
	var body struct{ ID string }
	if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != 201 || body.ID == "" {
		s.Fatalf("not created: %d %s", res.StatusCode, res.body)
	}
	return body.ID
}

// user creates an account and signs it in. A group limits its only assignment.
func (s *requestServer) user(owner caller, name, role, group string) caller {
	s.Helper()
	res := s.send(owner, "POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, name, requestPassword, role))
	id := s.created(res)
	if group != "" {
		var body struct{ Assignments []struct{ ID string } }
		s.must(json.Unmarshal(res.body, &body))
		path := "/api/v1/users/" + id + "/role-assignments"
		s.created(s.send(owner, "POST", path, fmt.Sprintf(`{"role":%q,"libraryGroupIds":[%q]}`, role, group)))
		if res := s.send(owner, "DELETE", path+"/"+body.Assignments[0].ID, ""); res.StatusCode != 204 {
			s.Fatalf("remove assignment: %d %s", res.StatusCode, res.body)
		}
	}
	who := s.login(name)
	who.id = id
	return who
}

func (s *requestServer) apiKey(who caller, permissions string) caller {
	s.Helper()
	res := s.send(who, "POST", "/api/v1/api-keys", `{"name":"harness","permissions":[`+permissions+`]}`)
	var body struct{ Secret string }
	if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != 201 || body.Secret == "" {
		s.Fatalf("API key: %d", res.StatusCode)
	}
	return caller{key: body.Secret, id: who.id}
}

func (s *requestServer) count(query string, args ...any) int {
	s.Helper()
	var n int
	s.must(s.db.QueryRowContext(s.Context(), store.Bind(s.pg, query), args...).Scan(&n))
	return n
}

// audits counts the audit entries of the draft operations.
func (s *requestServer) audits(outcome string) int {
	s.Helper()
	return s.count(`SELECT COUNT(*) FROM audit_events WHERE operation_id LIKE '%UserRequest%' AND outcome = ?`, outcome)
}

// denied checks that a call is refused, stored nothing and is audited once.
func (s *requestServer) denied(actor caller, permission string, code string, call func() reply) {
	s.Helper()
	stored, before, ok := s.count("SELECT COUNT(*) FROM intents WHERE origin = 'user_request'"), s.audits("denied"), s.audits("ok")
	s.fails(call(), 403, code)
	if s.audits("denied") != before+1 || s.audits("ok") != ok || s.count("SELECT COUNT(*) FROM intents WHERE origin = 'user_request'") != stored {
		s.Fatalf("the denial left %d entries", s.audits("denied")-before)
	}
	var user, action string
	s.must(s.db.QueryRowContext(s.Context(), `SELECT actor_user_id, action FROM audit_events WHERE outcome = 'denied' ORDER BY at DESC, id DESC LIMIT 1`).Scan(&user, &action))
	if user != actor.id || action != permission {
		s.Fatalf("denial attributed to %s for %s", user, action)
	}
}

func target(entity string, more ...string) string {
	return `{"target":{"entityId":"` + entity + `"},"slotId":"tv-hd","preset":"all","searchOnFulfil":false` + strings.Join(more, "") + `}`
}

func (s *requestServer) request(who caller, entity string) (gen.UserRequest, string) {
	s.Helper()
	res := s.send(who, "POST", "/api/v1/requests", target(entity))
	return s.ok(res, 201), res.Header.Get("ETag")
}

func (s *requestServer) act(who caller, id, action, etag, body string, headers ...string) reply {
	s.Helper()
	return s.send(who, "POST", "/api/v1/requests/"+id+"/"+action, body, append([]string{"If-Match", etag}, headers...)...)
}

// monitored counts a series' monitored episodes through the live library API.
func (s *requestServer) monitored(who caller, series string) (n int) {
	s.Helper()
	res := s.send(who, "GET", "/api/v1/tv/series/"+series, "")
	var body gen.TVSeriesDetails
	if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != 200 {
		s.Fatalf("series: %d %s", res.StatusCode, res.body)
	}
	for _, season := range body.Seasons {
		for _, episode := range season.Episodes {
			if episode.Monitored {
				n++
			}
		}
	}
	return n
}

// job returns the newest fulfilment job of a request.
func (s *requestServer) job(request string) (id int64, state string, attempted sql.NullString) {
	s.Helper()
	s.must(s.db.QueryRowContext(s.Context(), store.Bind(s.pg, `SELECT id, state, attempted_at FROM river_job WHERE kind = 'request_fulfil' AND args ->> 'requestId' = ? ORDER BY id DESC LIMIT 1`), request).Scan(&id, &state, &attempted))
	return id, state, attempted
}

// runJob makes a waiting job due and waits for it to run and reach want.
func (s *requestServer) runJob(request, want string) {
	s.Helper()
	id, state, last := s.job(request)
	if state != "scheduled" {
		s.Fatalf("job is %s", state)
	}
	s.exec("UPDATE river_job SET state = 'available', scheduled_at = created_at WHERE id = ?", id)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, state, attempted := s.job(request)
		if state == want && attempted != last {
			return
		}
		if time.Now().After(deadline) {
			s.Fatalf("job is %s, want %s", state, want)
		}
	}
}

// progress reads an approved request and checks what it reports about its
// fulfilment. It returns the ETag.
func (s *requestServer) progress(who caller, id string, state gen.RequestFulfilmentState, reason gen.RequestFulfilmentReason) string {
	s.Helper()
	res := s.send(who, "GET", "/api/v1/requests/"+id, "")
	body := s.ok(res, 200)
	got := body.Fulfilment
	if body.Status != gen.UserRequestStatusApproved || got == nil || got.State != state || (got.Reason == nil) != (reason == "") || got.Reason != nil && *got.Reason != reason {
		s.Fatalf("request reports %s, want %s %s", res.body, state, reason)
	}
	if bytes.Contains(res.body, []byte(s.library)) || bytes.Contains(res.body, []byte("tv-library")) {
		s.Fatalf("the request names its root: %s", res.body)
	}
	return res.Header.Get("ETag")
}

// hiddenJob checks that a job cannot be told apart from an absent one.
func (s *requestServer) hiddenJob(who caller, id int64) {
	s.Helper()
	for _, check := range []struct{ method, suffix string }{{http.MethodGet, ""}, {http.MethodPost, "/cancel"}} {
		hidden := s.fails(s.send(who, check.method, jobPath(id)+check.suffix, ""), 404, "not_found")
		absent := s.fails(s.send(who, check.method, jobPath(99999999)+check.suffix, ""), 404, "not_found")
		delete(hidden, "instance")
		delete(absent, "instance")
		if !maps.Equal(hidden, absent) {
			s.Fatalf("hidden job: %v, absent job: %v", hidden, absent)
		}
	}
}

func (s *requestServer) readJob(who caller, id int64) gen.Job {
	s.Helper()
	res := s.send(who, "GET", jobPath(id), "")
	var body gen.Job
	if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != 200 || body.Id != strconv.FormatInt(id, 10) {
		s.Fatalf("job: %d %s", res.StatusCode, res.body)
	}
	return body
}

func jobPath(id int64) string { return "/api/v1/jobs/" + strconv.FormatInt(id, 10) }

func (s *requestServer) exec(query string, args ...any) {
	s.Helper()
	_, err := s.db.ExecContext(s.Context(), store.Bind(s.pg, query), args...)
	s.must(err)
}

// The server serves the request operations through internal/api/requestadapter.
func TestServerContainsTheRequestAPI(t *testing.T) {
	const module = "github.com/gpdl49/bonnyread/"
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", module+"cmd/bonnyread").Output()
	if err != nil {
		t.Fatal(err)
	}
	deps := strings.Fields(string(out))
	for _, pkg := range []string{"internal/api", "internal/api/requestadapter"} {
		if !slices.Contains(deps, module+pkg) {
			t.Errorf("cmd/bonnyread does not import %s", pkg)
		}
	}
}

func TestRequestWorkflowOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestWorkflowOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestWorkflowOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestWorkflowOverHTTP(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	const requests = "/api/v1/requests"
	owner := s.login("owner")

	// The served document is complete on its own and describes the request
	// operations. The harness checks every reply against it.
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	group := func(name, roots string) string {
		return s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"`+name+`","rootFolderIds":[`+roots+`]}`))
	}
	tv, other := group("TV", `"tv-library"`), group("Other", "")
	alice, bob := s.user(owner, "alice", "requester", ""), s.user(owner, "bob", "requester", "")
	mod := s.user(owner, "mod", "manager", "")
	tvMod, otherMod := s.user(owner, "tv-mod", "manager", tv), s.user(owner, "other-mod", "manager", other)

	// The request operations are the ones that httpapi does not implement.
	var drafts []string
	for _, item := range s.spec.Paths.Map() {
		for _, op := range item.Operations() {
			if !httpapi.ServesOperation(strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]) {
				drafts = append(drafts, op.OperationID)
			}
		}
	}
	slices.Sort(drafts)
	if want := []string{"approveUserRequest", "createIssue", "createIssueComment", "createUserRequest", "declineUserRequest", "deleteRequestQuotaDefault", "deleteUserQuotaOverride",
		"discoverMovies", "discoverTV", "getIssue", "getMyRequestQuota", "getRequestQuotaDefault", "getSlotRequestRights", "getTVRequestTarget", "getUserQuotaOverride", "getUserRequest", "getUserRequestQuota",
		"listIssueComments", "listIssues", "listMovieDiscovery", "listMyRequestSlots", "listRelatedMovies", "listRelatedTV", "listTVDiscovery", "listUserRequests", "putRequestQuotaDefault", "putSlotRequestRights", "putUserQuotaOverride", "reopenIssue", "resolveIssue", "retryUserRequest", "searchRequestableTV", "withdrawUserRequest"}; !slices.Equal(drafts, want) {
		t.Fatalf("request operations: %v", drafts)
	}

	// Transport checks come before the workflow, which they leave untouched.
	one := target(s.series[0][1])
	s.fails(s.send(caller{}, "POST", requests, one), 401, "unauthenticated")
	s.fails(s.send(caller{key: "brk_unknown"}, "POST", requests, one), 401, "unauthenticated")
	s.fails(s.send(alice, "POST", requests, one, "Origin", ""), 403, "csrf_rejected")
	s.fails(s.send(alice, "POST", requests, one, "Origin", "http://attacker.example"), 403, "csrf_rejected")
	s.fails(s.send(alice, "POST", requests, one, "Sec-Fetch-Site", "cross-site"), 403, "csrf_rejected")
	s.fails(s.send(alice, "POST", requests+"?token=x", one), 400, "query_credential_rejected")
	s.fails(s.send(alice, "POST", requests, one, "Idempotency-Key", ""), 400, "validation_failed")
	s.fails(s.send(alice, "POST", requests, target(s.series[0][1], `,"quotaUnits":0`)), 400, "validation_failed")
	s.fails(s.send(alice, "POST", requests, target(s.series[0][1], `,"requestedBy":"bob"`)), 400, "validation_failed")
	s.fails(s.send(alice, "POST", requests, strings.Replace(one, `,"searchOnFulfil":false`, "", 1)), 422, "validation_failed")
	var episodeID int64
	s.must(s.db.QueryRowContext(t.Context(), store.Bind(s.pg, "SELECT MIN(id) FROM items WHERE container_id = ?"), s.series[0][1]).Scan(&episodeID))
	episodeRequest := fmt.Sprintf(`{"target":{"itemId":"%d"},"slotId":"tv-hd","preset":"all","searchOnFulfil":true}`, episodeID)
	s.fails(s.send(alice, "POST", requests, episodeRequest), 422, "validation_failed")
	s.fails(s.send(alice, "POST", requests, target("999999")), 404, "not_found")
	if s.audits("ok")+s.audits("denied")+s.count("SELECT COUNT(*) FROM intents WHERE origin = 'user_request'") != 0 {
		t.Fatal("a rejected submission left a request or an audit entry")
	}

	s.exec("INSERT INTO request_quota (default_subject, media_kind, days, unit_limit) VALUES ('requester', 'tv', 7, 10)")

	// Creation, its replay and its representation.
	res := s.send(alice, "POST", requests, one, "Idempotency-Key", "first")
	first, tag := s.ok(res, 201), res.Header.Get("ETag")
	location := res.Header.Get("Location")
	if first.Status != gen.UserRequestStatusPending || first.RequestedBy != alice.id || first.QuotaUnits != 1 || location != requestMount+requests+"/"+first.Id || res.Header.Get("Idempotent-Replayed") != "false" {
		t.Fatalf("created: %+v %v", first, res.Header)
	}
	replay := s.send(alice, "POST", requests, one, "Idempotency-Key", "first")
	if s.ok(replay, 201); !bytes.Equal(replay.body, res.body) || replay.Header.Get("ETag") != tag || replay.Header.Get("Location") != location || replay.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %s %v", replay.body, replay.Header)
	}
	s.fails(s.send(alice, "POST", requests, target(s.series[0][2]), "Idempotency-Key", "first"), 422, "idempotency_key_reused")
	path := strings.TrimPrefix(location, requestMount)
	if got := s.send(alice, "GET", path, ""); s.ok(got, 200).Id != first.Id || got.Header.Get("ETag") != tag {
		t.Fatalf("read: %v", got.Header)
	}
	if got := s.send(alice, "GET", path, "", "If-None-Match", tag); got.StatusCode != 304 || len(got.body) != 0 || got.Header.Get("ETag") != tag {
		t.Fatalf("conditional read: %d %s", got.StatusCode, got.body)
	}

	// Overlap comes before quota, and both explain themselves.
	body := s.fails(s.send(alice, "POST", requests, target(s.series[0][0])), 409, "request_overlap")
	if ids := body["requestIds"].([]any); len(ids) != 1 || ids[0] != first.Id {
		t.Fatalf("overlap: %v", body)
	}
	body = s.fails(s.send(alice, "POST", requests, target(s.series[3][0])), 403, "quota_exceeded")
	resets, err := time.Parse(time.RFC3339, body["resetsAt"].(string))
	if err != nil || body["limit"] != 10.0 || body["used"] != 1.0 || body["remaining"] != 9.0 || !resets.Equal(first.CreatedAt.Add(7*24*time.Hour)) {
		t.Fatalf("quota: %v %v", body, err)
	}
	if body = s.fails(s.send(bob, "POST", requests, target(s.series[3][0])), 403, "quota_exceeded"); body["resetsAt"] != nil {
		t.Fatalf("quota without charges: %v", body)
	}
	if s.audits("denied") != 0 {
		t.Fatal("a quota refusal was audited as a permission denial")
	}

	// The quota reads report what creation enforces, including stored overrides.
	const mine = "/api/v1/users/me/quota"
	named := func(id string) string { return "/api/v1/users/" + id + "/quota" }
	quota := func(who caller, path string) gen.KindQuota {
		t.Helper()
		var body gen.RequestQuotas
		if res := s.send(who, "GET", path, ""); json.Unmarshal(res.body, &body) != nil || res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("quota: %d %s %v", res.StatusCode, res.body, res.Header)
		}
		return body["tv"]
	}
	for _, got := range []gen.KindQuota{quota(alice, mine), quota(owner, named(alice.id)), quota(s.apiKey(alice, `"request:read"`), mine)} {
		if got.Limit.MustGet() != 10 || got.Used != 1 || got.Remaining.MustGet() != 9 || !got.ResetsAt.MustGet().Equal(resets) {
			t.Fatalf("quota: %+v", got)
		}
	}
	s.exec("INSERT INTO request_quota (user_id, media_kind, days, unit_limit) VALUES (?, 'tv', 7, 1)", alice.id)
	if got := quota(alice, mine); got.Limit.MustGet() != 1 || got.Remaining.MustGet() != 0 {
		t.Fatalf("overridden quota: %+v", got)
	}
	if body = s.fails(s.send(alice, "POST", requests, target(s.series[1][1])), 403, "quota_exceeded"); body["limit"] != 1.0 || body["used"] != 1.0 {
		t.Fatalf("overridden refusal: %v", body)
	}
	s.exec("DELETE FROM request_quota WHERE user_id = ?", alice.id)
	s.fails(s.send(caller{}, "GET", mine, ""), 401, "unauthenticated")
	s.fails(s.send(owner, "GET", named("not-a-uuid"), ""), 400, "validation_failed")
	s.fails(s.send(owner, "GET", named("00000000-0000-4000-8000-000000000000"), ""), 404, "not_found")
	s.denied(bob, "user:read", "forbidden", func() reply { return s.send(bob, "GET", named(alice.id), "") })

	// A denial is audited once, by the route guard or by the operation.
	reader := s.apiKey(alice, `"request:read"`)
	s.denied(alice, "request:create", "forbidden", func() reply { return s.send(reader, "POST", requests, target(s.series[1][1])) })
	s.denied(alice, "request:approve", "forbidden", func() reply { return s.act(alice, first.Id, "approve", tag, "") })
	s.denied(alice, "request:approve", "forbidden", func() reply {
		return s.send(alice, "POST", requests, target(s.series[1][1], `,"bypassQuota":true`))
	})
	s.exec("UPDATE slot_definitions SET default_for_requests = ? WHERE id = 'tv-hd'", false)
	s.denied(bob, "request:create", "slot_not_requestable", func() reply { return s.send(bob, "POST", requests, target(s.series[1][1])) })
	s.exec("UPDATE slot_definitions SET default_for_requests = ? WHERE id = 'tv-hd'", true)
	if got := s.send(reader, "GET", path, ""); s.ok(got, 200).Id != first.Id {
		t.Fatal("the read key cannot read")
	}

	// Hidden records look absent, whatever else is wrong with the call.
	second, secondTag := s.request(bob, s.series[1][1])
	denials := s.audits("denied")
	for _, who := range []caller{bob, otherMod, tvMod} {
		s.fails(s.send(who, "GET", path, ""), 404, "not_found")
		s.fails(s.send(who, "GET", path, "", "If-None-Match", tag), 404, "not_found")
	}
	s.fails(s.act(bob, first.Id, "withdraw", tag, ""), 404, "not_found")
	s.fails(s.act(otherMod, first.Id, "approve", `"stale"`, ""), 404, "not_found")
	s.fails(s.act(otherMod, first.Id, "decline", "", ""), 404, "not_found")
	if s.audits("denied") != denials {
		t.Fatal("a hidden record was audited as a permission denial")
	}
	list := func(who caller) []gen.UserRequest {
		t.Helper()
		var body gen.RequestPage
		if res := s.send(who, "GET", requests, ""); json.Unmarshal(res.body, &body) != nil || res.StatusCode != 200 {
			t.Fatalf("list: %d %s", res.StatusCode, res.body)
		}
		return body.Items
	}
	page := func(who caller, query string) (ids []string, cursor string, total int) {
		t.Helper()
		res := s.send(who, "GET", requests+"?include=totalCount"+query, "")
		var body struct {
			Items      []gen.UserRequest
			NextCursor *string
			TotalCount int
		}
		if err := json.Unmarshal(res.body, &body); err != nil || res.StatusCode != 200 {
			t.Fatalf("list: %d %s", res.StatusCode, res.body)
		}
		for _, item := range body.Items {
			ids = append(ids, item.Id)
		}
		if body.NextCursor != nil {
			cursor = *body.NextCursor
		}
		return ids, cursor, body.TotalCount
	}
	if ids, _, total := page(alice, ""); !slices.Equal(ids, []string{first.Id}) || total != 1 {
		t.Fatalf("requester list: %v of %d", ids, total)
	}
	if ids, _, total := page(otherMod, ""); len(ids) != 0 || total != 0 {
		t.Fatalf("out-of-scope list: %v of %d", ids, total)
	}
	ids, cursor, total := page(mod, "&limit=1")
	if !slices.Equal(ids, []string{first.Id}) || total != 2 || cursor == "" {
		t.Fatalf("first page: %v of %d", ids, total)
	}
	if ids, next, _ := page(mod, "&limit=1&cursor="+url.QueryEscape(cursor)); !slices.Equal(ids, []string{second.Id}) || next != "" {
		t.Fatalf("second page: %v", ids)
	}
	s.fails(s.send(owner, "GET", requests+"?cursor="+url.QueryEscape(cursor), ""), 400, "cursor_mismatch")

	// Approval applies the request at once.
	s.fails(s.act(mod, first.Id, "approve", "", ""), 428, "precondition_required")
	if stale := s.act(mod, first.Id, "approve", `"stale"`, ""); stale.Header.Get("ETag") != tag {
		t.Fatalf("stale approval: %v", stale.Header)
	} else {
		s.fails(stale, 412, "precondition_failed")
	}
	s.fails(s.act(mod, first.Id, "approve", tag, `{"slotId":"other"}`), 409, "conflict")
	s.fails(s.act(mod, first.Id, "approve", tag, "", "Origin", "http://attacker.example"), 403, "csrf_rejected")
	if n := s.monitored(owner, s.series[0][0]); n != 0 {
		t.Fatalf("%d episodes monitored before approval", n)
	}
	audited := s.audits("ok")
	res = s.act(mod, first.Id, "approve", tag, "", "Idempotency-Key", "approve-first")
	done := s.ok(res, 200)
	if done.Status != gen.UserRequestStatusApproved || done.FulfilledAt == nil || *done.DecidedBy != mod.id || res.Header.Get("ETag") == tag || s.monitored(owner, s.series[0][0]) != 2 {
		t.Fatalf("approved: %s", res.body)
	}
	if again := s.act(mod, first.Id, "approve", tag, "", "Idempotency-Key", "approve-first"); !bytes.Equal(again.body, res.body) || again.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("approval replay: %s", again.body)
	}
	s.fails(s.act(mod, first.Id, "decline", res.Header.Get("ETag"), ""), 409, "conflict")
	if n := s.audits("ok") - audited; n != 1 {
		t.Fatalf("approval has %d audit entries", n)
	}
	// Once placed, the request is in its library group's scope and no other's.
	s.ok(s.send(tvMod, "GET", path, ""), 200)
	s.fails(s.send(otherMod, "GET", path, ""), 404, "not_found")

	// Decline, with a reason that only readers of the request see.
	s.fails(s.act(mod, second.Id, "decline", secondTag, `{"declineReason":"`+strings.Repeat("x", 513)+`"}`), 400, "validation_failed")
	audited = s.audits("ok")
	res = s.act(mod, second.Id, "decline", secondTag, `{"declineReason":" Already available "}`)
	if got := s.ok(res, 200); got.Status != gen.UserRequestStatusDeclined || *got.DeclineReason != "Already available" {
		t.Fatalf("declined: %s", res.body)
	}
	if got := s.ok(s.send(bob, "GET", requests+"/"+second.Id, ""), 200); *got.DeclineReason != "Already available" {
		t.Fatalf("declined request: %+v", got)
	}
	s.fails(s.act(bob, second.Id, "withdraw", res.Header.Get("ETag"), ""), 409, "conflict")
	if n := s.audits("ok") - audited; n != 1 {
		t.Fatalf("decline has %d audit entries", n)
	}
	third, thirdTag := s.request(bob, s.series[1][1])
	if got := s.ok(s.act(bob, third.Id, "withdraw", thirdTag, ""), 200); got.Status != gen.UserRequestStatusWithdrawn || got.DecidedBy != nil {
		t.Fatalf("withdrawn: %+v", got)
	}

	// An audited bypass by an approver, who is also auto-approved.
	bypassed := s.ok(s.send(mod, "POST", requests, target(s.series[2][1], `,"bypassQuota":true`)), 201)
	if bypassed.Status != gen.UserRequestStatusApproved || bypassed.FulfilledAt == nil || !*bypassed.IgnoreQuota {
		t.Fatalf("auto-approved: %+v", bypassed)
	}

	// Approval while the root is away waits, retries and then fulfils.
	offline := func(id, etag string) string {
		t.Helper()
		s.must(os.Rename(s.library, s.library+"-offline"))
		res := s.act(mod, id, "approve", etag, "")
		if got := s.ok(res, 200); got.Status != gen.UserRequestStatusApproved || got.FulfilledAt != nil {
			t.Fatalf("deferred approval: %s", res.body)
		}
		return res.Header.Get("ETag")
	}
	online := func() { s.must(os.Rename(s.library+"-offline", s.library)) }
	fourth, fourthTag := s.request(alice, s.series[4][0])
	waitingTag := offline(fourth.Id, fourthTag)
	for range 3 {
		s.runJob(fourth.Id, "scheduled")
	}
	if got := s.send(alice, "GET", requests+"/"+fourth.Id, "", "If-None-Match", waitingTag); got.StatusCode != 304 {
		t.Fatalf("waiting changed the request: %d %s", got.StatusCode, got.body)
	}
	if tag := s.progress(alice, fourth.Id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable); tag != waitingTag {
		t.Fatalf("ETag %s, want %s", tag, waitingTag)
	}

	// The series is unplaced, so only unscoped managers can see it or its job.
	job, _, _ := s.job(fourth.Id)
	for _, who := range []caller{owner, mod, s.apiKey(mod, `"system:read:jobs","request:read"`)} {
		if got := s.readJob(who, job); got.Type != "request_fulfil" || got.Target.Type != "request" || got.Target.Id != fourth.Id || got.CreatedBy != mod.id || got.State != "queued" {
			t.Fatalf("job: %+v", got)
		}
	}
	for _, who := range []caller{tvMod, otherMod, s.apiKey(mod, `"system:read:jobs"`)} {
		s.hiddenJob(who, job)
	}
	for _, who := range []caller{alice, bob} {
		s.hiddenJob(who, job)
	}
	jobsForRequest := "/api/v1/jobs?type=request_fulfil&include=totalCount&targetId=" + fourth.Id
	for _, who := range []caller{owner, alice, bob, s.apiKey(mod, `"system:read:jobs"`)} {
		got := s.send(who, "GET", jobsForRequest, "")
		var page gen.JobPage
		s.must(json.Unmarshal(got.body, &page))
		want := 0
		if who.id == owner.id {
			want = 1
		}
		if got.StatusCode != 200 || page.TotalCount == nil || *page.TotalCount != want || len(page.Items) != want {
			t.Fatalf("request job listing: %d %s", got.StatusCode, got.body)
		}
	}

	// A new reason is a new version, although the row did not change.
	online()
	s.exec("UPDATE entities SET catalog_state = 'stub' WHERE id = ?", s.series[4][2])
	s.runJob(fourth.Id, "scheduled")
	if tag := s.progress(alice, fourth.Id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonMetadataIncomplete); tag == waitingTag {
		t.Fatal("the new reason kept the ETag")
	}
	if got := s.send(alice, "GET", requests+"/"+fourth.Id, "", "If-None-Match", waitingTag); got.StatusCode != 200 {
		t.Fatalf("conditional read: %d", got.StatusCode)
	}
	s.fails(s.act(alice, fourth.Id, "withdraw", waitingTag, ""), 412, "precondition_failed")
	s.exec("UPDATE entities SET catalog_state = 'complete' WHERE id = ?", s.series[4][2])
	s.runJob(fourth.Id, "completed")
	s.progress(alice, fourth.Id, gen.RequestFulfilmentFulfilled, "")
	if got := s.readJob(owner, job); got.State != "succeeded" || got.Target.Id != fourth.Id {
		t.Fatalf("completed job: %+v", got)
	}
	res = s.send(alice, "GET", requests+"/"+fourth.Id, "", "If-None-Match", waitingTag)
	if got := s.ok(res, 200); got.FulfilledAt == nil || got.Status != gen.UserRequestStatusApproved || res.Header.Get("ETag") == waitingTag || s.monitored(owner, s.series[4][0]) != 4 {
		t.Fatalf("fulfilled: %s", res.body)
	}

	// A withdrawal while it waits means that nothing is ever applied.
	fifth, fifthTag := s.request(alice, s.series[5][0])
	waitingTag = offline(fifth.Id, fifthTag)
	if got := s.ok(s.act(alice, fifth.Id, "withdraw", waitingTag, ""), 200); got.Status != gen.UserRequestStatusWithdrawn || *got.DecidedBy != mod.id || got.Fulfilment != nil {
		t.Fatalf("withdrawn while waiting: %+v", got)
	}
	online()
	s.runJob(fifth.Id, "cancelled")
	if got := s.ok(s.send(alice, "GET", requests+"/"+fifth.Id, ""), 200); got.FulfilledAt != nil || s.monitored(owner, s.series[5][0]) != 0 {
		t.Fatalf("withdrawn request was applied: %+v", got)
	}

	// A placed series is in its library group's scope, and so is the job. Both
	// follow the root to another group.
	moved, movedTag := s.request(alice, s.series[0][2])
	offline(moved.Id, movedTag)
	online()
	job, _, _ = s.job(moved.Id)
	seenBy := func(in, out caller) {
		t.Helper()
		s.readJob(in, job)
		s.progress(in, moved.Id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		s.hiddenJob(out, job)
		s.fails(s.send(out, "GET", requests+"/"+moved.Id, ""), 404, "not_found")
	}
	seenBy(tvMod, otherMod)
	s.exec("UPDATE library_group_members SET library_group_id = ? WHERE root_folder_id = 'tv-library'", other)
	seenBy(otherMod, tvMod)
	s.exec("UPDATE library_group_members SET library_group_id = ? WHERE root_folder_id = 'tv-library'", tv)
	discard := func(job int64) {
		t.Helper()
		s.exec("UPDATE river_job SET state = 'discarded', attempt = max_attempts, finalized_at = CURRENT_TIMESTAMP WHERE id = ?", job)
	}
	discard(job)
	tag = s.progress(tvMod, moved.Id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
	s.fails(s.act(otherMod, moved.Id, "retry", tag, ""), 404, "not_found")
	res = s.act(tvMod, moved.Id, "retry", tag, "")
	if got := s.ok(res, 200); got.Status != gen.UserRequestStatusApproved || got.Fulfilment.State != gen.RequestFulfilmentWaiting || *got.Fulfilment.Reason != gen.RequestFulfilmentReasonQueued || *got.DecidedBy != mod.id {
		t.Fatalf("retried: %s", res.body)
	}
	s.exec("DELETE FROM river_job WHERE id = ?", job) // As the queue does in time.
	if job, _, _ = s.job(moved.Id); s.readJob(tvMod, job).CreatedBy != tvMod.id {
		t.Fatal("the replacement job is attributed to somebody else")
	}
	s.runJob(moved.Id, "completed")
	tag = s.progress(alice, moved.Id, gen.RequestFulfilmentFulfilled, "")
	s.fails(s.act(tvMod, moved.Id, "retry", tag, ""), 409, "conflict")

	// A season that was removed from the catalog blocks its request. The job
	// keeps checking without using an attempt.
	sixth, sixthTag := s.request(alice, s.series[6][1])
	waitingTag = offline(sixth.Id, sixthTag)
	online()
	s.exec("UPDATE entities SET catalog_state = 'tombstoned' WHERE id = ?", s.series[6][1])
	for range 3 {
		s.runJob(sixth.Id, "scheduled")
	}
	job, _, _ = s.job(sixth.Id)
	if n := s.count("SELECT max_attempts - attempt FROM river_job WHERE id = ?", job); n < 24 {
		t.Fatalf("waiting left %d attempts", n)
	}
	if tag := s.progress(alice, sixth.Id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved); tag == waitingTag {
		t.Fatal("the blocked request kept its ETag")
	}
	for _, item := range list(alice) {
		if f := item.Fulfilment; (f != nil) != (item.Status == gen.UserRequestStatusApproved) || item.Id == sixth.Id && (f.State != gen.RequestFulfilmentBlocked || *f.Reason != gen.RequestFulfilmentReasonCatalogRemoved) {
			t.Fatalf("listed request %s reports %+v", item.Id, f)
		}
	}

	// A discarded job also leaves the request approved. The health check counts
	// it, and only those who may read jobs and the request can read the job.
	failed := func() (n int) {
		t.Helper()
		issues, err := health.JobsCheck{DB: s.db}.Run(t.Context())
		s.must(err)
		for _, issue := range issues {
			if issue.Code == health.CodeJobFailed {
				n++
			}
		}
		return n
	}
	if failed() != 0 {
		t.Fatal("a waiting job was reported as failed")
	}
	discard(job)
	if failed() != 1 {
		t.Fatal("a discarded job is not reported")
	}
	stoppedTag := s.progress(alice, sixth.Id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
	s.fails(s.act(mod, sixth.Id, "approve", waitingTag, ""), 412, "precondition_failed")
	s.fails(s.act(mod, sixth.Id, "approve", stoppedTag, ""), 409, "conflict")
	s.hiddenJob(alice, job)
	s.hiddenJob(tvMod, job)
	if got := s.readJob(owner, job); got.State != "failed" || got.Type != "request_fulfil" || got.Target.Id != sixth.Id {
		t.Fatalf("discarded job: %+v", got)
	}
	// The queue removes old jobs. Nothing queues another one.
	s.exec("DELETE FROM river_job WHERE id = ?", job)
	stoppedTag = s.progress(alice, sixth.Id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobMissing)
	if n := s.count("SELECT COUNT(*) FROM river_job WHERE kind = 'request_fulfil' AND state NOT IN ('completed', 'cancelled')"); n != 0 {
		t.Fatalf("%d jobs were queued again", n)
	}

	// An approver can queue one, but not while the season is gone.
	queued := func() int {
		return s.count("SELECT COUNT(*) FROM river_job WHERE kind = 'request_fulfil' AND args ->> 'requestId' = ?", sixth.Id)
	}
	s.fails(s.act(mod, sixth.Id, "retry", stoppedTag, ""), 409, "conflict")
	s.exec("UPDATE entities SET catalog_state = 'complete' WHERE id = ?", s.series[6][1])
	s.fails(s.act(caller{}, sixth.Id, "retry", stoppedTag, ""), 401, "unauthenticated")
	s.fails(s.act(mod, sixth.Id, "retry", stoppedTag, "", "Origin", "http://attacker.example"), 403, "csrf_rejected")
	s.fails(s.act(mod, sixth.Id, "retry", stoppedTag, "", "Idempotency-Key", ""), 400, "validation_failed")
	s.fails(s.act(mod, sixth.Id, "retry", stoppedTag, `{"rootFolderId":"other"}`), 400, "validation_failed")
	s.fails(s.act(mod, sixth.Id, "retry", "", ""), 428, "precondition_required")
	if stale := s.act(mod, sixth.Id, "retry", waitingTag, ""); stale.Header.Get("ETag") != stoppedTag {
		t.Fatalf("stale retry: %v", stale.Header)
	} else {
		s.fails(stale, 412, "precondition_failed")
	}
	s.denied(alice, "request:approve", "forbidden", func() reply { return s.act(alice, sixth.Id, "retry", stoppedTag, "") })
	blind := s.apiKey(mod, `"request:approve"`)
	s.denied(mod, "request:read", "forbidden", func() reply { return s.act(blind, sixth.Id, "retry", stoppedTag, "") })
	absent := s.fails(s.act(tvMod, "99999999", "retry", stoppedTag, ""), 404, "not_found")
	for _, who := range []caller{tvMod, otherMod} { // The series is unplaced.
		hidden := s.fails(s.act(who, sixth.Id, "retry", stoppedTag, ""), 404, "not_found")
		if hidden["detail"] != absent["detail"] {
			t.Fatalf("hidden request: %v, absent request: %v", hidden, absent)
		}
	}
	if queued() != 0 || s.progress(alice, sixth.Id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobMissing) != stoppedTag {
		t.Fatal("a refused retry changed the request")
	}
	audited = s.audits("ok")
	res = s.act(owner, sixth.Id, "retry", stoppedTag, "", "Idempotency-Key", "retry-sixth")
	if got := s.ok(res, 200); got.Status != gen.UserRequestStatusApproved || got.Fulfilment.State != gen.RequestFulfilmentWaiting || res.Header.Get("ETag") == stoppedTag || s.monitored(owner, s.series[6][0]) != 0 {
		t.Fatalf("retried: %s", res.body)
	}
	if again := s.act(owner, sixth.Id, "retry", stoppedTag, "", "Idempotency-Key", "retry-sixth"); !bytes.Equal(again.body, res.body) || again.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("retry replay: %d %s", again.StatusCode, again.body)
	}
	s.fails(s.act(owner, first.Id, "retry", stoppedTag, "", "Idempotency-Key", "retry-sixth"), 422, "idempotency_key_reused")
	s.fails(s.act(owner, sixth.Id, "retry", res.Header.Get("ETag"), ""), 409, "conflict")
	if queued() != 1 || s.audits("ok") != audited+1 {
		t.Fatalf("%d jobs and %d audit entries", queued(), s.audits("ok")-audited)
	}
	job, _, _ = s.job(sixth.Id)
	discard(job)
	stoppedTag = s.progress(alice, sixth.Id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
	if got := s.ok(s.act(alice, sixth.Id, "withdraw", stoppedTag, ""), 200); got.Status != gen.UserRequestStatusWithdrawn || got.Fulfilment != nil {
		t.Fatalf("withdrawn after a discard: %+v", got)
	}
	s.fails(s.act(mod, sixth.Id, "retry", s.send(mod, "GET", requests+"/"+sixth.Id, "").Header.Get("ETag"), ""), 409, "conflict")
	var none sql.NullString
	if err := s.db.QueryRowContext(t.Context(), "SELECT id FROM tv_searches LIMIT 1").Scan(&none); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the workflow started a search: %v %v", none, err)
	}

	// An explicit search choice is stored while pending. Approval fulfils
	// the request and queues one search per episode in the chosen season.
	season := s.series[2][2]
	searchBody := strings.Replace(target(season), `"searchOnFulfil":false`, `"searchOnFulfil":true`, 1)
	res = s.send(alice, "POST", requests, searchBody)
	wantsSearch := s.ok(res, 201)
	if wantsSearch.Status != gen.UserRequestStatusPending || wantsSearch.SearchOnFulfil == nil || !*wantsSearch.SearchOnFulfil ||
		s.count("SELECT COUNT(*) FROM tv_searches") != 0 {
		t.Fatalf("pending search request: %s", res.body)
	}
	tag = res.Header.Get("ETag")
	res = s.act(mod, wantsSearch.Id, "approve", tag, "", "Idempotency-Key", "approve-search")
	if got := s.ok(res, 200); got.Status != gen.UserRequestStatusApproved || got.FulfilledAt == nil || got.SearchOnFulfil == nil || !*got.SearchOnFulfil {
		t.Fatalf("approved search request: %s", res.body)
	}
	if again := s.act(mod, wantsSearch.Id, "approve", tag, "", "Idempotency-Key", "approve-search"); !bytes.Equal(again.body, res.body) || again.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("search approval replay: %d %s", again.StatusCode, again.body)
	}
	scoped := s.count(`SELECT COUNT(DISTINCT slots.item_id)
		FROM tv_searches searches
		JOIN item_slots slots ON slots.id = searches.item_slot_id
		JOIN items ON items.id = slots.item_id
		JOIN river_job jobs ON jobs.args ->> 'target' = searches.id
		WHERE jobs.kind = 'first_live' AND jobs.args ->> 'action' = 'tv_search'
			AND slots.slot_definition_id = 'tv-hd' AND items.container_id = ?`, season)
	searches := s.count("SELECT COUNT(*) FROM tv_searches")
	jobs := s.count("SELECT COUNT(*) FROM river_job WHERE kind = 'first_live' AND args ->> 'action' = 'tv_search'")
	downloads := s.count("SELECT COUNT(*) FROM downloads")
	if scoped != 2 || searches != 2 || jobs != 2 || downloads != 0 {
		t.Fatalf("request acquisition: %d episode targets, %d searches, %d jobs, %d downloads", scoped, searches, jobs, downloads)
	}

	// The system jobs permission includes movie and TV workflow jobs.
	// A legacy workflow owner name does not establish who created the job.
	// RETURNING names this row: running workers insert other jobs concurrently.
	s.must(s.db.QueryRowContext(t.Context(), `INSERT INTO river_job (kind, args, max_attempts, state, finalized_at)
		VALUES ('first_live', '{"action":"search","movieId":1,"target":"movie-search","owner":"owner"}', 1, 'completed', CURRENT_TIMESTAMP) RETURNING id`).Scan(&job))
	for _, who := range []caller{owner, mod, tvMod} {
		if got := s.readJob(who, job); got.Type != "search" || got.Target.Type != "search" || got.Target.Id != "movie-search" || got.CreatedBy != "" || got.State != "succeeded" {
			t.Fatalf("movie job: %+v", got)
		}
	}
	var series gen.TVSeriesDetails
	s.must(json.Unmarshal(s.send(owner, "GET", "/api/v1/tv/series/"+s.series[0][0], "").body, &series))
	res = s.send(owner, "POST", "/api/v1/tv/series/"+s.series[0][0]+"/episodes/"+series.Seasons[0].Episodes[0].Id+"/searches", "")
	var search struct{ SearchID string }
	if err := json.Unmarshal(res.body, &search); err != nil || res.StatusCode != 202 || search.SearchID == "" {
		t.Fatalf("TV search: %d %s", res.StatusCode, res.body)
	}
	s.must(s.db.QueryRowContext(t.Context(), store.Bind(s.pg, "SELECT id FROM river_job WHERE kind = 'first_live' AND args ->> 'target' = ?"), search.SearchID).Scan(&job))
	if got := s.readJob(tvMod, job); got.Type != "tv_search" || got.Target.Type != "tv_search" || got.Target.Id != search.SearchID {
		t.Fatalf("TV job: %+v", got)
	}
	if got := s.readJob(otherMod, job); got.Type != "tv_search" || got.Target.Id != search.SearchID {
		t.Fatalf("TV job with system jobs permission: %+v", got)
	}
}
