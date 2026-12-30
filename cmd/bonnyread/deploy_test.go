package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestDeployConfig(t *testing.T) {
	t.Setenv("BONNYREAD_MIGRATE", "off")
	database, err := adminDatabaseConfig()
	if err != nil || !database.MigrationsOff() {
		t.Fatalf("BONNYREAD_MIGRATE=off: %v", err)
	}
	t.Setenv("BONNYREAD_MIGRATE", "sometimes")
	if _, err := adminDatabaseConfig(); err == nil {
		t.Fatal("accepted BONNYREAD_MIGRATE=sometimes")
	}
	t.Setenv("BONNYREAD_MIGRATE", "auto")
	t.Setenv("BONNYREAD_DB_LISTEN_DSN", "postgres://listener@127.0.0.1/x")
	if _, err := adminDatabaseConfig(); err == nil {
		t.Fatal("accepted BONNYREAD_DB_LISTEN_DSN with SQLite")
	}
	t.Setenv("BONNYREAD_DB_DSN", "postgres://db@127.0.0.1/x")
	file := filepath.Join(t.TempDir(), "listen")
	t.Setenv("BONNYREAD_DB_LISTEN_DSN_FILE", file)
	if _, err := adminDatabaseConfig(); err == nil {
		t.Fatal("accepted both BONNYREAD_DB_LISTEN_DSN and BONNYREAD_DB_LISTEN_DSN_FILE")
	}
	t.Setenv("BONNYREAD_PPROF", "maybe")
	if _, err := readBootstrap("BONNYREAD_PPROF", os.LookupEnv); err == nil {
		t.Fatal("accepted BONNYREAD_PPROF=maybe")
	}
}

type deniedBackend struct{ httpapi.Backend }

func (deniedBackend) Authenticate(context.Context, access.CredentialKind, string) (access.Principal, error) {
	return access.Principal{}, nil
}

func TestAdminHandler(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Api", r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	get := func(handler http.Handler, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer brk_unknown")
		handler.ServeHTTP(w, r)
		return w
	}
	off := adminHandler(api, deniedBackend{}, false)
	for _, path := range []string{"/metrics", "/metrics/cluster", "/livez", "/readyz"} {
		if w := get(off, path); w.Code != http.StatusTeapot || w.Header().Get("X-Api") != path {
			t.Fatalf("%s was not served by the API: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/", "/api/v1/meta", "/debug/pprof/"} {
		if w := get(off, path); w.Code != http.StatusNotFound {
			t.Fatalf("admin listener served %s: %d", path, w.Code)
		}
	}
	on := adminHandler(api, deniedBackend{}, true)
	if w := get(on, "/debug/pprof/"); w.Code != http.StatusUnauthorized {
		t.Fatalf("pprof without a system:manage credential: %d", w.Code)
	}
}

// A BONNYREAD_MIGRATE=off node is live and not ready until another process migrates.
func TestWaitForSchemaSQLite(t *testing.T) {
	previous := schemaPoll
	schemaPoll = 50 * time.Millisecond
	t.Cleanup(func() { schemaPoll = previous })
	state := t.TempDir()
	listen := freeLoopbackAddress(t)
	database := store.DatabaseConfig{}.WithoutMigrations()
	done := make(chan error, 1)
	go func() { done <- waitForSchema(t.Context(), database, state, listen) }()

	status := func(path string) int {
		for range 100 {
			response, err := http.Get("http://" + listen + path)
			if err == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				response.Body.Close()
				return response.StatusCode
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("probe server never answered %s", path)
		return 0
	}
	if got := status("/livez"); got != http.StatusNoContent {
		t.Fatalf("/livez = %d", got)
	}
	if got := status("/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz = %d", got)
	}
	// The poller briefly takes the writer lock too.
	var migrated *store.Store
	var err error
	for range 100 {
		if migrated, err = store.Open(t.Context(), state); !errors.Is(err, storage.ErrWriterActive) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("waitForSchema did not return after migration")
	}
	// The temporary probe server released the address for the core.
	if _, err := http.Get("http://" + listen + "/livez"); err == nil {
		t.Fatal("the probe server still answers")
	}
}
