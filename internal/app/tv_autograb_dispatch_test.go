package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// tvGrabFixture is one monitored, aired three-episode season with a
// WEB-DL/Blu-ray profile and one Newznab indexer at upstream.
type tvGrabFixture struct {
	h         *identityHarness
	app       *App
	ctx       context.Context
	slots     map[int]int64
	items     map[int]int64
	indexerID string
}

func newTVGrabFixture(t *testing.T, database store.DatabaseConfig, upstream string) *tvGrabFixture {
	t.Helper()
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	app := h.core
	ctx := httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "fixture-owner", Grants: []string{"*"}})
	db := app.store.Catalog
	aired := "2021-01-03"
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &aired},
			{TVDBID: 303, Title: "Third", Number: 3, AirDate: &aired},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	season, err := app.store.TVSeason(ctx, series.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	f := &tvGrabFixture{h: h, app: app, ctx: ctx, slots: map[int]int64{}, items: map[int]int64{}}
	rows := db.EpisodeInfo.Query().Where(episodeinfo.SeasonIDEQ(season.ID)).Order(episodeinfo.ByEpisodeNumber()).AllX(ctx)
	for i, row := range rows {
		db.Item.UpdateOneID(row.ID).SetRuntimeMin(42).SaveX(ctx)
		if _, err := app.setTVEpisodeMonitoring(ctx, strconv.FormatInt(series.ID, 10), strconv.FormatInt(row.ID, 10), true); err != nil {
			t.Fatal(err)
		}
		f.items[i+1] = row.ID
		f.slots[i+1] = db.ItemSlot.Query().Where(itemslot.ItemIDEQ(row.ID)).OnlyIDX(ctx)
	}
	placement := db.TitleSlot.Query().OnlyX(ctx)
	db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").SaveX(ctx)
	priority := 1
	index, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: upstream, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey), Priority: &priority})
	if err != nil {
		t.Fatal(err)
	}
	f.indexerID = index.Id.String()
	return f
}

func (f *tvGrabFixture) offer(name string, protocol model.ReleaseProtocol, link string, now time.Time) tv.Candidate {
	key := hex.EncodeToString([]byte(name))
	return tv.NewCandidate(managed.ManagedResultID(f.indexerID, key), f.indexerID, acquisition.Release{
		Key: key, Title: name, Size: 1_500_000_000, Download: link, Protocol: protocol, PublishedAt: now,
	}, pendinggrab.SourceAutomatic, now)
}

func (f *tvGrabFixture) grab(t *testing.T, episode int, source grabdecision.Source, at time.Time, offered ...tv.Candidate) tv.AutograbResult {
	t.Helper()
	var result tv.AutograbResult
	if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
		var err error
		result, err = f.app.tvSearch().AutograbEpisode(f.ctx, tx, f.slots[episode], source, offered, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func (f *tvGrabFixture) decision(t *testing.T, c tv.Candidate) *ent.GrabDecision {
	t.Helper()
	row, err := f.app.store.Catalog.GrabDecision.Query().Where(grabdecision.ReleaseKeyEQ(c.Key)).Order(ent.Desc(grabdecision.FieldID)).First(f.ctx)
	if err != nil {
		t.Fatalf("decision for %s: %v", c.Release.Title, err)
	}
	return row
}

// TestTVAutograbTorrentCommit covers the torrent branch of commitTVGrab: a
// selected single-episode torrent is refused while no torrent client is
// configured, and once one is, it is claimed for the selected client with
// the seed obligation and submitted to it (DLD-023, EVL-093).
func TestTVAutograbTorrentCommit(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		f := newTVGrabFixture(t, database, server.URL)
		now := time.Now().UTC().Truncate(time.Second)
		magnet := "magnet:?xt=urn:btih:" + qbtest.Hash
		torrent := f.offer("Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test", model.ProtocolTorrent, magnet, now)

		if result := f.grab(t, 1, grabdecision.SourceAutomatic, now, torrent); len(result.Grabbed) != 0 {
			t.Fatalf("grabbed without a torrent client: %+v", result)
		}
		if got := f.decision(t, torrent); got.Verdict == grabdecision.VerdictGrabbed || !slices.Contains(got.Codes, acquisition.TorrentClientUnavailable) {
			t.Fatalf("decision without a client = %+v", got)
		}

		fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
		result := f.grab(t, 1, grabdecision.SourceAutomatic, now.Add(time.Minute), torrent)
		if len(result.Grabbed) != 1 {
			t.Fatalf("torrent grab = %+v", result)
		}
		row := result.Grabbed[0]
		if row.TorrentTarget == "" || row.SeedObligation == nil || row.NzbURL != magnet || row.ReleaseID != torrent.Key {
			t.Fatalf("torrent download = %+v", row)
		}
		if n := f.app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
			downloadtarget.ItemSlotIDEQ(f.slots[1])).CountX(f.ctx); n != 1 {
			t.Fatalf("download targets = %d", n)
		}
		jobs := tvSubmitJobs(t, f.app, f.ctx)
		if len(jobs) != 1 || jobs[0].Target != row.ID || jobs[0].TorrentTarget != row.TorrentTarget {
			t.Fatalf("submit jobs = %+v", jobs)
		}
		if got := f.decision(t, torrent); got.Verdict != grabdecision.VerdictGrabbed || got.DownloadID == nil || *got.DownloadID != row.ID {
			t.Fatalf("decision = %+v", got)
		}
	})
}

// TestTVFailedGrabPromotesFallback covers EVL-058 and EVL-079 for TV: a
// failed grab blocklists its release and re-evaluates the season's holds
// at once, so the Fallback hold is grabbed without a new search.
func TestTVFailedGrabPromotesFallback(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		f := newTVGrabFixture(t, database, server.URL)
		now := time.Now().UTC().Truncate(time.Second)
		link := func(name string) string { return server.URL + "/getnzb/" + hex.EncodeToString([]byte(name)) + ".nzb" }
		webName, blurayName := "Quiet.Harbor.S01E03.1080p.WEB-DL.H264-Test", "Quiet.Harbor.S01E03.1080p.BluRay.H264-Test"
		web := f.offer(webName, model.ProtocolUsenet, link(webName), now)
		bluray := f.offer(blurayName, model.ProtocolUsenet, link(blurayName), now)
		result := f.grab(t, 3, grabdecision.SourceAutomatic, now, web, bluray)
		if len(result.Grabbed) != 1 || result.Grabbed[0].ReleaseID != bluray.Key {
			t.Fatalf("first grab = %+v", result)
		}
		holds := f.app.store.Catalog.PendingGrab.Query().AllX(f.ctx)
		if len(holds) != 1 || holds[0].ReleaseKey != web.Key || holds[0].Reason != pendinggrab.ReasonFallback {
			t.Fatalf("holds = %+v", holds)
		}
		failed := result.Grabbed[0]
		before := len(tvResolveJobs(t, f.app, f.ctx))
		if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
			updated, _, err := tvcatalog.RecordTVObservation(f.ctx, tx, failed.ID, failed.Version,
				store.TVObservation{Phase: download.PhaseFailed, Detail: "download_failed"})
			if err != nil {
				return err
			}
			if err := f.app.tvSearch().GrabEnded(f.ctx, tx, updated); err != nil {
				return err
			}
			// An automatic grab's failure searches its targets again
			// (DLD-089 step 4); an interactive one does not.
			if err := f.app.tvSearch().Redownload(f.ctx, tx, updated, "someone"); err != nil {
				return err
			}
			if n := tx.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(f.ctx); n != 0 {
				t.Errorf("interactive failure queued %d redownloads", n)
			}
			return f.app.tvSearch().Redownload(f.ctx, tx, updated, "")
		}); err != nil {
			t.Fatal(err)
		}
		if n := f.app.store.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(failed.ID)).CountX(f.ctx); n != 1 {
			t.Fatalf("blocklist rows = %d", n)
		}
		if n := f.app.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(f.ctx); n != 1 {
			t.Fatalf("redownload intents = %d", n)
		}
		if jobs := tvResolveJobs(t, f.app, f.ctx); len(jobs) <= before {
			t.Fatalf("no resolve scheduled: %+v", jobs)
		}
		// The resolve job grabs the Fallback hold.
		result = f.grab(t, 3, grabdecision.SourceResolve, now.Add(time.Minute))
		if len(result.Grabbed) != 1 || result.Grabbed[0].ReleaseID != web.Key {
			t.Fatalf("resolve = %+v", result)
		}

		// A configuration failure blocklists nothing but still resolves.
		if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
			row := result.Grabbed[0]
			updated, _, err := tvcatalog.RecordTVObservation(f.ctx, tx, row.ID, row.Version,
				store.TVObservation{Phase: download.PhaseFailed, Detail: "nzb_fetch_unavailable"})
			if err != nil {
				return err
			}
			return f.app.tvSearch().GrabEnded(f.ctx, tx, updated)
		}); err != nil {
			t.Fatal(err)
		}
		if n := f.app.store.Catalog.Blocklist.Query().CountX(f.ctx); n != 1 {
			t.Fatalf("configuration failure blocklisted: %d rows", n)
		}
	})
}

// TestTVQueueSearchAutograbs covers the dispatch side: a TV search the
// search queue started grabs through the TV grab transaction and reports
// the grab as the intent's outcome (DLD-110, DLD-118, EVL-093).
func TestTVQueueSearchAutograbs(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch q.Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
			case "tvsearch":
				fmt.Fprintf(w, `<rss><channel>
					<item><guid>pilot</guid><title>Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=pilot&amp;apikey=%s" length="1500000000"/><attr name="category" value="5000"/><attr name="size" value="1500000000"/></item>
				</channel></rss>`, syntheticIndexerKey)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(upstream.Close)
		f := newTVGrabFixture(t, database, upstream.URL)
		ctx := f.ctx
		if err := f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.QueueItemSearch(ctx, tx, f.items[1], searchintent.LaneBacklog, "missing", nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		f.app.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) { return -1, time.Time{}, nil })
		budgets, err := f.app.managed.SearchBudgets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		intent := f.app.store.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(f.items[1])).OnlyX(ctx)
		if intent.State != searchintent.StateDispatched || intent.SearchID == nil {
			t.Fatalf("intent = %+v", intent)
		}
		if err := f.app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := f.app.Stop(stop); err != nil {
				t.Error(err)
			}
		})
		waitForTVSearch(t, f.app, *intent.SearchID, tvsearch.StateSucceeded)
		downloads := f.app.store.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(f.slots[1]))).AllX(ctx)
		if len(downloads) != 1 || downloads[0].ReleaseTitle != "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test" {
			for _, d := range f.app.store.Catalog.GrabDecision.Query().AllX(ctx) {
				t.Logf("decision %s %s %v", d.Title, d.Verdict, d.Codes)
			}
			t.Fatalf("downloads = %+v", downloads)
		}
		done := f.app.store.Catalog.SearchIntent.GetX(ctx, intent.ID)
		if done.State != searchintent.StateDone || done.Outcome == nil || !slices.Contains(done.Outcome.Grabbed, downloads[0].ID) {
			t.Fatalf("finished intent = %+v", done)
		}
	})
}

func tvSubmitJobs(t *testing.T, app *App, ctx context.Context) []workflow.Args {
	t.Helper()
	var out []workflow.Args
	listed, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range listed.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.Action == workflow.TVSubmitAction {
			out = append(out, args)
		}
	}
	return out
}
