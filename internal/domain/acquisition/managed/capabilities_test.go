package managed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

func testIndexer(t *testing.T, driver indexer.Driver, limits acquisition.Limits, handler http.HandlerFunc) (*Service, *ent.Indexer, *time.Time) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	service := New(db, func() time.Time { return now }, nil, nil,
		func(context.Context, settings.RequestKind, *string, *string) (*httpx.Proxy, *httpx.Solver, string, error) {
			return nil, nil, "", nil
		}, nil)
	row, err := db.Catalog.Indexer.Create().SetID("synthetic").SetName("Synthetic").
		SetBaseURL(server.URL).SetDriver(driver).SetLimits(limits).SetMovieCategories([]int{2000}).
		SetTags([]string{}).SetSearchParameters(map[string][]string{}).Save(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.IndexerState.Create().SetIndexerID(row.ID).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	return service, row, &now
}

func TestZnabCapsCache(t *testing.T) {
	for _, driver := range []indexer.Driver{indexer.DriverNewznab, indexer.DriverTorznab} {
		t.Run(string(driver), func(t *testing.T) {
			var calls atomic.Int32
			app, row, now := testIndexer(t, driver, acquisition.Limits{}, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("t") != "caps" {
					t.Error("expected caps discovery")
				}
				fmt.Fprintf(w, `<caps><limits max="%d"/><searching><search available="yes"/><movie-search available="no" supportedParams="q"/><tv-search available="yes" supportedParams=""/></searching></caps>`, calls.Add(1))
			})
			read := func(force bool, want int) {
				t.Helper()
				caps, err := app.IndexerCaps(t.Context(), row, "interactive", force)
				if err != nil || caps.MaxPage != want || int(calls.Load()) != want {
					t.Fatalf("caps = %+v, calls = %d, error = %v; want page size and calls %d", caps, calls.Load(), err, want)
				}
				if params := caps.Modes["search"]; len(params) != 1 || params[0] != "q" {
					t.Fatalf("legacy search params = %v", params)
				}
				if _, ok := caps.Modes["movie"]; ok || len(caps.Modes["tv"]) != 0 {
					t.Fatalf("unexpected parameters: %v", caps.Modes)
				}
			}
			read(false, 1)
			*now = now.Add(24*time.Hour - time.Second)
			read(false, 1)
			*now = now.Add(time.Second)
			read(false, 2)
			read(true, 3)
			read(false, 3)
		})
	}
}

func TestZnabPaging(t *testing.T) {
	for _, driver := range []indexer.Driver{indexer.DriverNewznab, indexer.DriverTorznab} {
		for _, scenario := range []struct {
			name      string
			budget    int
			wantPages int
			wantRows  int
			repeat    bool
		}{
			{name: "duplicate", wantPages: 2, wantRows: 1, repeat: true},
			{name: "page ceiling", wantPages: maxIndexerPages, wantRows: maxIndexerPages},
			{name: "query budget", budget: 2, wantPages: 2, wantRows: 2},
		} {
			t.Run(string(driver)+"/"+scenario.name, func(t *testing.T) {
				var calls atomic.Int32
				app, row, _ := testIndexer(t, driver, acquisition.Limits{QueryLimit: scenario.budget, QueryWindow: "day"}, func(w http.ResponseWriter, r *http.Request) {
					offset := calls.Add(1) - 1
					params := r.URL.Query()
					if params.Get("offset") != strconv.Itoa(int(offset)) || params.Get("limit") != "1" ||
						params.Get("q") != "wanted" || params.Has("year") || params.Has("imdbid") || params.Get("cat") != "2040" {
						t.Error("unexpected pagination or search parameters")
					}
					if scenario.repeat {
						offset = 0
					}
					fmt.Fprintf(w, `<rss><channel><response total="999"/><item><guid>%d</guid><title>Release</title><attr name="category" value="2040"/></item></channel></rss>`, offset)
				})
				client, err := app.OutboundIndexer(t.Context(), row, "interactive")
				if err != nil {
					t.Fatal(err)
				}
				defer client.CloseIdleConnections()
				row.SearchParameters = map[string][]string{"movie": {"q"}}
				caps := acquisition.Caps{MaxPage: 1, Modes: map[string][]string{"movie": {"imdbid"}}}
				query := url.Values{"t": {"movie"}, "q": {"wanted"}, "year": {"2025"}, "imdbid": {"42"}, "cat": {"2040"}}
				got, exhausted, err := app.IndexerPages(t.Context(), row, client, "interactive", caps, query, []int{2040}, nil)
				var budget *acquisition.ErrBudget
				if (scenario.budget > 0 && !errors.As(err, &budget)) || (scenario.budget == 0 && err != nil) {
					t.Fatalf("paging error = %v", err)
				}
				if exhausted || len(got) != scenario.wantRows || int(calls.Load()) != scenario.wantPages {
					t.Fatalf("exhausted = %t, rows = %d, requests = %d", exhausted, len(got), calls.Load())
				}
			})
		}
	}
}
