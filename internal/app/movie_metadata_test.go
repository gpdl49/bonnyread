package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func TestMonitorTMDbMovie(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-movie-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/3/movie/42":
			fmt.Fprint(w, `{"id":42,"title":"Quiet Harbor","release_date":"2024-04-10","runtime":97,"external_ids":{"imdb_id":"tt0000042"}}`)
		case "/3/movie/43":
			fmt.Fprint(w, `{"id":43,"title":"Mountain Road","release_date":"2025-01-02"}`)
		case "/3/movie/44":
			fmt.Fprint(w, `{"id":44,"title":"Undated Movie"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	h := openIdentityApp(t, func(config *Config) { config.TMDbOrigin = provider.URL })
	owner := cookieCredential(h.login())
	monitor := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return h.send("POST", "/api/v1/items", fmt.Sprintf(`{"metadataId":%q}`, id), owner)
	}

	h.expect(monitor("tmdb:42"), 503, "provider_unavailable")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"synthetic-movie-token"}`, owner), 200, "")
	h.expect(monitor("tmdb:042"), 422, "validation_failed")
	h.expect(monitor("tmdb:99"), 404, "not_found")
	h.expect(monitor("tmdb:44"), 422, "validation_failed")
	first := monitor("tmdb:42")
	h.expect(first, 201, "")
	item := decode[gen.Item](t, first)
	if item.MetadataId == nil || *item.MetadataId != "tmdb:42" || item.Title != "Quiet Harbor" || item.Year != 2024 || !item.Monitored {
		t.Fatalf("unexpected monitored item: %+v", item)
	}
	itemID, err := strconv.ParseInt(item.Id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	stored := testMovie(t, h.core.store.Catalog, itemID)
	if stored.MetadataID != "tmdb:42" {
		t.Fatalf("unexpected metadata id: %+v", stored)
	}
	if stored.RuntimeMinutes == nil || *stored.RuntimeMinutes != 97 || fmt.Sprint(moviework.Criteria(stored).ExternalIDs) != "[tmdb:42 imdb:tt0000042]" {
		t.Fatalf("unexpected catalog metadata: %+v", stored)
	}
	repeated := monitor("tmdb:42")
	h.expect(repeated, 201, "")
	if replay := decode[gen.Item](t, repeated); replay.Id != item.Id {
		t.Fatalf("same metadata ID created a new item: %+v", replay)
	}
	// Another movie is added beside it.
	h.expect(monitor("tmdb:43"), 201, "")
}
