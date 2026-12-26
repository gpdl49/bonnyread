package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
)

func TestBacklogRulesAPI(t *testing.T) {
	checkPlatformEngines(t, checkBacklogRulesAPI)
}

func checkBacklogRulesAPI(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())
	aired, second := "2021-01-03", "2021-01-10"
	series, _, err := h.core.store.IngestTVSeries(ctx, store.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: store.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []store.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []store.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &second},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesURL := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	w := h.send(http.MethodGet, seriesURL, "", owner)
	h.expect(w, http.StatusOK, "")
	for _, episode := range decode[gen.TVSeriesDetails](t, w).Seasons[0].Episodes {
		h.expect(h.send(http.MethodPut, seriesURL+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, owner), http.StatusOK, "")
	}

	// Preview uses the scheduler's evaluator (DLD-114).
	w = h.send(http.MethodPost, "/api/v1/backlog-rules/preview", `{"name":"x","mediaKind":"tv"}`, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogPreview](t, w); got.Total != 2 || got.Eligible != 2 || len(got.Candidates) != 2 ||
		got.Excluded.Wanted != 2 || got.Candidates[0].Item.Title != "Pilot" {
		t.Fatalf("preview = %+v", got)
	}
	filtered := `{"name":"x","filter":{"type":"group","match":"all","children":[{"type":"rule","field":"episode_number","operator":"gt","value":1}]}}`
	w = h.send(http.MethodPost, "/api/v1/backlog-rules/preview?limit=1", filtered, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogPreview](t, w); got.Total != 1 || got.Excluded.Filter != 1 || got.Candidates[0].Item.Title != "Second" {
		t.Fatalf("filtered preview = %+v", got)
	}
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules/preview",
		`{"name":"x","filter":{"type":"rule","field":"genres","operator":"contains","value":"Drama"}}`, owner),
		http.StatusUnprocessableEntity, "invalid_filter")
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"x","mediaKind":"movie","slot":"`+tvMonitoringSlotID+`"}`, owner),
		http.StatusUnprocessableEntity, "validation_failed")

	// CRUD with ETags.
	w = h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"TV backlog","mediaKind":"tv","reasons":["missing"],"batch":2}`, owner)
	h.expect(w, http.StatusCreated, "")
	rule := decode[gen.BacklogRule](t, w)
	if rule.Selector != "balanced_weighted" || rule.IntervalSeconds != 600 || rule.MinCycleSeconds != 604800 ||
		rule.PostReleaseGraceSeconds != 21600 || rule.ActiveDownloadCap != 3 || rule.Batch != 2 || rule.Cycle != 1 ||
		len(rule.Reasons) != 1 || w.Header().Get("ETag") == "" {
		t.Fatalf("created = %+v", rule)
	}
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"TV backlog"}`, owner), http.StatusConflict, "conflict")
	ruleURL := "/api/v1/backlog-rules/" + strconv.FormatInt(rule.Id, 10)
	etag := w.Header().Get("ETag")
	h.expect(h.sendIfMatch(http.MethodPut, ruleURL, `"stale"`, `{"name":"TV backlog"}`, owner), http.StatusPreconditionFailed, "precondition_failed")
	w = h.sendIfMatch(http.MethodPut, ruleURL, etag, `{"name":"TV backlog","selector":"oldest_search_first","filter":`+
		`{"type":"rule","field":"series_title","operator":"contains","value":"harbor"}}`, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogRule](t, w); got.Selector != "oldest_search_first" || got.Filter == nil || got.MediaKind != nil ||
		len(got.Reasons) != 3 || got.Version != rule.Version+1 {
		t.Fatalf("replaced = %+v", got)
	}
	w = h.send(http.MethodGet, "/api/v1/backlog-rules", "", owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogRuleList](t, w).Items; len(got) != 1 || got[0].Filter == nil || *got[0].Filter.Field != "series_title" {
		t.Fatalf("list = %+v", got)
	}
	w = h.send(http.MethodGet, ruleURL, "", owner)
	h.expect(w, http.StatusOK, "")
	h.expect(h.sendIfMatch(http.MethodDelete, ruleURL, w.Header().Get("ETag"), "", owner), http.StatusNoContent, "")
	h.expect(h.send(http.MethodGet, ruleURL, "", owner), http.StatusNotFound, "not_found")
}
