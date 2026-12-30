package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc/ircfake"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/solver"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type trackerEgressRoute struct {
	kind, name string
	auth       bool
}

var trackerEgressRoutes = []trackerEgressRoute{
	{"http", "http", false},
	{"http", "http-auth", true},
	{"socks5", "socks5", false},
	{"socks5", "socks5-auth", true},
}

func testTrackerRouteChoice(t *testing.T, app *App, route trackerEgressRoute) {
	ctx := t.Context()
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, egressCaps)
	}))
	t.Cleanup(backend.Close)
	target := guardedEgressTarget(t, false, "tracker")
	targets := map[string]string{target: backend.Listener.Addr().String()}
	selected := newEgressTestProxy(t, route.kind, route.auth, targets)
	fallback := newEgressTestProxy(t, route.kind, route.auth, targets)
	fallbackID := createEgressTestProxy(t, app, route.kind, route.auth, fallback.url, true, []string{"trackers"})
	t.Cleanup(func() {
		checkEgressError(t, app.store.Catalog.EgressProxy.UpdateOneID(fallbackID).SetIsDefault(false).Exec(context.Background()))
	})
	selectedID := createEgressTestProxy(t, app, route.kind, route.auth, selected.url, false, nil)
	tc := trackerEgressCase{driver: "newznab"}
	explicit := createEgressIndexer(t, app, tc, "http://"+target, &selectedID, nil)
	_, _, err := app.TestIndexer(ctx, explicit.ID)
	checkEgressError(t, err)
	selected.expectTarget(t, target)
	if fallback.attempts.Load() != 0 {
		t.Fatal("default proxy overrode the indexer's proxy")
	}
	defaulted := createEgressIndexer(t, app, tc, "http://"+target, nil, nil)
	_, _, err = app.TestIndexer(ctx, defaulted.ID)
	checkEgressError(t, err)
	fallback.expectTarget(t, target)
	defaultAttempts := fallback.attempts.Load()
	checkEgressError(t, app.store.Catalog.EgressProxy.UpdateOneID(fallbackID).SetDefaultKinds([]string{"metadata"}).Exec(ctx))
	direct := createEgressIndexer(t, app, tc, backend.URL, nil, nil)
	_, _, err = app.TestIndexer(ctx, direct.ID)
	checkEgressError(t, err)
	if fallback.attempts.Load() != defaultAttempts || calls.Load() != 3 {
		t.Fatal("indexer did not connect directly with trackers deselected")
	}
}

func testTrackerProxyFailure(t *testing.T, app *App, route trackerEgressRoute, failure string) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	target := guardedEgressTarget(t, false, "tracker")
	proxy := newEgressTestProxy(t, route.kind, route.auth, map[string]string{target: ""})
	proxy.refuse.Store(true)
	if failure == "down" {
		_ = proxy.listener.Close()
	}
	id := createEgressTestProxy(t, app, route.kind, route.auth, proxy.url, false, nil)
	row := createEgressIndexer(t, app, trackerEgressCase{driver: "newznab"}, "http://"+target, &id, nil)
	_, err := app.managed.FetchIndexerPayload(t.Context(), row, row.BaseURL+"/get.nzb", false)
	requireEgressFailure(t, err)
	if failure == "refused" && proxy.attempts.Load() != 3 {
		t.Errorf("managed grab made %d proxy attempts, want three", proxy.attempts.Load())
	}
	if containsEgressPassword(logs.String()) {
		t.Error("proxy password leaked in debug logs")
	}
}

func testTrackerRedirectFailure(t *testing.T, app *App, route trackerEgressRoute) {
	target := guardedEgressTarget(t, false, "tracker")
	origin := "http://" + target
	var proxy *egressTestProxy
	var redirects atomic.Int32
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			redirects.Add(1)
			proxy.refuse.Store(true)
			w.Header().Set("Connection", "close")
			http.Redirect(w, r, origin+"/file.torrent", http.StatusFound)
			return
		}
		t.Error("request reached the tracker after the proxy started refusing connections")
		fmt.Fprint(w, egressTorrent)
	}))
	t.Cleanup(backend.Close)
	proxy = newEgressTestProxy(t, route.kind, route.auth, map[string]string{target: backend.Listener.Addr().String()})
	backend.Start()
	id := createEgressTestProxy(t, app, route.kind, route.auth, proxy.url, false, nil)
	tc := trackerEgressCase{driver: "cardigann-public"}
	row := createEgressIndexer(t, app, tc, origin, &id, nil)
	_, err := app.managed.FetchIndexerPayload(t.Context(), row, origin+"/redirect", true)
	requireEgressFailure(t, err)
	if redirects.Load() != 1 || proxy.attempts.Load() < 2 {
		t.Error("did not exercise the redirect with an initially working proxy")
	}
}

func testTrackerSolver(t *testing.T, app *App, tc trackerEgressCase, route trackerEgressRoute) {
	ctx := t.Context()
	target := guardedEgressTarget(t, route.kind == "socks5", "tracker")
	solverTarget := guardedEgressTarget(t, route.kind == "socks5", "solver")
	origin := "http://" + target
	var active atomic.Int32
	var solveCalls atomic.Int32
	torrent := tc.operation == "torrent"
	path, payload := "/get.nzb", egressNZB
	if torrent {
		path, payload = "/file.torrent", egressTorrent
	}
	// The Cardigann form sign-in is tested separately. The public
	// definition lets this case exercise the challenge on a GET.
	if tc.driver == "cardigann" {
		tc.driver = "cardigann-public"
	}
	// Each route has its own clearance. A cookie arriving on the wrong
	// route fails immediately, even if a subsequent solve could recover.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := fmt.Sprintf("route-%d", active.Load())
		if c, err := r.Cookie("cf_clearance"); err == nil {
			if c.Value != want || r.UserAgent() != "fixture-solved" {
				t.Error("tracker received clearance from a different route")
			}
			fmt.Fprint(w, payload)
			return
		}
		w.Header().Set("Server", "cloudflare")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<title>Just a moment</title>")
	}))
	t.Cleanup(backend.Close)
	var proxies [2]*egressTestProxy
	solverBackend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := active.Load()
		solveCalls.Add(1)
		var in struct {
			Command string `json:"cmd"`
			URL     string
			Proxy   struct{ URL, Username, Password string }
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1" ||
			in.Command != "request.get" || in.URL != origin || in.Proxy.URL != proxies[index].url {
			t.Error("solver request did not carry the tracker origin and selected proxy")
		}
		wantUser, wantPassword := "", ""
		if route.auth {
			wantUser, wantPassword = egressUser, egressPassword
		}
		if in.Proxy.Username != wantUser || in.Proxy.Password != wantPassword {
			t.Error("solver received the wrong proxy authentication")
		}
		fmt.Fprintf(w, `{"status":"ok","solution":{"url":%q,"userAgent":"fixture-solved","cookies":[{"name":"cf_clearance","value":"route-%d"}]}}`, origin, index)
	}))
	t.Cleanup(solverBackend.Close)
	solverID := uuid.NewString()
	s, err := app.store.Catalog.Solver.Create().SetID(solverID).SetName(solverID).SetKind(solver.KindFlaresolverr).
		SetURL("http://" + solverTarget).SetMaxSessions(2).SetTimeoutSeconds(3).Save(ctx)
	checkEgressError(t, err)
	targets := map[string]string{target: backend.Listener.Addr().String(), solverTarget: solverBackend.Listener.Addr().String()}
	var ids [2]string
	for i := range proxies {
		proxies[i] = newEgressTestProxy(t, route.kind, route.auth, targets)
		ids[i] = createEgressTestProxy(t, app, route.kind, route.auth, proxies[i].url, false, nil)
	}
	solverBackend.Start()
	row := createEgressIndexer(t, app, tc, origin, &ids[0], &s.ID)
	for _, index := range []int{0, 0, 1, 0} {
		active.Store(int32(index))
		checkEgressError(t, app.store.Catalog.Indexer.UpdateOneID(row.ID).SetProxyID(ids[index]).Exec(ctx))
		current, err := managed.ReadIndexer(ctx, app.store.Catalog, row.ID)
		checkEgressError(t, err)
		data, err := app.managed.FetchIndexerPayload(ctx, current, origin+path, torrent)
		checkEgressError(t, err)
		if string(data) != payload {
			t.Error("solver replay did not return the fixture payload")
		}
	}
	if solveCalls.Load() != 2 {
		t.Errorf("solve count = %d, want one per route", solveCalls.Load())
	}
	for _, proxy := range proxies {
		proxy.expectTarget(t, target)
		proxy.expectTarget(t, solverTarget)
	}
}

func testIRCEgress(t *testing.T, route trackerEgressRoute) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	fake, err := ircfake.Start(ircfake.Options{})
	checkEgressError(t, err)
	t.Cleanup(fake.Close)
	host, port := fake.Addr()
	target := guardedEgressTarget(t, route.kind == "socks5", "irc")
	server, rawPort, err := net.SplitHostPort(target)
	checkEgressError(t, err)
	targetPort, err := strconv.Atoi(rawPort)
	checkEgressError(t, err)
	proxy := newEgressTestProxy(t, route.kind, route.auth, map[string]string{target: net.JoinHostPort(host, strconv.Itoa(port))})
	proxyID := createEgressTestProxy(t, app, route.kind, route.auth, proxy.url, false, nil)
	row := createIRCIndexer(t, app)
	def, _, err := managed.IRCDefinitionByID(ctx, app.store.Catalog, "torrentleech")
	checkEgressError(t, err)
	channel := def.IRC.Channels[0].Name
	useTLS := false
	network, _, err := app.CreateIrcNetwork(ctx, gen.IrcNetworkCreate{Name: "Egress fixture", Server: server, Port: &targetPort,
		Tls: &useTLS, Nick: "bonnybot", Channels: &[]gen.IrcChannelInput{{Name: channel, IndexerId: row.Id}}})
	checkEgressError(t, err)
	checkEgressError(t, app.store.Catalog.IrcNetwork.UpdateOneID(network.Id.String()).SetProxyID(proxyID).Exec(ctx))
	app.managed.StartIRC(ctx)
	t.Cleanup(app.managed.StopIRC)
	if !fake.WaitJoined(channel, 3*time.Second) {
		t.Fatal("IRC did not register and join through the selected proxy")
	}
	proxy.expectTarget(t, target)
}

func testTrackerProxyEnvironment(t *testing.T, route trackerEgressRoute) {
	// net/http caches process proxy environment on first use. The child
	// gives each setting a fresh process, irrespective of test order.
	const child = "BONNYREAD_TEST_TRACKER_PROXY_ENV"
	const envTracker = "environment-tracker.bonnyread.invalid"
	if mode := os.Getenv(child); mode != "" {
		wantProxy := mode == "http_proxy"
		request, err := http.NewRequest(http.MethodGet, "http://tracker.bonnyread.invalid", nil)
		checkEgressError(t, err)
		proxy, err := http.ProxyFromEnvironment(request)
		checkEgressError(t, err)
		if (proxy != nil) != wantProxy {
			t.Fatal("fixture did not activate the intended environment proxy setting")
		}
		app := openIndexerTestApp(t)
		tc := trackerEgressCase{
			name: "torznab", driver: "torznab", operation: "capabilities", paths: []string{"/api:caps"},
		}
		t.Run("explicit", func(t *testing.T) {
			testTrackerEgressCase(t, app, tc, route, true, false)
		})
		if wantProxy {
			t.Run("unassigned", func(t *testing.T) {
				row := createEgressIndexer(t, app, tc, "http://"+envTracker, nil, nil)
				_, _, err := app.TestIndexer(t.Context(), row.ID)
				checkEgressError(t, err)
			})
		}
		t.Run("default", func(t *testing.T) {
			testTrackerEgressCase(t, app, tc, route, true, true)
		})
		return
	}
	for _, mode := range []string{"http_proxy", "no_proxy"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			noProxy := ""
			if mode == "no_proxy" {
				noProxy = "tracker.bonnyread.invalid"
			}
			var envCalls atomic.Int32
			envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Host != envTracker || r.URL.Path != "/api" || r.URL.Query().Get("t") != "caps" {
					t.Error("HTTP_PROXY overrode the selected proxy")
					http.Error(w, "unexpected environment proxy request", http.StatusBadGateway)
					return
				}
				envCalls.Add(1)
				fmt.Fprint(w, egressCaps)
			}))
			t.Cleanup(envProxy.Close)
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run", "^"+t.Name()[:strings.LastIndex(t.Name(), "/")]+"$")
			cmd.Env = append(os.Environ(), child+"="+mode, "HTTP_PROXY="+envProxy.URL, "NO_PROXY="+noProxy,
				"http_proxy=", "no_proxy=", "REQUEST_METHOD=")
			out, err := cmd.CombinedOutput()
			if containsEgressPassword(string(out)) {
				t.Fatal("proxy password leaked in child test output")
			}
			if err != nil {
				t.Fatalf("isolated environment test failed: %v\n%s", err, out)
			}
			wantCalls := int32(0)
			if mode == "http_proxy" {
				wantCalls = 1
			}
			if calls := envCalls.Load(); calls != wantCalls {
				t.Errorf("environment proxy handled %d requests, want %d", calls, wantCalls)
			}
		})
	}
}

func containsEgressPassword(value string) bool {
	encodedBasic := base64.StdEncoding.EncodeToString([]byte(egressUser + ":" + egressPassword))
	return strings.Contains(value, egressPassword) || strings.Contains(value, url.QueryEscape(egressPassword)) ||
		strings.Contains(value, encodedBasic)
}

func requireEgressFailure(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("request succeeded while the proxy was unavailable")
	}
	if containsEgressPassword(err.Error()) {
		t.Fatal("proxy password leaked in request error")
	}
}

func testTrackerMagnet(t *testing.T, route trackerEgressRoute) {
	f := newTVWorkerServices(newTVImportFixture(t, store.DatabaseConfig{}))
	ctx := f.Context()
	target := guardedEgressTarget(t, false, "tracker")
	proxy := newEgressTestProxy(t, route.kind, route.auth, map[string]string{target: ""})
	proxy.refuse.Store(true)
	proxyID := createEgressTestProxy(t, f.app, route.kind, route.auth, proxy.url, false, nil)
	f.must(f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetBaseURL("http://" + target).SetProxyID(proxyID).Exec(ctx))
	fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(fake.Close)
	configureFakeTorrent(t, f.app, fake)

	magnet := "magnet:?xt=urn:btih:" + qbtest.Hash + "&tr=" + url.QueryEscape("http://"+target+"/announce")
	release := model.Release{Protocol: model.ProtocolTorrent, ID: managed.ManagedResultID(f.indexerID, strings.Repeat("b", 64)),
		Title: tvImportRelease, NZBURL: magnet}
	var claim tvcatalog.TVTorrentClaim
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		claim, err = f.app.tvSearch().TorrentClaim(ctx, tx.Catalog, release)
		if err != nil {
			return err
		}
		f.row, _, err = tvcatalog.ClaimTVTorrentGrab(ctx, tx, f.slot.ID, release, claim)
		return err
	}))
	f.must(f.work(f.startTorrent(workflow.TVSubmitAction, claim.Target)))
	if added := fake.LastAdd(); added.URL != magnet || added.File != "" {
		t.Error("torrent client did not receive the original magnet")
	}
	if proxy.attempts.Load() != 0 {
		t.Error("magnet submission opened a tracker proxy connection")
	}
}
