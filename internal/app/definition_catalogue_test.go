package app

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func TestIndexerCatalogueHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	web := &scopeFixture{identityHarness: h, owner: h.login()}
	const path = "/api/v1/indexer-catalogue"
	get := func(query string) gen.IndexerCataloguePage {
		t.Helper()
		response := web.call(http.MethodGet, path+query, "", web.owner)
		web.expect(response, http.StatusOK, "")
		return decode[gen.IndexerCataloguePage](t, response)
	}

	if page := get(""); page.FeedAvailable || !page.FeedEnabled || page.TotalCount != 0 || page.Items == nil {
		t.Fatalf("fresh catalogue = %+v", page)
	}

	tracker := func(id, name, kind, language string) string {
		return strings.NewReplacer("id: sandpiper", "id: "+id, "name: Sandpiper", "name: "+name,
			"type: private", "type: "+kind+"\nlanguage: "+language).Replace(sandpiperDefinition)
	}
	storeTestDefinitions(t, h.core, map[string]string{
		"a.yml":   tracker("a", "Albatross", "public", "en-US"),
		"b.yml":   tracker("b", "Bluebird", "semi-private", "fr-FR"),
		"c.yml":   tracker("c", "Curlew", "private", "en-GB"),
		"yts.yml": strings.Replace(tracker("yts", "YTS", "public", "en-US"), "path: browse", "path: https://separate.invalid/search", 1),
	})
	for _, tc := range []struct {
		query string
		total int
		ids   []string
	}{
		{"?q=baTR", 1, []string{"a"}},
		{"?language=en&kind=tv&category=2040&supported=true", 2, []string{"a", "c"}},
		{"?language=FR-fr&type=semi-private", 1, []string{"b"}},
		{"?type=public&supported=false", 1, []string{"yts"}},
		{"?limit=2", 4, []string{"a", "b"}},
		{"?limit=2&offset=2", 4, []string{"c", "yts"}},
		{"?limit=2&offset=200", 4, []string{}},
		{"?type=private&kind=movie&category=2000", 1, []string{"c"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			page := get(tc.query)
			ids := make([]string, 0, len(page.Items))
			for _, item := range page.Items {
				ids = append(ids, item.Id)
			}
			if !page.FeedAvailable || !page.FeedEnabled || page.TotalCount != tc.total || !slices.Equal(ids, tc.ids) {
				t.Fatalf("catalogue ids=%v, page=%+v", ids, page)
			}
		})
	}
	unsupported := get("?q=YTS").Items[0]
	if unsupported.Supported || unsupported.BaseUrl != nil || unsupported.UnsupportedReason == nil ||
		*unsupported.UnsupportedReason != "searches through a separate address" {
		t.Fatalf("unsupported definition = %+v", unsupported)
	}
	supported := get("?q=Albatross").Items[0]
	if !supported.Supported || supported.BaseUrl == nil || len(supported.RequiredSettings) != 2 ||
		!supported.RequiredSettings[1].Secret {
		t.Fatalf("supported definition = %+v", supported)
	}
	rejected := web.call(http.MethodPost, "/api/v1/indexers",
		`{"name":"YTS","driver":"cardigann","definitionId":"yts","baseUrl":"https://sandpiper.invalid/"}`, web.owner)
	web.expect(rejected, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rejected.Body.String(), "searches through a separate address") {
		t.Fatal("unsupported create did not explain the restriction")
	}

	storeTestDefinitionsAt(t, h.core, "e", map[string]string{"a.yml": tracker("a", "Avocet", "public", "en-GB")})
	if page := get("?q=Avocet"); page.TotalCount != 1 || page.Items[0].Name != "Avocet" {
		t.Fatalf("catalogue after activating new revision = %+v", page)
	}

	web.newUser("catalogue-viewer", "viewer")
	web.expect(web.call(http.MethodGet, path, "", web.loginAs("catalogue-viewer")), http.StatusForbidden, "")
	web.expect(web.call(http.MethodGet, path, "", nil), http.StatusUnauthorized, "")
}
