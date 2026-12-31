package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func (f *tvWorkerFixture) packRetryPath() string {
	return "/api/v1/tv/pack-reservations/" + f.pack.ID + "/retry"
}

func (f *tvWorkerFixture) retryPack(web *scopeFixture, version int64, cookie *http.Cookie, headers ...string) *httptest.ResponseRecorder {
	f.Helper()
	return web.call(http.MethodPost, f.packRetryPath(), fmt.Sprintf(`{"version":%d}`, version), cookie, headers...)
}

func (f *tvWorkerFixture) packRecoveryJobs() []*rivertype.JobRow {
	f.Helper()
	jobs, err := f.app.store.Queue.JobList(f.Context(), river.NewJobListParams().
		Kinds(tv.PackArgs{}.Kind(), tv.PackImportArgs{}.Kind()).OrderBy(river.JobListOrderByID, river.SortOrderDesc))
	f.must(err)
	return jobs.Jobs
}

func (f *tvWorkerFixture) currentPack() *ent.Download {
	f.Helper()
	row, err := downloadrow.ReadTVPack(f.Context(), f.app.store.Catalog, f.pack.ID)
	f.must(err)
	return row
}

func TestTVPackImportStartupRecovery(t *testing.T) {
	for _, state := range []rivertype.JobState{"missing", rivertype.JobStateDiscarded, rivertype.JobStateCancelled, rivertype.JobStateRunning} {
		t.Run(string(state), func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 4)
				f.finish(packShared)
				f.finish(packLast)
				s := f.app.store
				jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
				work, journal := f.planPackImport(jobID)
				first := journal[0]
				f.must(work.Apply(f.workCtx, first.ID, false))
				f.must(work.Apply(f.workCtx, first.ID, true))
				fileID := valueOf(s.Catalog.TVPackPlacement.GetX(ctx, first.ID).FileID)
				if fileID == 0 {
					t.Fatal("fixture did not record the first placement")
				}
				before := f.currentPack()
				events := s.Catalog.Event.Query().Where(event.TopicEQ("activity")).CountX(ctx)
				if state == "missing" {
					_, err := s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(), "DELETE FROM river_job WHERE id = ?"), jobID)
					f.must(err)
				} else {
					f.setJob(jobID, state)
				}

				f.must(f.recoverImports())
				f.must(f.recoverImports())
				row := f.currentPack()
				jobs := f.packRecoveryJobs()
				if len(jobs) != 1 {
					t.Fatalf("expected one import job row, got %v", jobs)
				}
				eventCount := s.Catalog.Event.Query().Where(event.TopicEQ("activity")).CountX(ctx)
				switch state {
				case "missing":
					if jobs[0].ID == jobID || row.Phase != before.Phase || row.Version != before.Version || eventCount != events {
						t.Fatalf("missing handoff: row=%s/%d, job=%+v", row.Phase, row.Version, jobs[0])
					}
					jobID = jobs[0].ID
				case rivertype.JobStateDiscarded:
					if jobs[0].ID != jobID || jobs[0].State != state || row.Phase != download.PhaseImportBlocked ||
						row.Detail != tv.ImportRetriesExhausted || row.Version != before.Version+1 || eventCount != events+1 {
						t.Fatalf("discarded recovery: row=%s(%s)/%d, job=%+v, events=%d", row.Phase, row.Detail, row.Version, jobs[0], eventCount-events)
					}
					for _, target := range row.Edges.Targets {
						if slices.Contains(first.ItemSlotIds, target.ItemSlotID) {
							if target.Outcome != downloadtarget.OutcomeImported || valueOf(target.MediaFileID) != fileID {
								t.Fatalf("recorded target %d: %s, file %v", target.ID, target.Outcome, target.MediaFileID)
							}
						} else if target.Outcome != downloadtarget.OutcomePending {
							t.Fatalf("unrecorded target %d: %s", target.ID, target.Outcome)
						}
					}
					wantDownloadNotice(t, s.Catalog, f.pack.ID, contract.ManualInteraction,
						"Episode 2: Imported", "Episode 3: Imported", "Episode 4: Not imported. The import ran out of retries.")
					path := filepath.Join(f.library, filepath.FromSlash(first.LibraryPath))
					content, err := os.ReadFile(path)
					if err != nil || string(content) != tvImportContent {
						t.Fatalf("recorded file changed: %q, %v", content, err)
					}
					web := f.http()
					web.expect(f.retryPack(web, row.Version, web.owner), http.StatusAccepted, "")
					submission := f.packRecoveryJobs()[0]
					observe := f.startPack(submission.ID)
					f.must(json.Unmarshal(submission.EncodedArgs, &observe.Args))
					f.must(tv.NewPackWorker(f.app.tvPacks).Work(f.workCtx, observe))
					jobID = f.packRecoveryJobs()[0].ID
				default:
					if jobs[0].ID != jobID || jobs[0].State != state || row.Phase != before.Phase ||
						row.Version != before.Version || eventCount != events {
						t.Fatalf("recovery changed a %s import: row=%s/%d, job=%+v", state, row.Phase, row.Version, jobs[0])
					}
					if state == rivertype.JobStateRunning {
						f.must(s.Transact(ctx, func(tx *store.Tx) error {
							return s.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
						}))
					}
					return
				}

				f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, startPackImport(t, s, jobID, row.ID)))
				if got := f.currentPack().Phase; got != download.PhaseImported {
					t.Fatalf("replayed pack phase = %s, want imported", got)
				}
				if got := valueOf(s.Catalog.TVPackPlacement.GetX(ctx, first.ID).FileID); got != fileID {
					t.Fatalf("replay changed recorded file ID %d to %d", fileID, got)
				}
			})
		})
	}
}

func TestTVPackRetryObservationHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, database)
		web := f.http()
		original := f.queuePack(ctx)
		worker := tv.NewPackWorker(f.app.tvPacks)
		f.mu.Lock()
		f.loseReply = true
		f.mu.Unlock()
		requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(original)))
		before := f.wantPack(download.PhaseSubmissionUnknown, "add_response_unknown", true)

		web.expect(f.retryPack(web, before.Version, web.owner), http.StatusConflict, "conflict")
		f.setJob(original, rivertype.JobStateDiscarded)
		web.expect(f.retryPack(web, before.Version-1, web.owner), http.StatusPreconditionFailed, "precondition_failed")
		web.expect(f.retryPack(web, 0, web.owner), http.StatusBadRequest, "validation_failed")
		web.expect(f.retryPack(web, before.Version, web.owner, "Idempotency-Key", ""), http.StatusBadRequest, "validation_failed")

		const key = "pack-observation-recovery"
		first := f.retryPack(web, before.Version, web.owner, "Idempotency-Key", key)
		web.expect(first, http.StatusAccepted, "")
		accepted := decode[gen.TVPackRetryAccepted](t, first)
		if accepted.ReservationId.String() != before.ID || accepted.Version != before.Version+1 ||
			first.Header().Get("Idempotent-Replayed") != "false" {
			t.Fatalf("recovery response = %+v, headers %v", accepted, first.Header())
		}
		replay := f.retryPack(web, before.Version, web.owner, "Idempotency-Key", key)
		web.expect(replay, http.StatusAccepted, "")
		if replay.Header().Get("Idempotent-Replayed") != "true" || decode[gen.TVPackRetryAccepted](t, replay) != accepted {
			t.Fatalf("recovery replay = %v %s", replay.Header(), replay.Body)
		}
		web.expect(f.retryPack(web, accepted.Version, web.owner, "Idempotency-Key", key), http.StatusUnprocessableEntity, "idempotency_key_reused")
		web.expect(f.retryPack(web, accepted.Version, web.owner), http.StatusConflict, "conflict")
		jobs := f.packRecoveryJobs()
		if len(jobs) != 2 || jobs[0].ID == original || jobs[0].Kind != (tv.PackArgs{}).Kind() {
			t.Fatalf("expected one observation retry, got %v", jobs)
		}
		var args tv.PackArgs
		f.must(json.Unmarshal(jobs[0].EncodedArgs, &args))
		if !args.ObserveOnly || args.GrabID != before.ID {
			t.Fatalf("unsafe retry args %+v", args)
		}
		audits := f.web.audit("tv_pack.retry")
		wantDiff := map[string]any{"rootId": before.Edges.TvPack.RootFolderID, "version": float64(accepted.Version),
			"jobId": fmt.Sprint(jobs[0].ID), "jobKind": args.Kind()}
		if len(audits) != 1 || audits[0].ActorUserID != web.ownerID() || audits[0].TargetID != before.ID ||
			audits[0].OperationID != "retryTVPackReservation" || !reflect.DeepEqual(audits[0].Diff, wantDiff) {
			t.Fatalf("unexpected recovery audit %v", audits)
		}
		f.setPackClientState(tvAbsent)
		job := f.startPack(jobs[0].ID)
		job.Args = args
		requirePackSnooze(t, worker.Work(f.workCtx, job))
		row := f.wantPack(download.PhaseSubmissionUnknown, "marker_absent", true)
		if row.Version != accepted.Version+1 || len(row.Edges.Targets) != len(before.Edges.Targets) ||
			row.Edges.Targets[0].ID != before.Edges.Targets[0].ID || f.count("addfile") != 1 || f.count("nzb") != 1 {
			t.Fatalf("observation changed claims or repeated submission: requests %v", f.requests)
		}
	})
}

func TestTVPackRetryImportCompetingHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 2)
		f.finish("Harbor.Signal.S01E02.mkv")
		// Keep the original journal but discard its worker before placement.
		oldJob := queueImportPack(t, f.app, ctx, f.pack.ID)
		_, journal := f.planPackImport(oldJob)
		f.setJob(oldJob, rivertype.JobStateDiscarded)

		// A live job in the opposite lane still blocks the import retry.
		active, err := f.app.store.Queue.Insert(ctx, tv.PackArgs{GrabID: f.pack.ID}, nil)
		f.must(err)
		web := f.http()
		before := f.currentPack()
		web.expect(f.retryPack(web, before.Version, web.owner), http.StatusConflict, "conflict")
		f.setJob(active.Job.ID, rivertype.JobStateCancelled)

		const callers = 4
		ready, codes := make(chan struct{}), make(chan int, callers)
		for range callers {
			r := httptest.NewRequest(http.MethodPost, f.packRetryPath(), strings.NewReader(fmt.Sprintf(`{"version":%d}`, before.Version)))
			r.Header.Set("Origin", identityOrigin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", uuid.NewString())
			r.AddCookie(web.owner)
			go func() {
				<-ready
				w := httptest.NewRecorder()
				web.handler.ServeHTTP(w, r)
				codes <- w.Code
			}()
		}
		close(ready)
		got := map[int]int{}
		for range callers {
			got[<-codes]++
		}
		if got[http.StatusAccepted] != 1 || got[http.StatusPreconditionFailed] != callers-1 {
			t.Fatalf("expected one accepted retry and stale competitors, got %v", got)
		}
		jobs := f.packRecoveryJobs()
		row := f.currentPack()
		if len(jobs) != 3 || jobs[0].Kind != (tv.PackImportArgs{}).Kind() || row.Version != before.Version+1 ||
			len(row.Edges.Targets) != len(before.Edges.Targets) || len(f.web.audit("tv_pack.retry")) != 1 {
			t.Fatalf("competing retries changed the reservation or created extra jobs: %+v, %v", row, jobs)
		}

		queueReads, historyReads := f.count("queue"), f.count("history")
		job := startPackImport(t, f.app.store, jobs[0].ID, row.ID)
		f.must((tv.NewPackImportWorker(f.app.tvPacks)).Work(f.workCtx, job))
		imported := f.currentPack()
		after, err := tv.ReadPackJournal(ctx, f.app.store.Catalog, row.ID)
		f.must(err)
		// The gain target is imported rather than deleted (D30).
		if imported.Phase != download.PhaseImported || len(imported.Edges.Targets) != 1 ||
			imported.Edges.Targets[0].Outcome != downloadtarget.OutcomeImported ||
			len(after) != 1 || after[0].ID != journal[0].ID || !after[0].Cleaned ||
			f.count("queue") != queueReads || f.count("history") != historyReads || f.count("nzb") != 0 || f.count("addfile") != 0 {
			t.Fatalf("import did not complete from the original journal: %+v, %v, requests %v", imported, after, f.requests)
		}
		web.expect(f.retryPack(web, imported.Version, web.owner), http.StatusConflict, "conflict")
	})
}

func TestTVPackRetryRefusalsHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, database)
		web := f.http()
		db := f.app.store.Catalog
		row := f.currentPack()
		refuse := func() {
			t.Helper()
			before := f.currentPack()
			web.expect(f.retryPack(web, before.Version, web.owner), http.StatusConflict, "conflict")
			after := f.currentPack()
			if before.Version != after.Version || len(after.Edges.Targets) != 1 ||
				len(f.packRecoveryJobs()) != 0 || len(f.web.audit("tv_pack.retry")) != 0 {
				t.Fatalf("refusal changed the reservation, jobs or audit: %+v", after)
			}
		}
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(), query), args...)
			f.must(err)
		}
		// Raw writes seed phases that DLD-042 would not reach from here.
		refuse() // prepared without an intent
		exec("UPDATE downloads SET add_intent = ?, phase = 'failed' WHERE id = ?", true, row.ID)
		refuse()
		exec("UPDATE downloads SET phase = 'importing' WHERE id = ?", row.ID)
		refuse() // no verified client identity
		exec("UPDATE downloads SET phase = 'submission_unknown' WHERE id = ?", row.ID)
		exec("UPDATE downloads SET nzb_url = '' WHERE id = ?", row.ID)
		refuse() // sanitized backup
		exec("UPDATE downloads SET nzb_url = ? WHERE id = ?", row.NzbURL, row.ID)
		exec("UPDATE tv_pack_downloads SET offer_snapshot = NULL WHERE download_id = ?", row.ID)
		refuse()
		offer, err := json.Marshal(row.Edges.TvPack.OfferSnapshot)
		f.must(err)
		exec("UPDATE tv_pack_downloads SET offer_snapshot = ? WHERE download_id = ?", string(offer), row.ID)
		row = f.currentPack()

		otherRoot := uuid.NewString()
		db.RootFolder.Create().SetID(otherRoot).SetPath(filepath.Join(t.TempDir(), "other-tv")).
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		group := func(name, root string) string {
			w := web.call(http.MethodPost, "/api/v1/library-groups", fmt.Sprintf(`{"name":%q,"rootFolderIds":[%q]}`, name, root), web.owner)
			web.expect(w, http.StatusCreated, "")
			return decode[struct{ ID string }](t, w).ID
		}
		original, current := group("Original", row.Edges.TvPack.RootFolderID), group("Current", otherRoot)
		_, originalOnly := web.scopedUser("pack-original", fmt.Sprintf(`{"role":"manager","kinds":["tv"],"libraryGroupIds":[%q]}`, original))
		_, currentOnly := web.scopedUser("pack-current", fmt.Sprintf(`{"role":"manager","kinds":["tv"],"libraryGroupIds":[%q]}`, current))
		_, viewer := web.scopedUser("pack-viewer", fmt.Sprintf(`{"role":"viewer","kinds":["tv"],"libraryGroupIds":[%q]}`, original))
		web.expect(f.retryPack(web, row.Version, viewer), http.StatusForbidden, "forbidden")
		web.expect(f.retryPack(web, row.Version, currentOnly), http.StatusNotFound, "not_found")
		db.TitleSlot.UpdateOneID(row.Edges.TvPack.TitleSlotID).SetRootFolderID(otherRoot).ExecX(ctx)
		web.expect(f.retryPack(web, row.Version, originalOnly), http.StatusNotFound, "not_found")
		web.expect(f.retryPack(web, row.Version, currentOnly), http.StatusNotFound, "not_found")
		refuse() // both scopes are required, then a move still refuses

		db.TitleSlot.UpdateOneID(row.Edges.TvPack.TitleSlotID).SetRootFolderID(row.Edges.TvPack.RootFolderID).ExecX(ctx)
		// A different operator cannot recover after the original requester loses authority.
		db.User.UpdateOneID(*row.Edges.TvPack.RequesterID).SetDisabled(true).ExecX(ctx)
		web.expect(f.retryPack(web, row.Version, originalOnly), http.StatusConflict, "conflict")
		db.User.UpdateOneID(*row.Edges.TvPack.RequesterID).SetDisabled(false).ExecX(ctx)
		const key = "scoped-replay"
		web.expect(f.retryPack(web, row.Version, originalOnly, "Idempotency-Key", key), http.StatusAccepted, "")
		db.TitleSlot.UpdateOneID(row.Edges.TvPack.TitleSlotID).SetRootFolderID(otherRoot).ExecX(ctx)
		web.expect(f.retryPack(web, row.Version, originalOnly, "Idempotency-Key", key), http.StatusNotFound, "not_found")
		jobs := f.packRecoveryJobs()
		if len(jobs) != 1 || len(f.web.audit("tv_pack.retry")) != 1 {
			t.Fatal("scope refusals queued extra work")
		}
		job := f.startPack(jobs[0].ID)
		f.must(json.Unmarshal(jobs[0].EncodedArgs, &job.Args))
		var cancelled *river.JobCancelError
		if err := (tv.NewPackWorker(f.app.tvPacks)).Work(f.workCtx, job); !errors.As(err, &cancelled) {
			t.Fatalf("a retry queued before a move must cancel, got %v", err)
		}
		if f.count("queue") != 0 || f.count("history") != 0 || f.count("nzb") != 0 || f.count("addfile") != 0 {
			t.Fatal("scope refusals contacted the indexer or downloader")
		}
	})
}
