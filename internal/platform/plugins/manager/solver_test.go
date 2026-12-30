package manager

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/plugintest"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
)

// The solver path of http_do detects the challenge, solves through the
// configured solver, stores the shared clearance and replays (PLT-123).
func TestHTTPSolverPath(t *testing.T) {
	f := newFixture(t)
	var solves atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("cf_clearance"); err != nil || c.Value != "cleared" || r.UserAgent() != "SolverUA" {
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<html><title>Just a moment...</title></html>")
			return
		}
		_, _ = io.WriteString(w, "protected content")
	}))
	defer upstream.Close()
	solverServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Cmd, URL string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		solves.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "solution": map[string]any{
			"url": in.URL, "userAgent": "SolverUA",
			"cookies": []map[string]any{{"name": "cf_clearance", "value": "cleared"}},
		}})
	}))
	defer solverServer.Close()
	solver, err := httpx.NewSolver(httpx.SolverConfig{ID: "s1", URL: solverServer.URL, MaxSessions: 1, Timeout: 10 * time.Second},
		nil, "", settings.ClearanceStore{DB: f.store.State.DB, Node: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	f.manager.Services.Outbound = func(_ context.Context, _ bundle.Kind, cfg ConfigRef) (*httpx.Proxy, *httpx.Solver, string, error) {
		if cfg.SolverID == nil {
			return nil, nil, "direct", nil
		}
		return nil, solver, "direct", nil
	}

	manifest := plugintest.Manifest("example.guest", "1.0.0", map[string]string{
		"hosts": `["127.0.0.1"]`, "capabilities": `{"http":{"private_networks":true},"cloudflare":true}`,
	})
	res, err := f.registry.Install(t.Context(), registry.InstallRequest{Name: "g.bnyplug", Data: plugintest.Package(t, manifest, hostGuest(t), nil), AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.registry.Approve(t.Context(), res.Plugin.ID, "admin", nil); err != nil {
		t.Fatal(err)
	}
	solverID := "s1"
	withSolver := cfg
	withSolver.SolverID = &solverID
	request, _ := json.Marshal(map[string]any{"op": "http", "url": upstream.URL, "solver": true})
	for i := range 2 {
		out, err := f.manager.Call(t.Context(), "example.guest", withSolver, "bonny_host", request)
		if err != nil || !strings.Contains(string(out), "protected content") {
			t.Fatalf("solver request %d: %s %v", i, out, err)
		}
	}
	if solves.Load() != 1 {
		t.Fatalf("solver called %d times; the clearance should be reused", solves.Load())
	}
	// Without a configured solver the path is unavailable, not bypassed.
	other := cfg
	other.OwnerID = "9"
	if _, err := f.manager.Call(t.Context(), "example.guest", other, "bonny_host", request); err == nil || !strings.Contains(err.Error(), "not configured: cloudflare solver") {
		t.Fatalf("solver path without a solver: %v", err)
	}
}
