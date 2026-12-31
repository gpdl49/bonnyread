package app

import (
	"fmt"
	"github.com/riverqueue/river"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func torrentPackFixture(t *testing.T, database store.DatabaseConfig) (*tvGrabFixture, *tvWorkerFixture, *qbtest.Server) {
	t.Helper()
	upstream := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(upstream.Close)
	f := newTVGrabFixture(t, database, upstream.URL)
	fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(fake.Close)
	fake.SetPrivate(ptr(true))
	fake.SetFiles([]qbittorrent.File{
		{Index: 0, Name: "Quiet.Harbor.S01E01.mkv", Size: 300_000_000, Priority: 1},
		{Index: 1, Name: "sample.mkv", Size: 10_000_000, Priority: 1},
	})
	configureFakeTorrent(t, f.app, fake)
	profileID := f.app.store.Catalog.TitleSlot.Query().OnlyX(f.ctx).QualityProfileID
	f.app.store.Catalog.QualityProfile.UpdateOneID(profileID).SetUpgradesAllowed(true).ExecX(f.ctx)
	f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetDriver("torznab").SetTorrentPolicy(&model.TorrentPolicy{
		SeedRatio: ptr(0.0), SeedSeconds: ptr(int64(30)), PackSeedSeconds: ptr(int64(3600)),
	}).ExecX(f.ctx)
	work := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: f.app, web: f.h}}
	work.holdQueue()
	return f, work, fake
}

func grabPrivateTorrentPack(t *testing.T, f *tvGrabFixture, worker *tvWorkerFixture) {
	t.Helper()
	now := time.Now().UTC()
	offer := f.offer("Quiet.Harbor.S01.1080p.WEB-DL.H264-Test", model.ProtocolTorrent, "magnet:?xt=urn:btih:"+qbtest.Hash, now)
	offer.Release.Size = 900_000_000
	offer.Release.Attributes = map[string]string{"private": "true"}
	picked := f.grab(t, 1, grabdecision.SourceAutomatic, now, offer)
	if len(picked.Grabbed) != 1 {
		t.Fatalf("pack grab: %+v", picked)
	}
	row := picked.Grabbed[0]
	if row.SeedObligation == nil || row.SeedObligation.MinSeconds != 3600 || row.SeedObligation.MinRatio != 0 || !valueOf(row.Private) {
		t.Fatalf("pack did not snapshot the private season policy: %+v", row.SeedObligation)
	}
	worker.row, worker.pack = row, row
	f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetTorrentPolicy(&model.TorrentPolicy{PackSeedSeconds: ptr(int64(60))}).ExecX(f.ctx)
	worker.run(workflow.TVSubmitAction)
	worker.want(download.PhaseDownloading, "add_acknowledged")
	worker.run(workflow.TVObserveAction)
	if row := worker.want(download.PhaseDownloading, "torrent_pending"); row.ClientID != qbtest.Hash {
		t.Fatal("torrent observer did not confirm the pack identity")
	}
	catalog := f.app.store.Catalog
	if !catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(row.ID),
		downloadevent.TypeEQ(downloads.ContentAppliedEvent)).ExistX(f.ctx) {
		t.Fatal("the magnet's files were not checked after metadata")
	}
	actions, err := f.app.store.Queue.JobList(f.ctx, river.NewJobListParams().Kinds(downloads.ClientActionArgs{}.Kind()))
	worker.must(err)
	if len(actions.Jobs) != 0 {
		t.Fatal("torrent pack observation queued a client action to skip files")
	}

}

func TestTVTorrentPackImportReplayAndRetention(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, work, fake := torrentPackFixture(t, database)
		grabPrivateTorrentPack(t, f, work)
		id := work.pack.ID
		directory := filepath.Join(fake.LastAdd().SavePath, "Quiet.Harbor.S01")
		work.must(os.MkdirAll(directory, 0700))
		for number := 1; number <= 3; number++ {
			path := filepath.Join(directory, fmt.Sprintf("Quiet.Harbor.S01E%02d.mkv", number))
			work.must(os.WriteFile(path, []byte(tvImportContent), 0600))
		}
		fake.SetContentPath(directory)
		fake.SetState("uploading", 1, 0)
		work.run(workflow.TVObserveAction)
		work.want(download.PhaseImporting, "torrent_complete")

		jobID := torrentPackImportJob(work)
		placing, journal := work.planPackImport(jobID)
		if len(journal) != 3 {
			t.Fatalf("expected three placements, got %d", len(journal))
		}
		work.must(placing.Apply(work.workCtx, journal[0].ID, false))
		work.must(placing.Apply(work.workCtx, journal[0].ID, true))
		_, err := placing.PreparePlacement(work.workCtx, journal[1].ID)
		work.must(err)

		// Stop after publishing the second file and before recording its catalog row.
		restart := func() {
			work.stopQueue()
			f.h.reopen()
			f.app, work.app = f.h.core, f.h.core
			work.holdQueue()
		}
		restart()
		_, err = work.app.store.State.DB.ExecContext(f.ctx, store.Bind(work.app.store.IsPostgres(),
			"UPDATE river_job SET state = 'available' WHERE id = ?"), jobID)
		work.must(err)
		runTVAutomationJob(work, jobID, tv.NewPackImportWorker(work.app.tvPacks))
		row := work.want(download.PhaseImported, "library_files_recorded")
		if row.Retention != download.RetentionSeeding || row.SeedObligation.MinSeconds != 3600 {
			t.Fatalf("finalization did not atomically start seeding with the saved obligation: %+v", row.SeedObligation)
		}

		// Reopen after finalization, before running the queued seeding evaluation.
		restart()
		catalog := work.app.store.Catalog
		for _, op := range journal {
			placed := catalog.TVPackPlacement.GetX(f.ctx, op.ID)
			source := filepath.Join(work.app.downloadDir, filepath.FromSlash(op.SourcePath))
			contents, err := os.ReadFile(source)
			work.must(err)
			if string(contents) != tvImportContent || !placed.Cleaned || placed.FileID == nil {
				t.Fatal("replay changed the payload or left a placement unfinished")
			}
		}
		fake.SetSeeding(5, 3500)
		work.run("seed")
		if got := catalog.Download.GetX(f.ctx, id); got.Removal != nil || got.Retention != download.RetentionSeeding {
			t.Fatal("met the pack obligation before its captured season seed time")
		}
		// Simulate a still-unsettled claim while the client has met the obligation.
		target := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).FirstX(f.ctx)
		catalog.DownloadTarget.UpdateOneID(target.ID).SetOutcome(downloadtarget.OutcomePending).ClearMediaFileID().ExecX(f.ctx)
		fake.SetSeeding(5, 3600)
		work.run("seed")
		if got := catalog.Download.GetX(f.ctx, id); got.Removal != nil {
			t.Fatal("removal planned with an unsettled target")
		}
		catalog.DownloadTarget.UpdateOneID(target.ID).SetOutcome(downloadtarget.OutcomeImported).SetMediaFileID(*target.MediaFileID).ExecX(f.ctx)
		work.run("seed")
		work.run("seed")
		work.run("seed")
		if _, _, removes := fake.Counts(); removes != 1 {
			t.Fatalf("torrent removals = %d, want one", removes)
		}
	})
}

func TestTVTorrentPackFailureAndSupersession(t *testing.T) {
	for _, scenario := range []string{"native failure", "supersession", "partial"} {
		t.Run(scenario, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, work, fake := torrentPackFixture(t, database)
				grabPrivateTorrentPack(t, f, work)
				catalog := work.app.store.Catalog
				switch scenario {
				case "native failure":
					catalog.ItemSlot.UpdateOneID(f.slots[3]).SetMonitored(false).ExecX(f.ctx)
					fake.SetState("error", 0.5, 10)
					work.run(workflow.TVObserveAction)
					row := catalog.Download.GetX(f.ctx, work.pack.ID)
					if row.Phase != download.PhaseFailed || row.Retention != download.RetentionSeeding || row.Removal != nil {
						t.Fatalf("failed pack = %s/%s removal %v", row.Phase, row.Retention, row.Removal)
					}
					if got := catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(f.ctx); got != 2 {
						t.Fatalf("redownload intents = %d, want two still-wanted episodes", got)
					}
				case "supersession":
					now := time.Now().UTC()
					offer := f.offer("Quiet.Harbor.S01.1080p.BluRay.H264-Better", model.ProtocolTorrent,
						"magnet:?xt=urn:btih:1111111111111111111111111111111111111111", now)
					offer.Release.Size = 900_000_000
					picked := f.grab(t, 1, grabdecision.SourceAutomatic, now, offer)
					if len(picked.Grabbed) != 1 {
						t.Fatalf("superseding grab: %+v, decision %+v", picked, f.decision(t, offer))
					}
					old, err := downloadrow.ReadTVPack(f.ctx, catalog, work.pack.ID)
					work.must(err)
					if old.Phase != download.PhaseAbandoned || old.Retention != download.RetentionSeeding || old.Removal != nil {
						t.Fatalf("superseded private pack: %s/%s", old.Phase, old.Retention)
					}
					for _, target := range old.Edges.Targets {
						if target.Outcome != downloadtarget.OutcomeSuperseded {
							t.Fatal("supersession left an old episode claimed")
						}
					}
				case "partial":
					directory := filepath.Join(fake.LastAdd().SavePath, "Quiet.Harbor.S01")
					work.must(os.MkdirAll(directory, 0700))
					for number := 1; number <= 3; number++ {
						path := filepath.Join(directory, fmt.Sprintf("Quiet.Harbor.S01E%02d.mkv", number))
						work.must(os.WriteFile(path, []byte(tvImportContent), 0600))
					}
					fake.SetContentPath(directory)
					fake.SetState("uploading", 1, 0)
					work.run(workflow.TVObserveAction)
					work.want(download.PhaseImporting, "torrent_complete")
					id := torrentPackImportJob(work)
					placing, journal := work.planPackImport(id)
					if len(journal) != 3 {
						t.Fatalf("expected three planned placements, got %d", len(journal))
					}
					work.must(placing.Apply(work.workCtx, journal[0].ID, false))
					work.must(placing.Apply(work.workCtx, journal[0].ID, true))
					obstruction := filepath.Join(f.h.config.TVLibraryDir, filepath.FromSlash(journal[1].LibraryPath))
					work.must(os.WriteFile(obstruction, []byte("operator file"), 0600))
					runTVAutomationJob(work, id, tv.NewPackImportWorker(work.app.tvPacks))
					row := catalog.Download.GetX(f.ctx, work.pack.ID)
					if row.Phase != download.PhaseImportBlocked || row.Removal != nil {
						t.Fatalf("partial import = %s/%s removal %v", row.Phase, row.Detail, row.Removal)
					}
					imported := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
						downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported)).CountX(f.ctx)
					if imported != 1 {
						t.Fatalf("recorded %d of the three episode claims before the block", imported)
					}
					for _, op := range journal {
						got, err := os.ReadFile(filepath.Join(work.app.downloadDir, filepath.FromSlash(op.SourcePath)))
						work.must(err)
						if string(got) != tvImportContent {
							t.Fatal("partial import changed the client's payload")
						}
					}
				}
				if _, _, removes := fake.Counts(); removes != 0 {
					t.Fatalf("removed an obligated private pack: %d", removes)
				}
			})
		})
	}
}

func torrentPackImportJob(work *tvWorkerFixture) int64 {
	work.Helper()
	jobs, err := work.app.store.Queue.JobList(work.Context(), river.NewJobListParams().Kinds(tv.PackImportArgs{}.Kind()))
	work.must(err)
	if len(jobs.Jobs) != 1 {
		work.Fatalf("expected one import handoff, got %d", len(jobs.Jobs))
	}
	return jobs.Jobs[0].ID
}

func TestTVTorrentPackManualGrab(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="tvdbid,season"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
			case "tvsearch":
				fmt.Fprintf(w, `<rss><channel><item><guid>pack</guid><title>Quiet.Harbor.S01.1080p.WEB-DL.H264-Test</title><enclosure url="magnet:?xt=urn:btih:%s" length="900000000"/><attr name="category" value="5000"/></item></channel></rss>`, qbtest.Hash)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(upstream.Close)
		f := newTVGrabFixture(t, database, upstream.URL)
		fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
		catalog := f.app.store.Catalog
		catalog.Indexer.UpdateOneID(f.indexerID).SetDriver("torznab").SetEnableInteractiveSearch(true).ExecX(f.ctx)
		series := catalog.Title.Query().OnlyX(f.ctx)
		season := catalog.EpisodeInfo.Query().FirstX(f.ctx).SeasonID
		run := &e111Run{T: t, identityHarness: f.h, owner: cookieCredential(f.h.login())}
		run.start()
		t.Cleanup(run.stop)
		post := func(path, key string) *httptest.ResponseRecorder {
			req := run.request("POST", path, "", run.owner)
			req.Header.Set("Idempotency-Key", key)
			reply := httptest.NewRecorder()
			run.handler.ServeHTTP(reply, req)
			run.expect(reply, 202, "")
			return reply
		}
		path := fmt.Sprintf("/api/v1/tv/series/%d/seasons/%d/searches", *series.EntityID, season)
		started := decode[gen.TVSeasonSearchJob](t, post(path, "torrent-season-search"))
		poll := "/api/v1/tv/season-searches/" + started.Id
		var picked gen.TVSeasonCandidate
		run.wait("select torrent season pack", func() bool {
			job := decode[gen.TVSeasonSearchJob](t, run.call("poll torrent season search", "GET", poll, "", 200))
			if job.Result == nil {
				return false
			}
			for _, index := range job.Result.Indexers {
				for _, candidate := range index.Candidates {
					if candidate.Selected {
						picked = candidate
						return true
					}
				}
			}
			return false
		})
		grabPath := poll + "/candidates/" + picked.Id + "/grab"
		first := decode[gen.TVPackReservation](t, post(grabPath, "torrent-season-grab"))
		replay := decode[gen.TVPackReservation](t, post(grabPath, "torrent-season-grab-repeated"))
		if first.Id != replay.Id || first.Torrent == nil || first.TargetEpisodes == nil || len(*first.TargetEpisodes) != 3 {
			t.Fatalf("manual grab did not return one torrent pack with three targets: %+v", first)
		}
		run.wait("submit manual torrent pack once", func() bool {
			row := catalog.Download.GetX(f.ctx, first.Id.String())
			_, adds, _ := fake.Counts()
			return row.Phase == download.PhaseDownloading && adds == 1
		})
	})
}
