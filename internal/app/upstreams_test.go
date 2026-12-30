package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

// A fresh install has only a state directory (11-api F1, F2): it must start,
// serve setup, and report the missing pieces through health.
func TestFreshInstallStartsWithoutUpstreams(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	core := openTestApp(t, Config{StateDir: state})

	if _, err := os.Stat(filepath.Join(state, "downloads")); err != nil {
		t.Fatalf("default download directory: %v", err)
	}
	if err := core.downloader.Verify(t.Context(), core.downloadDir); !errors.Is(err, errDownloaderNotConfigured) {
		t.Fatalf("downloader without configuration: %v", err)
	}
	if _, err := core.managed.LegacyIndexer().Search(t.Context(), acquisition.Movie{ID: "tt0000001"}); !errors.Is(err, acquisition.ErrNotConfigured) {
		t.Fatalf("indexer without configuration: %v", err)
	}

	handler, err := httpapi.New(core, "https://bonnyread.example")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil))
	var meta gen.Meta
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil || w.Code != http.StatusOK || meta.SetupComplete {
		t.Fatalf("meta %d %s (%v)", w.Code, w.Body, err)
	}

	if err := core.observability.health.RunCheck(t.Context(), "upstreams"); err != nil {
		t.Fatal(err)
	}
	rows, err := core.store.Catalog.HealthIssue.Query().Where(healthissue.CheckID("upstreams")).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, row := range rows {
		codes[row.Code] = true
	}
	for _, code := range []string{"indexer_not_configured", "download_client_not_configured", "library_not_configured"} {
		if !codes[code] {
			t.Errorf("health lacks %s: %v", code, codes)
		}
	}
}

func TestUpstreamNeedsURLAndKey(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if _, err := Open(t.Context(), Config{StateDir: state, IndexerOrigin: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("an indexer URL without a key opened")
	}
}
