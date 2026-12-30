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
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/oapi-codegen/nullable"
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
			fmt.Fprintf(w, `<item><guid>daily-%d</guid><title>%s</title><enclosure url="/api?t=get&amp;id=daily-%d&amp;apikey=%s" length="480000000"/><attr name="category" value="5000"/><attr name="language" value="fra"/><attr name="uploader" value="DailyCrew"/></item>`,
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
		TVDBID: 909, Title: "Evening Ledger", OriginalLanguage: "eng", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "23:30"},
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
	if len(results.Items) != 5 || (!slices.Contains(accepted, tvDailyLocal) || !slices.Contains(accepted, tvDailyStandard) || len(accepted) != 2) {
		t.Fatalf("accepted %q of %d results, want the local-date and canonical numbered releases", accepted, len(results.Items))
	}
	i := slices.IndexFunc(results.Items, func(result gen.ReleaseResult) bool { return result.Accepted && result.Title == tvDailyLocal })
	grabPath := resultsPath + "/" + results.Items[i].Id + "/grab"

	// The grab revalidates the current air date. A refresh that moved the
	// episode to its UTC date makes the stored result name another day.
	second, err := strconv.ParseInt(episodes[1].Id, 10, 64)
	must(err)
	must(catalog.EpisodeInfo.UpdateOneID(second).SetAirDate(local).Exec(ctx))
	f.expect(f.call(http.MethodPost, grabPath, "", f.owner), http.StatusConflict, "conflict")
	must(catalog.EpisodeInfo.UpdateOneID(second).SetAirDate(utcDate).Exec(ctx))
	must(catalog.EpisodeInfo.UpdateOneID(first).SetAirDate("2021-03-03").Exec(ctx))
	f.expect(f.call(http.MethodPost, grabPath, "", f.owner), http.StatusUnprocessableEntity, "release_rejected")
	must(catalog.EpisodeInfo.UpdateOneID(first).SetAirDate(local).Exec(ctx))

	placement := catalog.TitleSlot.Query().OnlyX(ctx)
	delay := catalog.DelayProfile.Create().SetName("Daily only torrent").SetPreferredProtocol("torrent").SetOnlyProtocol(true).SaveX(ctx)
	catalog.TitleSlot.UpdateOneID(placement.ID).SetDelayProfileOverrideID(delay.ID).ExecX(ctx)
	f.expect(f.call(http.MethodPost, grabPath, "", f.owner), http.StatusUnprocessableEntity, "release_rejected")
	catalog.TitleSlot.UpdateOneID(placement.ID).ClearDelayProfileOverrideID().ExecX(ctx)

	grab := f.call(http.MethodPost, grabPath, "", f.owner)
	f.expect(grab, http.StatusAccepted, "")
	id := decode[gen.Job](t, grab).Target.Id
	waitUntil(t, ctx, func() bool {
		phase := catalog.Download.GetX(ctx, id).Phase
		return phase == download.PhaseImported || phase == download.PhaseFailed || phase == download.PhaseImportBlocked
	})
	got := catalog.Download.GetX(ctx, id)
	if meta := got.ReleaseMetadata; meta == nil || meta.OriginalLanguage != "en" ||
		!slices.Equal(meta.Languages, []string{"fr"}) || meta.Attributes["uploader"] != "DailyCrew" {
		t.Fatal("daily search and grab lost its advertised language or uploader")
	}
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
	f.expect(f.call(http.MethodGet, resultsPath, "", f.owner), http.StatusNotFound, "not_found")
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

// Exercise a full daily year with every episode monitored and a page of
// fresh RSS candidates. Log the read-side matching and lock/hold transaction
// separately so a database round-trip regression is visible.
func TestTVDailySeasonScale(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		firstDay := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		var extra []model.TVCatalogEpisode
		for n := 1; n <= 366; n++ {
			if n == 2 {
				continue
			}
			date := firstDay.AddDate(0, 0, n-1).Format(time.DateOnly)
			extra = append(extra, model.TVCatalogEpisode{TVDBID: int64(5000 + n), Number: n, Title: fmt.Sprintf("Episode %d", n), AirDate: &date})
		}
		f := newTVImportFixture(t, database, extra...)
		db := f.app.store.Catalog
		db.Entity.UpdateOneID(f.info.SeasonID).SetNumber(2024).ExecX(ctx)
		db.Item.Update().Where(item.ContainerIDEQ(f.info.SeasonID)).SetRuntimeMin(42).ExecX(ctx)
		db.EpisodeInfo.Update().Where(episodeinfo.SeasonIDEQ(f.info.SeasonID)).SetSeasonNumber(2024).ExecX(ctx)
		db.EpisodeInfo.UpdateOneID(f.info.ID).SetAirDate("2024-01-02").ExecX(ctx)
		db.Item.UpdateOneID(f.info.ID).SetReleaseAt(firstDay.AddDate(0, 0, 1)).ExecX(ctx)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.SetTVSeriesType(ctx, tx, f.series, title.SeriesTypeDaily)
			return err
		}))
		infos := db.EpisodeInfo.Query().Where(episodeinfo.SeasonIDEQ(f.info.SeasonID), episodeinfo.IDNEQ(f.info.ID)).AllX(ctx)
		slots := make([]*ent.ItemSlotCreate, 0, len(infos))
		for _, row := range infos {
			slots = append(slots, db.ItemSlot.Create().SetItemID(row.ID).SetTitleSlotID(f.place.ID).
				SetSlotDefinitionID(f.place.SlotDefinitionID).SetMonitored(true))
		}
		db.ItemSlot.CreateBulk(slots...).SaveX(ctx)
		profile, err := f.app.CreateDelayProfile(ctx, gen.DelayProfileInput{Name: "Daily delay", PreferredProtocol: "usenet", UsenetDelaySeconds: 3600})
		f.must(err)
		_, err = f.app.ReplaceTVDelaySlot(ctx, f.place.SlotDefinitionID, gen.DelaySlotInput{DelayProfileId: nullable.NewNullableWithValue(profile.Id)})
		f.must(err)
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		index, _, err := f.app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Daily RSS", EnableRss: new(true),
			Driver: "newznab", BaseUrl: server.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
		f.must(err)
		row := db.Indexer.GetX(ctx, index.Id.String())
		var offers []*ent.IndexerDiscoveredRelease
		links := map[string]string{}
		now := time.Now().UTC()
		for n := 1; n <= 100; n++ {
			date := firstDay.AddDate(0, 0, 366-n).Format("2006.01.02")
			offer, link := tvRSSOffer(row, n, "Harbor.Signal."+date+".1080p.WEB-DL", 1_500_000_000, server.URL)
			offer.Release.PublishedAt = now
			offers = append(offers, offer)
			links[strconv.Itoa(n)] = link
		}
		start := time.Now()
		plan, err := f.app.tvSearch().PrepareFeed(ctx, offers, links)
		f.must(err)
		readTime := time.Since(start)
		start = time.Now()
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error { return plan.Commit(ctx, tx) }))
		holdTime := time.Since(start)
		if count := db.PendingGrab.Query().CountX(ctx); count != len(offers) {
			decision := db.GrabDecision.Query().FirstX(ctx)
			t.Fatalf("held %d of %d releases; first decision %s %v", count, len(offers), decision.Verdict, decision.Codes)
		}
		start = time.Now()
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			result, err := f.app.tvSearch().Autograb(tv.WithAutomaticEvaluation(ctx), tx, f.place.ID, f.info.SeasonID,
				grabdecision.SourceResolve, nil, now.Add(time.Minute))
			if err == nil && len(result.Held) != len(offers) {
				return fmt.Errorf("resolve kept %d of %d holds", len(result.Held), len(offers))
			}
			return err
		}))
		t.Logf("366 slots, 100 releases: feed %s, lock and persist holds %s, resolve holds %s", readTime, holdTime, time.Since(start))

		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.QueueTVSearch(ctx, tx, f.slot.ID)
			return err
		}))
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.SetTVSeriesType(ctx, tx, f.series, title.SeriesTypeStandard)
			return err
		}))
		if db.PendingGrab.Query().CountX(ctx) != 0 || db.TVSearch.Query().CountX(ctx) != 0 {
			t.Fatal("changing series type left holds or episode searches")
		}
	})
}

func TestTVDailyAdoptAndScan(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, database)
		core := f.app
		firstDate, nextDate := "2024-12-21", "2024-12-22"
		series, _, err := tvcatalog.IngestTVSeries(ctx, core.store, model.TVCatalogSeries{TVDBID: 202, Title: "Quiet Coast",
			Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "23:30"},
			Seasons: []model.TVCatalogSeason{{TVDBID: 401, Number: 2024, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 501, Title: "Arrival", Number: 1, AirDate: &firstDate},
				{TVDBID: 502, Title: "Fog", Number: 2, AirDate: &nextDate},
			}}}})
		f.must(err)
		f.must(core.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.SetTVSeriesType(ctx, tx, series.ID, title.SeriesTypeDaily)
			return err
		}))
		adopted := "Quiet Coast/Quiet.Coast.21.12.2024.720p.mkv"
		writeTree(t, f.library, map[string]string{adopted: "episode one"})
		scan := func() {
			t.Helper()
			f.must(core.scanService().Run(ctx, scanning.Args{RootID: tv.MonitoringRootID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}))
		}
		scan()
		confirm := gen.TVLibraryImportConfirmation{RootId: tv.MonitoringRootID, Folder: "Quiet Coast", MetadataId: "tvdb:202"}
		result, err := core.ConfirmTVLibraryImport(scanOwnerContext(t, core), confirm)
		f.must(err)
		if len(result.Adopted) != 1 || result.Adopted[0].Path != adopted {
			t.Fatalf("daily adoption: %+v", result)
		}
		discovered := "Quiet Coast/Quiet Coast - 2024 12 22 - Fog.mkv"
		writeTree(t, f.library, map[string]string{discovered: "episode two"})
		before := diskState(t, f.library)
		scan()
		if !maps(diskState(t, f.library), before) {
			t.Fatal("daily scan changed files on disk")
		}
		catalog := core.store.Catalog
		for date, path := range map[string]string{firstDate: adopted, nextDate: discovered} {
			file := catalog.CatalogFile.Query().Where(catalogfile.PathEQ(path)).OnlyX(ctx)
			link := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).WithItemSlot().OnlyX(ctx)
			if info := catalog.EpisodeInfo.GetX(ctx, link.Edges.ItemSlot.ItemID); valueOf(info.AirDate) != date {
				t.Fatalf("%s linked to air date %v, want %s", path, info.AirDate, date)
			}
		}
	})
}
