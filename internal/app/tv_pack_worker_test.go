package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func newTVPackWorkerFixture(t *testing.T, database store.DatabaseConfig, extraQueues ...string) (*tvWorkerFixture, context.Context) {
	t.Helper()
	return newTVPackFixtureEpisodes(t, database, 2, extraQueues...)
}

func newTVPackFixtureEpisodes(t *testing.T, database store.DatabaseConfig, count int, extraQueues ...string) (*tvWorkerFixture, context.Context) {
	t.Helper()
	aired := "2021-01-01"
	episodes := []model.TVCatalogEpisode{{TVDBID: 301, Title: "First episode", Number: 1, AirDate: &aired}}
	for number := 3; number <= count; number++ {
		episodes = append(episodes, model.TVCatalogEpisode{
			TVDBID: int64(300 + number), Title: "Episode " + strconv.Itoa(number), Number: number, AirDate: &aired,
		})
	}
	f := newTVWorkerServices(newTVImportFixture(t, database, episodes...), extraQueues...)
	app, db := f.app, f.app.store.Catalog
	owner := db.User.Query().OnlyX(t.Context())
	principal, err := app.credentials.PrincipalFor(t.Context(), owner, "", "")
	f.must(err)
	ctx := httpapi.WithPrincipal(t.Context(), principal)
	var first *ent.ItemSlot
	for _, extra := range episodes {
		episode, err := app.store.TVEpisodeByTVDBID(ctx, extra.TVDBID)
		f.must(err)
		_, err = app.setTVEpisodeMonitoring(ctx, strconv.FormatInt(f.series, 10), strconv.FormatInt(episode.ID, 10), true)
		f.must(err)
		db.Item.UpdateOneID(episode.ID).SetRuntimeMin(42).ExecX(ctx)
		if extra.Number == 1 {
			first = db.ItemSlot.Query().Where(itemslot.ItemIDEQ(episode.ID), itemslot.TitleSlotIDEQ(f.place.ID)).OnlyX(ctx)
		}
	}
	db.Indexer.UpdateOneID(f.indexerID).SetEnableInteractiveSearch(true).ExecX(ctx)
	db.QualityProfile.UpdateOneID(f.place.QualityProfileID).SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").ExecX(ctx)
	db.Item.UpdateOneID(f.slot.ItemID).SetRuntimeMin(42).ExecX(ctx)
	// The incumbent leaves one non-gaining slot that must stay reserved.
	db.TitleSlot.UpdateOneID(f.place.ID).SetPackPolicyOverride(map[string]any{"policy": "any"}).ExecX(ctx)
	file := db.CatalogFile.Create().SetTitleSlotID(f.place.ID).SetRootFolderID(f.place.RootFolderID).
		SetPath("Harbor.Signal.S01E01.1080p.BluRay.H264-Test.mkv").SetSizeBytes(1000000).SaveX(ctx)
	db.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(first.ID).ExecX(ctx)
	snapshot, err := app.tvSearch().ReadSeasonEvaluation(ctx, db, f.place.ID, f.info.SeasonID, app.clock(), "")
	f.must(err)
	offer := snapshot.Offer
	offer.FullSeason = true
	for number := 1; number <= count; number++ {
		offer.Targets = append(offer.Targets, model.TVPackTarget{
			ItemSlotID: snapshot.SlotByNumber[number], Episode: number, Gain: number != 1,
		})
	}
	f.must(app.store.Transact(ctx, func(tx *store.Tx) error {
		f.pack, err = tvcatalog.ClaimTVPackGrab(ctx, tx, 42, time.Now(), owner.ID, model.Release{
			ID: managed.ManagedResultID(f.indexerID, strings.Repeat("a", 64)), Title: "Harbor.Signal.S01.1080p.WEB-DL.H264-Test",
			SizeBytes: 1000000, Protocol: model.ProtocolUsenet, NZBURL: f.indexerURL + "/api?t=get&id=fixture", TVPack: &offer,
			Metadata: &model.ReleaseMetadata{Languages: []string{"fr"}, Attributes: map[string]string{"language": "fra", "uploader": "PackCrew"}},
		})
		if err != nil {
			return err
		}
		return app.captureNZBFastTarget(ctx, tx, f.pack)
	}))
	return f, ctx
}

func (f *tvWorkerFixture) startPack(jobID int64) *river.Job[tv.PackArgs] {
	f.Helper()
	ctx, s := f.Context(), f.app.store
	_, err := s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(),
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?"), jobID)
	f.must(err)
	row, err := s.Queue.JobGet(ctx, jobID)
	f.must(err)
	return &river.Job[tv.PackArgs]{JobRow: row, Args: tv.PackArgs{GrabID: f.pack.ID}}
}

func (f *tvWorkerFixture) queuePack(ctx context.Context) int64 {
	f.Helper()
	f.must(f.app.enqueueTVPackSubmission(ctx, f.pack.ID))
	f.must(f.app.enqueueTVPackSubmission(ctx, f.pack.ID))
	jobs, err := f.app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackArgs{}).Kind()))
	f.must(err)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].Queue != (tv.PackArgs{}).InsertOpts().Queue {
		f.Fatalf("expected one private pack job, got %d", len(jobs.Jobs))
	}
	return jobs.Jobs[0].ID
}

func (f *tvWorkerFixture) wantPack(phase download.Phase, detail string, intent bool) *ent.Download {
	f.Helper()
	ctx, db := f.Context(), f.app.store.Catalog
	row, err := downloadrow.ReadTVPack(ctx, db, f.pack.ID)
	f.must(err)
	if row.Phase != phase || row.Detail != detail || row.AddIntent != intent {
		f.Fatalf("pack is %s/%s/intent=%t, want %s/%s/intent=%t", row.Phase, row.Detail, row.AddIntent, phase, detail, intent)
	}
	// The targets are the gain episodes only (D30): episode 2, not the
	// already-satisfied episode 1.
	offer := row.Edges.TvPack.OfferSnapshot
	if len(row.Edges.Targets) != 1 || len(offer.Targets) != 2 || offer.Targets[0].Gain || !offer.Targets[1].Gain ||
		row.Edges.Targets[0].ItemSlotID != offer.Targets[1].ItemSlotID {
		f.Fatal("worker changed the pack footprint")
	}
	f.wantLibraryUntouched()
	if db.CatalogFile.Query().CountX(ctx) != 1 || db.Download.Query().Where(downloadrow.NotTVPack()).ExistX(ctx) {
		f.Fatal("worker created files or episode downloads")
	}
	return row
}

func TestTVPackWorkerRecovery(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, database)
		jobID := f.queuePack(ctx)
		// The job list exposes pack status to a system jobs reader.
		visible, err := f.app.getJob(ctx, httpapi.Call{JobID: strconv.FormatInt(jobID, 10)})
		f.must(err)
		var body gen.Job
		f.must(json.Unmarshal(visible.Body, &body))
		if body.Type != "tv_pack_submission" || body.Target.Id != f.pack.ID {
			t.Fatalf("unexpected pack job: %+v", body)
		}
		worker := tv.NewPackWorker(f.app.tvPacks)
		f.mu.Lock()
		f.loseReply = true
		f.mu.Unlock()
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseSubmissionUnknown, "add_response_unknown", true)

		// Missing or ambiguous observations must keep the spent intent.
		f.setPackClientState(tvAbsent)
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseSubmissionUnknown, "marker_absent", true)
		f.setPackClientState(tvAmbiguous)
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseSubmissionUnknown, "ambiguous_marker", true)
		f.setPackClientState(tvQueued)
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobID)))
		if row := f.wantPack(download.PhaseDownloading, "queue_observed", true); row.ClientID != "NZB-tv" {
			t.Fatalf("reconciled client ID = %q", row.ClientID)
		}
		f.finish("")
		f.must(worker.Work(f.workCtx, f.startPack(jobID)))
		f.wantPack(download.PhaseImporting, "history_settled", true)
		job, err := f.app.store.Queue.JobGet(ctx, jobID)
		f.must(err)
		if job.State != rivertype.JobStateCompleted || f.count("addfile") != 1 || f.count("nzb") != 1 {
			t.Fatalf("job state %s, requests %v", job.State, f.requests)
		}
		// Recording the settled payload queued the pack import (D30 handoff).
		imports, err := f.app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackImportArgs{}).Kind()))
		f.must(err)
		if len(imports.Jobs) != 1 || imports.Jobs[0].Queue != workflow.IOQueue {
			t.Fatalf("settled payload queued %d import jobs", len(imports.Jobs))
		}
		f.queuePack(ctx) // terminal handoff is idempotent
		err = f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, _, err := tvcatalog.ClaimTVGrab(ctx, tx, f.pack.Edges.Targets[0].ItemSlotID, model.Release{
				ID: managed.ManagedResultID(f.indexerID, strings.Repeat("b", 64)), Protocol: model.ProtocolUsenet, NZBURL: f.pack.NzbURL,
				Title: "Harbor.Signal.S01E01.1080p.WEB-DL.H264-Test",
			})
			return err
		})
		if !errors.Is(err, store.ErrTVSlotBusy) {
			t.Fatalf("gain episode lost its claim: %v", err)
		}
	})
}

func (f *tvWorkerFixture) setPackClientState(state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

func requirePackSnooze(t *testing.T, err error) *river.JobSnoozeError {
	t.Helper()
	var snooze *river.JobSnoozeError
	if !errors.As(err, &snooze) {
		t.Fatalf("expected pack retry, got %v", err)
	}
	return snooze
}

func TestTVPackWorkerRevalidatesBeforeAdd(t *testing.T) {
	for _, name := range []string{"indexer_origin", "budget", "placement_during_fetch", "footprint_during_fetch", "fence_during_fetch"} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, database)
				s := f.app.store
				id := f.queuePack(ctx)
				phase, detail := download.PhaseFailed, "submission_revalidation_refused"
				var wantErr error
				fetches := 0
				var onFetch func()
				switch name {
				case "indexer_origin":
					s.Catalog.Indexer.UpdateOneID(f.indexerID).SetBaseURL("http://127.0.0.1:1").ExecX(ctx)
				case "budget":
					source, err := managed.ReadIndexer(ctx, s.Catalog, f.indexerID)
					f.must(err)
					_, err = f.app.managed.ReserveIndexerRequest(ctx, source, "grab")
					f.must(err)
					phase, detail = download.PhaseSubmitting, "indexer_budget_denied"
				case "placement_during_fetch":
					fetches = 1
					onFetch = func() {
						if err := s.Catalog.TitleSlot.UpdateOneID(f.place.ID).SetPath("moved").Exec(ctx); err != nil {
							t.Error(err)
						}
					}
				case "footprint_during_fetch":
					fetches = 1
					onFetch = func() {
						if err := s.Catalog.ItemSlot.UpdateOneID(f.slot.ID).SetMonitored(false).Exec(ctx); err != nil {
							t.Error(err)
						}
					}
				case "fence_during_fetch":
					fetches = 1
					wantErr = store.ErrStaleClaim
					phase, detail = download.PhaseSubmitting, ""
					onFetch = func() {
						_, err := s.Claim(ctx, "tv_pack:"+f.pack.ID, f.startPack(id).JobRow)
						if err != nil {
							t.Error(err)
						}
					}
				}
				f.mu.Lock()
				f.onFetch = onFetch
				f.mu.Unlock()
				err := (tv.NewPackWorker(f.app.tvPacks)).Work(f.workCtx, f.startPack(id))
				switch {
				case wantErr != nil:
					if !errors.Is(err, wantErr) {
						t.Fatalf("stale worker got %v, want %v", err, wantErr)
					}
				case name == "budget":
					if requirePackSnooze(t, err).Duration <= workflow.ObservationDelay {
						t.Fatal("budget delay ignored the retry time")
					}
				default:
					f.must(err)
				}
				f.wantPack(phase, detail, false)
				if f.count("nzb") != fetches || f.count("addfile") != 0 {
					t.Fatalf("unexpected requests: %v", f.requests)
				}
				// A refused revalidation means the offer changed, not that the
				// release is bad: it is not blocklisted (EVL-058).
				if s.Catalog.Blocklist.Query().ExistX(ctx) {
					t.Fatal("a refused revalidation blocklisted the pack's release")
				}
			})
		})
	}
}

func TestTVPackWorkerPriorMarkerAndSpentIntent(t *testing.T) {
	for _, name := range []string{"held_marker", "crash_before_send"} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, database)
				id := f.queuePack(ctx)
				phase, detail := download.PhaseDuplicateHeld, "external_or_unresolved_original"
				if name == "held_marker" {
					f.setPackClientState(tvHeld)
				} else {
					// Simulate a process dying after the durable transition and
					// before sending its one allowed add.
					f.app.store.Catalog.Download.UpdateOneID(f.pack.ID).SetAddIntent(true).
						SetPhase(download.PhaseSubmissionUnknown).AddVersion(1).ExecX(ctx)
					phase, detail = download.PhaseSubmissionUnknown, "marker_absent"
				}
				// Repeated observation after years have passed still keeps every
				// claim. Even a discarded River job can be handed off again.
				s := f.app.store
				_, err := s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(),
					"UPDATE downloads SET created_at = ? WHERE id = ?"), time.Now().AddDate(-10, 0, 0), f.pack.ID)
				f.must(err)
				worker := tv.NewPackWorker(f.app.tvPacks)
				for range 3 {
					requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(id)))
					f.wantPack(phase, detail, true)
					if err := f.app.enqueueTVPackImport(ctx, f.pack.ID); !errors.Is(err, tv.ErrPackPayload) {
						t.Fatalf("uncertain pack became importable: %v", err)
					}
				}
				_, err = s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(),
					"UPDATE river_job SET state = 'discarded', finalized_at = CURRENT_TIMESTAMP WHERE id = ?"), id)
				f.must(err)
				f.wantPack(phase, detail, true)
				f.must(f.app.enqueueTVPackSubmission(ctx, f.pack.ID))
				jobs, err := s.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackArgs{}).Kind()).States(rivertype.JobStateAvailable))
				f.must(err)
				if len(jobs.Jobs) != 1 {
					t.Fatalf("expected a new observation job, got %d", len(jobs.Jobs))
				}
				requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(jobs.Jobs[0].ID)))
				row := f.wantPack(phase, detail, true)
				if name == "held_marker" && (row.HeldClientID != "NZB-held" || row.ClientID != "") {
					t.Fatal("reconciliation treated the unresolved duplicate as the original")
				}
				if f.count("nzb") != 0 || f.count("addfile") != 0 {
					t.Fatalf("existing or spent submission attempted a new fetch or add: %v", f.requests)
				}
			})
		})
	}
}

func TestTVPackWorkerRiverScheduling(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, database, (tv.PackArgs{}).InsertOpts().Queue)
		id := f.queuePack(ctx)
		wait := func(description string, ready func(*rivertype.JobRow) bool) {
			t.Helper()
			deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for {
				job, err := f.app.store.Queue.JobGet(deadline, id)
				if err == nil && ready(job) {
					return
				}
				select {
				case <-deadline.Done():
					t.Fatalf("River did not %s: %v", description, deadline.Err())
				case <-ticker.C:
				}
			}
		}
		wait("snooze the first attempt", func(job *rivertype.JobRow) bool {
			// River records short snoozes as available jobs with a future
			// scheduled_at, so the persisted snooze counter is the evidence.
			return bytes.Contains(job.Metadata, []byte(`"snoozes"`))
		})
		f.finish("")
		wait("complete after observing history", func(job *rivertype.JobRow) bool {
			return job.State == rivertype.JobStateCompleted
		})
		f.wantPack(download.PhaseImporting, "history_settled", true)
		if f.count("addfile") != 1 || f.count("nzb") != 1 {
			t.Fatalf("River retried the add: %v", f.requests)
		}
	})
}

// A season pack is a Download (D30), so the DLD-094 user actions apply to it:
// failing or ignoring it ends it and frees its gain slots, and a running pack
// import refuses the action like an episode import does.
func TestUserActionsOnTVPackDownload(t *testing.T) {
	for _, test := range []struct {
		action, body string
		phase        download.Phase
	}{
		{"fail", `,"blocklist":false,"search":false`, download.PhaseFailed},
		{"ignore", ``, download.PhaseAbandoned},
	} {
		t.Run(test.action, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, database)
				s, web := f.app.store, f.http()
				route := "/api/v1/downloads/" + f.pack.ID + "/" + test.action
				gain := f.pack.Edges.Targets[0].ItemSlotID
				claim := func(key string) error {
					return s.Transact(ctx, func(tx *store.Tx) error {
						_, _, err := tvcatalog.ClaimTVGrab(ctx, tx, gain, model.Release{
							ID: managed.ManagedResultID(f.indexerID, strings.Repeat(key, 64)), Protocol: model.ProtocolUsenet, NZBURL: f.pack.NzbURL,
							Title: "Harbor.Signal.S01E02.1080p.WEB-DL.H264-Test",
						})
						return err
					})
				}
				if err := claim("b"); !errors.Is(err, store.ErrTVSlotBusy) {
					t.Fatalf("an open pack did not hold its gain slot: %v", err)
				}

				// A running pack import refuses the action.
				inserted, err := s.Queue.Insert(ctx, tv.PackImportArgs{GrabID: f.pack.ID}, nil)
				f.must(err)
				startPackImport(t, s, inserted.Job.ID, f.pack.ID)
				f.must(s.Transact(ctx, func(tx *store.Tx) error {
					running, err := f.app.importRunning(ctx, tx, f.pack.ID)
					if err == nil && !running {
						t.Error("importRunning missed the running pack import")
					}
					return err
				}))
				body := fmt.Sprintf(`{"version":%d%s}`, f.currentPack().Version, test.body)
				web.expect(web.call(http.MethodPost, route, body, web.owner), http.StatusConflict, "conflict")
				f.setJob(inserted.Job.ID, rivertype.JobStateCancelled)

				web.expect(web.call(http.MethodPost, route, body, web.owner), http.StatusOK, "")
				row := f.currentPack()
				if row.Phase != test.phase || row.Edges.TvPack == nil {
					t.Fatalf("pack is %s after %s", row.Phase, test.action)
				}
				web.expect(web.call(http.MethodPost, route, fmt.Sprintf(`{"version":%d%s}`, row.Version, test.body), web.owner),
					http.StatusConflict, "conflict")
				// The ended pack no longer holds its gain slot (EVL-061).
				f.must(claim("c"))
			})
		})
	}
}

func (app *App) enqueueTVPackSubmission(ctx context.Context, id string) error {
	return app.tvPacks().EnqueueSubmission(ctx, id, requestPrincipal(ctx))
}

func (app *App) enqueueTVPackImport(ctx context.Context, id string) error {
	return app.tvPacks().EnqueueImport(ctx, id, requestPrincipal(ctx))
}
