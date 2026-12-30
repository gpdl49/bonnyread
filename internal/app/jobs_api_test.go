package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

func TestJobsListScopeAndPagination(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		web := f.http()
		ctx := t.Context()
		memberID, member := web.scopedUser("jobs-tv-member", `{"role":"member","kinds":["tv"]}`)
		_, other := web.scopedUser("jobs-movie-member", `{"role":"member","kinds":["movie"]}`)
		_, operator := web.scopedUser("jobs-operator", `{"role":"manager","kinds":["movie"]}`)
		db := f.app.store
		insert := func(snapshotState rivertype.JobState, creator string) *rivertype.JobRow {
			t.Helper()
			id := uuid.NewString()
			f.must(db.Catalog.TVSearch.Create().SetID(id).SetItemSlotID(f.slot.ID).Exec(ctx))
			opts := &river.InsertOpts{Metadata: []byte(fmt.Sprintf(`{"job_creator":%q,"job_permission":"library:execute:search"}`, creator))}
			result, err := db.Queue.Insert(ctx, workflow.Args{Action: workflow.TVSearchAction, Target: id, TorrentTarget: "https://tracker.invalid/?apikey=hidden-fixture-key"}, opts)
			f.must(err)
			sets := "state=?"
			switch snapshotState {
			case rivertype.JobStateCompleted:
				sets += ", finalized_at=CURRENT_TIMESTAMP"
			case rivertype.JobStateRetryable, rivertype.JobStateScheduled:
				// Keep River's scheduler from promoting these fixture rows.
				if db.IsPostgres() {
					sets += ", scheduled_at=CURRENT_TIMESTAMP + INTERVAL '1 hour'"
				} else {
					sets += ", scheduled_at=strftime('%Y-%m-%d %H:%M:%f', 'now', '+1 hour')"
				}
			}
			_, err = db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(), "UPDATE river_job SET "+sets+" WHERE id=?"), string(snapshotState), result.Job.ID)
			f.must(err)
			return result.Job
		}
		old := insert(rivertype.JobStateCompleted, memberID)
		hidden := insert(rivertype.JobStateAvailable, "")
		newest := insert(rivertype.JobStateRetryable, memberID)
		insert(rivertype.JobStateScheduled, memberID)
		insert(rivertype.JobStateRunning, memberID)

		const root = "/api/v1/jobs"
		list := func(path string, caller *http.Cookie) gen.JobPage {
			t.Helper()
			w := web.call(http.MethodGet, root+path, "", caller)
			web.expect(w, http.StatusOK, "")
			if strings.Contains(w.Body.String(), "hidden-fixture-key") || strings.Contains(w.Body.String(), "torrentTarget") {
				t.Fatal("response exposed worker arguments")
			}
			return decode[gen.JobPage](t, w)
		}
		page := list("?type=tv_search&limit=1&include=totalCount&createdBy="+url.QueryEscape(memberID), member)
		if len(page.Items) != 1 || page.TotalCount == nil || *page.TotalCount != 4 || !page.NextCursor.IsSpecified() || page.NextCursor.IsNull() {
			t.Fatalf("unexpected first page: %+v", page)
		}
		after, err := page.NextCursor.Get()
		f.must(err)
		second := list("?type=tv_search&limit=1&include=totalCount&createdBy="+url.QueryEscape(memberID)+"&cursor="+url.QueryEscape(after), member)
		if len(second.Items) != 1 || second.Items[0].Id == page.Items[0].Id {
			t.Fatalf("cursor repeated a job: %+v", second)
		}
		memberPage := list("?type=tv_search&include=totalCount", member)
		if memberPage.TotalCount == nil || *memberPage.TotalCount != 4 || len(memberPage.Items) != 4 {
			t.Fatalf("hidden job affected the member's page: %+v", memberPage)
		}
		operatorPage := list("?type=tv_search&include=totalCount", operator)
		if operatorPage.TotalCount == nil || *operatorPage.TotalCount != 5 {
			t.Fatalf("operator cannot see all jobs: %+v", operatorPage)
		}
		retries := list("?state=retrying&targetId="+decode[gen.Job](t, web.call(http.MethodGet, fmt.Sprintf("%s/%d", root, newest.ID), "", member)).Target.Id, member)
		if len(retries.Items) != 1 || retries.Items[0].Id != fmt.Sprint(newest.ID) {
			t.Fatalf("retry filter: %+v", retries)
		}
		if excluded := list("?type=tv_search", other); len(excluded.Items) != 0 {
			t.Fatalf("out-of-scope jobs: %+v", excluded)
		}
		web.expect(web.call(http.MethodGet, fmt.Sprintf("%s/%d", root, hidden.ID), "", member), 404, "not_found")
		web.expect(web.call(http.MethodPost, fmt.Sprintf("%s/%d/cancel", root, hidden.ID), "", member), 404, "not_found")
		web.expect(web.call(http.MethodPost, fmt.Sprintf("%s/%d/cancel", root, old.ID), "", member), 409, "conflict")
	})
}

func TestJobsCancelTVGrabKeepsAddIntent(t *testing.T) {
	for _, state := range []string{"queued", "running", "add-intent", "client-accepted"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f := newTVWorkerFixture(t, database)
				ctx := t.Context()
				web := f.http()
				var job *rivertype.JobRow
				var running attempt
				if state == "queued" {
					f.must(f.app.store.Transact(ctx, func(tx *store.Tx) (err error) {
						job, err = f.app.enqueue(ctx, tx, workflow.Args{Action: workflow.TVSubmitAction, Target: f.row.ID}, 0)
						return err
					}))
				} else {
					running = f.start(workflow.TVSubmitAction)
					job = running.job.JobRow
				}
				consumed := state == "add-intent" || state == "client-accepted"
				if consumed {
					_, err := running.tvAttempt().ClaimIntent(ctx, f.row)
					f.must(err)
				}
				if state == "client-accepted" {
					_, err := f.app.downloader.(tv.UsenetClient).AddForCategory(ctx, f.category, f.row.ID, []byte(tvFlowNZB))
					f.must(err)
				}
				path := fmt.Sprintf("/api/v1/jobs/%d/cancel", job.ID)
				w := web.call(http.MethodPost, path, "", web.owner, "Idempotency-Key", "cancel-grab")
				web.expect(w, http.StatusOK, "")
				out := decode[gen.Job](t, w)
				if state == "queued" && out.State != "cancelled" || state != "queued" && (out.CancellationRequested == nil || !*out.CancellationRequested || out.State != "running") {
					t.Fatalf("wrong cancellation status: %+v", out)
				}
				replay := web.call(http.MethodPost, path, "", web.owner, "Idempotency-Key", "cancel-grab")
				if replay.Code != http.StatusOK || replay.Header().Get("Idempotent-Replayed") != "true" || replay.Body.String() != w.Body.String() {
					t.Fatalf("wrong replay: %d %v", replay.Code, replay.Header())
				}
				if state != "queued" {
					if err := running.complete(ctx, func(*store.Tx) error { return nil }); !errors.Is(err, store.ErrStaleClaim) {
						t.Fatalf("cancelled attempt could commit: %v", err)
					}
				}
				if !consumed {
					f.want(download.PhaseAbandoned, "grab_cancelled")
					return
				}
				if held := f.want(download.PhaseSubmissionUnknown, "add_response_unknown"); !held.AddIntent {
					t.Fatal("cancellation released the add intent")
				}
				// Model the worker acknowledging River's cancellation before
				// the observation attempt is due.
				_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
					"UPDATE river_job SET state='cancelled', finalized_at=CURRENT_TIMESTAMP WHERE id=?"), job.ID)
				f.must(err)
				adds := f.count("addfile")
				f.run(workflow.TVObserveAction)
				if f.count("addfile") != adds {
					t.Fatal("observation added the download again")
				}
			})
		})
	}
}

func TestJobsCancelTVImportRetainsJournal(t *testing.T) {
	for _, state := range []string{"queued", "running", "published"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, roots, row := journaledTVFixture(t, database)
				f.app.keepCompleted = true
				web := f.http()
				job := f.wantNext(workflow.TVImportAction)
				var running attempt
				var published os.FileInfo
				if state != "queued" {
					running = f.start(workflow.TVImportAction)
					job = running.job.JobRow
				}
				if state == "published" {
					roots.interrupt = errors.New("test pause after publication")
					if err := f.work(running); err == nil {
						t.Fatal("fixture did not stop before catalog record")
					}
					info, err := os.Stat(f.destination(row))
					f.must(err)
					published = info
				}
				path := fmt.Sprintf("/api/v1/jobs/%d/cancel", job.ID)
				web.expect(web.call(http.MethodPost, path, "", web.owner), http.StatusOK, "")
				blocked := f.want(download.PhaseImportBlocked, "import_cancelled")
				if blocked.SourcePath != row.SourcePath || blocked.LibraryPath != row.LibraryPath || blocked.Sha256 != row.Sha256 {
					t.Fatal("cancellation changed the import journal")
				}
				if _, err := os.Stat(filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))); err != nil {
					t.Fatalf("cancellation lost the source: %v", err)
				}
				f.wantSlot(itemslot.CoverageNone, 0)
				ctx := t.Context()
				if state != "queued" {
					if err := running.complete(ctx, func(*store.Tx) error { return nil }); !errors.Is(err, store.ErrStaleClaim) {
						t.Fatalf("cancelled attempt could commit: %v", err)
					}
					_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
						"UPDATE river_job SET state='cancelled', finalized_at=CURRENT_TIMESTAMP WHERE id=?"), job.ID)
					f.must(err)
				}
				web.expect(f.retry(web, blocked.Version, web.owner), http.StatusAccepted, "")
				f.run(workflow.TVImportAction)
				f.want(download.PhaseImported, "library_file_recorded")
				f.wantSlot(itemslot.CoverageComplete, 1)
				if published != nil {
					after, err := os.Stat(f.destination(row))
					f.must(err)
					if !os.SameFile(published, after) {
						t.Fatal("retry replaced the published file")
					}
				}
			})
		})
	}
}

func TestJobsCancelRacesWithCompletion(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		ctx, stop := context.WithTimeout(f.workCtx, 15*time.Second)
		defer stop()
		running := f.start("reindex")
		path := fmt.Sprintf("/api/v1/jobs/%d/cancel", running.job.ID)
		web := f.http()
		start := make(chan struct{})
		completed := make(chan error, 1)
		go func() {
			<-start
			completed <- running.complete(ctx, func(*store.Tx) error { return nil })
		}()
		close(start)
		w := web.call(http.MethodPost, path, "", web.owner)
		err := <-completed
		switch {
		case err == nil:
			web.expect(w, http.StatusConflict, "conflict")
		case errors.Is(err, store.ErrStaleClaim):
			web.expect(w, http.StatusOK, "")
			if body := decode[gen.Job](t, w); body.CancellationRequested == nil || !*body.CancellationRequested {
				t.Fatalf("cancellation did not win: %+v", body)
			}
		default:
			t.Fatal(err)
		}
	})
}

func TestJobsCancelTVPackKeepsAddIntent(t *testing.T) {
	for _, state := range []string{"queued", "running", "client-accepted"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackWorkerFixture(t, database)
				web := f.http()
				id := f.queuePack(ctx)
				var job *river.Job[tv.PackArgs]
				if state != "queued" {
					job = f.startPack(id)
				}
				accepted := state == "client-accepted"
				if accepted {
					f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
						_, err := tvcatalog.ClaimTVAddIntent(ctx, tx, f.pack.ID, f.pack.Version)
						return err
					}))
					_, err := f.app.downloader.(tv.UsenetClient).AddForCategory(ctx, f.category, f.pack.ID, []byte(tvFlowNZB))
					f.must(err)
				}
				web.expect(web.call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/cancel", id), "", web.owner), http.StatusOK, "")
				if accepted {
					f.wantPack(download.PhaseSubmissionUnknown, "add_response_unknown", true)
				} else {
					f.wantPack(download.PhaseAbandoned, "grab_cancelled", false)
				}
				if job != nil {
					if _, err := f.app.store.Claim(ctx, "tv_pack:"+f.pack.ID, job.JobRow); !errors.Is(err, store.ErrStaleClaim) {
						t.Fatalf("cancelled pack job could still claim: %v", err)
					}
				}
				if accepted && f.count("addfile") != 1 || !accepted && f.count("addfile") != 0 {
					t.Fatalf("cancel issued an add: %d", f.count("addfile"))
				}
			})
		})
	}
}

func TestJobsCancelTVSearchTerminatesSearch(t *testing.T) {
	for _, state := range []string{"queued", "running"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f := newTVWorkerFixture(t, database)
				ctx := t.Context()
				web := f.http()
				id := uuid.NewString()
				db := f.app.store
				f.must(db.Catalog.TVSearch.Create().SetID(id).SetItemSlotID(f.slot.ID).Exec(ctx))
				inserted, err := db.Queue.Insert(ctx, workflow.Args{Action: workflow.TVSearchAction, Target: id}, nil)
				f.must(err)
				jobID := inserted.Job.ID
				var fence store.Fence
				var job *rivertype.JobRow
				if state == "running" {
					_, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
						"UPDATE river_job SET state='running', attempt=1, attempted_at=CURRENT_TIMESTAMP WHERE id=?"), jobID)
					f.must(err)
					job, err = db.Queue.JobGet(ctx, jobID)
					f.must(err)
					fence, err = db.Claim(ctx, "tv_search:"+id, job)
					f.must(err)
				}
				web.expect(web.call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/cancel", jobID), "", web.owner), http.StatusOK, "")
				if got := db.Catalog.TVSearch.GetX(ctx, id).State; got != tvsearch.StateFailed {
					t.Fatalf("search left waiting: %s", got)
				}
				if job != nil {
					err := db.Transact(ctx, func(tx *store.Tx) error { return db.CheckFence(ctx, tx, fence, job) })
					if !errors.Is(err, store.ErrStaleClaim) {
						t.Fatalf("cancelled search could still commit: %v", err)
					}
				}
			})
		})
	}
}

func TestJobsCancelMovieSearchAndGrab(t *testing.T) {
	for _, state := range []string{"queued", "running", "add-intent", "client-accepted"} {
		t.Run(state, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f := newTVWorkerFixture(t, database)
				daemon := &conformanceDownloader{}
				f.app.downloader = daemon
				web := f.http()
				ctx, db := t.Context(), f.app.store
				movieSearch := uuid.NewString()
				downloadID := uuid.NewString()
				var movieID int64
				f.must(db.Transact(ctx, func(tx *store.Tx) error {
					movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Movie", Year: 2024, Slot: Slot})
					if err != nil {
						return err
					}
					movieID = movie.ID
					if err := tx.Catalog.Search.Create().SetID(movieSearch).SetItemID(movieID).Exec(ctx); err != nil {
						return err
					}
					if err := tx.Catalog.Download.Create().SetID(downloadID).SetReleaseID("fixture:movie").
						SetReleaseTitle("Movie release").SetNzbURL("https://tracker.invalid/release").Exec(ctx); err != nil {
						return err
					}
					return targetMovie(ctx, tx, downloadID, movie)
				}))
				enqueue := func(action, target string, running bool) attempt {
					t.Helper()
					args := workflow.Args{Action: action, ItemID: movieID, Target: target}
					var row *rivertype.JobRow
					f.must(db.Transact(ctx, func(tx *store.Tx) (err error) {
						row, err = f.app.enqueue(ctx, tx, args, 0)
						return err
					}))
					if !running {
						return attempt{app: f.app, job: &river.Job[workflow.Args]{JobRow: row, Args: args}}
					}
					_, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
						"UPDATE river_job SET state='running', attempt=1, attempted_at=CURRENT_TIMESTAMP WHERE id=?"), row.ID)
					f.must(err)
					row, err = db.Queue.JobGet(ctx, row.ID)
					f.must(err)
					fence, err := db.Claim(ctx, workSubject(args), row)
					f.must(err)
					return attempt{app: f.app, job: &river.Job[workflow.Args]{JobRow: row, Args: args}, fence: fence}
				}
				cancel := func(work attempt) {
					t.Helper()
					web.expect(web.call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/cancel", work.job.ID), "", web.owner), http.StatusOK, "")
					if state != "queued" {
						if err := work.complete(ctx, func(*store.Tx) error { return nil }); !errors.Is(err, store.ErrStaleClaim) {
							t.Fatalf("cancelled movie attempt could commit: %v", err)
						}
					}
				}
				if state == "queued" || state == "running" {
					cancel(enqueue("search", movieSearch, state == "running"))
					if row := db.Catalog.Search.GetX(ctx, movieSearch); row.State != search.StateFailed {
						t.Fatal("movie search stayed pending")
					}
				}
				work := enqueue("submit", downloadID, state != "queued")
				consumed := state == "add-intent" || state == "client-accepted"
				if consumed {
					_, err := work.movieAttempt().ConsumeIntent(ctx, db.Catalog.Download.GetX(ctx, downloadID))
					f.must(err)
				}
				if state == "client-accepted" {
					_, err := daemon.Add(ctx, downloadID, []byte("synthetic payload"))
					f.must(err)
				}
				cancel(work)
				row := db.Catalog.Download.GetX(ctx, downloadID)
				if !consumed {
					if row.Phase != download.PhaseAbandoned || row.AddIntent || daemon.adds.Load() != 0 {
						t.Fatalf("unused intent was not cancelled: %s/%t", row.Phase, row.AddIntent)
					}
					return
				}
				if row.Phase != download.PhaseSubmissionUnknown || !row.AddIntent {
					t.Fatalf("consumed intent was released: %s/%t", row.Phase, row.AddIntent)
				}
				_, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
					"UPDATE river_job SET state='cancelled', finalized_at=CURRENT_TIMESTAMP WHERE id=?"), work.job.ID)
				f.must(err)
				adds := daemon.adds.Load()
				f.must(enqueue("observe", downloadID, true).movieAttempt().Download(f.workCtx))
				if daemon.adds.Load() != adds {
					t.Fatal("observation repeated the movie client's add")
				}
			})
		})
	}
}
