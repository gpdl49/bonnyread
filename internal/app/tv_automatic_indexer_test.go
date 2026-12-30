package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

func TestTVAutomaticIndexerImport(t *testing.T) {
	for _, driver := range []string{"newznab", "torznab", "rss", "cardigann"} {
		t.Run(driver, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				checkTVAutomaticIndexerImport(t, database, driver)
			})
		})
	}
}

func checkTVAutomaticIndexerImport(t *testing.T, database store.DatabaseConfig, driver string) {
	t.Helper()
	ctx := t.Context()
	fixture := newTVImportFixture(t, database)
	fixture.app.store.Catalog.Item.UpdateOneID(fixture.slot.ItemID).SetRuntimeMin(42).ExecX(ctx)
	var f *tvWorkerFixture
	torrent := driver == "torznab" || driver == "cardigann"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("t") == "caps":
			fmt.Fprint(w, `<caps><limits max="100"/><searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
		case r.URL.Query().Get("t") == "get":
			if driver == "rss" {
				fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic</segment></segments></file></nzb>`)
			} else {
				f.serveIndexer(w, r)
			}
		case r.URL.Path == "/episode.torrent":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			fmt.Fprintf(w, "d4:infod6:lengthi13e4:name%d:%s12:piece lengthi16384e6:pieces20:01234567890123456789ee", len(tvImportFile), tvImportFile)
		case r.URL.Path == "/browse":
			fmt.Fprintf(w, `<table class="list"><tr class="row"><td class="cat" data-cat="8"></td><td><a class="name" href="/details?id=1">%s</a><a class="get" href="/episode.torrent">get</a></td><td class="size">1.5 GB</td><td class="date">%d</td><td class="seeds">7</td></tr></table>`, tvImportRelease, time.Now().Unix())
		case r.URL.Path == "/rss" || r.URL.Query().Get("t") == "tvsearch":
			link, contentType := "/api?t=get&amp;id=episode", "application/x-nzb"
			if torrent {
				link, contentType = "/episode.torrent", "application/x-bittorrent"
			}
			fmt.Fprintf(w, `<rss version="2.0"><channel><item><guid>episode</guid><title>%s</title><enclosure url="%s" type="%s" length="1500000000"/><attr name="category" value="5000"/><attr name="seeders" value="7"/><attr name="minimumratio" value="2.5"/><attr name="minimumseedtime" value="123"/><attr name="minimumseedtimepack" value="456"/><attr name="private" value="1"/></item></channel></rss>`, tvImportRelease, link, contentType)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	config := gen.IndexerCreate{Name: "TV automation " + driver, Driver: gen.IndexerDriver(driver), BaseUrl: upstream.URL,
		ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)}
	if driver == "rss" {
		enabled := true
		config.EnableRss = &enabled
		config.Settings = &map[string]string{"url": upstream.URL + "/rss", "protocol": "usenet"}
		config.ApiKey = nullable.Nullable[string]{}
	}
	if driver == "cardigann" {
		prefix, _, _ := strings.Cut(sandpiperDefinition, "settings:\n")
		_, search, _ := strings.Cut(sandpiperDefinition, "\nsearch:\n")
		_, caps, _ := strings.Cut(sandpiperDefinition, "\ncaps:\n")
		caps, _, _ = strings.Cut(caps, "\nlogin:\n")
		definition := prefix + "caps:\n" + caps + "\nsearch:\n" + search
		definition = strings.Replace(definition, "type: private", "type: public", 1)
		storeTestDefinitions(t, fixture.app, map[string]string{"sandpiper.yml": definition})
		id := "sandpiper"
		config.DefinitionId = &id
		config.ApiKey = nullable.Nullable[string]{}
	}
	f = newTVWorkerServices(fixture)
	f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetEnableAutoSearch(false).ExecX(ctx)
	indexer, _, err := f.app.CreateIndexer(ctx, config)
	f.must(err)
	var fake *qbtest.Server
	if torrent {
		fake = qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
	}
	if driver == "rss" {
		key := managed.RSSScheduleKey(indexer.Id.String())
		now := time.Now()
		f.app.store.Catalog.Schedule.Update().Where(schedule.IDNEQ(key)).SetNextRunAtMs(now.Add(time.Hour).UnixMilli()).ExecX(ctx)
		f.app.store.Catalog.Schedule.UpdateOneID(key).SetNextRunAtMs(now.Add(-time.Minute).UnixMilli()).ExecX(ctx)
		_, err := f.app.schedules().Dispatch(ctx)
		f.must(err)
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerRSSArgs{}.Kind(), ""), f.app.managed.RSSWorker())
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerEvaluateArgs{}.Kind(), ""),
			f.app.managed.EvaluateWorker(f.app.movieSearch().PrepareFeed, f.app.tvSearch().PrepareFeed))
	} else {
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.QueueItemSearch(ctx, tx, f.slot.ItemID, searchintent.LaneBacklog, "missing", nil)
			return err
		}))
		budgets, err := f.app.managed.SearchBudgets(ctx)
		f.must(err)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}))
		runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), workflow.TVSearchAction), &worker{app: f.app})
	}
	f.row, err = f.app.store.Catalog.Download.Query().Only(ctx)
	if err != nil {
		for _, d := range f.app.store.Catalog.GrabDecision.Query().AllX(ctx) {
			t.Logf("decision %s %s %v", d.Title, d.Verdict, d.Codes)
		}
		t.Fatalf("no episode download: %v; searches %v", err, f.app.store.Catalog.IndexerSearch.Query().AllX(ctx))
	}
	runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), workflow.TVSubmitAction), &worker{app: f.app})
	if torrent {
		dir := filepath.Join(f.app.downloadDir, qbittorrent.Category, f.row.ID)
		f.must(os.MkdirAll(dir, 0700))
		f.must(os.WriteFile(filepath.Join(dir, tvImportFile), []byte(tvImportContent), 0600))
		fake.SetContentPath(dir)
		fake.SetState("uploading", 1, 0)
		if _, adds, _ := fake.Counts(); adds != 1 {
			t.Fatalf("torrent adds = %d", adds)
		}
	} else {
		f.finish(tvImportFile)
		if adds := f.count("addfile"); adds != 1 {
			t.Fatalf("NZBFast adds = %d", adds)
		}
	}
	runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), workflow.TVObserveAction), &worker{app: f.app})
	runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), workflow.TVImportAction), &worker{app: f.app})
	row := f.want(download.PhaseImported, "library_file_recorded")
	if got, err := os.ReadFile(filepath.Join(f.library, row.LibraryPath)); err != nil || string(got) != tvImportContent {
		t.Fatalf("imported episode at %q: %v", row.LibraryPath, err)
	}
	if links := f.app.store.Catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDEQ(f.slot.ID)).CountX(ctx); links != 1 {
		t.Fatalf("episode file links = %d", links)
	}
}

func queuedTVAutomationJob(f *tvWorkerFixture, kind, action string) int64 {
	f.Helper()
	query := river.NewJobListParams().Kinds(kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStatePending)
	if action != "" {
		query = query.Where("args ->> 'action' = @action", river.NamedArgs{"action": action})
	}
	jobs, err := f.app.store.Queue.JobList(f.Context(), query)
	f.must(err)
	if len(jobs.Jobs) != 1 {
		f.Fatalf("found %d jobs for %s/%s, want 1, decisions: %v", len(jobs.Jobs), kind, action,
			f.app.store.Catalog.GrabDecision.Query().AllX(f.Context()))
	}
	return jobs.Jobs[0].ID
}

func runTVAutomationJob[T river.JobArgs](f *tvWorkerFixture, id int64, worker interface {
	Work(context.Context, *river.Job[T]) error
}) {
	f.Helper()
	ctx := f.Context()
	_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?"), id)
	f.must(err)
	row, err := f.app.store.Queue.JobGet(ctx, id)
	f.must(err)
	job := &river.Job[T]{JobRow: row}
	f.must(json.Unmarshal(row.EncodedArgs, &job.Args))
	f.must(worker.Work(f.workCtx, job))
}
