package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

func TestTVCatalogAccessAndPagination(t *testing.T) {
	f := openScopeFixture(t)
	const catalog = "/api/v1/tv/series"
	const lookup = "/api/v1/metadata/tv/search?q=Quiet+Harbor"
	for i, name := range []string{"Quiet Harbor", "Mountain Signal"} {
		_, err := f.core.store.CreateTVSeries(t.Context(), store.TVSeriesInput{TVDBID: int64(101 + i), Title: name})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, tvViewer := f.scopedUser("tv-viewer", `{"role":"viewer","kinds":["tv"]}`)
	first := f.call(http.MethodGet, catalog+"?limit=1", "", tvViewer)
	f.expect(first, http.StatusOK, "")
	page := decode[gen.TVSeriesList](t, first)
	cursor, err := page.NextCursor.Get()
	if err != nil || len(page.Items) != 1 || page.Items[0].MetadataId != "tvdb:101" {
		t.Fatalf("unexpected first TV page: %+v, cursor error: %v", page, err)
	}
	last := f.call(http.MethodGet, catalog+"?limit=1&cursor="+url.QueryEscape(cursor), "", tvViewer)
	f.expect(last, http.StatusOK, "")
	page = decode[gen.TVSeriesList](t, last)
	if !page.NextCursor.IsNull() || len(page.Items) != 1 || page.Items[0].MetadataId != "tvdb:102" {
		t.Fatalf("unexpected last TV page: %+v", page)
	}
	f.expect(f.call(http.MethodGet, catalog+"?cursor=wrong", "", tvViewer), http.StatusBadRequest, "cursor_mismatch")
	f.expect(f.call(http.MethodPost, catalog, `{"metadataId":"tvdb:101"}`, tvViewer), http.StatusForbidden, "forbidden")

	_, movieAdmin := f.scopedUser("movie-admin", `{"role":"admin","kinds":["movie"]}`)
	f.expect(f.call(http.MethodGet, catalog, "", movieAdmin), http.StatusNotFound, "not_found")
	f.expect(f.call(http.MethodGet, lookup, "", movieAdmin), http.StatusNotFound, "not_found")
	f.expect(f.call(http.MethodPost, catalog, `{"metadataId":"tmdb:101"}`, movieAdmin), http.StatusNotFound, "not_found")
	_, mixed := f.scopedUser("mixed-tv-viewer", `{"role":"viewer","kinds":["tv"]}`, `{"role":"admin","kinds":["movie"]}`)
	f.expect(f.call(http.MethodGet, catalog, "", mixed), http.StatusOK, "")
	f.expect(f.call(http.MethodPost, catalog, `{"metadataId":"tvdb:101"}`, mixed), http.StatusForbidden, "forbidden")
	_, grouped := f.scopedUser("grouped-tv-viewer", fmt.Sprintf(`{"role":"viewer","kinds":["tv"],"libraryGroupIds":[%q]}`, f.groups["A"]))
	f.expect(f.call(http.MethodGet, catalog, "", grouped), http.StatusNotFound, "not_found")
}

func TestTVCatalogTMDbIMDbLink(t *testing.T) {
	var calls atomic.Int32
	providers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/login":
			fmt.Fprint(w, `{"data":{"token":"invented-token"}}`)
		case "/v4/series/101/extended":
			fmt.Fprint(w, `{"data":{"id":101,"name":"The Indigo Ferry","originalCountry":"usa","airsTime":"20:00",
				"defaultSeasonType":1,"seasons":[{"id":201,"number":1,"type":{"id":1,"type":"official"}}]}}`)
		case "/v4/series/101/episodes/default":
			fmt.Fprint(w, `{"data":{"series":{"id":101},"episodes":[
				{"id":301,"seriesId":101,"name":"Pilot","seasonNumber":1,"number":1,"aired":"2021-01-03"}]}}`)
		case "/3/tv/51":
			switch calls.Add(1) {
			case 1:
				fmt.Fprint(w, `{"id":51,"external_ids":{"tvdb_id":101,"imdb_id":"tt0000051"}}`)
			case 2:
				fmt.Fprint(w, `{"id":51,"external_ids":{"tvdb_id":101,"imdb_id":"tt0000052"}}`)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/3/tv/52":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(providers.Close)
	h := openIdentityApp(t, func(cfg *Config) { cfg.TVDBOrigin, cfg.TMDbOrigin = providers.URL, providers.URL })
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	for _, source := range []string{"tvdb", "tmdb"} {
		f.expect(f.call("PUT", "/api/v1/metadata/credentials/"+source+"/api-key", `{"secret":"fixture-only"}`, f.owner), 200, "")
	}
	const catalog = "/api/v1/tv/series"
	w := f.call("POST", catalog, `{"metadataId":"tvdb:101"}`, f.owner)
	f.expect(w, 200, "")
	series := decode[gen.TVSeries](t, w)
	for range 3 {
		linked := f.call("POST", catalog, `{"metadataId":"tmdb:51"}`, f.owner)
		f.expect(linked, http.StatusOK, "")
		if got := decode[gen.TVSeries](t, linked); got.Id != series.Id {
			t.Fatalf("known TMDb ID resolved to %s, want %s", got.Id, series.Id)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("known TMDb ID made %d provider calls, want one initial lookup", calls.Load())
	}
	f.expect(f.call("POST", catalog, `{"metadataId":"tmdb:52"}`, f.owner), http.StatusServiceUnavailable, "provider_unavailable")
	f.expect(f.call("POST", catalog+"/"+series.Id+"/refresh", "", f.owner), 200, "")
	link, err := h.core.store.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("imdb"), externalid.NamespaceEQ("series")).WithEntity().Only(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if link.Value != "tt0000051" || link.State != externalid.StateActive || fmt.Sprint(link.Edges.Entity.ID) != series.Id || series.MetadataId != "tvdb:101" {
		t.Fatalf("IMDb link %v, series %+v", link, series)
	}
}
