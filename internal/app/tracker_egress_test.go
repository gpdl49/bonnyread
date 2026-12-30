package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/drivers"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
)

const (
	egressTorrent = "d4:infod4:name7:lanternee"
	egressNZB     = `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>fixture</segment></segments></file></nzb>`
	egressCaps    = `<caps><limits max="100"/><searching><search available="yes" supportedParams="q"/><movie-search available="yes" supportedParams="q"/></searching><categories><category id="2000" name="Movies"/></categories></caps>`
	egressRSS     = `<rss version="2.0"><channel></channel></rss>`
)

type trackerEgressCase struct {
	name, driver, operation string
	settings                map[string]string
	paths                   []string
}

func TestTrackerEgress(t *testing.T) {
	app := openIndexerTestApp(t)
	const publicDefinition = `id: wren
name: Wren
type: public
links: [https://wren.invalid/]
caps:
  categorymappings:
    - {id: 7, cat: Movies/HD}
  modes:
    search: [q]
search:
  paths:
    - path: browse
  rows:
    selector: tr.row
  fields:
    title: {selector: a.name}
    download: {selector: a.get, attribute: href}
`
	storeTestDefinitions(t, app, map[string]string{"wren.yml": publicDefinition, "dunlin.yml": dunlinDefinition + `
download:
  selectors:
    - {selector: "a#download", attribute: href}
`})
	// Advance the rate limiter's fixture clock past native minimum spacing
	// between reservations. Each operation still uses its real rate path.
	var ticks atomic.Int64
	start := time.Now()
	app.managed.RateLimiter().Now = func() time.Time {
		return start.Add(time.Duration(ticks.Add(1)) * time.Minute)
	}
	for _, tc := range trackerEgressCases(t) {
		for _, route := range trackerEgressRoutes {
			t.Run(tc.name+"/"+tc.operation+"/"+route.name, func(t *testing.T) {
				testTrackerEgressCase(t, app, tc, route, false, false)
			})
			if tc.operation == "torrent" || tc.operation == "nzb" {
				t.Run(tc.name+"/solver-"+tc.operation+"/"+route.name, func(t *testing.T) {
					testTrackerSolver(t, app, tc, route)
				})
			}
		}
	}
	for _, operation := range []struct {
		name string
		run  func(*testing.T, trackerEgressRoute)
	}{
		{"irc/connect", testIRCEgress},
		{"torznab/magnet", testTrackerMagnet},
		{"newznab/route-choice", func(t *testing.T, route trackerEgressRoute) { testTrackerRouteChoice(t, app, route) }},
		{"newznab/proxy-down", func(t *testing.T, route trackerEgressRoute) { testTrackerProxyFailure(t, app, route, "down") }},
		{"newznab/proxy-refused", func(t *testing.T, route trackerEgressRoute) { testTrackerProxyFailure(t, app, route, "refused") }},
		{"cardigann/redirect-failure", func(t *testing.T, route trackerEgressRoute) { testTrackerRedirectFailure(t, app, route) }},
		{"torznab/environment", testTrackerProxyEnvironment},
	} {
		for _, route := range trackerEgressRoutes {
			t.Run(operation.name+"/"+route.name, func(t *testing.T) { operation.run(t, route) })
		}
	}
}

func trackerEgressCases(t *testing.T) []trackerEgressCase {
	t.Helper()
	cases := []trackerEgressCase{
		{"newznab", "newznab", "capabilities", nil, []string{"/api:caps"}},
		{"newznab", "newznab", "search", nil, []string{"/api:caps", "/api:search"}},
		{"newznab", "newznab", "poll", nil, []string{"/api:caps", "/api:search"}},
		{"newznab", "newznab", "nzb", nil, []string{"/get.nzb"}},
		{"torznab", "torznab", "capabilities", nil, []string{"/api:caps"}},
		{"torznab", "torznab", "search", nil, []string{"/api:caps", "/api:search"}},
		{"torznab", "torznab", "poll", nil, []string{"/api:caps", "/api:search"}},
		{"torznab", "torznab", "torrent", nil, []string{"/file.torrent"}},
		{"rss", "rss", "test", nil, []string{"/feed"}},
		{"rss", "rss", "poll", nil, []string{"/feed"}},
		{"rss", "rss", "torrent", nil, []string{"/file.torrent"}},
		{"rss-usenet", "rss", "nzb", map[string]string{"protocol": "usenet"}, []string{"/get.nzb"}},
		{"cardigann", "cardigann", "test", nil, []string{"/login.php", "/take.php", "/home", "/home"}},
		{"cardigann", "cardigann", "search", nil, []string{"/login.php", "/take.php", "/home", "/home", "/browse"}},
		{"cardigann", "cardigann", "poll", nil, []string{"/login.php", "/take.php", "/home", "/home", "/browse"}},
		{"cardigann", "cardigann", "torrent", nil, []string{"/login.php", "/take.php", "/home", "/home", "/details.php", "/dl/1.torrent", "/dl/1.torrent", "/file.torrent"}},
	}
	type nativeFixture struct {
		name         string
		settings     map[string]string
		test, search []string
	}
	natives := []nativeFixture{
		{"animebytes", map[string]string{"username": "USER", "passkey": "PASSKEY"}, []string{"/scrape.php"}, []string{"/scrape.php"}},
		{"beyondhd", map[string]string{"apikey": "APIKEY", "rsskey": "RSSKEY"}, []string{"/api/torrents/APIKEY"}, []string{"/api/torrents/APIKEY"}},
		{"broadcasthenet", map[string]string{"apikey": "APIKEY"}, []string{"/:userInfo"}, []string{"/:getTorrents"}},
		{"filelist", map[string]string{"username": "USER", "passkey": "PASSKEY"}, []string{"/api.php"}, []string{"/api.php"}},
		{"hdbits", map[string]string{"username": "USER", "passkey": "PASSKEY"}, []string{"/api/torrents"}, []string{"/api/torrents"}},
		{"passthepopcorn", map[string]string{"apiuser": "USER", "apikey": "APIKEY"}, []string{"/torrents.php"}, []string{"/torrents.php"}},
	}
	for _, name := range []string{"animez", "avistaz", "cinemaz", "privatehd"} {
		paths := []string{"/api/v1/jackett/auth", "/api/v1/jackett/torrents"}
		natives = append(natives, nativeFixture{name, map[string]string{"username": "USER", "password": "PW", "pid": "PID"}, paths, paths})
	}
	for _, driver := range drivers.All() {
		if !slices.ContainsFunc(natives, func(f nativeFixture) bool {
			return f.name == driver.ID
		}) {
			t.Fatalf("missing egress rows for native driver %s", driver.ID)
		}
	}
	for _, f := range natives {
		cases = append(cases,
			trackerEgressCase{f.name, "native", "test", f.settings, f.test},
			trackerEgressCase{f.name, "native", "search", f.settings, f.search},
			trackerEgressCase{f.name, "native", "poll", f.settings, f.search},
			trackerEgressCase{f.name, "native", "torrent", f.settings, []string{"/file.torrent"}},
		)
	}
	return cases
}

func testTrackerEgressCase(t *testing.T, app *App, tc trackerEgressCase, route trackerEgressRoute, proxyDNS, useDefault bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	target := guardedEgressTarget(t, proxyDNS, "tracker")
	origin := "http://" + target
	if proxyDNS {
		host, _, _ := strings.Cut(target, ":")
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{DNSStart: func(info httptrace.DNSStartInfo) {
			if info.Host == host {
				t.Error("client tried to resolve the proxy-only tracker name")
			}
		}})
	}
	var mu sync.Mutex
	var requests []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := serveEgressTracker(t, w, r, tc, origin)
		mu.Lock()
		requests = append(requests, path)
		mu.Unlock()
	}))
	t.Cleanup(backend.Close)
	proxy := newEgressTestProxy(t, route.kind, route.auth, map[string]string{target: backend.Listener.Addr().String()})
	proxyID := createEgressTestProxy(t, app, route.kind, route.auth, proxy.url, useDefault, []string{"trackers"})
	selected := &proxyID
	if useDefault {
		selected = nil
	}
	row := createEgressIndexer(t, app, tc, origin, selected, nil)

	switch tc.operation {
	case "test", "capabilities":
		_, _, err := app.TestIndexer(ctx, row.ID)
		checkEgressError(t, err)
	case "search":
		result := managed.SearchIndexer(ctx, app.managed, row, "interactive", row.MovieCategories,
			func(acquisition.Caps, []int) []url.Values { return []url.Values{{"t": {"search"}, "q": {"Lantern"}}} },
			"unsupported", func(context.Context, acquisition.Release, *managed.SearchResult[struct{}]) {})
		checkEgressError(t, result.Err)
	case "poll":
		_, _, err := app.managed.PollIndexerRSS(ctx, row)
		checkEgressError(t, err)
	case "torrent", "nzb":
		path, want := "/file.torrent", egressTorrent
		if tc.driver == "cardigann" {
			path = "/details.php"
		}
		if tc.operation == "nzb" {
			path, want = "/get.nzb", egressNZB
		}
		data, err := app.managed.FetchIndexerPayload(ctx, row, origin+path, tc.operation == "torrent")
		checkEgressError(t, err)
		if string(data) != want {
			t.Error("download did not return the fixture payload")
		}
	}
	proxy.expectTarget(t, target)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(requests, tc.paths) {
		t.Errorf("tracker requests = %v, want %v", requests, tc.paths)
	}
}

func createEgressTestProxy(t *testing.T, app *App, kind string, auth bool, address string, isDefault bool, kinds []string) string {
	t.Helper()
	id := uuid.NewString()
	create := app.store.Catalog.EgressProxy.Create().SetID(id).SetName(id).SetKind(egressproxy.Kind(kind)).
		SetURL(address).SetIsDefault(isDefault).SetDefaultKinds(kinds)
	if auth {
		create.SetUsername(egressUser).SetPassword(egressPassword)
	}
	row, err := create.Save(t.Context())
	checkEgressError(t, err)
	return row.ID
}

func createEgressIndexer(t *testing.T, app *App, tc trackerEgressCase, origin string, proxyID, solverID *string) *ent.Indexer {
	t.Helper()
	ctx := t.Context()
	in := gen.IndexerCreate{Name: t.Name(), Driver: gen.IndexerDriver(tc.driver), BaseUrl: origin}
	categories := []int{2000, 5000}
	in.MovieCategories = &categories
	switch tc.driver {
	case "cardigann-public":
		definition := "wren"
		in.DefinitionId = &definition
		in.Driver = "cardigann"
	case "cardigann":
		definition := "dunlin"
		local := map[string]string{"username": "ana", "password": "fixture-password"}
		in.DefinitionId, in.Settings = &definition, &local
	case "native":
		in.DefinitionId = &tc.name
		in.Settings = &tc.settings
	case "rss":
		local := map[string]string{"url": origin + "/feed"}
		if protocol := tc.settings["protocol"]; protocol != "" {
			local["protocol"] = protocol
		}
		in.Settings = &local
	default:
		in.ApiKey = nullable.NewNullableWithValue(syntheticIndexerKey)
	}
	created, _, err := app.CreateIndexer(ctx, in)
	checkEgressError(t, err)
	id := created.Id.String()
	err = app.store.Catalog.Indexer.UpdateOneID(id).SetNillableProxyID(proxyID).SetNillableSolverID(solverID).Exec(ctx)
	checkEgressError(t, err)
	row, err := managed.ReadIndexer(ctx, app.store.Catalog, id)
	checkEgressError(t, err)
	return row
}

func checkEgressError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if containsEgressPassword(err.Error()) {
		t.Fatal("proxy password leaked in error")
	}
	t.Fatal(err)
}

func serveEgressTracker(t *testing.T, w http.ResponseWriter, r *http.Request, tc trackerEgressCase, origin string) string {
	t.Helper()
	path := r.URL.Path
	switch path {
	case "/api":
		action := r.URL.Query().Get("t")
		if action == "caps" {
			fmt.Fprint(w, egressCaps)
		} else {
			fmt.Fprint(w, egressRSS)
		}
		return path + ":" + action
	case "/feed":
		fmt.Fprint(w, egressRSS)
	case "/get.nzb":
		fmt.Fprint(w, egressNZB)
	case "/file.torrent":
		fmt.Fprint(w, egressTorrent)
	case "/login.php":
		fmt.Fprint(w, `<form id="signin" action="take.php" method="post"><input name="username"><input name="password"></form>`)
	case "/take.php":
		if r.PostFormValue("username") != "ana" || r.PostFormValue("password") != "fixture-password" {
			t.Error("tracker login did not receive fixture credentials")
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "signed-in", Path: "/"})
		http.Redirect(w, r, "/home", http.StatusFound)
	case "/home", "/browse":
		if session, err := r.Cookie("session"); err != nil || session.Value != "signed-in" {
			t.Error("tracker did not receive its session cookie")
		}
		if path == "/home" {
			fmt.Fprint(w, `<a href="/logout">Logout</a>`)
		} else {
			fmt.Fprint(w, syntheticBrowse)
		}
	case "/details.php":
		fmt.Fprint(w, `<a id="download" href="/dl/1.torrent">Download</a>`)
	case "/dl/1.torrent":
		http.Redirect(w, r, origin+"/file.torrent", http.StatusFound)
	default:
		return serveEgressNative(t, w, r, tc.name)
	}
	return path
}

func serveEgressNative(t *testing.T, w http.ResponseWriter, r *http.Request, name string) string {
	t.Helper()
	path := r.URL.Path
	switch path {
	case "/scrape.php":
		fmt.Fprint(w, `{"Matches":0,"Groups":[]}`)
	case "/api/torrents/APIKEY":
		fmt.Fprint(w, `{"status_code":1,"status_message":"Success","results":[]}`)
	case "/":
		var call struct {
			Method string
			ID     int
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error("invalid fixture JSON-RPC request")
		}
		result := `{"torrents":[],"results":"0"}`
		if call.Method == "userInfo" {
			result = "{}"
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, call.ID, result)
		return path + ":" + call.Method
	case "/api.php":
		fmt.Fprint(w, "[]")
	case "/api/torrents":
		fmt.Fprint(w, `{"status":0,"data":[]}`)
	case "/torrents.php":
		fmt.Fprint(w, `{"TotalResults":"0","Movies":[]}`)
	case "/api/v1/jackett/auth":
		fmt.Fprint(w, `{"token":"TOKEN","expiry":3600}`)
	case "/api/v1/jackett/torrents":
		if r.Header.Get("Authorization") != "Bearer TOKEN" {
			t.Error("tracker did not receive the sign-in token")
		}
		fmt.Fprint(w, `{"data":[]}`)
	default:
		t.Errorf("%s sent an unexpected tracker request", name)
		http.NotFound(w, r)
	}
	return path
}
