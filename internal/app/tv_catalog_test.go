package app

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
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
