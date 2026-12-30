package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

func TestTVEpisodeSearchHTTP(t *testing.T) {
	checkPlatformEngines(t, checkTVEpisodeSearchHTTP)
}

func checkTVEpisodeSearchHTTP(t *testing.T, database store.DatabaseConfig) {
	var queries atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
		case "tvsearch":
			if q.Get("apikey") != syntheticIndexerKey || q.Get("tvdbid") != "101" || q.Get("season") != "1" ||
				q.Get("ep") != "1" || q.Get("cat") != "5000" {
				t.Errorf("unexpected TV search parameters: id=%q season=%q ep=%q cat=%q", q.Get("tvdbid"), q.Get("season"), q.Get("ep"), q.Get("cat"))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			queries.Add(1)
			fmt.Fprintf(w, `<rss><channel>
				<item><guid>pilot</guid><title>Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=pilot&amp;apikey=%s" length="1024"/><attr name="category" value="5000"/></item>
				<item><guid>other</guid><title>Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=other&amp;apikey=%s" length="1024"/><attr name="category" value="5000"/></item>
				<item><guid>pack</guid><title>Quiet.Harbor.S01.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=pack&amp;apikey=%s" length="1024"/><attr name="category" value="5000"/></item>
			</channel></rss>`, syntheticIndexerKey, syntheticIndexerKey, syntheticIndexerKey)
		default:
			t.Errorf("unexpected indexer request %q", q.Get("t"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)

	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	ctx := t.Context()
	group := func(name, root string) string {
		t.Helper()
		w := f.call(http.MethodPost, "/api/v1/library-groups", fmt.Sprintf(`{"name":%q,"rootFolderIds":[%q]}`, name, root), f.owner)
		f.expect(w, http.StatusCreated, "")
		return decode[struct{ ID string }](t, w).ID
	}
	tvGroup := group("TV", tv.MonitoringRootID)
	movieRoot, err := libraryroots.DefaultMovieRoot(ctx, h.core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	movieGroup := group("Movies", movieRoot.ID)
	member := func(name, kind, groupID string) *http.Cookie {
		t.Helper()
		_, cookie := f.scopedUser(name, fmt.Sprintf(`{"role":"member","kinds":[%q],"libraryGroupIds":[%q]}`, kind, groupID))
		return cookie
	}
	allowed := member("scoped-tv-search", "tv", tvGroup)
	wrongGroup := member("scoped-wrong-tv-group", "tv", movieGroup)
	wrongKind := member("scoped-movie-search", "movie", tvGroup)

	aired, future := "2021-01-03", "2099-02-06"
	series, _, err := tvcatalog.IngestTVSeries(ctx, h.core.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Future", Number: 2, AirDate: &future},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesPath := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	episodes := decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner)).Seasons[0].Episodes
	episodePath := seriesPath + "/episodes/" + episodes[0].Id
	futurePath := seriesPath + "/episodes/" + episodes[1].Id
	searchPath := episodePath + "/searches"
	f.expect(f.call(http.MethodPost, searchPath, "", f.owner), http.StatusConflict, "conflict")
	for _, path := range []string{episodePath, futurePath} {
		f.expect(f.call(http.MethodPut, path+"/monitoring", `{"monitored":true}`, f.owner), http.StatusOK, "")
	}
	f.expect(h.send(http.MethodPost, searchPath, "", cookieCredential(allowed)), http.StatusBadRequest, "validation_failed")
	f.expect(f.call(http.MethodPost, searchPath, "{}", allowed), http.StatusBadRequest, "validation_failed")
	f.expect(f.call(http.MethodPost, futurePath+"/searches", "", allowed), http.StatusConflict, "conflict")
	f.expect(f.call(http.MethodPost, "/api/v1/tv/series/999999/episodes/"+episodes[0].Id+"/searches", "", allowed), http.StatusNotFound, "not_found")
	pilotID, err := strconv.ParseInt(episodes[0].Id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.core.store.Catalog.Item.UpdateOneID(pilotID).SetRuntimeMin(42).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	configured, _, err := h.core.CreateIndexer(ctx, gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: upstream.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
	if err != nil {
		t.Fatal(err)
	}
	const key = "scoped-tv-search-key"
	first := f.call(http.MethodPost, searchPath, "", allowed, "Idempotency-Key", key)
	f.expect(first, http.StatusAccepted, "")
	accepted := decode[gen.SearchAccepted](t, first)
	retry := f.call(http.MethodPost, searchPath, "", allowed, "Idempotency-Key", key)
	f.expect(retry, http.StatusAccepted, "")
	if retry.Header().Get("Idempotent-Replayed") != "true" || decode[gen.SearchAccepted](t, retry) != accepted {
		t.Fatalf("unexpected replay: %s %s", retry.Header().Get("Idempotent-Replayed"), retry.Body)
	}
	f.expect(f.call(http.MethodPost, futurePath+"/searches", "", allowed, "Idempotency-Key", key), http.StatusUnprocessableEntity, "idempotency_key_reused")
	resultsPath := "/api/v1/tv/searches/" + accepted.SearchId.String() + "/results"
	for _, denied := range []*http.Cookie{wrongKind, wrongGroup} {
		f.expect(f.call(http.MethodPost, searchPath, "", denied, "Idempotency-Key", key), http.StatusNotFound, "not_found")
		f.expect(f.call(http.MethodGet, resultsPath, "", denied), http.StatusNotFound, "not_found")
	}
	f.expect(f.call(http.MethodGet, "/api/v1/searches/"+accepted.SearchId.String()+"/results", "", f.owner), http.StatusNotFound, "not_found")
	f.expect(f.call(http.MethodGet, "/api/v1/tv/searches/invalid/results", "", allowed), http.StatusBadRequest, "validation_failed")

	queued, err := h.core.store.Catalog.TVSearch.Query().Only(ctx)
	if err != nil || queued.ID != accepted.SearchId.String() || queued.State != tvsearch.StateQueued {
		t.Fatalf("queued search = %+v, %v", queued, err)
	}
	if err := h.core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.core.Stop(stop); err != nil {
			t.Error(err)
		}
	}()
	waitForTVSearch(t, h.core, queued.ID, tvsearch.StateSucceeded)
	stored, err := h.core.store.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(queued.ID)).WithIndexer().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Releases) != 3 || stored.Edges.Indexer == nil || stored.ExpiresAt.Before(time.Now()) {
		t.Fatalf("stored search had %d releases, indexer loaded=%t, expiration=%s, outcome=%+v",
			len(stored.Releases), stored.Edges.Indexer != nil, stored.ExpiresAt, stored.Outcome)
	}
	if queries.Load() != 1 {
		t.Fatalf("indexer queries = %d, want one", queries.Load())
	}

	firstPage := f.call(http.MethodGet, resultsPath+"?limit=1", "", allowed)
	f.expect(firstPage, http.StatusOK, "")
	page := decode[gen.SearchResults](t, firstPage)
	if len(page.Items) != 1 || !page.Items[0].Accepted || !strings.Contains(page.Items[0].Title, "S01E01") ||
		page.Items[0].Slot != tv.MonitoringSlotID || page.Items[0].Evaluation == nil ||
		managed.ManagedResultIndexer(page.Items[0].Id) != configured.Id.String() || strings.Contains(firstPage.Body.String(), syntheticIndexerKey) {
		t.Fatalf("unexpected search result: %s", firstPage.Body)
	}
	cursor, err := page.NextCursor.Get()
	if err != nil || cursor == "" {
		t.Fatalf("missing next cursor: %s", firstPage.Body)
	}
	next := f.call(http.MethodGet, resultsPath+"?cursor="+url.QueryEscape(cursor), "", allowed)
	f.expect(next, http.StatusOK, "")
	rejected := decode[gen.SearchResults](t, next)
	if len(rejected.Items) != 2 || rejected.Items[0].Accepted || rejected.Items[1].Accepted ||
		!rejected.NextCursor.IsNull() {
		t.Fatalf("unexpected rejected results: %s", next.Body)
	}
	filter := resultsPath + "?indexerId=" + configured.Id.String()
	filtered := f.call(http.MethodGet, filter, "", allowed)
	f.expect(filtered, http.StatusOK, "")
	if got := len(decode[gen.SearchResults](t, filtered).Items); got != 3 {
		t.Fatalf("indexer filter returned %d releases, want 3", got)
	}
	f.expect(f.call(http.MethodGet, filter+"&cursor="+url.QueryEscape(cursor), "", allowed), http.StatusBadRequest, "cursor_mismatch")
	f.expect(f.call(http.MethodGet, "/api/v1/tv/downloads", "", f.owner), http.StatusOK, "")

	if err := h.core.store.Catalog.Item.UpdateOneID(pilotID).ClearRuntimeMin().Exec(ctx); err != nil {
		t.Fatal(err)
	}
	missingRuntime := f.call(http.MethodPost, searchPath, "", allowed)
	f.expect(missingRuntime, http.StatusAccepted, "")
	missingRuntimeID := decode[gen.SearchAccepted](t, missingRuntime).SearchId.String()
	waitForTVSearch(t, h.core, missingRuntimeID, tvsearch.StateSucceeded)
	withoutRuntime := f.call(http.MethodGet, "/api/v1/tv/searches/"+missingRuntimeID+"/results", "", allowed)
	f.expect(withoutRuntime, http.StatusOK, "")
	if !slices.ContainsFunc(decode[gen.SearchResults](t, withoutRuntime).Items, func(result gen.ReleaseResult) bool {
		return strings.Contains(result.Title, "S01E01") && !result.Accepted && slices.Contains(result.Reasons, "UnknownRuntime")
	}) {
		t.Fatalf("expected a runtime rejection: %s", withoutRuntime.Body)
	}

	if err := h.core.store.Catalog.Indexer.UpdateOneID(configured.Id.String()).SetEnableInteractiveSearch(false).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	failed := f.call(http.MethodPost, searchPath, "", allowed)
	f.expect(failed, http.StatusAccepted, "")
	failedID := decode[gen.SearchAccepted](t, failed).SearchId.String()
	waitForTVSearch(t, h.core, failedID, tvsearch.StateFailed)
	unfinished := decode[gen.TVSearchResults](t, f.call(http.MethodGet, "/api/v1/tv/searches/"+failedID+"/results", "", allowed))
	if valueOf(unfinished.State) != "failed" || len(unfinished.Items) != 0 {
		t.Fatalf("unexpected results of a failed search: %+v", unfinished)
	}
	// The repeated identical search was served from the query memo
	// (ACQ-085), so the upstream saw one request.
	if queries.Load() != 1 {
		t.Fatalf("disabled indexer was queried, got %d requests", queries.Load())
	}
}

func waitForTVSearch(t *testing.T, app *App, id string, state tvsearch.State) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		search, err := app.store.Catalog.TVSearch.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if search.State != tvsearch.StateQueued {
			if search.State != state {
				t.Fatalf("search state = %s, want %s", search.State, state)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("search %s did not finish: %v", id, ctx.Err())
		case <-ticker.C:
		}
	}
}
