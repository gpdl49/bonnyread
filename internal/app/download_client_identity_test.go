package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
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
						SetReleaseTitle("Fixture").SetClientID(qbtest.Hash)
					if variant != "legacy_unbound" {
						create.SetTorrentTarget(target)
					}
					row := create.SaveX(ctx)
					err := first.store.Transact(ctx, func(tx *store.Tx) error {
						for _, action := range []string{downloads.ClientStop, downloads.ClientStart, downloads.ClientRelabel, downloads.ClientReannounce, downloads.ClientSkipFiles} {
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
				if len(jobs) != 5 {
					t.Fatalf("queued %d actions, want five", len(jobs))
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
		for _, variant := range []string{"unchanged", "key", "replacement", "legacy_unbound"} {
			t.Run(mutation+"/"+variant, func(t *testing.T) {
				checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
					var f *tvWorkerFixture
					var work attempt
					if mutation == "submit" {
						f = newTVWorkerFixture(t, db)
						work = f.start(tvSubmitAction)
					} else {
						f, _, _ = journaledTVFixture(t, db)
						f.run(tvImportAction)
						work = f.start(downloads.ClientCleanupAction)
					}
					ctx := f.Context()
					if f.row.UsenetTarget == "" || f.row.TorrentTarget != "" {
						t.Fatal("NZBFast grab did not capture a Usenet target")
					}
					before := len(f.requests)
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
					case "legacy_unbound":
						f.app.store.Catalog.Download.UpdateOneID(f.row.ID).ClearUsenetTarget().ExecX(ctx)
					}
					f.must(f.work(work))
					if variant == "replacement" || variant == "legacy_unbound" {
						if len(f.requests) != before || replacement.Load() != 0 {
							t.Fatal("a blocked job contacted a download client")
						}
						events, err := f.app.ListDownloadEvents(ctx, f.row.ID)
						f.must(err)
						for _, event := range events.Items {
							if event.Reason != nil && *event.Reason == downloads.DetailClientTargetChanged {
								return
							}
						}
						t.Fatal("no durable client refusal")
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
	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workArgs{}.Kind()).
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
	job := &river.Job[workArgs]{JobRow: row}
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
	for _, action := range []string{"submit", "seed_remove", "seed_stop"} {
		for _, variant := range []string{"unchanged", "password", "replacement"} {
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
					release.release.Protocol = model.ProtocolTorrent
					release.release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
					row := h.run(grabdecision.SourceRss, h.now, release).Grabbed
					if row == nil {
						t.Fatal("no reserved Download")
					}
					submit := startIdentityTestJob(t, app, row.ID, "submit")
					work := submit
					if action != "submit" {
						if err := submit.run(ctx); err != nil {
							t.Fatal(err)
						}
						fake.SetSeeding(10, 360000)
						update := app.store.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseImported).
							SetRetention(download.RetentionSeeding).SetClientID(qbtest.Hash)
						if action == "seed_remove" {
							update.SetRemoval(download.RemovalRemove)
						} else {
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
					if err := work.run(ctx); err != nil {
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
						if action == "submit" && (adds != 0 || updated.AddIntent) {
							t.Fatal("blocked submission spent its add intent")
						}
						return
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
					if err := work.run(t.Context()); err != nil {
						t.Fatal(err)
					}
					assertFile(t, filepath.Join(watch, id+".magnet"), false)
					assertFile(t, filepath.Join(newWatch, id+".magnet"), false)
					if got := app.store.Catalog.Download.GetX(t.Context(), id).Detail; got != downloads.DetailClientTargetChanged {
						t.Fatalf("detail = %s", got)
					}
				} else {
					if err := work.run(t.Context()); err != nil {
						t.Fatal(err)
					}
					assertFile(t, filepath.Join(watch, id+".magnet"), true)
				}
			})
		})
	}
}
