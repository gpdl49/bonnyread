package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestUnavailableReleaseRedownload(t *testing.T) {
	for _, kind := range []string{"episode", "pack", "movie", "torrent"} {
		for _, status := range []int{404, 410, 300} {
			t.Run(fmt.Sprintf("%s/%d", kind, status), func(t *testing.T) {
				t.Parallel()
				checkUnavailableReleaseRedownload(t, kind, status)
			})
		}
	}
}

func TestManualUnavailableReleaseDoesNotRedownload(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	f.nzbStatus = http.StatusNotFound
	ctx := t.Context()
	job := f.start(workflow.TVSubmitAction)
	job.job.Args.Requester = "fixture-owner"
	f.must(f.work(job))
	first := f.want(download.PhaseFailed, downloads.DetailReleaseUnavailable)
	db := f.app.store.Catalog
	if f.count("nzb") != 1 || f.count("addfile") != 0 || first.AddIntent || first.Removal != nil {
		t.Fatal("manual release failure retried submission or consumed an add intent")
	}
	if !db.Blocklist.Query().Where(blocklist.DownloadIDEQ(first.ID)).ExistX(ctx) ||
		db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).ExistX(ctx) {
		t.Fatal("manual failure should blocklist the release without queueing another search")
	}
}

func checkUnavailableReleaseRedownload(t *testing.T, kind string, status int) {
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()

	isTV, isTorrent := kind != "movie", kind == "torrent"
	bad, good := "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Expired", "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Available"
	category, caps, size := "5000", `<tv-search available="yes" supportedParams="q,tvdbid,season,ep"/>`, int64(1_500_000_000)
	replacementPack := kind == "pack" && status == 300
	if kind == "pack" {
		bad = "Quiet.Harbor.S01.1080p.WEB-DL.H264-Expired"
		if replacementPack {
			good = "Quiet.Harbor.S01.1080p.WEB-DL.H264-Available"
		}
	}
	if !isTV {
		bad, good = webAlpha, webBeta
		category, caps, size = "2000", `<movie-search available="yes" supportedParams="q,year,tmdbid"/>`, 6<<30
	}
	var expiredFetches, availableFetches, nzbAdds, removals atomic.Int32
	var nextMarker atomic.Pointer[string]
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch query.Get("t") {
		case "caps":
			fmt.Fprintf(w, `<caps><limits max="100"/><searching>%s</searching><categories><category id=%q name="fixture"/></categories></caps>`, caps, category)
		case "movie", "tvsearch", "search":
			fmt.Fprint(w, `<rss><channel>`)
			if !isTV || query.Get("ep") == "1" {
				for _, item := range []struct{ guid, title string }{{"expired", bad}, {"available", good}} {
					fmt.Fprintf(w, `<item><guid>%s</guid><title>%s</title><pubDate>%s</pubDate><enclosure url="/api?t=get&amp;id=%s" length="%d"/><attr name="category" value=%q/><attr name="seeders" value="10"/></item>`,
						item.guid, item.title, time.Now().UTC().Format(http.TimeFormat), item.guid, size, category)
				}
			}
			fmt.Fprint(w, `</channel></rss>`)
		case "get":
			switch query.Get("id") {
			case "expired":
				expiredFetches.Add(1)
				if status == 300 {
					fmt.Fprint(w, `<error code="300" description="No such item"/>`)
				} else {
					w.WriteHeader(status)
				}
			case "available":
				availableFetches.Add(1)
				if isTorrent {
					fmt.Fprintf(w, "d4:infod6:lengthi13e4:name%d:%s12:piece lengthi16384e6:pieces20:01234567890123456789ee", len(tvImportFile), tvImportFile)
				} else {
					fmt.Fprint(w, egressNZB)
				}
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	f := newTVGrabFixture(t, store.DatabaseConfig{}, upstream.URL)
	clientCategory := nzbfast.TVCategory
	if !isTV {
		clientCategory = nzbfast.MovieCategory
	}
	root := f.app.downloadDir
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if q.Get("name") == "delete" {
			removals.Add(1)
			fmt.Fprint(w, `{"status":true}`)
			return
		}
		switch q.Get("mode") {
		case "version":
			fmt.Fprintf(w, `{"nzbfast":%q}`, nzbfast.Version)
		case "get_config":
			config := tvNZBFastConfig(root, clientCategory)
			fmt.Fprint(w, strings.ReplaceAll(config, nzbfast.TVCategory, clientCategory))
		case "status":
			fmt.Fprint(w, `{"status":{"diskspace1":100}}`)
		case "addfile":
			marker := q.Get("nzbname")
			nextMarker.Store(&marker)
			nzbAdds.Add(1)
			fmt.Fprintf(w, `{"status":true,"nzo_ids":[%q],"held":[]}`, marker)
		case "queue":
			if marker := nextMarker.Load(); marker != nil {
				fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":%q,"filename":%q,"status":"Downloading"}],"noofslots":1,"noofslots_total":1}}`, *marker, *marker)
			} else {
				fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0,"noofslots_total":0}}`)
			}
		case "history":
			fmt.Fprint(w, `{"history":{"slots":[],"noofslots":0}}`)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(daemon.Close)
	f.h.config.NZBFastOrigin = daemon.URL
	f.h.reopen()
	f.app = f.h.core
	app, db := f.app, f.app.store.Catalog
	indexerUpdate := db.Indexer.UpdateOneID(f.indexerID).SetLimits(model.Limits{QueryWindow: "day", GrabWindow: "day"})
	protocol := model.ProtocolUsenet
	adds := func() int32 { return nzbAdds.Load() }
	if isTorrent {
		indexerUpdate.SetDriver(indexer.DriverTorznab)
		protocol = model.ProtocolTorrent
		client := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(client.Close)
		configureFakeTorrent(t, app, client)
		adds = func() int32 {
			_, added, _ := client.Counts()
			return int32(added)
		}
	}
	indexerUpdate.ExecX(ctx)
	if kind == "pack" {
		db.TitleSlot.UpdateOneID(db.TitleSlot.Query().OnlyIDX(ctx)).SetPackPolicyOverride(map[string]any{"policy": "any"}).ExecX(ctx)
	}

	now := time.Now().UTC()
	key := fmt.Sprintf("%x", sha256.Sum256([]byte("expired")))
	releaseID := managed.ManagedResultID(f.indexerID, key)
	release := acquisition.Release{Key: key, Title: bad, Size: size, Protocol: protocol, PublishedAt: now,
		Download: upstream.URL + "/api?t=get&id=expired", Attributes: map[string]string{"seeders": "10"}}
	var first string
	action := workflow.TVSubmitAction
	if isTV {
		result := f.grab(t, 1, grabdecision.SourceAutomatic, now, tv.NewCandidate(releaseID, f.indexerID, release, pendinggrab.SourceAutomatic, now))
		if len(result.Grabbed) != 1 {
			t.Fatalf("initial TV grab = %+v, decisions = %v", result, db.GrabDecision.Query().AllX(ctx))
		}
		first = result.Grabbed[0].ID
	} else {
		h := newAutograbHarnessFor(t, app)
		h.useUpgradeProfile()
		result := h.run(grabdecision.SourceAutomatic, now, movie.NewCandidate(releaseID, f.indexerID, release, pendinggrab.SourceAutomatic, now))
		if result.Grabbed == nil {
			t.Fatalf("initial movie grab = %+v", result)
		}
		first, action = result.Grabbed.ID, "submit"
	}
	submit := func() error {
		workCtx := rivertest.WorkContext(ctx, app.store.Queue)
		if kind != "pack" {
			return startIdentityTestJob(t, app, first, action).run(workCtx)
		}
		jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(tv.PackArgs{}.Kind()))
		if err != nil || len(jobs.Jobs) != 1 {
			t.Fatalf("pack submission jobs = %v: %v", jobs, err)
		}
		fx := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}, pack: db.Download.GetX(ctx, first)}
		return tv.NewPackWorker(app.tvPacks).Work(workCtx, fx.startPack(jobs.Jobs[0].ID))
	}
	wantFetches := int32(1)
	if kind == "pack" && status == http.StatusGone {
		// Interrupt the failure transaction at the intent write, after the
		// phase and blocklist writes. A restarted worker retries the unit.
		_, err := app.store.State.DB.ExecContext(ctx, `CREATE TRIGGER interrupt_v10_intent BEFORE INSERT ON search_intents
			BEGIN SELECT RAISE(ABORT, 'interrupted intent write'); END`)
		if err != nil {
			t.Fatal(err)
		}
		if err := submit(); err == nil || !strings.Contains(err.Error(), "interrupted intent write") {
			t.Fatalf("interrupted failure: %v", err)
		}
		if db.Download.GetX(ctx, first).Phase == download.PhaseFailed ||
			db.Blocklist.Query().Where(blocklist.DownloadIDEQ(first)).ExistX(ctx) {
			t.Fatal("an interrupted redownload left a committed failure or blocklist entry")
		}
		f.h.reopen()
		app, db = f.h.core, f.h.core.store.Catalog
		if _, err := app.store.State.DB.ExecContext(ctx, "DROP TRIGGER interrupt_v10_intent"); err != nil {
			t.Fatal(err)
		}
		wantFetches++
	}
	if err := submit(); err != nil {
		t.Fatal(err)
	}

	failed := db.Download.GetX(ctx, first)
	if expiredFetches.Load() != wantFetches || adds() != 0 || failed.Phase != download.PhaseFailed ||
		failed.Detail != downloads.DetailReleaseUnavailable || failed.AddIntent || failed.Removal != nil {
		t.Fatalf("first attempt = %s/%s, intent=%t, removal=%v, fetches=%d, adds=%d",
			failed.Phase, failed.Detail, failed.AddIntent, failed.Removal, expiredFetches.Load(), adds())
	}
	entry := db.Blocklist.Query().Where(blocklist.DownloadIDEQ(first)).OnlyX(ctx)
	if entry.Reason != downloads.DetailReleaseUnavailable || entry.IndexerID != f.indexerID || entry.ReleaseKey != key {
		t.Fatalf("unexpected blocklist entry for expired release: %+v", entry)
	}
	if !db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).ExistX(ctx) ||
		db.Event.Query().Where(event.TypeEQ(contract.DownloadFailed)).CountX(ctx) != 1 {
		t.Fatal("expected a redownload and one failure notification")
	}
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
	waitUntil(t, ctx, func() bool {
		query := db.Download.Query().Where(download.ReleaseTitleEQ(good), download.PhaseEQ(download.PhaseDownloading))
		if replacementPack {
			query.Where(download.HasTvPack())
		} else {
			query.Where(downloadrow.NotTVPack())
		}
		return query.ExistX(ctx)
	})
	if expiredFetches.Load() != wantFetches || availableFetches.Load() != 1 || adds() != 1 || removals.Load() != 0 {
		t.Fatalf("expired fetches=%d, available fetches=%d, adds=%d, removals=%d",
			expiredFetches.Load(), availableFetches.Load(), adds(), removals.Load())
	}
}
