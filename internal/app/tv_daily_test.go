package app

import (
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// The daily fixture's episode airs at 23:30 New York time on 2021-03-04, which
// is 04:30 UTC on 2021-03-05. Scene names of daily shows carry the local date.
const (
	tvDailyLocal    = "Evening.Ledger.2021.03.04.1080p.WEB-DL.H264-Test"
	tvDailyUTC      = "Evening.Ledger.2021.03.05.1080p.WEB-DL.H264-Test"
	tvDailyStandard = "Evening.Ledger.S2021E01.1080p.WEB-DL.H264-Test"
	tvDailyPart     = "Evening.Ledger.2021.03.04.Part.2.1080p.WEB-DL.H264-Test"
	tvDailyOther    = "Evening.Ledger.Weekend.2021.03.04.1080p.WEB-DL.H264-Test"
)

// tvDailyServices fakes a Newznab indexer and NZBFast for the daily workflow.
type tvDailyServices struct {
	t         *testing.T
	downloads string
	payload   []byte

	mu      sync.Mutex
	queries []string
	marker  string
}

func (s *tvDailyServices) serveIndexer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch q.Get("t") {
	case "caps":
		fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
	case "tvsearch":
		s.mu.Lock()
		s.queries = append(s.queries, fmt.Sprintf("tvdbid=%s season=%s ep=%s q=%s", q.Get("tvdbid"), q.Get("season"), q.Get("ep"), q.Get("q")))
		s.mu.Unlock()
		fmt.Fprint(w, `<rss><channel>`)
		for i, title := range []string{tvDailyUTC, tvDailyStandard, tvDailyPart, tvDailyOther, tvDailyLocal} {
			fmt.Fprintf(w, `<item><guid>daily-%d</guid><title>%s</title><enclosure url="/api?t=get&amp;id=daily-%d&amp;apikey=%s" length="480000000"/><attr name="category" value="5000"/></item>`,
				i, title, i, syntheticIndexerKey)
		}
		fmt.Fprint(w, `</channel></rss>`)
	case "get":
		fmt.Fprint(w, tvFlowNZB)
	default:
		s.t.Errorf("unexpected indexer request %q", q.Get("t"))
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *tvDailyServices) serveNZBFast(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	marker := s.marker
	s.mu.Unlock()
	storage := filepath.Join(s.downloads, nzbfast.TVCategory, marker)
	switch r.URL.Query().Get("mode") {
	case "version":
		fmt.Fprint(w, `{"nzbfast":"1.11.0"}`)
	case "get_config":
		fmt.Fprint(w, tvNZBFastConfig(s.downloads, nzbfast.TVCategory))
	case "queue":
		fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0,"noofslots_total":0}}`)
	case "history":
		if marker == "" {
			fmt.Fprint(w, `{"history":{"slots":[],"noofslots":0}}`)
			return
		}
		fmt.Fprint(w, tvNZBFastHistory(marker, storage))
	case "addfile":
		marker = r.URL.Query().Get("nzbname")
		storage = filepath.Join(s.downloads, nzbfast.TVCategory, marker)
		err := os.MkdirAll(storage, 0700)
		if err == nil {
			// The payload keeps the release name, which carries the local date.
			err = os.WriteFile(filepath.Join(storage, tvDailyLocal+".mkv"), s.payload, 0600)
		}
		if err != nil || r.URL.Query().Get("cat") != nzbfast.TVCategory {
			s.t.Errorf("submission in category %q: %v", r.URL.Query().Get("cat"), err)
		}
		s.mu.Lock()
		s.marker = marker
		s.mu.Unlock()
		fmt.Fprint(w, `{"status":true,"nzo_ids":["NZB-tv"]}`)
	default:
		s.t.Errorf("unexpected NZBFast request %q", r.URL.Query().Get("mode"))
		w.WriteHeader(http.StatusBadRequest)
	}
}

// TestTVDailyEpisodeWorkflow searches, grabs and imports one episode of a
// series already classified as daily. Its broadcast crosses UTC midnight, so
// only EpisodeInfo.air_date, never the UTC date of release_at, identifies it.
func TestTVDailyEpisodeWorkflow(t *testing.T) {
	checkPlatformEngines(t, checkTVDailyEpisodeWorkflow)
}

func checkTVDailyEpisodeWorkflow(t *testing.T, database store.DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	services := &tvDailyServices{t: t, payload: bytes.Repeat([]byte("synthetic daily episode\n"), 20_000)}
	serve := func(handler http.HandlerFunc) string {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.URL
	}
	indexerURL := serve(services.serveIndexer)
	var library string
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		library = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		config.TVLibraryDir = library
		if err := os.Mkdir(library, 0700); err != nil {
			t.Fatal(err)
		}
		services.downloads = config.DownloadDir
		config.NZBFastOrigin = serve(services.serveNZBFast)
	})
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	catalog := h.core.store.Catalog
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Episode 2 aired on the UTC date of episode 1. Episodes 3 and 4 share
	// an air date, so neither can be identified by a daily name.
	local, utcDate, shared, runtime := "2021-03-04", "2021-03-05", "2021-03-08", 42
	series, _, err := tvcatalog.IngestTVSeries(ctx, h.core.store, model.TVCatalogSeries{
		TVDBID: 909, Title: "Evening Ledger", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "23:30"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 919, Number: 2021, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 9101, Title: "Late Ballots", Number: 1, AirDate: &local, RuntimeMin: &runtime},
			{TVDBID: 9102, Title: "Morning After", Number: 2, AirDate: &utcDate, RuntimeMin: &runtime},
			{TVDBID: 9103, Title: "Double Bill A", Number: 3, AirDate: &shared, RuntimeMin: &runtime},
			{TVDBID: 9104, Title: "Double Bill B", Number: 4, AirDate: &shared, RuntimeMin: &runtime},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The catalog suggests daily, as the heuristic does for a year-numbered
	// series with more than 100 episodes. The suggestion alone is not applied.
	must(catalog.SeriesInfo.UpdateOneID(series.ID).SetSuggestedSeriesType(seriesinfo.SuggestedSeriesTypeDaily).
		SetSuggestedSeriesTypeOrigin(seriesinfo.SuggestedSeriesTypeOriginDailyHeuristic).Exec(ctx))

	seriesPath := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	typePath := seriesPath + "/series-type"
	details := decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner))
	checkTVSeriesTypeState(t, details.SeriesType, gen.TVSeriesTypeStateSelectedStandard)
	episodes := details.Seasons[0].Episodes
	if len(episodes) != 4 {
		t.Fatalf("got %d episodes", len(episodes))
	}
	first, err := strconv.ParseInt(episodes[0].Id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	row := catalog.Item.GetX(ctx, first)
	info := catalog.EpisodeInfo.GetX(ctx, first)
	if row.ReleaseAt == nil || row.ReleaseAt.UTC().Format(time.DateOnly) != utcDate || *info.AirDate != local {
		t.Fatalf("fixture does not cross UTC midnight: release_at %v, air_date %v", row.ReleaseAt, info.AirDate)
	}
	for _, episode := range episodes {
		f.expect(f.call(http.MethodPut, seriesPath+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, f.owner), http.StatusOK, "")
	}
	// Monitoring created a standard Title; only the user's choice makes it
	// daily. The choice needs library:update on TV.
	libraryTitle := catalog.Title.Query().Where(title.EntityIDEQ(series.ID)).OnlyX(ctx)
	if libraryTitle.SeriesType == nil || *libraryTitle.SeriesType != title.SeriesTypeStandard {
		t.Fatalf("monitoring applied the suggested series type: %v", libraryTitle.SeriesType)
	}
	_, tvViewer := f.scopedUser("tv-viewer", `{"role":"viewer","kinds":["tv"]}`)
	f.expect(f.call(http.MethodPut, typePath, `{"seriesType":"daily"}`, tvViewer), http.StatusForbidden, "forbidden")
	_, movieAdmin := f.scopedUser("movie-admin", `{"role":"admin","kinds":["movie"]}`)
	f.expect(f.call(http.MethodPut, typePath, `{"seriesType":"daily"}`, movieAdmin), http.StatusNotFound, "not_found")
	f.expect(f.call(http.MethodPut, typePath, `{"seriesType":"anime"}`, f.owner), http.StatusBadRequest, "validation_failed")
	f.expect(f.call(http.MethodPut, "/api/v1/tv/series/999999/series-type", `{"seriesType":"daily"}`, f.owner), http.StatusNotFound, "not_found")
	if got := catalog.Title.GetX(ctx, libraryTitle.ID).SeriesType; *got != title.SeriesTypeStandard {
		t.Fatalf("a refused choice stored %s", *got)
	}
	chosen := f.call(http.MethodPut, typePath, `{"seriesType":"daily"}`, f.owner)
	f.expect(chosen, http.StatusOK, "")
	checkTVSeriesTypeState(t, decode[gen.TVSeriesDetails](t, chosen).SeriesType, gen.TVSeriesTypeStateSelectedDaily)
	checkTVSeriesTypeState(t, decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner)).SeriesType,
		gen.TVSeriesTypeStateSelectedDaily)
	f.expect(f.call(http.MethodPost, "/api/v1/indexers", fmt.Sprintf(`{"name":"Synthetic TV","driver":"newznab","baseUrl":%q,"apiKey":%q}`,
		indexerURL, syntheticIndexerKey), f.owner), http.StatusCreated, "")
	if err := h.core.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := h.core.Stop(shutdown); err != nil {
			t.Error(err)
		}
	})

	// An air date shared by two episodes is refused before any search.
	f.expect(f.call(http.MethodPost, seriesPath+"/episodes/"+episodes[2].Id+"/searches", "", f.owner), http.StatusConflict, "conflict")

	episodePath := seriesPath + "/episodes/" + episodes[0].Id
	search := f.call(http.MethodPost, episodePath+"/searches", "", f.owner)
	f.expect(search, http.StatusAccepted, "")
	resultsPath := "/api/v1/tv/searches/" + decode[gen.SearchAccepted](t, search).SearchId.String() + "/results"
	var results gen.TVSearchResults
	waitUntil(t, ctx, func() bool {
		results = decode[gen.TVSearchResults](t, f.call(http.MethodGet, resultsPath, "", f.owner))
		return valueOf(results.State) == "succeeded"
	})
	services.mu.Lock()
	queries := slices.Clone(services.queries)
	services.mu.Unlock()
	if !slices.Equal(queries, []string{"tvdbid=909 season=2021 ep=03/04 q="}) {
		t.Errorf("daily search sent %q, want the local air date", queries)
	}
	var accepted []string
	for _, result := range results.Items {
		if result.Accepted {
			accepted = append(accepted, result.Title)
		}
	}
	if len(results.Items) != 5 || !slices.Equal(accepted, []string{tvDailyLocal}) {
		t.Fatalf("accepted %q of %d results, want only the local-date release", accepted, len(results.Items))
	}
	i := slices.IndexFunc(results.Items, func(result gen.ReleaseResult) bool { return result.Accepted })
	grabPath := resultsPath + "/" + results.Items[i].Id + "/grab"

	// The grab revalidates the current air date. A refresh that moved the
	// episode to its UTC date makes the stored result name another day.
	must(catalog.EpisodeInfo.UpdateOneID(first).SetAirDate(utcDate).Exec(ctx))
	f.expect(f.call(http.MethodPost, grabPath, "", f.owner), http.StatusConflict, "conflict") // now shares episode 2's date
	must(catalog.EpisodeInfo.UpdateOneID(first).SetAirDate("2021-03-03").Exec(ctx))
	f.expect(f.call(http.MethodPost, grabPath, "", f.owner), http.StatusUnprocessableEntity, "release_rejected")
	must(catalog.EpisodeInfo.UpdateOneID(first).SetAirDate(local).Exec(ctx))

	grab := f.call(http.MethodPost, grabPath, "", f.owner)
	f.expect(grab, http.StatusAccepted, "")
	id := decode[gen.Job](t, grab).Target.Id
	waitUntil(t, ctx, func() bool {
		phase := catalog.Download.GetX(ctx, id).Phase
		return phase == download.PhaseImported || phase == download.PhaseFailed || phase == download.PhaseImportBlocked
	})
	got := catalog.Download.GetX(ctx, id)
	want := "tvdb-909/Season 2021/Evening Ledger - 2021-03-04 - Late Ballots.mkv"
	if got.Phase != download.PhaseImported || got.LibraryPath != want {
		t.Fatalf("download ended %s/%s at %q, want imported at %q", got.Phase, got.Detail, got.LibraryPath, want)
	}
	content, err := os.ReadFile(filepath.Join(library, filepath.FromSlash(want)))
	if err != nil || !bytes.Equal(content, services.payload) {
		t.Fatalf("library file differs from the payload: %d bytes, %v", len(content), err)
	}
	link := catalog.CatalogFileLink.Query().WithItemSlot().WithFile().OnlyX(ctx)
	if link.Edges.ItemSlot.ItemID != first || link.Edges.ItemSlot.Coverage != itemslot.CoverageComplete {
		t.Errorf("the file covers item %d with %s", link.Edges.ItemSlot.ItemID, link.Edges.ItemSlot.Coverage)
	}

	// Choosing standard again changes later imports only: the published
	// daily file keeps its name and its catalog record.
	back := f.call(http.MethodPut, typePath, `{"seriesType":"standard"}`, f.owner)
	f.expect(back, http.StatusOK, "")
	checkTVSeriesTypeState(t, decode[gen.TVSeriesDetails](t, back).SeriesType, gen.TVSeriesTypeStateSelectedStandard)
	if content, err := os.ReadFile(filepath.Join(library, filepath.FromSlash(want))); err != nil || !bytes.Equal(content, services.payload) {
		t.Fatalf("the daily file changed after choosing standard: %d bytes, %v", len(content), err)
	}
	if after := catalog.CatalogFileLink.Query().WithFile().OnlyX(ctx); after.Edges.File.Path != link.Edges.File.Path {
		t.Fatalf("the catalog file moved from %q to %q", link.Edges.File.Path, after.Edges.File.Path)
	}
	if path := catalog.Download.GetX(ctx, id).LibraryPath; path != want {
		t.Fatalf("the download's library path changed to %q", path)
	}
}

// checkTVSeriesTypeState checks the series type in use beside the fixture's
// daily heuristic suggestion, which is reported whatever the user chose.
func checkTVSeriesTypeState(t *testing.T, state gen.TVSeriesTypeState, selected gen.TVSeriesTypeStateSelected) {
	t.Helper()
	if state.Selected != selected || state.Suggested != gen.TVSeriesTypeStateSuggestedDaily ||
		state.SuggestionOrigin == nil || *state.SuggestionOrigin != gen.TVSeriesTypeStateSuggestionOriginDailyHeuristic {
		t.Fatalf("series type %+v (origin %v), want %s with the daily heuristic suggestion", state, state.SuggestionOrigin, selected)
	}
}
