package settings_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/solver"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestDefaultProxyRequestKinds(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		testDefaultProxyRequestKinds(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		testDefaultProxyRequestKinds(t, db)
	})
}

func testDefaultProxyRequestKinds(t *testing.T, db *store.Store) {
	t.Helper()
	ctx := t.Context()
	var directCalls, proxiedCalls, failures atomic.Int32
	endpoint := func(calls *atomic.Int32, code int) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(code)
		}))
		t.Cleanup(server.Close)
		return server
	}
	direct, proxied := endpoint(&directCalls, http.StatusNoContent), endpoint(&proxiedCalls, http.StatusNoContent)
	failed := endpoint(&failures, http.StatusBadGateway)
	proxyURL := testproxy.New(t, "http", strings.TrimPrefix(direct.URL, "http://"), strings.TrimPrefix(proxied.URL, "http://"))
	const proxyID = "route-test"
	if err := db.Catalog.EgressProxy.Create().SetID(proxyID).SetName("Route test").
		SetKind(egressproxy.KindHTTP).SetURL(proxyURL).SetIsDefault(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	kinds := []struct {
		name string
		kind settings.RequestKind
	}{
		{"trackers", settings.Trackers()},
		{"download_clients", settings.DownloadClients()},
		{"metadata", settings.Metadata()},
		{"sign_in", settings.SignIn()},
		{"notifications", settings.Notifications()},
		{"feeds", settings.Feeds()},
	}
	policy := httpx.Policy{Class: httpx.AdminConfigured, DisableRetries: true}
	call := func(t *testing.T, client *httpx.EgressClient, wantProxy bool) {
		t.Helper()
		directBefore, proxiedBefore := directCalls.Load(), proxiedCalls.Load()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, direct.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		directDelta, proxyDelta := directCalls.Load()-directBefore, proxiedCalls.Load()-proxiedBefore
		if wantProxy && (directDelta != 0 || proxyDelta != 1) || !wantProxy && (directDelta != 1 || proxyDelta != 0) {
			t.Fatalf("proxy wanted=%t, got %d direct and %d proxied requests", wantProxy, directDelta, proxyDelta)
		}
	}
	updateKinds := func(t *testing.T, selected []string) {
		t.Helper()
		err := db.Transact(ctx, func(tx *store.Tx) error {
			row, err := tx.Catalog.EgressProxy.Get(ctx, proxyID)
			if err != nil {
				return err
			}
			row.DefaultKinds = selected
			_, err = settings.UpdateProxy(ctx, tx, row)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	clients := make([]*httpx.EgressClient, len(kinds))
	for i, kind := range kinds {
		client, err := httpx.NewWithEgress(policy, settings.DefaultProxy(db.Catalog, kind.kind))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.CloseIdleConnections)
		clients[i] = client
		call(t, client, kind.kind == settings.Trackers())
	}
	for i, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			updateKinds(t, []string{kind.name})
			for j, client := range clients {
				call(t, client, i == j)
			}
		})
	}
	updateKinds(t, []string{})
	for i, kind := range kinds {
		call(t, clients[i], false)
		proxy, _, _, err := settings.New(db, "node").Resolve(ctx, kind.kind, new(proxyID), nil)
		if err != nil || proxy == nil || proxy.URL != proxyURL {
			t.Fatalf("explicit proxy did not apply to %s: %v", kind.name, err)
		}
	}
	if err := db.Catalog.EgressProxy.UpdateOneID(proxyID).SetURL(failed.URL).
		SetDefaultKinds([]string{"trackers"}).AddVersion(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, direct.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	directBefore := directCalls.Load()
	res, err := clients[0].Do(req)
	if res != nil {
		_ = res.Body.Close()
	}
	if err == nil || failures.Load() != 1 || directCalls.Load() != directBefore {
		t.Fatalf("a failed proxy must fail the request without a direct attempt: %v", err)
	}
}

func TestSolverClearancesFollowTrackerEgress(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var directSolves, proxySolves atomic.Int32
	newOrigin := func(cookie string, calls *atomic.Int32, proxied bool) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1":
				origin := "http://" + r.Host
				var input struct {
					URL   string
					Proxy *struct{ URL string }
				}
				err := json.NewDecoder(r.Body).Decode(&input)
				if err != nil || input.URL != origin || (input.Proxy != nil) != proxied {
					t.Error("solver received a mismatched origin or proxy")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				calls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "ok",
					"solution": map[string]any{
						"url": origin, "userAgent": "Fixture",
						"cookies": []map[string]string{{"name": "cf_clearance", "value": cookie}},
					},
				})
			case "/tracker":
				clearance, err := r.Cookie("cf_clearance")
				if err != nil || clearance.Value != cookie {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}
	direct := newOrigin("direct", &directSolves, false)
	origin := direct.URL
	proxied := newOrigin("proxied", &proxySolves, true)
	proxyURL := testproxy.New(t, "http", strings.TrimPrefix(direct.URL, "http://"), strings.TrimPrefix(proxied.URL, "http://"))
	if err := db.Catalog.EgressProxy.Create().SetID("proxy").SetName("Solver proxy").
		SetKind(egressproxy.KindHTTP).SetURL(proxyURL).SetIsDefault(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	const solverID = "solver"
	if err := db.Catalog.Solver.Create().SetID(solverID).SetName("Fixture solver").
		SetKind(solver.KindFlaresolverr).SetURL(origin).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	service := settings.New(db, "node")
	for _, route := range []struct {
		kinds []string
		value string
	}{
		{[]string{"trackers"}, "proxied"},
		{[]string{}, "direct"},
		{[]string{}, "direct"},
		{[]string{"trackers"}, "proxied"},
	} {
		if err := db.Catalog.EgressProxy.UpdateOneID("proxy").SetDefaultKinds(route.kinds).AddVersion(1).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		proxy, solver, _, err := service.Resolve(ctx, settings.Trackers(), nil, new(solverID))
		if err != nil {
			t.Fatal(err)
		}
		client, err := httpx.New(httpx.Policy{Class: httpx.AdminConfigured, Proxy: proxy})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/tracker", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, clearance, err := solver.Do(client, req, func(res *http.Response) bool {
			return res.StatusCode == http.StatusForbidden
		}, nil)
		if res != nil {
			_ = res.Body.Close()
		}
		client.CloseIdleConnections()
		solver.CloseIdleConnections()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusNoContent || clearance != route.value {
			t.Fatalf("unexpected clearance on the %s route: HTTP %d", route.value, res.StatusCode)
		}
	}
	if directSolves.Load() != 1 || proxySolves.Load() != 2 {
		t.Fatalf("expected one direct solve and a separate solve for each proxy revision, got %d and %d", directSolves.Load(), proxySolves.Load())
	}
}
