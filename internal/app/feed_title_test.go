package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/feedmatch"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestFeedAndSearchMatchCatalogueTitles(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVImportFixture(t, database)
		ctx, db := f.Context(), f.app.store.Catalog
		upstream := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(upstream.Close)
		enabled := true
		index, _, err := f.app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Title feed", Driver: "newznab",
			BaseUrl: upstream.URL, EnableRss: &enabled})
		f.must(err)
		indexer := db.Indexer.GetX(ctx, index.Id.String())
		var rows []*ent.IndexerDiscoveredRelease
		links := map[string]string{}
		add := func(name string, category int, attributes map[string]string) *ent.IndexerDiscoveredRelease {
			key := fmt.Sprintf("%064x", len(rows)+1)
			row := db.IndexerDiscoveredRelease.Create().SetIndexerID(indexer.ID).SetReleaseKey(managed.ManagedResultID(indexer.ID, key)).
				SetRelease(acquisition.Release{Title: name, Key: key, Protocol: model.ProtocolUsenet, Size: 1_500_000_000,
					Categories: []int{category}, Attributes: attributes}).SaveX(ctx)
			row.Edges.Indexer = indexer
			rows = append(rows, row)
			links[strconv.Itoa(row.ID)] = upstream.URL + "/api?t=get&id=" + key
			return row
		}
		year, runtime := 2022, 96
		caps := acquisition.Caps{Modes: map[string][]string{"search": {"q"}}}
		for _, tc := range []struct{ title, release, query string }{
			{"Spider-Man: No Way Home", "Spider.Man.No.Way.Home", "Spider Man No Way Home"},
			{"Ocean's Eleven", "Oceans.Eleven", "Oceans Eleven"},
			{"Fast & Furious", "Fast.and.Furious", "Fast and Furious"},
			{"Monsters, Inc.", "Monsters.Inc", "Monsters Inc"},
			{"Amélie", "Amelie", "Amelie"},
			{"Grey's Anatomy", "Greys.Anatomy", "Greys Anatomy"},
			{"Law & Order", "Law.and.Order", "Law and Order"},
			{"Star Trek: Discovery", "Star.Trek.Discovery", "Star Trek Discovery"},
			{"S.W.A.T.", "SWAT", "SWAT"},
			{"Jazz", "Jazz", "Jazz"},
			{"1899", "1899", "1899"},
			{"...And Justice for All", "And.Justice.for.All", "And Justice for All"},
			{"Severance", "Severance", "Severance"},
		} {
			movie := newTestMovie(t, f.app.store, moviecatalog.MovieInput{Title: tc.title, Year: year, RuntimeMinutes: &runtime})
			add(tc.release+".2022.1080p.WEB-DL.H264-Test", 2000, nil)
			episode := seedTitleFeedEpisode(f, tc.title, year, "", int64(movie.ID)+1000)
			release := tc.release + ".2022.S01E02.1080p.WEB-DL.H264-Test"
			add(release, 5000, nil)
			movieQueries := acquisition.MovieQueries(acquisition.Movie{Title: tc.title, Year: year}, caps, nil, nil)
			tvQueries := acquisition.TVEpisodeQueries(acquisition.TVEpisode{Title: tc.title, Season: 1, Episode: 2}, caps, nil, nil)
			if len(movieQueries) != 1 || movieQueries[0].Get("q") != tc.query+" 2022" ||
				len(tvQueries) != 1 || tvQueries[0].Get("q") != tc.query+" S01E02" {
				t.Errorf("search text for %q: movie %v, TV %v", tc.title, movieQueries, tvQueries)
			}
			if !evaluate.MatchesMovie(arr.Engine{}, tc.release+".2022.1080p.WEB-DL.H264-Test",
				evaluate.Target{MovieTitle: tc.title, MovieYear: year}) {
				t.Errorf("movie search rejected %q", tc.title)
			}
			if !(arr.Engine{}).MatchTVSingleEpisode(release, tc.title, 1, 2, year) {
				t.Errorf("episode search rejected %q (slot %d)", tc.title, episode.ID)
			}
		}
		for _, tc := range []struct{ title, release string }{
			{"Ocean's Eleven", "Oceans.Eleven.Sequel.2022"},
			{"Harbor Signal", "Harbor.Signal.After.Dark.2022"},
			{"Severance", "Severance.2023"},
		} {
			add(tc.release+".1080p.WEB-DL.H264-Test", 2000, nil)
			add(tc.release+".S01E02.1080p.WEB-DL.H264-Test", 5000, nil)
			if (arr.Engine{}).MatchTVSingleEpisode(tc.release+".S01E02.1080p.WEB-DL.H264-Test", tc.title, 1, 2, year) ||
				evaluate.MatchesMovie(arr.Engine{}, tc.release+".1080p.WEB-DL.H264-Test", evaluate.Target{MovieTitle: tc.title, MovieYear: year}) {
				t.Errorf("search accepted unrelated release %q", tc.release)
			}
		}
		officeUK := seedTitleFeedEpisode(f, "The Office", 2001, "tt0290978", 25_001)
		officeUS := seedTitleFeedEpisode(f, "The Office", 2005, "tt0386676", 25_002)
		ambiguous := add("The.Office.S01E02.1080p.WEB-DL.H264-Test", 5000, nil)
		add("The.Office.2005.S01E02.1080p.WEB-DL.H264-Test", 5000, nil)
		add("The.Office.S01E02.1080p.WEB-DL.H264-Other", 5000, map[string]string{"imdb": "290978"})
		yearTitles := []struct {
			slot    *ent.ItemSlot
			release string
		}{
			{seedTitleFeedEpisode(f, "Doctor Who (2005)", 2005, "", 25_003), "Doctor.Who.2005.S01E02.1080p.WEB-DL.H264-Test"},
			{seedTitleFeedEpisode(f, "The Flash (2014)", 2014, "", 25_004), "The.Flash.2014.S01E02.1080p.WEB-DL.H264-Test"},
			{seedTitleFeedEpisode(f, "The Flash", 1990, "", 25_005), "The.Flash.1990.S01E02.1080p.WEB-DL.H264-Test"},
		}
		for _, tc := range yearTitles {
			add(tc.release, 5000, nil)
		}

		newTestMovie(t, f.app.store, moviecatalog.MovieInput{Title: "The Matrix", Year: 1999, RuntimeMinutes: &runtime, ExternalIDs: []string{"imdb:tt0133093"}})
		var identified []*ent.IndexerDiscoveredRelease
		for n, value := range []string{"0133093", "133093", "tt0133093"} {
			identified = append(identified, add(fmt.Sprintf("Another.Film.1999.1080p.WEB-DL.H264-Ref%d", n), 2000,
				map[string]string{"imdbid": value}))
		}
		unknown := add("Another.Film.1999.1080p.WEB-DL.H264-Unknown", 2000, map[string]string{"imdb": "0", "tmdbid": "0"})
		movies, err := f.app.movieSearch().PrepareFeed(ctx, rows, links)
		f.must(err)
		tv, err := f.app.tvSearch().PrepareFeed(ctx, rows, links)
		f.must(err)
		if movies == nil || tv == nil || movies.EvaluatedTitles != 14 || tv.EvaluatedTitles != 18 {
			t.Fatalf("movie and TV preparation = %+v, %+v", movies, tv)
		}
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := movies.Commit(ctx, tx); err != nil {
				return err
			}
			return tv.Commit(ctx, tx)
		}))
		if reasons := db.IndexerDiscoveredRelease.GetX(ctx, ambiguous.ID).Verdicts[0].Reasons; len(reasons) != 1 || reasons[0] != feedmatch.AmbiguousTitle {
			t.Fatalf("ambiguous release reasons = %v", reasons)
		}
		for _, row := range identified {
			verdicts := db.IndexerDiscoveredRelease.GetX(ctx, row.ID).Verdicts
			if len(verdicts) != 1 {
				t.Fatalf("IMDb reference missed: %v", row.Release.Attributes)
			}
		}
		if len(db.IndexerDiscoveredRelease.GetX(ctx, unknown.ID).Verdicts) != 0 {
			t.Fatal("unknown IMDb or TMDb reference matched a title")
		}
		for _, slot := range []*ent.ItemSlot{officeUK, officeUS} {
			if db.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(slot.ID)).CountX(ctx) != 1 {
				t.Errorf("expected one resolved Office grab for slot %d", slot.ID)
			}
		}
		for _, tc := range yearTitles {
			target := db.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(tc.slot.ID)).WithDownload().OnlyX(ctx)
			if got := target.Edges.Download.ReleaseTitle; got != tc.release {
				t.Errorf("slot %d grabbed %q, want %q", tc.slot.ID, got, tc.release)
			}
		}
	})
}

func seedTitleFeedEpisode(f tvImportFixture, title string, year int, imdb string, fixtureID int64) *ent.ItemSlot {
	f.Helper()
	ctx := f.Context()
	runtime := 42
	series, _, err := tvcatalog.IngestTVSeries(ctx, f.app.store, model.TVCatalogSeries{
		TVDBID: fixtureID, Title: title, Year: &year, IMDbID: imdb,
		Seasons: []model.TVCatalogSeason{{TVDBID: fixtureID, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: fixtureID, Title: "Episode two", Number: 2, RuntimeMin: &runtime},
		}}},
	})
	f.must(err)
	episode, err := f.app.store.TVEpisodeByTVDBID(ctx, fixtureID)
	f.must(err)
	var slot *ent.ItemSlot
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		slot, _, err = tvcatalog.SetTVEpisodeMonitoring(ctx, tx, model.TVMonitoringInput{SeriesID: series.ID, EpisodeID: episode.ID,
			QualityProfileID: f.place.QualityProfileID, RootFolderID: f.place.RootFolderID,
			SlotDefinitionID: f.place.SlotDefinitionID, Path: fmt.Sprintf("shows/title-fixture-%d", fixtureID), Monitored: true})
		return err
	}))
	return slot
}
