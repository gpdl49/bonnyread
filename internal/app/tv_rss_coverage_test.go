package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestTVRSSPackAndRange(t *testing.T) {
	for _, test := range []struct {
		name, coords, driver string
		targets              int
	}{
		{"pack", "S01", "newznab", 3},
		{"range", "S01E01-E02", "newznab", 2},
		{"torrent pack", "S01", "torznab", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, upstream := newTVRSSFixture(t, database, test.driver)
				db := f.app.store.Catalog
				size := int64(1_500_000_000 * max(1, test.targets))
				if test.targets == 0 {
					size = 4_500_000_000
				}
				row := db.Indexer.GetX(f.ctx, f.indexerID)
				pack, url := tvRSSOffer(row, 1, "Quiet.Harbor."+test.coords+".1080p.WEB-DL.H264-Test", size, upstream)
				duplicate, duplicateURL := tvRSSOffer(row, 2, pack.Release.Title, size, upstream)
				plan, err := f.app.tvSearch().PrepareFeed(f.ctx, []*ent.IndexerDiscoveredRelease{pack, duplicate},
					map[string]string{"1": url, "2": duplicateURL})
				if err != nil || plan == nil {
					t.Fatalf("prepare RSS coverage: %v", err)
				}
				if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error { return plan.Commit(f.ctx, tx) }); err != nil {
					t.Fatal(err)
				}
				if got := db.DownloadTarget.Query().CountX(f.ctx); got != test.targets {
					t.Fatalf("targets = %d, want %d; decisions %v", got, test.targets, db.GrabDecision.Query().AllX(f.ctx))
				}
				if test.targets == 0 {
					for _, d := range db.GrabDecision.Query().AllX(f.ctx) {
						if d.Verdict != grabdecision.VerdictRejected || !slices.Contains(d.Codes, tv.TVTorrentPackUnsupported) {
							t.Fatalf("torrent pack decision = %+v", d)
						}
					}
					if db.GrabDecision.Query().CountX(f.ctx) != 2 {
						t.Fatal("both unsupported releases need a decision")
					}
				} else if db.TVPackDownload.Query().CountX(f.ctx) != 1 {
					t.Fatal("one pack download must own the selected targets")
				}
			})
		})
	}
}

func TestTVRSSSpecialOutsideWanted(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, upstream := newTVRSSFixture(t, database, "newznab")
		db := f.app.store.Catalog
		placement := db.TitleSlot.Query().OnlyX(f.ctx)
		libraryTitle := db.Title.GetX(f.ctx, placement.TitleID)
		seriesID := *libraryTitle.EntityID
		season := db.Entity.Create().SetKind("season").SetTitle("Specials").SetCleanTitle("specials").SetSortTitle("Specials").
			SetParentID(seriesID).SetNumber(0).SetCatalogState("complete").SaveX(f.ctx)
		episode := db.Item.Create().SetKind("episode").SetTitle("Special").SetCleanTitle("special").SetSortKey(2).
			SetContainerID(season.ID).SetRuntimeMin(42).SetCatalogState("complete").SetReleaseAt(time.Now().Add(-48 * time.Hour)).SaveX(f.ctx)
		db.EpisodeInfo.Create().SetItemID(episode.ID).SetSeasonID(season.ID).SetSeasonNumber(0).SetEpisodeNumber(2).ExecX(f.ctx)

		err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
			_, _, err := tvcatalog.SetTVEpisodeMonitoring(f.ctx, tx, model.TVMonitoringInput{
				SeriesID: seriesID, EpisodeID: episode.ID, RootFolderID: placement.RootFolderID,
				QualityProfileID: placement.QualityProfileID, SlotDefinitionID: placement.SlotDefinitionID,
				Path: placement.Path, Monitored: true,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		q := db.ItemSlot.Query().Where(itemslot.ItemIDEQ(episode.ID))
		tv.WithSearchSlot(q)
		slot := q.OnlyX(f.ctx)
		if slot.Edges.TitleSlot.Edges.Title.IncludeSpecials || tv.EligibleSearch(slot, time.Now()) {
			t.Fatal("the monitored special must stay outside normal wanted searches")
		}
		row := db.Indexer.GetX(f.ctx, f.indexerID)
		release, url := tvRSSOffer(row, 1, "Quiet.Harbor.S00E02.1080p.WEB-DL.H264-Test", 1_500_000_000, upstream)
		plan, err := f.app.tvSearch().PrepareFeed(f.ctx, []*ent.IndexerDiscoveredRelease{release}, map[string]string{"1": url})
		if err != nil || plan == nil {
			t.Fatalf("prepare special: %v", err)
		}
		if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error { return plan.Commit(f.ctx, tx) }); err != nil {
			t.Fatal(err)
		}
		if got := db.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(slot.ID)).CountX(f.ctx); got != 1 {
			t.Fatalf("special targets = %d; decisions %v", got, db.GrabDecision.Query().AllX(f.ctx))
		}
	})
}

func TestTVRSSRaceAcrossIndexers(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, upstream := newTVRSSFixture(t, database, "newznab")
		db := f.app.store.Catalog
		enabled := true
		second, _, err := f.app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Second TV feed", Driver: "newznab", BaseUrl: upstream, EnableRss: &enabled})
		if err != nil {
			t.Fatal(err)
		}
		var plans []*managed.PreparedDiscovered
		for _, id := range []string{f.indexerID, second.Id.String()} {
			row, url := tvRSSOffer(db.Indexer.GetX(f.ctx, id), 1, "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test", 1_500_000_000, upstream)
			plan, err := f.app.tvSearch().PrepareFeed(f.ctx, []*ent.IndexerDiscoveredRelease{row}, map[string]string{"1": url})
			if err != nil || plan == nil {
				t.Fatalf("prepare feed: %v", err)
			}
			plans = append(plans, plan)
		}
		start, finished := make(chan struct{}), make(chan error, 3)
		offer := f.offer("Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Search", model.ProtocolUsenet, upstream+"/search.nzb", time.Now())
		offer.Release.Attributes = map[string]string{"tvdbid": "101"}
		offer = tv.NewCandidate(offer.Key, offer.IndexerID, offer.Release, pendinggrab.SourceAutomatic, time.Now())
		go func() {
			<-start
			finished <- f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
				_, err := f.app.tvSearch().AutograbEpisode(f.ctx, tx, f.slots[1], grabdecision.SourceAutomatic, []tv.Candidate{offer}, time.Now())
				return err
			})
		}()
		for _, plan := range plans {
			go func() {
				<-start
				finished <- f.app.store.Transact(f.ctx, func(tx *store.Tx) error { return plan.Commit(f.ctx, tx) })
			}()
		}
		close(start)
		for range 3 {
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
		}
		if got := db.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(f.slots[1])).CountX(f.ctx); got != 1 {
			t.Fatalf("episode targets = %d", got)
		}
		if jobs := tvSubmitJobs(t, f.app, f.ctx); len(jobs) != 1 {
			t.Fatalf("submit jobs = %v", jobs)
		}
	})
}

func newTVRSSFixture(t *testing.T, database store.DatabaseConfig, driver string) (*tvGrabFixture, string) {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	f := newTVGrabFixture(t, database, server.URL)
	f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetDriver(indexer.Driver(driver)).SetEnableRss(true).ExecX(f.ctx)
	return f, server.URL
}

func tvRSSOffer(row *ent.Indexer, id int, title string, size int64, upstream string) (*ent.IndexerDiscoveredRelease, string) {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d/%s", id, title))))
	release := acquisition.Release{Key: key, Title: title, Size: size, Categories: []int{5000}, Protocol: managed.IndexerProtocol(row)}
	discovered := &ent.IndexerDiscoveredRelease{ID: id, IndexerID: row.ID, ReleaseKey: managed.ManagedResultID(row.ID, key),
		DiscoveredAt: time.Now().UTC(), Release: release}
	discovered.Edges.Indexer = row
	return discovered, upstream + "/episode"
}

func TestRSSGapQueuesAutomaticCatchup(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx := f.Context()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><limits max="100"/><searching><search available="yes" supportedParams="q"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
			case "search":
				fmt.Fprintf(w, `<rss><channel><item><guid>old-release</guid><title>Other.Series.S01E01.1080p.WEB-DL</title><pubDate>%s</pubDate><enclosure url="/api?t=get" length="1500000000"/></item></channel></rss>`,
					time.Now().Add(-25*time.Hour).UTC().Format(time.RFC1123Z))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(upstream.Close)
		enabled := true
		index, _, err := f.app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Gap fixture", Driver: "newznab", BaseUrl: upstream.URL,
			EnableRss: &enabled, Limits: &gen.IndexerLimits{QueryLimit: 12, QueryWindow: "day"}})
		f.must(err)
		state, err := managed.IndexerState(ctx, f.app.store.Catalog, index.Id.String())
		f.must(err)
		state.Update().SetRssGUID("missing-cursor").SetRssPublishedAt(time.Now().Add(-48 * time.Hour)).ExecX(ctx)
		job, err := f.app.schedules().RunNow(ctx, managed.RSSScheduleKey(index.Id.String()))
		f.must(err)
		runTVAutomationJob(f, job, f.app.managed.RSSWorker())
		state = f.app.store.Catalog.IndexerState.GetX(ctx, state.ID)
		if !state.RssGap {
			t.Fatal("poll did not report a gap after hitting the age cap")
		}
		issues, err := f.app.managed.IndexerHealth().Run(ctx)
		f.must(err)
		if !slices.ContainsFunc(issues, func(issue health.Issue) bool {
			return issue.Code == "indexer_rss_gap" && issue.Subject == index.Id.String()
		}) {
			t.Fatalf("RSS gap health issues = %+v", issues)
		}
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerEvaluateArgs{}.Kind(), ""),
			f.app.managed.EvaluateWorker(f.app.movieSearch().PrepareFeed, f.app.tvSearch().PrepareFeed))
		intent := f.app.store.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(f.slot.ItemID)).OnlyX(ctx)
		if intent.Lane != searchintent.LaneBacklog || intent.Reason != "rss_gap" || intent.State != searchintent.StateQueued {
			t.Fatalf("catch-up intent = %+v", intent)
		}
		reset := time.Now().Add(2 * time.Hour).Truncate(time.Microsecond)
		f.app.managed.SetBudgetForTest(func(_ context.Context, _ string, class string) (int, time.Time, error) {
			if class == "interactive" {
				return -1, time.Time{}, fmt.Errorf("catch-up tried the interactive budget")
			}
			return 0, reset, nil
		})
		budgets, err := f.app.managed.SearchBudgets(ctx)
		f.must(err)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}))
		intent = f.app.store.Catalog.SearchIntent.GetX(ctx, intent.ID)
		if intent.State != searchintent.StateQueued || intent.NotBefore == nil || !intent.NotBefore.Equal(reset) {
			t.Fatalf("catch-up ignored the automatic quota: %+v", intent)
		}

		// A successful intervening poll clears the gap state. A new gap soon
		// after this slot searched must still obey the 24-hour cooldown.
		f.app.store.Catalog.SearchIntent.UpdateOneID(intent.ID).SetState(searchintent.StateDone).ClearDedupeKey().ExecX(ctx)
		f.app.store.Catalog.SearchLedger.Create().SetItemID(f.slot.ItemID).
			SetSlotDefinitionID(f.slot.SlotDefinitionID).SetLastSearchedAt(f.app.clock().Add(-30 * time.Minute)).ExecX(ctx)
		state.Update().SetRssGap(false).ExecX(ctx)
		job, err = f.app.schedules().RunNow(ctx, managed.RSSScheduleKey(index.Id.String()))
		f.must(err)
		runTVAutomationJob(f, job, f.app.managed.RSSWorker())
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerEvaluateArgs{}.Kind(), ""),
			f.app.managed.EvaluateWorker(f.app.movieSearch().PrepareFeed, f.app.tvSearch().PrepareFeed))
		if n := f.app.store.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(f.slot.ItemID)).CountX(ctx); n != 1 {
			t.Fatalf("second gap created another search for a recently searched slot: %d intents", n)
		}
	})
}

func TestRSSCatchupQueueDoesNotHideUserSearch(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx := f.Context()
		var user int64
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			const insertItems = `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<600)
				INSERT INTO items (created_at,updated_at,kind,title,clean_title,sort_key,catalog_state)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','Catchup '||n,'catchup '||n,n,'complete' FROM seq`
			if _, err := tx.SQL.ExecContext(ctx, insertItems); err != nil {
				return err
			}
			const insertIntents = `INSERT INTO search_intents (created_at,updated_at,item_id,slot_definition_id,lane,reason,dedupe_key)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,id,?,'backlog','rss_gap','catchup:'||id FROM items
				WHERE clean_title LIKE 'catchup %'`
			if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), insertIntents), f.slot.SlotDefinitionID); err != nil {
				return err
			}
			row, err := tx.Catalog.SearchIntent.Create().SetItemID(f.slot.ItemID).SetSlotDefinitionID(f.slot.SlotDefinitionID).
				SetLane(searchintent.LaneUser).SetDedupeKey("user-search").Save(ctx)
			if err == nil {
				user = row.ID
			}
			return err
		}))
		f.app.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) {
			return -1, time.Time{}, nil
		})
		budgets, err := f.app.managed.SearchBudgets(ctx)
		f.must(err)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}))
		row := f.app.store.Catalog.SearchIntent.GetX(ctx, user)
		if row.State != searchintent.StateDispatched || row.SearchID == nil {
			t.Fatalf("600 backlog intents hid the user search: %+v", row)
		}
	})
}
