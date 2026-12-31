package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestSupersessionTVUsenet(t *testing.T) {
	for _, state := range []string{"not submitted", "submitting with lost answer", "running", "finished at client", "importing", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f := newTVWorkerServices(newTVImportFixture(t, database))
				setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
				ctx := t.Context()
				catalog := f.app.store.Catalog
				catalog.Indexer.UpdateOneID(f.indexerID).SetEnableRss(true).SetLimits(model.Limits{}).ExecX(ctx)
				f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
					var err error
					f.row, _, err = tvcatalog.ClaimTVGrab(ctx, tx, f.slot.ID, model.Release{Protocol: model.ProtocolUsenet,
						ID: managed.ManagedResultID(f.indexerID, strings.Repeat("a", 64)), Title: tvUpgradeBaseline,
						NZBURL: f.indexerURL + "/api?t=get&id=fixture"})
					if err != nil {
						return err
					}
					return f.app.captureNZBFastTarget(ctx, tx, f.row)
				}))
				var deleteRequest string
				switch state {
				case "submitting with lost answer":
					f.loseReply = true
					catalog.Download.UpdateOneID(f.row.ID).SetAddIntent(true).ExecX(ctx)
					client := f.app.downloader.(*nzbfast.Client)
					if _, err := client.AddForCategory(ctx, nzbfast.TVCategory, f.row.ID, []byte("fixture")); err == nil {
						t.Fatal("expected NZBFast's answer to be lost")
					}
					deleteRequest = "delete:queue:NZB-tv:1"
				case "running":
					f.run(workflow.TVSubmitAction)
					deleteRequest = "delete:queue:NZB-tv:1"
				case "finished at client":
					f.run(workflow.TVSubmitAction)
					f.finish("")
					deleteRequest = "delete:history:NZB-tv:1"
				case "importing":
					catalog.Download.UpdateOneID(f.row.ID).SetPhase(download.PhaseImporting).ExecX(ctx)
				case "cancelled":
					web := f.http()
					row := catalog.Download.GetX(ctx, f.row.ID)
					web.expect(web.call(http.MethodPost, "/api/v1/downloads/"+row.ID+"/ignore",
						fmt.Sprintf(`{"version":%d}`, row.Version), web.owner), http.StatusOK, "")
				}
				now := time.Now().UTC()
				offer := tvUpgradeOffer(f, pendinggrab.SourceRss, tvImportRelease, now)
				result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, offer)
				f.must(err)
				if state == "importing" {
					if len(result.Grabbed) != 0 {
						t.Fatal("a replacement reserved a slot that had reached import")
					}
					f.want(download.PhaseImporting, "queued")
					return
				}
				if len(result.Grabbed) != 1 {
					t.Fatalf("replacement count = %d, decisions %v", len(result.Grabbed), catalog.GrabDecision.Query().AllX(ctx))
				}
				if state == "cancelled" {
					f.want(download.PhaseAbandoned, downloads.DetailUserIgnored)
				} else {
					f.want(download.PhaseAbandoned, downloads.DetailSuperseded)
					assertReplacedTarget(t, catalog, f.row.ID, f.slot.ID, result.Grabbed[0])
				}
				if deleteRequest == "" {
					if f.cleanups() != 0 {
						t.Fatal("cleanup scheduled without a client item")
					}
					if state == "not submitted" {
						f.run(workflow.TVSubmitAction)
						if f.count("addfile") != 0 {
							t.Fatal("superseded submission reached the client")
						}
					}
					f.wantDeletes()
				} else {
					// The job must survive the reservation process. Running
					// cleanup twice must still remove the client item once.
					if f.cleanups() != 1 {
						t.Fatal("expected one durable cleanup job")
					}
					if state == "running" {
						f.stopQueue()
						web := f.tvImportFixture.web
						web.config.NZBFastOrigin = f.nzbfastOrigin
						web.config.NZBFastKey = "fixture-key"
						web.reopen()
						f.app, catalog = web.core, web.core.store.Catalog
						f.holdQueue()
						if f.cleanups() != 1 {
							t.Fatal("restart lost or duplicated the cleanup job")
						}
					}
					f.run(downloads.ClientCleanupAction)
					f.run(downloads.ClientCleanupAction)
					f.wantDeletes(deleteRequest)
					row := f.want(download.PhaseAbandoned, downloads.DetailSuperseded)
					if row.Retention != download.RetentionRemoved || !row.DataDeleted {
						t.Fatalf("replacement cleanup = %+v", row)
					}
				}
				if n := catalog.Blocklist.Query().CountX(ctx); n != 0 {
					t.Fatalf("supersession blocklisted %d releases", n)
				}
			})
		})
	}
}

func assertReplacedTarget(t *testing.T, catalog *ent.Client, old string, slot int64, replacement *ent.Download) {
	t.Helper()
	ctx := t.Context()
	target := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(old), downloadtarget.ItemSlotIDEQ(slot)).OnlyX(ctx)
	if target.Outcome != downloadtarget.OutcomeSuperseded || target.ReplacementTitle == nil || *target.ReplacementTitle != replacement.ReleaseTitle {
		t.Fatalf("superseded target = %+v", target)
	}
	if n := catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(slot)).CountX(ctx); n != 1 {
		t.Fatalf("active targets for slot %d = %d", slot, n)
	}
	event := catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(old), downloadevent.TypeEQ("superseded")).OnlyX(ctx)
	var data map[string]string
	if err := json.Unmarshal(event.Data, &data); err != nil || data["replacementDownloadId"] != replacement.ID {
		t.Fatalf("supersession event = %v, %v", data, err)
	}
}

func TestSupersessionMovieTorrents(t *testing.T) {
	for _, privacy := range []string{"public", "private", "unknown"} {
		t.Run(privacy, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				var private *bool
				if privacy != "unknown" {
					private = boolPointer(privacy == "private")
				}
				s := newSeedingHarnessOn(t, database, map[string]string{"seedratio": "10", "seedtime": "86400"}, private,
					func(client *ent.TorrentClientUpdateOne) { client.SetSeedRatio(10).SetSeedSeconds(86400) })
				payload := s.downloading()
				s.useUpgradeProfile()
				offer := s.candidate(blurayBeta, s.now)
				result := s.run(grabdecision.SourceRss, s.now, offer)
				if result.Grabbed == nil {
					t.Fatalf("replacement refused: %+v", s.latest(blurayBeta))
				}
				row := s.row()
				if row.Phase != download.PhaseAbandoned || row.Detail != downloads.DetailSuperseded {
					t.Fatalf("old torrent = %s/%s", row.Phase, row.Detail)
				}
				assertReplacedTarget(t, s.app.store.Catalog, s.id,
					s.app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(s.id)).OnlyX(t.Context()).ItemSlotID, result.Grabbed)
				if private != nil && !*private {
					s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved && row.DataDeleted })
					if _, err := os.Stat(payload); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("old payload still present: %v", err)
					}
				} else {
					if row.Retention != download.RetentionSeeding || row.Removal != nil {
						t.Fatalf("private or unknown torrent disposition = %s/%v", row.Retention, row.Removal)
					}
					if _, err := os.Stat(payload); err != nil {
						t.Fatal(err)
					}
				}
				if n := s.app.store.Catalog.Blocklist.Query().CountX(s.ctx); n != 0 {
					t.Fatalf("supersession blocklisted %d releases", n)
				}
				if n := s.app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(s.id), downloadtarget.MediaFileIDNotNil()).CountX(s.ctx); n != 0 {
					t.Fatal("superseded torrent imported")
				}
			})
		})
	}
}

func TestSupersessionTVKeepsOtherTarget(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		aired := "2021-01-10"
		f := newTVWorkerServices(newTVImportFixture(t, database,
			model.TVCatalogEpisode{TVDBID: 303, Number: 3, AirDate: &aired}))
		ctx := t.Context()
		monitorSupersessionEpisode(f)
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		now := time.Now().UTC()
		old := tvUpgradeOffer(f, pendinggrab.SourceRss, tvUpgradeBaseline, now)
		first, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, old)
		f.must(err)
		if len(first.Grabbed) != 1 {
			t.Fatalf("old grab = %+v", first)
		}
		f.row = first.Grabbed[0]
		catalog := f.app.store.Catalog
		catalog.Indexer.UpdateOneID(f.indexerID).SetEnableRss(true).SetLimits(model.Limits{}).ExecX(ctx)
		second := catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(f.place.ID), itemslot.IDNEQ(f.slot.ID)).OnlyX(ctx)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, f.row.ID, second.ID)
			return err
		}))
		f.run(workflow.TVSubmitAction)
		upgrade := tvUpgradeOffer(f, pendinggrab.SourceRss, tvImportRelease, now)
		result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, upgrade)
		f.must(err)
		if len(result.Grabbed) != 1 {
			t.Fatalf("replacement = %+v", result)
		}
		assertReplacedTarget(t, catalog, f.row.ID, f.slot.ID, result.Grabbed[0])
		web := f.http()
		for _, view := range []string{"queue", "history"} {
			response := web.call(http.MethodGet, "/api/v1/download-targets?view="+view, "", web.owner)
			web.expect(response, http.StatusOK, "")
			if !strings.Contains(response.Body.String(), "Replaced by "+tvImportRelease) {
				t.Fatalf("%s did not identify the replacement: %s", view, response.Body.String())
			}
		}
		f.want(download.PhaseDownloading, "add_acknowledged")
		if n := catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(second.ID)).CountX(ctx); n != 1 || f.cleanups() != 0 {
			t.Fatalf("remaining targets %d, cleanup jobs %d", n, f.cleanups())
		}
	})
}

func TestSupersessionMovieRaceAndPartition(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := indexerTestConfig(t)
		config.Database = database
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		h.useUpgradeProfile()
		alternate := newTestMovie(t, h.app.store, moviecatalog.MovieInput{Title: "Beacon Harbor", Year: 2024, RuntimeMinutes: ptr(118)})
		h.app.store.Catalog.AltTitle.Create().SetItemID(alternate.ID).SetTitle("Lantern Harbor").SetCleanTitle("lantern harbor").SetUsage(alttitle.UsageParse).
			SetSource(alttitle.SourceUser).SaveX(ctx)
		other := *h
		other.movie = alternate.ID
		old := h.run(grabdecision.SourceRss, h.now, h.candidate(webAlpha, h.now))
		if old.Grabbed == nil {
			t.Fatal("no incumbent")
		}
		type attemptResult struct {
			grab *ent.Download
			err  error
		}
		start, results := make(chan struct{}), make(chan attemptResult, 2)
		for _, title := range []string{blurayBeta, blurayZeta} {
			go func() {
				<-start
				var result moviework.AutograbResult
				err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
					var err error
					result, err = h.app.movieSearch().Autograb(ctx, tx, h.movie, grabdecision.SourceRss,
						[]moviework.Candidate{h.candidate(title, h.now)}, evaluate.Space{}, h.now)
					return err
				})
				results <- attemptResult{grab: result.Grabbed, err: err}
			}()
		}
		close(start)
		var winner *ent.Download
		for range 2 {
			result := <-results
			if result.err != nil {
				t.Error(result.err)
			}
			if result.grab != nil {
				if winner != nil {
					t.Fatal("two concurrent cutoff-quality releases entered the slot")
				}
				winner = result.grab
			}
		}
		if winner == nil {
			t.Fatal("neither upgrade won")
		}
		catalog := h.app.store.Catalog
		slot := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(old.Grabbed.ID)).OnlyX(ctx)
		assertReplacedTarget(t, catalog, old.Grabbed.ID, slot.ItemSlotID, winner)
		second := other.run(grabdecision.SourceRss, h.now, h.candidate(winner.ReleaseTitle, h.now)).Grabbed
		if second == nil || second.ID == winner.ID || second.ReleaseID != winner.ReleaseID {
			t.Fatalf("release was not partitioned by title: first=%+v second=%+v", winner, second)
		}
		// After the winner fails, the old release is still selectable.
		catalog.Download.UpdateOneID(winner.ID).SetPhase(download.PhaseFailed).ExecX(ctx)
		regrab := h.run(grabdecision.SourceRss, h.now, h.candidate(webAlpha, h.now)).Grabbed
		if regrab == nil || regrab.ID == old.Grabbed.ID || regrab.ReleaseID != old.Grabbed.ReleaseID {
			t.Fatalf("original release could not be grabbed again: %+v", regrab)
		}
	})
}

func TestSupersessionPackDropsImportingTarget(t *testing.T) {
	for _, importing := range []bool{false, true} {
		t.Run(fmt.Sprint(importing), func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				aired := "2021-01-10"
				f := newTVWorkerServices(newTVImportFixture(t, database,
					model.TVCatalogEpisode{TVDBID: 303, Number: 3, AirDate: &aired}))
				ctx, now := t.Context(), time.Now().UTC()
				monitorSupersessionEpisode(f)
				setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
				f.app.store.Catalog.Indexer.UpdateOneID(f.indexerID).SetEnableRss(true).SetLimits(model.Limits{}).ExecX(ctx)
				old := tvUpgradeOffer(f, pendinggrab.SourceRss, tvUpgradeBaseline, now)
				first, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, old)
				f.must(err)
				if len(first.Grabbed) != 1 {
					t.Fatalf("old grab = %+v", first)
				}
				f.row = first.Grabbed[0]
				catalog := f.app.store.Catalog
				if importing {
					catalog.Download.UpdateOneID(f.row.ID).SetPhase(download.PhaseImporting).ExecX(ctx)
				}
				pack := tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01.1080p.WEB-DL.H264-QUAY", now)
				result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, pack)
				f.must(err)
				if len(result.Grabbed) != 1 {
					t.Fatalf("pack grab = %+v, decisions %+v", result, catalog.GrabDecision.Query().AllX(ctx))
				}
				row := result.Grabbed[0]
				targets := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).AllX(ctx)
				if importing {
					if len(targets) != 1 || targets[0].ItemSlotID == f.slot.ID {
						t.Fatalf("unexpected pack targets: %+v", targets)
					}
					f.want(download.PhaseImporting, "queued")
					jobs, err := f.app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.ResolveArgs{}).Kind()).First(10))
					f.must(err)
					if len(jobs.Jobs) != 1 {
						t.Fatalf("resolve jobs = %v", jobs.Jobs)
					}
				} else {
					if len(targets) != 2 {
						t.Fatalf("pack targets = %d", len(targets))
					}
					assertReplacedTarget(t, catalog, f.row.ID, f.slot.ID, row)
				}
				// With the pack still in flight, a genuine newer quality
				// upgrade must be refused if it would split the pack.
				if !importing {
					profile := catalog.QualityProfile.GetX(ctx, f.place.QualityProfileID)
					catalog.QualityProfile.UpdateOneID(profile.ID).SetCutoff("Bluray-1080p").
						SetItems(append(profile.Items, model.QualityProfileItem{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true})).ExecX(ctx)
					newer := tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01E02.1080p.BluRay-GAIN", now)
					result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, newer)
					f.must(err)
					if len(result.Grabbed) != 0 {
						t.Fatal("a single episode split a pack reservation")
					}
					wantTVUpgradeRejection(f, newer, evaluate.Code("RunningPackPartialReplacement"))
				}
			})
		})
	}
}

func monitorSupersessionEpisode(f *tvWorkerFixture) {
	f.Helper()
	ctx := f.Context()
	episode, err := f.app.store.TVEpisodeByTVDBID(ctx, 303)
	f.must(err)
	f.app.store.Catalog.Item.UpdateOneID(episode.ID).SetRuntimeMin(42).ExecX(ctx)
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		_, _, err := tvcatalog.SetTVEpisodeMonitoring(ctx, tx, model.TVMonitoringInput{
			SeriesID: f.series, EpisodeID: episode.ID, QualityProfileID: f.place.QualityProfileID,
			RootFolderID: f.place.RootFolderID, SlotDefinitionID: f.place.SlotDefinitionID, Path: f.place.Path, Monitored: true,
		})
		return err
	}))
}

func TestSupersessionSurvivesProviderFold(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, db := t.Context(), f.app.store
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		db.Catalog.Indexer.UpdateOneID(f.indexerID).SetEnableRss(true).SetLimits(model.Limits{}).ExecX(ctx)
		now := time.Now()
		offer := func(title string) *ent.Download {
			t.Helper()
			result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, tvUpgradeOffer(f, pendinggrab.SourceRss, title, now))
			f.must(err)
			if len(result.Grabbed) != 1 {
				t.Fatalf("grab %s: %+v", title, result)
			}
			return result.Grabbed[0]
		}
		f.row = offer(tvUpgradeBaseline)
		f.run(workflow.TVSubmitAction)
		replacement := offer(tvImportRelease)
		fold, slots := foldedTVTarget(f, nil, nil, true)
		// A duplicate tracked target of the same old download is legal on
		// separate slots before the provider identifies them as one.
		f.must(db.Transact(ctx, func(tx *store.Tx) error {
			targets, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, f.row.ID, slots[2].ID)
			if err != nil {
				return err
			}
			return targets[0].Update().SetOutcome(downloadtarget.OutcomeSuperseded).SetReplacementTitle(replacement.ReleaseTitle).Exec(ctx)
		}))
		f.must(fold())
		target := db.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(replacement.ID)).OnlyX(ctx)
		assertReplacedTarget(t, db.Catalog, f.row.ID, target.ItemSlotID, replacement)
		if db.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(f.row.ID)).CountX(ctx) != 1 {
			t.Fatal("fold kept duplicate superseded targets")
		}
		if f.cleanups() != 1 {
			t.Fatal("fold changed the scheduled cleanup")
		}
		f.run(downloads.ClientCleanupAction)
		f.wantDeletes("delete:queue:NZB-tv:1")
		if old := f.want(download.PhaseAbandoned, downloads.DetailSuperseded); old.Retention != download.RetentionRemoved {
			t.Fatalf("cleanup after fold = %s", old.Retention)
		}
	})
}

func TestSupersessionPackNotificationsAndFailure(t *testing.T) {
	for _, disposition := range []string{"unavailable", "encrypted", "imported"} {
		t.Run(disposition, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, database)
				db := f.app.store
				db.Catalog.Indexer.UpdateOneID(f.indexerID).SetEnableRss(true).SetLimits(model.Limits{}).ExecX(ctx)
				db.Catalog.QualityProfile.UpdateOneID(f.place.QualityProfileID).SetUpgradesAllowed(true).ExecX(ctx)
				old := f.pack
				now := time.Now()
				offer := tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01.1080p.BluRay.H264-QUAY", now)
				result, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, offer)
				f.must(err)
				if len(result.Grabbed) != 1 {
					t.Fatalf("pack replacement = %+v, decisions %v", result, db.Catalog.GrabDecision.Query().AllX(ctx))
				}
				f.pack = result.Grabbed[0]
				assertReplacedTarget(t, db.Catalog, old.ID, f.slot.ID, f.pack)
				wantDownloadNotice(t, db.Catalog, f.pack.ID, contract.Grabbed, "Episode 2: Grabbed")

				// Start the wholly replaced pack's old submission worker.
				// It must emit neither a failure nor an import refresh.
				oldJob, err := db.Queue.Insert(ctx, tv.PackArgs{GrabID: old.ID}, nil)
				f.must(err)
				worker := tv.NewPackWorker(f.app.tvPacks)
				previous := f.startPack(oldJob.Job.ID)
				previous.Args.GrabID = old.ID
				f.must(worker.Work(f.workCtx, previous))
				for _, kind := range []string{contract.DownloadFailed, contract.FileImported} {
					if len(downloadNotices(t, db.Catalog, old.ID, kind)) != 0 {
						t.Fatalf("superseded pack published %s", kind)
					}
				}

				jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(tv.PackArgs{}.Kind()).States(rivertype.JobStateAvailable))
				f.must(err)
				if len(jobs.Jobs) != 1 {
					t.Fatalf("wanted the replacement pack job, got %d", len(jobs.Jobs))
				}
				jobID := jobs.Jobs[0].ID
				switch disposition {
				case "unavailable":
					f.nzbStatus = http.StatusNotFound
				case "encrypted":
					requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
					f.mu.Lock()
					f.locked, f.historyStatus = true, "Failed"
					f.mu.Unlock()
					f.finish("")
				case "imported":
					requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
					f.finish(packFirst)
					f.finish("Harbor.Signal.S01E02.mkv")
				}
				f.must(worker.Work(f.workCtx, f.startPack(jobID)))
				if disposition == "imported" {
					importer := tv.NewPackImportWorker(f.app.tvPacks)
					importID := queueImportPack(t, f.app, ctx, f.pack.ID)
					f.must(importer.Work(f.workCtx, startPackImport(t, db, importID, f.pack.ID)))
					if row := f.currentPack(); row.Phase != download.PhaseImported {
						t.Fatalf("replacement pack did not import: %s (%s)", row.Phase, row.Detail)
					}
					source := wantDownloadNotice(t, db.Catalog, f.pack.ID, contract.FileImported, "Episode 2: Imported")
					wantSeriesRefresh(t, db.Catalog, source, filepath.Join(f.library, f.place.Path))
					if got := db.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(f.pack.ID),
						downloadevent.TypeEQ("pack_refresh_queued")).CountX(ctx); got != 1 {
						t.Fatalf("replacement claimed %d refreshes, want one", got)
					}
					return
				}
				wantDownloadNotice(t, db.Catalog, f.pack.ID, contract.DownloadFailed)
				count := db.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(f.slot.ItemID), searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx)
				if count != 1 {
					t.Fatalf("failure queued %d redownload intents, want one", count)
				}
				replay, err := db.Queue.Insert(ctx, tv.PackArgs{GrabID: f.pack.ID}, nil)
				f.must(err)
				f.must(worker.Work(f.workCtx, f.startPack(replay.Job.ID)))
				wantDownloadNotice(t, db.Catalog, f.pack.ID, contract.DownloadFailed)
				if got := db.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(f.slot.ItemID), searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx); got != 1 {
					t.Fatalf("failure replay queued %d redownload intents, want one", got)
				}
			})
		})
	}
}
