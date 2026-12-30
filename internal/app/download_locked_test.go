package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvkind "github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river/rivertest"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestLockedNZBFastRedownload(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		tv, legacy, allLocked bool
	}{
		{name: "movie"},
		{name: "episode after upgrade", tv: true, legacy: true},
		{name: "all candidates locked", allLocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				checkLockedNZBFastRedownload(t, database, tc.tv, tc.legacy, tc.allLocked)
			})
		})
	}
}

func checkLockedNZBFastRedownload(t *testing.T, database store.DatabaseConfig, tv, legacy, allLocked bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	releaseSize := int64(6 << 30)
	titles := []string{webAlpha, webBeta, "Lantern.Harbor.2024.1080p.WEB-DL.H264-Gamma", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Delta"}
	category, caps := "2000", `<movie-search available="yes" supportedParams="q,year,tmdbid"/>`
	if tv {
		releaseSize = 1_500_000_000
		titles = []string{"Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Alpha", "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Beta"}
		category, caps = "5000", `<tv-search available="yes" supportedParams="q,tvdbid,season,ep"/>`
	}
	var mu sync.Mutex
	var mirrorSearches atomic.Int32
	var fetched, added, removed []string
	rows := map[string]bool{}
	provider := func(mirror bool) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch q := r.URL.Query(); q.Get("t") {
			case "caps":
				fmt.Fprintf(w, `<caps><limits max="100"/><searching>%s</searching><categories><category id=%q name="fixture"/></categories></caps>`, caps, category)
			case "movie", "tvsearch", "search":
				if mirror {
					mirrorSearches.Add(1)
				}
				fmt.Fprint(w, `<rss><channel>`)
				for i, title := range titles {
					key := fmt.Sprintf("fixture-%d", i)
					if mirror {
						if i > 0 {
							break
						}
						key = "mirror-copy"
					}
					fmt.Fprintf(w, `<item><guid>%s</guid><title>%s</title><pubDate>%s</pubDate><enclosure url="/api?t=get&amp;id=%s" length="%d"/><attr name="category" value=%q/></item>`, key, title, time.Now().UTC().Format(http.TimeFormat), key, releaseSize, category)
				}
				fmt.Fprint(w, `</channel></rss>`)
			case "get":
				mu.Lock()
				fetched = append(fetched, q.Get("id"))
				mu.Unlock()
				fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic</segment></segments></file></nzb>`)
			default:
				http.Error(w, "unsupported fixture query", http.StatusBadRequest)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}
	primary, mirror := provider(false), provider(true)
	f := newTVGrabFixture(t, database, primary.URL)
	var itemID int64
	root := f.app.downloadDir
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := req.URL.Query()
		mode := q.Get("mode")
		if q.Get("name") == "delete" {
			marker := q.Get("value")
			if mode != "history" || q.Get("del_files") != "1" || !rows[marker] {
				t.Error("incorrect disposition or deletion of a different item")
			}
			removed = append(removed, marker)
			delete(rows, marker)
			fmt.Fprint(w, `{"status":true}`)
			return
		}
		switch mode {
		case "version":
			fmt.Fprintf(w, `{"nzbfast":%q}`, nzbfast.Version)
		case "get_config":
			config := tvNZBFastConfig(root, nzbfast.TVCategory)
			if !tv {
				config = strings.ReplaceAll(config, nzbfast.TVCategory, nzbfast.MovieCategory)
			}
			fmt.Fprint(w, config)
		case "status":
			fmt.Fprint(w, `{"status":{"diskspace1":100}}`)
		case "addfile":
			marker := q.Get("nzbname")
			rows[marker] = allLocked || len(added) == 0
			added = append(added, marker)
			fmt.Fprintf(w, `{"status":true,"nzo_ids":[%q],"held":[]}`, marker)
		case "queue":
			var queued []string
			for marker, locked := range rows {
				if !locked {
					queued = append(queued, fmt.Sprintf(`{"nzo_id":%q,"filename":%q,"status":"Downloading"}`, marker, marker))
				}
			}
			fmt.Fprintf(w, `{"queue":{"slots":[%s],"noofslots":%d,"noofslots_total":%d}}`, strings.Join(queued, ","), len(queued), len(queued))
		case "history":
			var marker string
			if req.Method == http.MethodGet {
				marker = q.Get("search")
			} else {
				var filter struct {
					IDs string `json:"nzo_ids"`
				}
				if err := json.NewDecoder(req.Body).Decode(&filter); err != nil {
					t.Error(err)
				}
				marker = filter.IDs
			}
			if rows[marker] {
				fmt.Fprintf(w, `{"history":{"slots":[{"nzo_id":%q,"name":%q,"status":"Failed","password_required":true,"fail_action":"password","auto_retry_at":null}],"noofslots":1}}`, marker, marker)
				return
			}
			fmt.Fprint(w, `{"history":{"slots":[],"noofslots":0}}`)
		default:
			http.Error(w, "unsupported fixture query", http.StatusBadRequest)
		}
	}))
	t.Cleanup(daemon.Close)
	f.h.config.NZBFastOrigin = daemon.URL
	f.h.reopen()
	f.app = f.h.core
	app := f.app
	app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetLimits(model.Limits{QueryWindow: "day", GrabWindow: "day"}).ExecX(ctx)
	_, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Mirror", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: mirror.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey),
		Limits: &gen.IndexerLimits{QueryWindow: "day", GrabWindow: "day"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	guid := "fixture-0"
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(guid)))
	candidate := tvkind.NewCandidate(managed.ManagedResultID(f.indexerID, key), f.indexerID, acquisition.Release{
		Key: key, Title: titles[0], Size: releaseSize, Protocol: model.ProtocolUsenet, PublishedAt: now,
		Download: primary.URL + "/api?t=get&id=" + guid,
	}, pendinggrab.SourceAutomatic, now)
	submit, observe := "submit", "observe"
	var firstID string
	if tv {
		itemID = f.items[1]
		submit, observe = workflow.TVSubmitAction, workflow.TVObserveAction
		result := f.grab(t, 1, grabdecision.SourceAutomatic, now, candidate)
		if len(result.Grabbed) != 1 {
			t.Fatalf("initial TV grab = %+v", result)
		}
		firstID = result.Grabbed[0].ID
	} else {
		h := newAutograbHarnessFor(t, app)
		h.useUpgradeProfile()
		itemID = h.movie
		movieCandidate := moviework.NewCandidate(candidate.Key, candidate.IndexerID, candidate.Release, pendinggrab.SourceAutomatic, now.UTC())
		result := h.run(grabdecision.SourceAutomatic, now, movieCandidate)
		if result.Grabbed == nil {
			t.Fatalf("initial movie grab = %+v", result)
		}
		firstID = result.Grabbed.ID
	}
	run := func(action string) {
		t.Helper()
		if err := startIdentityTestJob(t, app, firstID, action).run(rivertest.WorkContext(ctx, app.store.Queue)); err != nil {
			t.Fatal(err)
		}
	}
	run(submit)
	if legacy {
		app.store.Catalog.Download.UpdateOneID(firstID).SetPhase(download.PhaseImportBlocked).SetDetail("password_required").ExecX(ctx)
		f.h.reopen()
		app = f.h.core
	}
	run(observe)
	db := app.store.Catalog
	if n := db.SearchIntent.Query().Where(searchintent.ItemIDEQ(itemID), searchintent.LaneEQ(searchintent.LaneRedownload),
		searchintent.StateEQ(searchintent.StateQueued)).CountX(ctx); n != 1 {
		t.Fatalf("queued redownloads before restart = %d", n)
	}
	// No queue workers have run. Reopen on the same database before either
	// cleanup or the persisted redownload dispatch can start.
	f.h.reopen()
	app = f.h.core
	db = app.store.Catalog
	if err := app.store.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.store.Queue.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	}()
	wantAdds, wantRemovals := 2, 1
	if allLocked {
		wantAdds, wantRemovals = downloads.RedownloadLimit, downloads.RedownloadLimit
	}
	waitUntil(t, ctx, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(added) >= wantAdds && len(removed) >= wantRemovals
	})
	failed := db.Download.GetX(ctx, firstID)
	if failed.Phase != download.PhaseFailed || failed.Detail != nzbfast.DetailEncrypted || failed.FailedAt == nil {
		t.Fatalf("first download phase = %s/%s", failed.Phase, failed.Detail)
	}
	waitUntil(t, ctx, func() bool {
		return db.Download.GetX(ctx, firstID).Retention == download.RetentionRemoved
	})
	entry := db.Blocklist.Query().Where(blocklist.DownloadIDEQ(firstID)).OnlyX(ctx)
	if entry.Reason != nzbfast.DetailEncrypted || entry.SizeBytes == nil || *entry.SizeBytes != releaseSize {
		t.Fatalf("first blocklist entry = %s (%v)", entry.Reason, entry.SizeBytes)
	}
	if n := db.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(firstID), downloadevent.TypeEQ("failed")).CountX(ctx); n != 1 {
		t.Fatalf("failure history events = %d", n)
	}
	if n := db.Event.Query().Where(event.TypeEQ(contract.DownloadFailed)).CountX(ctx); n != wantRemovals {
		t.Fatalf("failed notifications = %d, want %d", n, wantRemovals)
	}
	if mirrorSearches.Load() == 0 {
		t.Fatal("the second indexer never offered its copy")
	}
	if allLocked {
		if n := db.Event.Query().Where(event.TypeEQ("search.intent_dropped")).CountX(ctx); n != 1 {
			t.Fatalf("recurrence events = %d", n)
		}
		if n := db.SearchIntent.Query().Where(searchintent.ItemIDEQ(itemID), searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx); n != wantAdds-1 {
			t.Fatalf("total redownloads = %d", n)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(added) != wantAdds || len(fetched) != wantAdds || removed[0] != firstID {
		t.Fatalf("adds = %v, removals = %v", added, removed)
	}
	sort.Strings(fetched)
	for i, key := range fetched {
		if i >= wantAdds || !strings.HasPrefix(key, "fixture-") || i > 0 && key == fetched[i-1] {
			t.Fatalf("fetches repeated or included the indexer mirror: %v", fetched)
		}
	}
}

func TestNZBFastQueuePasswordHintCanImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f := newTVWorkerFixture(t, db)
		f.run(workflow.TVSubmitAction)
		f.mu.Lock()
		f.queuePasswordHint = true
		f.mu.Unlock()
		f.run(workflow.TVObserveAction)
		f.want(download.PhaseDownloading, "queue_observed")

		f.finish(tvImportFile)
		f.run(workflow.TVObserveAction)
		f.want(download.PhaseImporting, "history_settled")
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		if n := f.app.store.Catalog.Blocklist.Query().CountX(t.Context()); n != 0 {
			t.Fatalf("a provisional password hint produced %d blocklist entries", n)
		}
	})
}

func TestLockedNZBFastOutageAndClientIdentity(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f := newTVWorkerFixture(t, db)
		f.run(workflow.TVSubmitAction)
		f.finish("")
		f.mu.Lock()
		// The marker search returns a locked history row, but the
		// follow-up lookup by known ID fails, so the poll is incomplete.
		f.locked, f.targetedHistoryDown, f.historyStatus = true, true, "Failed"
		f.mu.Unlock()
		f.run(workflow.TVObserveAction)
		f.want(download.PhaseDownloading, "client_observation_unavailable")
		catalog := f.app.store.Catalog
		if catalog.Blocklist.Query().CountX(t.Context()) != 0 {
			t.Fatal("incomplete history blocklisted the release")
		}
		f.wantDeletes()
		f.mu.Lock()
		f.targetedHistoryDown = false
		f.mu.Unlock()
		target := f.app.nzbfastTarget
		f.app.nzbfastTarget = "replaced-client"
		before := downloadIdentityRequestCount(f)
		requirePackSnooze(t, f.work(f.start(workflow.TVObserveAction)))
		if downloadIdentityRequestCount(f) != before {
			t.Fatal("observed the replacement client")
		}
		f.want(download.PhaseDownloading, downloads.DetailClientTargetChanged)
		f.app.nzbfastTarget = target
		f.run(workflow.TVObserveAction)
		f.want(download.PhaseFailed, nzbfast.DetailEncrypted)
		f.app.nzbfastTarget = "replaced-client"
		f.run(downloads.ClientCleanupAction)
		if row := catalog.Download.GetX(t.Context(), f.row.ID); row.RetentionDetail != downloads.DetailClientTargetChanged {
			t.Fatalf("cleanup disposition = %s", row.RetentionDetail)
		}
		if f.count("addfile") != 1 {
			t.Fatal("repeated the add")
		}
		f.wantDeletes()
	})
}

func TestLockedNZBFastPack(t *testing.T) {
	for _, atImport := range []bool{false, true} {
		name := "parked at extraction"
		if atImport {
			name = "before import planning"
		}
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, db)
				id := f.queuePack(ctx)
				worker := tv.NewPackWorker(f.app.tvPacks)
				requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(id)))
				f.finish("")
				if atImport {
					f.must(worker.Work(f.workCtx, f.startPack(id)))
					f.wantPack(download.PhaseImporting, "history_settled", true)
				}
				f.mu.Lock()
				f.locked, f.historyStatus = true, "Failed"
				f.mu.Unlock()
				if atImport {
					importID := queueImportPack(t, f.app, ctx, f.pack.ID)
					importer := tv.NewPackImportWorker(f.app.tvPacks)
					f.must(importer.Work(f.workCtx, startPackImport(t, f.app.store, importID, f.pack.ID)))
				} else {
					f.must(worker.Work(f.workCtx, f.startPack(id)))
				}
				row := f.wantPack(download.PhaseFailed, nzbfast.DetailEncrypted, true)
				catalog := f.app.store.Catalog
				entry := catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).OnlyX(ctx)
				if entry.Reason != nzbfast.DetailEncrypted || row.Removal == nil || *row.Removal != download.RemovalRemoveData {
					t.Fatalf("pack blocklist reason %s, disposition %v", entry.Reason, row.Removal)
				}
				if n := catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx); n != 0 {
					t.Fatalf("unexpected fresh pack redownload intents = %d", n)
				}
			})
		})
	}
}
