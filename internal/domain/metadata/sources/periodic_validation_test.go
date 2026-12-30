package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPeriodicMetadataValidation(t *testing.T) {
	run := func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		db, err := store.OpenConfigured(ctx, t.TempDir(), database, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		at := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
		now := func() time.Time { return at }
		var tmdbTests, tvdbTests, fetches atomic.Int32
		var invalid atomic.Bool
		invalid.Store(true)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/3/authentication":
				tmdbTests.Add(1)
				if invalid.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"success":true}`)
			case "/v4/login":
				tvdbTests.Add(1)
				fmt.Fprint(w, `{"data":{"token":"fixture-token"}}`)
			case "/3/movie/1":
				fetches.Add(1)
				if invalid.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"id":1,"title":"Fixture"}`)
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		resolver := credentials.NewResolverWithProjectKeys(db.Catalog, func(projectkeys.Source) (string, bool) { return "", false })
		for _, source := range projectkeys.Sources {
			if err := credentials.SetUser(ctx, db.Catalog, source, credentials.KindAPIKey, "test-key"); err != nil {
				t.Fatal(err)
			}
		}
		limiter := ratelimit.New(db.State.DB)
		s, err := New(ctx, resolver, nil, func() *ratelimit.Limiter { return limiter }, now,
			Origins{TMDb: server.URL, TVDB: server.URL}, func() *store.Store { return db })
		if err != nil {
			t.Fatal(err)
		}
		defer s.CloseIdleConnections()
		check := SourceCheck{Resolver: func() *credentials.Resolver { return resolver }, Sources: s, Now: now}
		plan := func() {
			t.Helper()
			if err := s.ValidateDue(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		expectHealth := func(want int) {
			t.Helper()
			issues, err := check.Run(ctx)
			if err != nil || len(issues) != want {
				t.Fatalf("source issues = %+v, %v; want %d", issues, err, want)
			}
			if want != 0 && (issues[0].Code != CodeSourceDegraded || issues[0].Subject != string(tmdb.SourceID)) {
				t.Fatalf("unexpected source issue: %+v", issues[0])
			}
		}
		fetch := func() error {
			_, err := s.TMDb().Fetch(metadata.WithLane(ctx, metadata.LaneRefresh),
				metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Movie, ID: "1"}, metadata.FetchOpts{})
			return err
		}
		plan()
		expectHealth(1)
		if ready, err := s.BackgroundReady(ctx, tvdb.SourceID); err != nil || !ready {
			t.Fatalf("TVDB ready = %v, %v", ready, err)
		}
		for range 3 {
			at = at.Add(time.Minute)
			plan()
			if err := fetch(); !isAuthError(err) {
				t.Fatalf("background fetch = %v", err)
			}
		}
		if tmdbTests.Load() != 1 || tvdbTests.Load() != 1 || fetches.Load() != 0 {
			t.Fatalf("repeated requests: TMDb tests=%d TVDB tests=%d fetches=%d", tmdbTests.Load(), tvdbTests.Load(), fetches.Load())
		}
		invalid.Store(false)
		if err := credentials.SetUser(ctx, db.Catalog, projectkeys.TMDb, credentials.KindAPIKey, "replacement-key"); err != nil {
			t.Fatal(err)
		}
		plan()
		expectHealth(0)
		if err := fetch(); err != nil {
			t.Fatal(err)
		}
		// A rejection between periodic tests also suspends subsequent work.
		invalid.Store(true)
		if err := fetch(); !isAuthError(err) {
			t.Fatalf("rejected key fetch: %v", err)
		}
		expectHealth(1)
		if err := fetch(); !isAuthError(err) || fetches.Load() != 2 {
			t.Fatalf("background made another request: %v, fetches=%d", err, fetches.Load())
		}
		invalid.Store(false)
		at = at.Add(25 * time.Hour)
		plan()
		expectHealth(0)
		if tmdbTests.Load() != 3 || tvdbTests.Load() != 2 {
			t.Fatalf("keys weren't revalidated: TMDb=%d TVDB=%d", tmdbTests.Load(), tvdbTests.Load())
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { run(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}
