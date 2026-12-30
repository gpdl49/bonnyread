package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestQueuedTorrentActionsRequireCapturedClient(t *testing.T) {
	for _, variant := range []string{"unchanged", "password", "replacement", "legacy", "legacy_unbound", "restored"} {
		t.Run(variant, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
				ctx := t.Context()
				config := indexerTestConfig(t)
				config.Database = db
				var oldCalls, newCalls atomic.Int32
				var wantSecret atomic.Value
				const originalSecret = "synthetic-original"
				const rotatedSecret = "synthetic-rotated"
				wantSecret.Store(originalSecret)
				original := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v2/auth/login":
						if r.PostFormValue("password") != wantSecret.Load().(string) {
							_, _ = w.Write([]byte("Fails."))
							return
						}
						http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fixture"})
						_, _ = w.Write([]byte("Ok."))
					default:
						oldCalls.Add(1)
					}
				}))
				defer original.Close()
				replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					newCalls.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				}))
				defer replacement.Close()

				first, err := Open(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				jobs := func() []*rivertype.JobRow {
					defer func() {
						if err := first.Close(); err != nil {
							t.Error(err)
						}
					}()
					db := first.store.Catalog
					target := torrenttransport.Target(qbittorrent.Config{URL: original.URL, Mode: qbittorrent.Cookie})
					db.TorrentClient.Create().SetID(torrenttransport.MovieClientID).SetURL(original.URL).
						SetMode(torrentclient.ModeCookie).SetUsername("downloader").SetSecret(originalSecret).SaveX(ctx)
					create := db.Download.Create().SetID("fixture-download").SetReleaseID("fixture-torrent").
						SetReleaseTitle("Fixture").SetNzbURL("magnet:?xt=urn:btih:" + qbtest.Hash).SetClientID(qbtest.Hash)
					if variant != "legacy_unbound" {
						create.SetTorrentTarget(target)
					}
					row := create.SaveX(ctx)
					err := first.store.Transact(ctx, func(tx *store.Tx) error {
						for _, action := range []string{downloads.ClientStop, downloads.ClientRelabel, downloads.ClientReannounce, downloads.ClientSkipFiles} {
							args := downloads.ClientActionArgs{Client: torrenttransport.MovieClientID, Download: row.ID, Action: action,
								Ref: qbtest.Hash, Label: "fixture", Files: []int{0}}
							if variant == "legacy" || variant == "legacy_unbound" {
								if _, err := first.store.Queue.InsertTx(ctx, tx.SQL, args, nil); err != nil {
									return err
								}
							} else if err := first.downloadWorkers().EnqueueClientAction(ctx, tx, args); err != nil {
								return err
							}
						}
						switch variant {
						case "replacement", "restored":
							return tx.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(replacement.URL).Exec(ctx)
						case "password":
							wantSecret.Store(rotatedSecret)
							return tx.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSecret(rotatedSecret).Exec(ctx)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					list, err := first.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((downloads.ClientActionArgs{}).Kind()))
					if err != nil {
						t.Fatal(err)
					}
					return list.Jobs
				}()
				if len(jobs) != 4 {
					t.Fatalf("queued %d actions, want four", len(jobs))
				}

				app := openTestApp(t, config)
				if variant == "restored" {
					app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(original.URL).ExecX(ctx)
				}
				blocked := variant == "replacement" || variant == "legacy_unbound"
				for _, row := range jobs {
					if _, err := app.store.State.DB.ExecContext(ctx,
						"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = $1", row.ID); err != nil {
						t.Fatal(err)
					}
					running, err := app.store.Queue.JobGet(ctx, row.ID)
					if err != nil {
						t.Fatal(err)
					}
					job := river.Job[downloads.ClientActionArgs]{JobRow: running}
					if err := json.Unmarshal(row.EncodedArgs, &job.Args); err != nil {
						t.Fatal(err)
					}
					err = app.downloadWorkers().ClientActionWorker().Work(ctx, &job)
					var cancelled *river.JobCancelError
					if blocked && !errors.As(err, &cancelled) || !blocked && err != nil {
						t.Fatalf("%s returned %v, blocked = %v", job.Args.Action, err, blocked)
					}
				}
				events, err := app.ListDownloadEvents(ctx, "fixture-download")
				if err != nil {
					t.Fatal(err)
				}
				if blocked {
					if oldCalls.Load() != 0 || newCalls.Load() != 0 || len(events.Items) != len(jobs) {
						t.Fatalf("blocked jobs contacted a client or omitted events: old=%d new=%d events=%d",
							oldCalls.Load(), newCalls.Load(), len(events.Items))
					}
					for _, event := range events.Items {
						if event.Reason == nil || *event.Reason != downloads.DetailClientTargetChanged {
							t.Fatalf("unexpected client refusal: %+v", event)
						}
					}
				} else if oldCalls.Load() != int32(len(jobs)) || newCalls.Load() != 0 || len(events.Items) != 0 {
					t.Fatalf("action counts: old=%d new=%d events=%d", oldCalls.Load(), newCalls.Load(), len(events.Items))
				}
			})
		})
	}
}

func TestQueuedNZBFastAddAndCleanupRequireCapturedClient(t *testing.T) {
	for _, mutation := range []string{"submit", "cleanup"} {
		for _, variant := range []string{"unchanged", "key", "replacement", "legacy"} {
			t.Run(mutation+"/"+variant, func(t *testing.T) {
				checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
					var f *tvWorkerFixture
					var work attempt
					if mutation == "submit" {
						f = newTVWorkerFixture(t, db)
						work = f.start(workflow.TVSubmitAction)
					} else {
						f, _, _ = journaledTVFixture(t, db)
						f.run(workflow.TVImportAction)
						work = f.start(downloads.ClientCleanupAction)
					}
					ctx := f.Context()
					if f.row.UsenetTarget == "" || f.row.TorrentTarget != "" {
						t.Fatal("NZBFast grab did not capture a Usenet target")
					}
					before := downloadIdentityRequestCount(f)
					var replacement atomic.Int32
					switch variant {
					case "key":
						// The fixture accepts either key through the same endpoint.
						client, err := nzbfast.New(f.nzbfastOrigin, "rotated-fixture-key")
						f.must(err)
						f.app.downloader = client
					case "replacement":
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							replacement.Add(1)
							w.WriteHeader(http.StatusBadRequest)
						}))
						defer server.Close()
						client, err := nzbfast.New(server.URL, "fixture-key")
						f.must(err)
						f.app.downloader = client
						f.app.nzbfastTarget = torrenttransport.NZBFastTarget(server.URL)
					case "legacy":
						f.app.store.Catalog.Download.UpdateOneID(f.row.ID).ClearUsenetTarget().ExecX(ctx)
						work.job.Args.UsenetTarget = ""
					}
					err := f.work(work)
					if variant == "replacement" && mutation == "submit" {
						requirePackSnooze(t, err)
					} else {
						f.must(err)
					}
					if variant == "replacement" {
						if downloadIdentityRequestCount(f) != before || replacement.Load() != 0 {
							t.Fatal("a blocked job contacted a download client")
						}
						assertClientTargetEvents(t, f.app, f.row.ID, 1)
						if mutation == "submit" {
							return
						}
						client, err := nzbfast.New(f.nzbfastOrigin, "fixture-key")
						f.must(err)
						f.app.downloader = client
						f.app.nzbfastTarget = torrenttransport.NZBFastTarget(f.nzbfastOrigin)
						runDownloadIdentityHousekeeper(t, f.app, "downloads.client_cleanup")
						recovered := startIdentityTestJob(t, f.app, f.row.ID, downloads.ClientCleanupAction)
						f.must(f.work(recovered))
					}
					if mutation == "submit" {
						f.want(download.PhaseDownloading, "add_acknowledged")
						if f.count("addfile") != 1 {
							t.Fatal("the Download must send exactly one add")
						}
					} else {
						f.wantDeletes("delete:history:NZB-tv:1")
					}
				})
			})
		}
	}
}

func startIdentityTestJob(t *testing.T, app *App, target, action string) attempt {
	t.Helper()
	ctx := t.Context()
	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
		Where("args ->> 'target' = @target AND args ->> 'action' = @action",
			river.NamedArgs{"target": target, "action": action}))
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs.Jobs) != 1 {
		t.Fatalf("%s: queued %d jobs, want one", action, len(jobs.Jobs))
	}
	row := jobs.Jobs[0]
	if _, err := app.store.State.DB.ExecContext(ctx,
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = $1", row.ID); err != nil {
		t.Fatal(err)
	}
	row, err = app.store.Queue.JobGet(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	job := &river.Job[workflow.Args]{JobRow: row}
	if err := json.Unmarshal(row.EncodedArgs, &job.Args); err != nil {
		t.Fatal(err)
	}
	fence, err := app.store.Claim(ctx, workSubject(job.Args), row)
	if err != nil {
		t.Fatal(err)
	}
	return attempt{app: app, job: job, fence: fence}
}

func TestQueuedTorrentAddAndRemovalRequireCapturedClient(t *testing.T) {
	for _, action := range []string{"submit", "seed_remove", "seed_stop", "seed_poll"} {
		for _, variant := range []string{"unchanged", "password", "replacement"} {
			if action == "seed_poll" && variant != "replacement" {
				continue
			}
			t.Run(action+"/"+variant, func(t *testing.T) {
				checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
					ctx := t.Context()
					config := indexerTestConfig(t)
					config.Database = db
					app := openTestApp(t, config)
					h := newAutograbHarnessFor(t, app)
					fake := qbtest.New(app.downloadDir, qbittorrent.Cookie)
					defer fake.Close()
					configureFakeTorrent(t, app, fake)
					release := h.candidate(webAlpha, h.now)
					release.Release.Protocol = model.ProtocolTorrent
					release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
					row := h.run(grabdecision.SourceRss, h.now, release).Grabbed
					if row == nil {
						t.Fatal("no reserved Download")
					}
					submit := startIdentityTestJob(t, app, row.ID, "submit")
					work := submit
					if action != "submit" {
						if err := submit.run(rivertest.WorkContext(ctx, app.store.Queue)); err != nil {
							t.Fatal(err)
						}
						update := app.store.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseAbandoned).
							SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding).SetClientID(qbtest.Hash)
						switch action {
						case "seed_remove":
							update.SetRemoval(download.RemovalRemove)
						case "seed_stop":
							fake.SetSeeding(10, 360000)
							rule := seedingRule("fixture-stop", 1, gen.SeedingRuleActionStop)
							rule.MaxRatio = nullable.NewNullableWithValue(2.0)
							setSeedingRules(t, &seedingHarness{autograbHarness: h, t: t, ctx: ctx, id: row.ID, fake: fake}, rule)
						}
						row = update.SaveX(ctx)
						if err := app.store.Transact(ctx, func(tx *store.Tx) error { return app.enqueueSeed(ctx, tx, row, 0) }); err != nil {
							t.Fatal(err)
						}
						work = startIdentityTestJob(t, app, row.ID, "seed")
					}

					var calls atomic.Int32
					switch variant {
					case "password":
						const rotated = "synthetic-rotated"
						fake.Counts()
						fake.Secret = rotated
						app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSecret(rotated).ExecX(ctx)
					case "replacement":
						replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							calls.Add(1)
							w.WriteHeader(http.StatusBadRequest)
						}))
						defer replacement.Close()
						app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(replacement.URL).ExecX(ctx)
					}
					workCtx := rivertest.WorkContext(ctx, app.store.Queue)
					err := work.run(workCtx)
					if variant == "replacement" && action == "submit" {
						requirePackSnooze(t, err)
					} else if err != nil {
						t.Fatal(err)
					}
					_, adds, removes := fake.Counts()
					stops, _, _, _ := fake.Actions()
					updated := app.store.Catalog.Download.GetX(ctx, row.ID)
					if variant == "replacement" {
						code := updated.Detail
						if action != "submit" {
							code = updated.RetentionDetail
						}
						if calls.Load() != 0 || removes != 0 || stops != 0 || code != downloads.DetailClientTargetChanged {
							t.Fatalf("replacement handled unsafe action: calls=%d removes=%d stops=%d detail=%s", calls.Load(), removes, stops, code)
						}
						assertClientTargetEvents(t, app, row.ID, 1)
						if action == "submit" && (adds != 0 || updated.AddIntent) {
							t.Fatal("blocked submission spent its add intent")
						}
						app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(fake.URL).ExecX(ctx)
						if action != "submit" {
							runDownloadIdentityHousekeeper(t, app, "downloads.torrent_seeding")
							work = startIdentityTestJob(t, app, row.ID, "seed")
						}
						if err := work.run(workCtx); err != nil {
							t.Fatal(err)
						}
						_, adds, removes = fake.Counts()
						stops, _, _, _ = fake.Actions()
					}
					if action == "seed_poll" {
						recovered := app.store.Catalog.Download.GetX(ctx, row.ID)
						if recovered.RetentionDetail != downloads.RetentionSeeding || recovered.ObservedAt == nil {
							t.Fatalf("restored seeding detail = %q, observed = %v", recovered.RetentionDetail, recovered.ObservedAt)
						}
						app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL("http://127.0.0.1:1").ExecX(ctx)
						if err := startIdentityTestJob(t, app, row.ID, "seed").run(workCtx); err != nil {
							t.Fatal(err)
						}
						if got := app.store.Catalog.Download.GetX(ctx, row.ID).RetentionDetail; got != downloads.DetailClientTargetChanged {
							t.Fatalf("second blocked seeding detail = %q", got)
						}
						assertClientTargetEvents(t, app, row.ID, 2)
					}
					if adds != 1 || action == "seed_remove" && removes != 1 || action == "seed_stop" && stops != 1 {
						t.Fatalf("successful %s had adds=%d removes=%d stops=%d", action, adds, removes, stops)
					}
				})
			})
		}
	}
}

func TestQueuedBlackholePublicationRequiresCapturedFolders(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaced=%t", changed), func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
				magnet := "magnet:?xt=urn:btih:" + managedHash
				app, id, watch, complete := blackholeHarness(t, db, magnet, func(s *gen.TorrentBlackholeSettings) {
					s.SaveMagnetFiles = ptr(true)
				})
				work := startIdentityTestJob(t, app, id, "submit")
				if changed {
					newWatch := canonicalDir(t, filepath.Join(t.TempDir(), "watch"))
					input := blackholeInput(newWatch, complete, 1)
					input.Blackhole.SaveMagnetFiles = ptr(true)
					if _, err := app.ReplaceTorrentClient(t.Context(), input); err != nil {
						t.Fatal(err)
					}
					assertFile(t, filepath.Join(newWatch, id+".magnet"), false)
					requirePackSnooze(t, work.run(rivertest.WorkContext(t.Context(), app.store.Queue)))
					assertFile(t, filepath.Join(watch, id+".magnet"), false)
					assertFile(t, filepath.Join(newWatch, id+".magnet"), false)
					if got := app.store.Catalog.Download.GetX(t.Context(), id).Detail; got != downloads.DetailClientTargetChanged {
						t.Fatalf("detail = %s", got)
					}
				} else {
					if err := work.run(rivertest.WorkContext(t.Context(), app.store.Queue)); err != nil {
						t.Fatal(err)
					}
					assertFile(t, filepath.Join(watch, id+".magnet"), true)
				}
			})
		})
	}
}

func assertClientTargetEvents(t *testing.T, app *App, id string, want int) {
	t.Helper()
	events, err := app.ListDownloadEvents(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var got int
	for _, event := range events.Items {
		if event.Reason != nil && *event.Reason == downloads.DetailClientTargetChanged {
			got++
		}
	}
	if got != want {
		t.Fatalf("client-target events = %d, want %d", got, want)
	}
}

func runDownloadIdentityHousekeeper(t *testing.T, app *App, name string) {
	t.Helper()
	found := false
	err := app.housekeepingHooks(time.Now).AfterMaintenance(func(task string, _ time.Duration, run func(context.Context) (housekeeping.Result, error)) error {
		if task != name {
			return nil
		}
		found = true
		_, err := run(t.Context())
		return err
	})
	if err != nil || !found {
		t.Fatalf("housekeeper %s = %v, found %t", name, err, found)
	}
}

func TestNZBFastEpisodeResumesAfterClientRestore(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f := newTVWorkerFixture(t, db)
		f.run(workflow.TVSubmitAction)
		f.finish(tvImportFile)
		work := f.start(workflow.TVObserveAction)
		original, target := f.app.downloader, f.app.nzbfastTarget
		f.app.nzbfastTarget = torrenttransport.NZBFastTarget("https://replacement.invalid")
		before := downloadIdentityRequestCount(f)
		for range 3 {
			if got := requirePackSnooze(t, f.work(work)).Duration; got != time.Minute {
				t.Fatalf("target check snoozed for %s", got)
			}
		}
		if downloadIdentityRequestCount(f) != before {
			t.Fatal("a blocked observation contacted NZBFast")
		}
		f.want(download.PhaseDownloading, downloads.DetailClientTargetChanged)
		assertClientTargetEvents(t, f.app, f.row.ID, 1)
		f.app.downloader, f.app.nzbfastTarget = original, target
		f.must(f.work(work))
		f.want(download.PhaseImporting, "history_settled")
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		if f.count("addfile") != 1 {
			t.Fatal("episode recovery must preserve the single add")
		}
	})
}

func TestNZBFastPackResumesAfterClientRestore(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, db)
		jobID := f.queuePack(ctx)
		worker := tv.NewPackWorker(f.app.tvPacks)
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseDownloading, "add_acknowledged", true)
		target := f.app.nzbfastTarget
		f.app.nzbfastTarget = torrenttransport.NZBFastTarget("https://replacement.invalid")
		before := downloadIdentityRequestCount(f)
		for range 3 {
			if got := requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID))).Duration; got != time.Minute {
				t.Fatalf("target check snoozed for %s", got)
			}
		}
		f.wantPack(download.PhaseDownloading, downloads.DetailClientTargetChanged, true)
		assertClientTargetEvents(t, f.app, f.pack.ID, 1)
		if downloadIdentityRequestCount(f) != before {
			t.Fatal("a blocked pack observation contacted NZBFast")
		}
		f.app.nzbfastTarget = target
		// The import validates the whole season, including episodes whose
		// existing library files will be kept.
		f.finish(packFirst)
		f.finish("Harbor.Signal.S01E02.mkv")
		f.must(worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseImporting, "history_settled", true)
		importID := queueImportPack(t, f.app, ctx, f.pack.ID)
		importer := tv.NewPackImportWorker(f.app.tvPacks)
		f.must(importer.Work(f.workCtx, startPackImport(t, f.app.store, importID, f.pack.ID)))
		if imported := f.app.store.Catalog.Download.GetX(ctx, f.pack.ID); imported.Phase != download.PhaseImported {
			t.Fatalf("recovered pack phase = %s (%s)", imported.Phase, imported.Detail)
		}
		if f.count("addfile") != 1 {
			t.Fatal("pack recovery must preserve the single add")
		}
	})
}

func TestLegacyNZBFastObservationBindsOnlyAnExactMarker(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f := newTVWorkerFixture(t, db)
		f.run(workflow.TVSubmitAction)
		f.app.store.Catalog.Download.UpdateOneID(f.row.ID).ClearUsenetTarget().ExecX(f.Context())
		f.setPackClientState(tvAbsent)
		f.run(workflow.TVObserveAction)
		if row := f.want(download.PhaseSubmissionUnknown, "marker_absent"); row.UsenetTarget != "" || !row.AddIntent {
			t.Fatal("an absent marker supplied ownership or cleared the spent intent")
		}
		f.setPackClientState(tvQueued)
		f.run(workflow.TVObserveAction)
		if row := f.want(download.PhaseDownloading, "queue_observed"); row.UsenetTarget != f.app.nzbfastTarget || !row.AddIntent {
			t.Fatal("an exact marker did not restore endpoint ownership")
		}
		if f.count("addfile") != 1 {
			t.Fatal("legacy reconciliation sent a second add")
		}
	})
}

func TestHousekeepingRecoversUnacknowledgedTorrentOnRestoredClient(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		h := newAutograbHarnessFor(t, app)
		fake := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		defer fake.Close()
		configureFakeTorrent(t, app, fake)
		release := h.candidate(webAlpha, h.now)
		release.Release.Protocol = model.ProtocolTorrent
		release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
		row := h.run(grabdecision.SourceRss, h.now, release).Grabbed
		if row == nil {
			t.Fatal("no reserved Download")
		}
		workCtx := rivertest.WorkContext(ctx, app.store.Queue)
		if err := startIdentityTestJob(t, app, row.ID, "submit").run(workCtx); err != nil {
			t.Fatal(err)
		}
		row = app.store.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseAbandoned).
			SetRetention(download.RetentionActive).ClearClientID().SaveX(ctx)
		if err := app.store.Transact(ctx, func(tx *store.Tx) error { return app.enqueueCleanup(ctx, tx, row) }); err != nil {
			t.Fatal(err)
		}
		cleanup := startIdentityTestJob(t, app, row.ID, downloads.ClientCleanupAction)
		app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL("http://127.0.0.1:1").ExecX(ctx)
		if err := cleanup.run(workCtx); err != nil {
			t.Fatal(err)
		}
		assertClientTargetEvents(t, app, row.ID, 1)
		app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(fake.URL).ExecX(ctx)
		runDownloadIdentityHousekeeper(t, app, "downloads.client_cleanup")
		if err := startIdentityTestJob(t, app, row.ID, downloads.ClientCleanupAction).run(workCtx); err != nil {
			t.Fatal(err)
		}
		row = app.store.Catalog.Download.GetX(ctx, row.ID)
		if row.Retention != download.RetentionSeeding || row.ClientID != qbtest.Hash {
			t.Fatalf("restored client did not take seeding ownership: %+v", row)
		}
	})
}

func downloadIdentityRequestCount(f *tvWorkerFixture) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

type movieIdentityDownloader struct {
	fakeDownloader
	reads int
}

func (client *movieIdentityDownloader) Add(_ context.Context, marker string, _ []byte) (nzbfast.AddReceipt, error) {
	client.adds++
	client.marker = marker
	return nzbfast.AddReceipt{ClientID: "NZB-fixture"}, nil
}

func (client *movieIdentityDownloader) Observe(ctx context.Context, marker, known string) (nzbfast.Observation, error) {
	client.reads++
	return client.fakeDownloader.Observe(ctx, marker, known)
}

func TestMovieResumesAfterClientRestore(t *testing.T) {
	for _, protocol := range []model.ReleaseProtocol{model.ProtocolTorrent, model.ProtocolUsenet} {
		t.Run(string(protocol), func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
				ctx := t.Context()
				config := indexerTestConfig(t)
				config.Database = db
				app := openTestApp(t, config)
				h := newAutograbHarnessFor(t, app)
				if protocol == model.ProtocolUsenet {
					indexer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = w.Write([]byte(`<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>fixture</segment></segments></file></nzb>`))
					}))
					defer indexer.Close()
					settings, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Movie fixture", Driver: gen.IndexerDriver("newznab"),
						BaseUrl: indexer.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
					if err != nil {
						t.Fatal(err)
					}
					h.indexer = settings.Id.String()
					release := h.candidate(webAlpha, h.now)
					release.Release.Download = indexer.URL + "/api?t=get&id=fixture"
					runMovieIdentityRecovery(t, app, h, release, protocol)
					return
				}
				release := h.candidate(webAlpha, h.now)
				runMovieIdentityRecovery(t, app, h, release, protocol)
			})
		})
	}
}

func runMovieIdentityRecovery(t *testing.T, app *App, h *autograbHarness, release moviework.Candidate, protocol model.ReleaseProtocol) {
	t.Helper()
	ctx := t.Context()
	release.Release.Protocol = protocol
	torrent := qbtest.New(app.downloadDir, qbittorrent.Cookie)
	defer torrent.Close()
	client := &movieIdentityDownloader{fakeDownloader: fakeDownloader{root: app.downloadDir}}
	if protocol == model.ProtocolTorrent {
		configureFakeTorrent(t, app, torrent)
		release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
	} else {
		app.downloader = client
	}
	row := h.run(grabdecision.SourceRss, h.now, release).Grabbed
	if row == nil {
		t.Fatal("no reserved Download")
	}
	workCtx := rivertest.WorkContext(ctx, app.store.Queue)
	if err := startIdentityTestJob(t, app, row.ID, "submit").run(workCtx); err != nil {
		t.Fatal(err)
	}
	if submitted := app.store.Catalog.Download.GetX(ctx, row.ID); submitted.Phase != download.PhaseDownloading || !submitted.AddIntent {
		t.Fatalf("movie submit phase = %s (%s), intent = %t", submitted.Phase, submitted.Detail, submitted.AddIntent)
	}
	payload := filepath.Join(app.downloadDir, nzbfast.MovieCategory, row.ID)
	if protocol == model.ProtocolTorrent {
		payload = torrent.LastAdd().SavePath
		torrent.SetState("uploading", 1, 0)
		torrent.SetContentPath(filepath.Join(payload, fixture.MediaName))
	}
	if err := os.MkdirAll(payload, 0700); err != nil {
		t.Fatal(err)
	}
	media, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, fixture.MediaName), media, 0600); err != nil {
		t.Fatal(err)
	}
	observe := startIdentityTestJob(t, app, row.ID, "observe")
	originalUsenet := app.nzbfastTarget
	if protocol == model.ProtocolTorrent {
		app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL("http://127.0.0.1:1").ExecX(ctx)
	} else {
		app.nzbfastTarget = torrenttransport.NZBFastTarget("https://replacement.invalid")
	}
	before := client.reads
	for range 3 {
		requirePackSnooze(t, observe.run(workCtx))
	}
	if client.reads != before {
		t.Fatal("the blocked job read from NZBFast")
	}
	assertClientTargetEvents(t, app, row.ID, 1)
	if protocol == model.ProtocolTorrent {
		app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(torrent.URL).ExecX(ctx)
	} else {
		app.nzbfastTarget = originalUsenet
	}
	if err := observe.run(workCtx); err != nil {
		t.Fatal(err)
	}
	if err := startIdentityTestJob(t, app, row.ID, "import").run(workCtx); err != nil {
		t.Fatal(err)
	}
	updated := app.store.Catalog.Download.GetX(ctx, row.ID)
	_, torrentAdds, _ := torrent.Counts()
	if updated.Phase != download.PhaseImported || client.adds+torrentAdds != 1 {
		t.Fatalf("recovered movie phase=%s, adds=%d", updated.Phase, client.adds+torrentAdds)
	}
}

func TestTorrentTargetChangeAfterIntentBeforeAdd(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		h := newAutograbHarnessFor(t, app)
		fake := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		defer fake.Close()
		configureFakeTorrent(t, app, fake)
		release := h.candidate(webAlpha, h.now)
		release.Release.Protocol = model.ProtocolTorrent
		release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
		row := h.run(grabdecision.SourceRss, h.now, release).Grabbed
		if row == nil {
			t.Fatal("no reserved Download")
		}
		work := startIdentityTestJob(t, app, row.ID, "submit")
		originalPublish := app.store.OnPublish
		var changed bool
		app.store.OnPublish = func(ctx context.Context, tx *store.Tx, event *ent.Event) error {
			if originalPublish != nil {
				if err := originalPublish(ctx, tx, event); err != nil {
					return err
				}
			}
			if changed || event.Topic != "activity" {
				return nil
			}
			current, err := tx.Catalog.Download.Get(ctx, row.ID)
			if err != nil || current.Detail != "add_intent_persisted" {
				return err
			}
			changed = true
			return tx.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL("http://127.0.0.1:1").Exec(ctx)
		}
		workCtx := rivertest.WorkContext(ctx, app.store.Queue)
		requirePackSnooze(t, work.run(workCtx))
		if _, adds, _ := fake.Counts(); !changed || adds != 0 {
			t.Fatalf("target changed=%t, adds before restoration=%d", changed, adds)
		}
		if current := app.store.Catalog.Download.GetX(ctx, row.ID); current.AddIntent || current.Detail != downloads.DetailClientTargetChanged {
			t.Fatalf("the proven unsent add was not released: %s, intent=%t", current.Detail, current.AddIntent)
		}
		app.store.OnPublish = originalPublish
		app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(fake.URL).ExecX(ctx)
		if err := work.run(workCtx); err != nil {
			t.Fatal(err)
		}
		if err := startIdentityTestJob(t, app, row.ID, "observe").run(workCtx); err != nil {
			t.Fatal(err)
		}
		if _, adds, _ := fake.Counts(); adds != 1 {
			t.Fatalf("add and reconciliation sent %d requests, want one", adds)
		}
	})
}
