package acquisition_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestIndexerSolverReplayAndPersistedReuse(t *testing.T) {
	const apiKey = "synthetic-indexer-api-key"
	var protectedRequests, solves, replaySlots atomic.Int32
	indexer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protectedRequests.Add(1)
		if r.URL.Query().Get("apikey") != apiKey {
			t.Error("indexer did not receive its configured credentials")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		cookie, err := r.Cookie("cf_clearance")
		if err != nil || cookie.Value != "synthetic-clearance" || r.UserAgent() != "synthetic-solver-agent" {
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, "<html><title>Just a moment...</title></html>")
			return
		}
		fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q"/></searching><categories><category id="1" name="synthetic-clearance"/></categories></caps>`)
	}))
	defer indexer.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		solves.Add(1)
		var payload struct {
			Command string `json:"cmd"`
			URL     string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1" || r.Method != http.MethodPost || payload.Command != "request.get" || payload.URL != indexer.URL {
			t.Error("unexpected solver request or indexer credentials sent to solver")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","solution":{"url":%q,"userAgent":"synthetic-solver-agent",
			"cookies":[{"name":"cf_clearance","value":"synthetic-clearance","expires":%d}]}}`,
			indexer.URL+"/", time.Now().Add(time.Hour).Unix())
	}))
	defer server.Close()

	dir := t.TempDir()
	for range 2 {
		// Reopen the catalog and build a fresh client to prove reuse survives a restart.
		func() {
			db, err := store.Open(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			solver, err := httpx.NewSolver(httpx.SolverConfig{
				ID: "synthetic", URL: server.URL, MaxSessions: 2, Timeout: 2 * time.Second,
			}, nil, "direct", settings.ClearanceStore{DB: db.State.DB})
			if err != nil {
				t.Fatal(err)
			}
			client, err := acquisition.NewIndexerWithEgress(indexer.URL, apiKey, nil, solver, func(context.Context) error {
				replaySlots.Add(1)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			caps, err := client.Capabilities(t.Context())
			if err != nil || len(caps.Modes["movie"]) != 1 || len(caps.Categories) != 1 || caps.Categories[0].Name != "[redacted]" {
				t.Fatalf("capabilities after clearance: %v, %v", caps, err)
			}
		}()
	}
	if solves.Load() != 1 || protectedRequests.Load() != 3 || replaySlots.Load() != 1 {
		t.Fatalf("got %d solver calls, %d indexer requests and %d replay reservations, want 1, 3 and 1", solves.Load(), protectedRequests.Load(), replaySlots.Load())
	}
}
