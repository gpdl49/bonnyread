package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

const foreignTVFile = "synthetic existing file"

func (f *tvWorkerFixture) http() *scopeFixture {
	f.Helper()
	f.web.rotatePeers = true
	return &scopeFixture{identityHarness: f.web, owner: f.web.login()}
}

func (f *tvWorkerFixture) retry(web *scopeFixture, version int64, cookie *http.Cookie, headers ...string) *httptest.ResponseRecorder {
	f.Helper()
	return web.call(http.MethodPost, "/api/v1/tv/downloads/"+f.row.ID+"/retry-import", fmt.Sprintf(`{"version":%d}`, version), cookie, headers...)
}

// wantRetryAudits returns the audited retries, which must number want.
func (f *tvWorkerFixture) wantRetryAudits(want int) []*ent.AuditEvent {
	f.Helper()
	rows := f.web.audit("tv_download.import_retried")
	if len(rows) != want {
		f.Fatalf("%d audited retries, want %d", len(rows), want)
	}
	return rows
}

// blockedTVFixture returns a download that a file at its library path blocks.
func blockedTVFixture(t *testing.T, database store.DatabaseConfig) (*tvWorkerFixture, *importRoots, *ent.Download) {
	t.Helper()
	f, roots, row := journaledTVFixture(t, database)
	f.must(os.MkdirAll(filepath.Dir(f.destination(row)), 0700))
	f.must(os.WriteFile(f.destination(row), []byte(foreignTVFile), 0600))
	f.run(workflow.TVImportAction)
	return f, roots, f.want(download.PhaseImportBlocked, "library_path_conflict")
}

// importJobs returns every import job of the download, newest first.
func (f *tvWorkerFixture) importJobs() []*rivertype.JobRow {
	f.Helper()
	jobs, err := f.app.store.Queue.JobList(f.Context(), river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		OrderBy(river.JobListOrderByID, river.SortOrderDesc).
		Where(`args ->> 'action' = @action`, river.NamedArgs{"action": workflow.TVImportAction}))
	f.must(err)
	return jobs.Jobs
}

// startImportQueue starts the io queue that runs TV imports (IMP-093). The tv
// queue stays stopped so the client cleanup a committed import enqueues does
// not run under the test.
func (f *tvWorkerFixture) startImportQueue() {
	f.Helper()
	f.must(f.app.store.Queue.Queues().Add(workflow.IOQueue, river.QueueConfig{MaxWorkers: 1}))
}

func (f *tvWorkerFixture) waitFor(phase download.Phase) {
	f.Helper()
	waitUntil(f.T, f.Context(), func() bool {
		return f.app.store.Catalog.Download.GetX(f.Context(), f.row.ID).Phase == phase
	})
}

// The operator retries, first with the conflict still there, over HTTP. River
// runs each import.
func TestTVImportRetryOverHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, blocked := blockedTVFixture(t, database)
		web := f.http()
		requests, commits := len(f.requests), roots.commits
		f.startImportQueue()

		w := f.retry(web, blocked.Version, web.owner)
		web.expect(w, http.StatusAccepted, "")
		job := decode[gen.Job](t, w)
		if job.Type != workflow.TVImportAction || job.Target.Type != "tv_download" || job.Target.Id != f.row.ID ||
			w.Header().Get("Location") != "/api/v1/jobs/"+job.Id || w.Header().Get("Idempotent-Replayed") != "false" {
			t.Errorf("accepted job %+v with headers %v", job, w.Header())
		}
		web.expect(web.call(http.MethodGet, w.Header().Get("Location"), "", web.owner), http.StatusOK, "")
		audited := f.wantRetryAudits(1)[0]
		if audited.Outcome != auditevent.OutcomeOk || audited.ActorUserID != web.ownerID() || audited.ActorCredentialID == "" ||
			audited.ActorCredentialKind != auditevent.ActorCredentialKindSession || audited.ActorSystem != "" ||
			audited.OperationID != "retryTVImport" || audited.RequestID == "" ||
			audited.TargetType != "tv_download" || audited.TargetID != f.row.ID || audited.TargetName != "" {
			t.Errorf("audit = %+v", audited)
		}
		// The exact diff keeps the NZB URL, release title and paths out.
		wantDiff := map[string]any{"itemSlotId": strconv.FormatInt(tvDownloadSlotID(t, f.app.store.Catalog, blocked.ID), 10), "rootId": *blocked.RootFolderID,
			"version": float64(blocked.Version + 1), "jobId": job.Id}
		if !reflect.DeepEqual(audited.Diff, wantDiff) {
			t.Errorf("audit diff = %v, want %v", audited.Diff, wantDiff)
		}
		f.waitFor(download.PhaseImportBlocked)
		again := f.want(download.PhaseImportBlocked, "library_path_conflict")
		wantFrozen(t, blocked, again)
		if content, err := os.ReadFile(f.destination(blocked)); err != nil || string(content) != foreignTVFile {
			t.Fatalf("the retry changed the existing file: %q, %v", content, err)
		}

		f.must(os.Rename(f.destination(blocked), filepath.Join(filepath.Dir(f.library), "moved.mkv")))
		web.expect(f.retry(web, again.Version, web.owner), http.StatusAccepted, "")
		f.waitFor(download.PhaseImported)
		imported := f.app.store.Catalog.Download.GetX(t.Context(), f.row.ID)
		if imported.LibraryPath != blocked.LibraryPath || imported.Sha256 != blocked.Sha256 || imported.ClientID != blocked.ClientID {
			t.Errorf("the retry changed the journal: %+v", imported)
		}
		if content, err := os.ReadFile(f.destination(blocked)); err != nil || string(content) != tvImportContent {
			t.Errorf("imported file = %q, %v", content, err)
		}
		f.wantSlot(itemslot.CoverageComplete, 1)
		if len(f.requests) != requests || roots.commits != commits+2 {
			t.Errorf("%d placements after %d, client and indexer requests %v", roots.commits, commits, f.requests[requests:])
		}
		events := f.app.store.Catalog.Event.Query().Where(event.TopicEQ("activity")).CountX(t.Context())
		if int64(events) != imported.Version-1 {
			t.Errorf("published %d events for %d changes", events, imported.Version-1)
		}
		web.expect(f.retry(web, imported.Version, web.owner), http.StatusConflict, "conflict")
		f.wantRetryAudits(2)
		// The retries themselves notify nobody; each committed outcome does once.
		routes := wantTVNotifications(t, f.app, blocked.NzbURL, contract.ManualInteraction, contract.ManualInteraction,
			contract.FileImported, contract.DownloadImported)
		if owner := routes[contract.FileImported].Source.OwnerID; owner != web.ownerID() {
			t.Errorf("import notification belongs to %q, want the operator", owner)
		}
	})
}

func TestTVImportRetryVersionAndReplay(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, blocked := blockedTVFixture(t, database)
		web := f.http()
		before := len(f.importJobs())
		web.expect(f.retry(web, blocked.Version-1, web.owner), http.StatusPreconditionFailed, "precondition_failed")
		web.expect(f.retry(web, blocked.Version+1, web.owner), http.StatusPreconditionFailed, "precondition_failed")
		web.expect(f.retry(web, 0, web.owner), http.StatusBadRequest, "validation_failed")
		web.expect(f.retry(web, blocked.Version, web.owner, "Idempotency-Key", ""), http.StatusBadRequest, "validation_failed")
		f.wantUnchanged(blocked)
		f.wantRetryAudits(0)

		// A refusal does not use up its key.
		const key = "retry-replay"
		web.expect(f.retry(web, blocked.Version-1, web.owner, "Idempotency-Key", key), http.StatusPreconditionFailed, "precondition_failed")
		first := f.retry(web, blocked.Version, web.owner, "Idempotency-Key", key)
		web.expect(first, http.StatusAccepted, "")
		retried := f.want(download.PhaseImporting, "operator_retry")
		wantFrozen(t, blocked, retried)
		if retried.Version != blocked.Version+1 {
			t.Errorf("version %d after %d", retried.Version, blocked.Version)
		}
		replay := f.retry(web, blocked.Version, web.owner, "Idempotency-Key", key)
		web.expect(replay, http.StatusAccepted, "")
		if replay.Header().Get("Idempotent-Replayed") != "true" || replay.Header().Get("Location") != first.Header().Get("Location") ||
			decode[gen.Job](t, replay).Id != decode[gen.Job](t, first).Id {
			t.Errorf("replay = %v %s", replay.Header(), replay.Body)
		}
		web.expect(f.retry(web, retried.Version, web.owner, "Idempotency-Key", key), http.StatusUnprocessableEntity, "idempotency_key_reused")
		web.expect(f.retry(web, blocked.Version, web.owner), http.StatusPreconditionFailed, "precondition_failed")
		web.expect(f.retry(web, retried.Version, web.owner), http.StatusConflict, "conflict")
		f.wantUnchanged(retried)
		f.wantRetryAudits(1)
		wantTVNotifications(t, f.app, blocked.NzbURL, contract.ManualInteraction)
		if jobs := f.importJobs(); len(jobs) != before+1 {
			t.Errorf("%d import jobs, want one more than %d", len(jobs), before)
		}
	})
}

func TestTVImportRetryConcurrently(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, blocked := blockedTVFixture(t, database)
		web := f.http()
		before := len(f.importJobs())
		// Requests are built one at a time, because the fixture counts them.
		const callers = 6
		ready, codes := make(chan struct{}), make(chan int, callers)
		for range callers {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/tv/downloads/"+f.row.ID+"/retry-import",
				strings.NewReader(fmt.Sprintf(`{"version":%d}`, blocked.Version)))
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
			t.Errorf("responses = %v, want one 202 and the rest 412", got)
		}
		f.wantRetryAudits(1)
		if row := f.want(download.PhaseImporting, "operator_retry"); row.Version != blocked.Version+1 {
			t.Errorf("version %d after %d", row.Version, blocked.Version)
		}
		if jobs := f.importJobs(); len(jobs) != before+1 {
			t.Errorf("%d import jobs, want one more than %d", len(jobs), before)
		}
	})
}

// A stranded import may be retried once its job is over, whoever owned it.
func TestTVImportRetryNeedsNoLiveJob(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		web := f.http()
		job := f.start(workflow.TVImportAction).job
		if job.Args.Owner == f.app.server.OwnerName {
			_, err := f.app.store.State.DB.ExecContext(t.Context(), fmt.Sprintf(
				store.Bind(f.app.store.IsPostgres(), "UPDATE river_job SET args = ? WHERE id = %d"), job.ID),
				strings.Replace(string(job.EncodedArgs), job.Args.Owner, "another-owner", 1))
			f.must(err)
		}
		for _, state := range []rivertype.JobState{rivertype.JobStateRunning, rivertype.JobStateAvailable,
			rivertype.JobStateScheduled, rivertype.JobStateRetryable} {
			f.setJob(job.ID, state)
			web.expect(f.retry(web, row.Version, web.owner), http.StatusConflict, "conflict")
			f.wantUnchanged(row)
		}
		for _, state := range []rivertype.JobState{rivertype.JobStateDiscarded, rivertype.JobStateCancelled} {
			f.setJob(job.ID, state)
			web.expect(f.retry(web, row.Version, web.owner), http.StatusAccepted, "")
			next := f.want(download.PhaseImporting, "operator_retry")
			wantFrozen(t, row, next)
			if next.Version != row.Version+1 {
				t.Errorf("%s: version %d after %d", state, next.Version, row.Version)
			}
			newest := f.importJobs()[0]
			var args workflow.Args
			f.must(json.Unmarshal(newest.EncodedArgs, &args))
			if newest.ID == job.ID || newest.Queue != workflow.IOQueue || args.Target != row.ID || args.Requester != web.ownerID() {
				t.Errorf("%s: retry job %d in %s with %+v", state, newest.ID, newest.Queue, args)
			}
			f.must(f.recoverImports()) // the new job owns the import
			f.wantUnchanged(next)
			row, job.ID = next, newest.ID
		}
	})
}

func TestTVImportRetryRefusals(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, blocked := blockedTVFixture(t, database)
		web := f.http()
		catalog, ctx := f.app.store.Catalog, t.Context()
		jobs, requests, commits := len(f.importJobs()), len(f.requests), roots.commits
		refuse := func(what string) {
			t.Helper()
			row := catalog.Download.GetX(ctx, f.row.ID)
			web.expect(f.retry(web, row.Version, web.owner), http.StatusConflict, "conflict")
			f.wantUnchanged(row)
			if len(f.importJobs()) != jobs || len(f.requests) != requests || roots.commits != commits {
				t.Errorf("%s: a refused retry had effects", what)
			}
		}
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(), query), args...)
			f.must(err)
		}

		exec("UPDATE downloads SET nzb_url = ''")
		refuse("restored")
		exec("UPDATE downloads SET nzb_url = ?", blocked.NzbURL)
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetCoverage(itemslot.CoverageComplete).ExecX(ctx)
		refuse("covered")
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetCoverage(itemslot.CoverageNone).ExecX(ctx)
		catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateTombstoned).ExecX(ctx)
		refuse("tombstoned")
		catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateComplete).ExecX(ctx)
		exec("UPDATE downloads SET root_folder_id = NULL, source_path = NULL, library_path = NULL, sha256 = NULL, size_bytes = NULL")
		for _, phase := range []string{"import_blocked", "submitting", "submission_unknown", "downloading", "duplicate_held"} {
			exec("UPDATE downloads SET phase = ?", phase)
			refuse(phase + " without a journal")
		}
		exec("UPDATE downloads SET phase = 'failed'")
		refuse("failed")
		f.wantRetryAudits(0)
		wantTVNotifications(t, f.app, blocked.NzbURL, contract.ManualInteraction)
	})
}

func TestTVImportRetryScope(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, blocked := blockedTVFixture(t, database)
		web := f.http()
		ctx, catalog := t.Context(), f.app.store.Catalog
		// The series moves to another root after its import was journaled.
		otherRoot := uuid.NewString()
		catalog.RootFolder.Create().SetID(otherRoot).SetPath(filepath.Join(filepath.Dir(f.library), "other-television")).
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		group := func(name, root string) string {
			w := web.call(http.MethodPost, "/api/v1/library-groups", fmt.Sprintf(`{"name":%q,"rootFolderIds":[%q]}`, name, root), web.owner)
			web.expect(w, http.StatusCreated, "")
			return decode[struct{ ID string }](t, w).ID
		}
		journaled, current := group("Journaled", tv.MonitoringRootID), group("Current", otherRoot)
		user := func(name, role, kind string, groups ...string) *http.Cookie {
			ids, err := json.Marshal(groups)
			f.must(err)
			_, cookie := web.scopedUser(name, fmt.Sprintf(`{"role":%q,"kinds":[%q],"libraryGroupIds":%s}`, role, kind, ids))
			return cookie
		}
		both := user("retry-both", "manager", "tv", journaled, current)
		onlyJournaled := user("retry-journaled", "manager", "tv", journaled)
		onlyCurrent := user("retry-current", "manager", "tv", current)
		movies := user("retry-movies", "manager", "movie", journaled, current)
		viewer := user("retry-viewer", "viewer", "tv", journaled, current)

		web.expect(f.retry(web, blocked.Version, onlyCurrent), http.StatusNotFound, "not_found")
		catalog.TitleSlot.UpdateOneID(f.place.ID).SetRootFolderID(otherRoot).ExecX(ctx)
		for _, cookie := range []*http.Cookie{onlyJournaled, onlyCurrent, movies} {
			web.expect(f.retry(web, blocked.Version, cookie), http.StatusNotFound, "not_found")
		}
		web.expect(f.retry(web, blocked.Version, viewer), http.StatusForbidden, "forbidden")
		web.expect(f.retry(web, blocked.Version, nil), http.StatusUnauthorized, "unauthenticated")
		web.expect(web.call(http.MethodPost, "/api/v1/tv/downloads/"+uuid.NewString()+"/retry-import", `{"version":1}`, both),
			http.StatusNotFound, "not_found")
		f.wantUnchanged(blocked)
		f.wantRetryAudits(0)

		web.expect(f.retry(web, blocked.Version, both, "Idempotency-Key", "scoped"), http.StatusAccepted, "")
		// A replay is authorized like a new request.
		web.expect(f.retry(web, blocked.Version, onlyCurrent, "Idempotency-Key", "scoped"), http.StatusNotFound, "not_found")
		f.wantRetryAudits(1)

		// The import still writes to the journaled root.
		f.must(os.Remove(f.destination(blocked)))
		f.startImportQueue()
		f.waitFor(download.PhaseImported)
		if _, err := os.Stat(f.destination(blocked)); err != nil {
			t.Error(err)
		}
	})
}

// A failure at any later write must undo the change, its job and its audit
// record, and keep the key free.
func TestTVImportRetryIsAtomic(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, blocked := blockedTVFixture(t, database)
		web := f.http()
		jobs, publish := len(f.importJobs()), f.app.store.OnPublish
		failing, audited := "", false
		// Each Tx has its own client, so the writes that follow the job's event
		// are intercepted from there.
		f.app.store.OnPublish = func(ctx context.Context, tx *store.Tx, published *ent.Event) error {
			if published.Topic == "jobs" {
				if failing == "jobs" {
					return errors.New("synthetic publish failure")
				}
				tx.Catalog.AuditEvent.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
						if failing == "audit" {
							return nil, errors.New("synthetic audit failure")
						}
						value, err := next.Mutate(ctx, m)
						audited = err == nil
						return value, err
					})
				})
				tx.Catalog.Operation.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
						if failing == "operation" {
							return nil, errors.New("synthetic operation failure")
						}
						return next.Mutate(ctx, m)
					})
				})
			}
			if publish == nil {
				return nil
			}
			return publish(ctx, tx, published)
		}
		for _, failing = range []string{"jobs", "audit", "operation"} {
			audited = false
			web.expect(f.retry(web, blocked.Version, web.owner, "Idempotency-Key", "atomic"), http.StatusInternalServerError, "internal_error")
			if audited != (failing == "operation") {
				t.Errorf("%s: audit written = %t", failing, audited)
			}
			f.wantUnchanged(blocked)
			f.wantRetryAudits(0)
			if len(f.importJobs()) != jobs {
				t.Errorf("%s: a failed retry left its job", failing)
			}
		}
		failing = ""
		web.expect(f.retry(web, blocked.Version, web.owner, "Idempotency-Key", "atomic"), http.StatusAccepted, "")
		f.wantRetryAudits(1)
		wantTVNotifications(t, f.app, blocked.NzbURL, contract.ManualInteraction)
	})
}
