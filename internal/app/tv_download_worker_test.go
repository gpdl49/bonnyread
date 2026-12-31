package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const tvAbsent, tvQueued, tvFinished, tvHeld, tvAmbiguous = "absent", "queued", "finished", "held", "ambiguous"

// tvWorkerFixture has a synthetic NZBFast and a synthetic Newznab indexer.
type tvWorkerFixture struct {
	tvImportFixture
	indexerID     string
	row           *ent.Download
	pack          *ent.Download
	indexerURL    string
	nzbfastOrigin string
	workCtx       context.Context // River's context for a running worker

	stopQueue           func()
	mu                  sync.Mutex
	requests            []string // every request that reached either service
	category            string   // the TV category directory in the live settings
	loseReply           bool     // accept the add, then drop the connection
	state               string
	nzbStatus           int
	onFetch             func()
	historyMarker       string
	historyStorage      string
	historyStatus       string // the finished row's status, Completed by default
	locked              bool
	targetedHistoryDown bool
	queuePasswordHint   bool
}

func newTVWorkerFixture(t *testing.T, database store.DatabaseConfig) *tvWorkerFixture {
	t.Helper()
	f := newTVWorkerServices(newTVImportFixture(t, database))
	var err error
	f.must(f.app.store.Transact(f.Context(), func(tx *store.Tx) error {
		f.row, _, err = tvcatalog.ClaimTVGrab(f.Context(), tx, f.slot.ID, model.Release{Protocol: model.ProtocolUsenet,
			ID: managed.ManagedResultID(f.indexerID, strings.Repeat("a", 64)), Title: tvImportRelease, NZBURL: f.indexerURL + "/api?t=get&id=fixture"})
		if err != nil {
			return err
		}
		return f.app.captureNZBFastTarget(f.Context(), tx, f.row)
	}))
	return f
}

func newTVWorkerServices(fixture tvImportFixture, extraQueues ...string) *tvWorkerFixture {
	t := fixture.T
	t.Helper()
	f := &tvWorkerFixture{tvImportFixture: fixture, category: nzbfast.TVCategory,
		state: tvAbsent, nzbStatus: http.StatusOK}
	client := httptest.NewServer(http.HandlerFunc(f.serveNZBFast))
	t.Cleanup(client.Close)
	indexer := httptest.NewServer(http.HandlerFunc(f.serveIndexer))
	t.Cleanup(indexer.Close)
	f.holdQueue(extraQueues...)
	downloader, err := nzbfast.New(client.URL, "fixture-key")
	f.must(err)
	f.app.downloader = downloader
	f.nzbfastOrigin = client.URL
	f.app.nzbfastTarget = torrenttransport.NZBFastTarget(client.URL)
	configured, _, err := f.app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: indexer.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey),
		Limits: &gen.IndexerLimits{QueryWindow: "day", GrabWindow: "day", GrabLimit: 1}})
	f.must(err)
	f.indexerID = configured.Id.String()
	f.indexerURL = indexer.URL
	return f
}

type tvGateArgs struct{}

func (tvGateArgs) Kind() string { return "tv_worker_test_gate" }

// tvGateWorker occupies the queue's one slot and lends its context, so that a
// test can run the TV jobs one at a time. Completing a job needs that context.
type tvGateWorker struct {
	river.WorkerDefaults[tvGateArgs]
	running chan context.Context
	release chan struct{}
}

func (*tvGateWorker) Timeout(*river.Job[tvGateArgs]) time.Duration { return -1 }

func (gate *tvGateWorker) Work(ctx context.Context, _ *river.Job[tvGateArgs]) error {
	gate.running <- ctx
	<-gate.release
	return nil
}

// The gate keeps search dispatch jobs queued so these tests can control
// the download worker one observation at a time.
type tvSearchDispatchStub struct {
	river.WorkerDefaults[managed.SearchQueueDispatchArgs]
}

func (*tvSearchDispatchStub) Work(context.Context, *river.Job[managed.SearchQueueDispatchArgs]) error {
	return nil
}

// Provider merges schedule automatic renames, which these tests leave queued.
type tvRenameStubArgs struct{}

func (tvRenameStubArgs) Kind() string { return autoRenameJob }

func (f *tvWorkerFixture) addIndexerWorkers(workers *river.Workers) {
	app := f.app
	river.AddWorker(workers, app.managed.DispatchWorker())
	river.AddWorker(workers, app.managed.RSSWorker())
	river.AddWorker(workers, app.managed.CapsWorker())
	river.AddWorker(workers, app.managed.EvaluateWorker(app.movieSearch().PrepareFeed))
	river.AddWorker(workers, app.managed.AutomaticWorker())
	river.AddWorker(workers, app.movieSearch().ResolveWorker())
	river.AddWorker(workers, app.tvSearch().ResolveWorker())
}

func (f *tvWorkerFixture) holdQueue(extraQueues ...string) {
	f.Helper()
	gate := &tvGateWorker{running: make(chan context.Context, 1), release: make(chan struct{})}
	workers := river.NewWorkers()
	river.AddWorker(workers, gate)
	river.AddWorker(workers, &tvSearchDispatchStub{})
	river.AddWorker(workers, river.WorkFunc(func(context.Context, *river.Job[tvRenameStubArgs]) error { return nil }))
	river.AddWorker(workers, &worker{app: f.app})
	river.AddWorker(workers, tv.NewImportRecoveryWorker(f.app.store))
	river.AddWorker(workers, tv.NewPackWorker(f.app.tvPacks))
	river.AddWorker(workers, tv.NewPackImportWorker(f.app.tvPacks))
	f.addIndexerWorkers(workers)
	f.app.notifications.RegisterWorkers(workers)
	// Route jobs stay queued, so tests can inspect them without invoking a sink.
	f.must(f.app.store.ConfigureQueue(workers, extraQueues...))
	_, err := f.app.store.Queue.Insert(f.Context(), tvGateArgs{}, nil)
	f.must(err)
	queue := f.app.store.Queue
	f.must(queue.Start(context.Background()))
	f.stopQueue = sync.OnceFunc(func() {
		close(gate.release)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := queue.StopAndCancel(ctx); err != nil {
			f.Error(err)
		}
	})
	f.Cleanup(f.stopQueue)
	select {
	case f.workCtx = <-gate.running:
	case <-time.After(10 * time.Second):
		f.Fatal("the gate job did not start")
	}
}

func (f *tvWorkerFixture) serveIndexer(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, "nzb")
	if r.URL.Query().Get("t") != "get" || r.URL.Query().Get("apikey") != syntheticIndexerKey {
		f.Errorf("unexpected indexer request %q", r.URL.Query().Get("t"))
	}
	if f.onFetch != nil {
		f.onFetch()
	}
	w.WriteHeader(f.nzbStatus)
	fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic</segment></segments></file></nzb>`)
}

func (f *tvWorkerFixture) serveNZBFast(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	query := r.URL.Query()
	mode := query.Get("mode")
	if query.Get("name") == "delete" {
		f.requests = append(f.requests, "delete:"+mode+":"+query.Get("value")+":"+query.Get("del_files"))
		fmt.Fprint(w, `{"status":true}`)
		return
	}
	f.requests = append(f.requests, mode)
	switch mode {
	case "version":
		fmt.Fprint(w, `{"nzbfast":"1.11.0"}`)
	case "get_config":
		fmt.Fprint(w, tvNZBFastConfig(f.app.downloadDir, f.category))
	case "addfile":
		if query.Get("cat") != nzbfast.TVCategory || query.Get("nzbname") != f.marker() {
			f.Errorf("add used category %q and marker %q", query.Get("cat"), query.Get("nzbname"))
		}
		// The intent must be committed before the client sees the add.
		if f.pack != nil {
			if row, err := f.app.store.Catalog.Download.Get(context.Background(), f.pack.ID); err != nil || !row.AddIntent {
				f.Errorf("pack add arrived without a committed intent: %v", err)
			}
		} else if row, err := f.app.store.Catalog.Download.Get(context.Background(), f.row.ID); err != nil || !row.AddIntent {
			f.Errorf("add arrived without a committed intent: %v", err)
		}
		if f.state == tvAbsent {
			f.state = tvQueued
		}
		if f.loseReply {
			panic(http.ErrAbortHandler)
		}
		if f.state == tvHeld {
			fmt.Fprint(w, `{"status":true,"nzo_ids":["NZB-held"],"held":["NZB-held"]}`)
			return
		}
		fmt.Fprint(w, `{"status":true,"nzo_ids":["NZB-tv"],"held":[]}`)
	case "queue":
		switch f.state {
		case tvQueued:
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"NZB-tv","filename":%q,"status":"Downloading","password_needed":%t}],"noofslots":1,"noofslots_total":1}}`, f.marker(), f.queuePasswordHint)
		case tvAmbiguous:
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"NZB-tv","filename":%q,"status":"Downloading"},{"nzo_id":"NZB-other","filename":%q,"status":"Downloading"}],"noofslots":2,"noofslots_total":2}}`, f.marker(), f.marker())
		case tvHeld:
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"NZB-held","filename":%q,"status":"Paused","held_for":"NZB-other"}],"noofslots":1,"noofslots_total":1}}`, f.marker())
		default:
			fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0,"noofslots_total":0}}`)
		}
	case "status":
		fmt.Fprint(w, `{"status":{"diskspace1":100}}`)
	case "history":
		if f.targetedHistoryDown && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if f.state != tvFinished {
			fmt.Fprint(w, `{"history":{"slots":[],"noofslots":0}}`)
			return
		}
		marker, storage := f.marker(), f.storage()
		if f.historyMarker != "" {
			marker = f.historyMarker
		}
		if f.historyStorage != "" {
			storage = f.historyStorage
		}
		history := tvNZBFastHistory(marker, storage)
		if f.historyStatus != "" {
			history = strings.Replace(history, `"Completed"`, strconv.Quote(f.historyStatus), 1)
		}
		if f.locked {
			history = strings.Replace(history, `"password_required":false`, `"password_required":true,"fail_action":"password"`, 1)
		}
		fmt.Fprint(w, history)
	default:
		f.Errorf("unexpected NZBFast request %q", mode)
		w.WriteHeader(http.StatusBadRequest)
	}
}

// tvNZBFastConfig returns settings that pass verification when the TV
// category uses its own directory.
func tvNZBFastConfig(downloads, tvDirectory string) string {
	return fmt.Sprintf(`{"config":{"nzbfast":{"out_dir":%q,"auto_rename":false,
		"rename_junk":false,"rename_media_only":false,"rename_from_nzb":false,
		"early_file_publish":false,"write_through":false,"heal_auto":false,
		"refeed_nzb":false,"alt_auto_search":false,"alt_auto_switch":false,
		"identity_lookup":false,"index_enabled":false,"spot_enabled":false,
		"watchlist_external":false,"smart_folders":[],"library_cats":[],
		"move_completed":"","move_completed_cats":"","write_through_cats":"",
		"pre_queue_script":"","script":"","dupe_scope":"exact","dupe_action":"pause",
		"history_keep_count":0,"history_keep_secs":0,
		"cat_meta":{"bonnyread-tv":{"dir":%q,"nzb_name":false,"script":"None"}}}}}`, downloads, tvDirectory)
}

// tvNZBFastHistory reports one completed download.
func tvNZBFastHistory(marker, storage string) string {
	return fmt.Sprintf(`{"history":{"slots":[{"nzo_id":"NZB-tv","name":%q,"status":"Completed","storage":%q,"move_pending":false,
			"move_failed":"","move_split":"","password_required":false,"unpack_blocked_by":"","auto_retry_at":null}],"noofslots":1}}`, marker, storage)
}

func (f *tvWorkerFixture) marker() string {
	if f.pack != nil {
		return f.pack.ID
	}
	return f.row.ID
}

func (f *tvWorkerFixture) storage() string {
	return filepath.Join(f.app.downloadDir, nzbfast.TVCategory, f.marker())
}

func (f *tvWorkerFixture) finish(name string) {
	f.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = tvFinished
	if name != "" {
		f.must(os.MkdirAll(f.storage(), 0700))
		f.must(os.WriteFile(filepath.Join(f.storage(), name), []byte(tvImportContent), 0600))
	}
}

func (f *tvWorkerFixture) count(request string) (count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, seen := range f.requests {
		if seen == request {
			count++
		}
	}
	return count
}

// start claims a queued job as River does and returns the running attempt.
func (f *tvWorkerFixture) start(action string) attempt {
	f.Helper()
	ctx, queue := f.Context(), f.app.store.Queue
	var queued *rivertype.JobRow
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) (err error) {
		queued, err = f.app.enqueue(ctx, tx, workflow.Args{Action: action, Target: f.row.ID, Owner: "fixture-owner"}, 0)
		return err
	}))
	_, err := f.app.store.State.DB.ExecContext(ctx, fmt.Sprintf(
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = %d", queued.ID))
	f.must(err)
	running, err := queue.JobGet(ctx, queued.ID)
	f.must(err)
	job := &river.Job[workflow.Args]{JobRow: running}
	f.must(json.Unmarshal(running.EncodedArgs, &job.Args))
	fence, err := f.app.store.Claim(ctx, workSubject(job.Args), running)
	f.must(err)
	return attempt{app: f.app, job: job, fence: fence}
}

func (f *tvWorkerFixture) run(action string) {
	f.Helper()
	f.must(f.work(f.start(action)))
}

func (f *tvWorkerFixture) work(running attempt) error { return running.run(f.workCtx) }

func (f *tvWorkerFixture) want(phase download.Phase, detail string) *ent.Download {
	f.Helper()
	row := f.app.store.Catalog.Download.GetX(f.Context(), f.row.ID)
	if row.Phase != phase || row.Detail != detail {
		f.Fatalf("download is %s/%s, want %s/%s", row.Phase, row.Detail, phase, detail)
	}
	return row
}

// pending returns the TV jobs that wait to run.
func (f *tvWorkerFixture) pending() []*rivertype.JobRow {
	f.Helper()
	jobs, err := f.app.store.Queue.JobList(f.Context(), river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable, rivertype.JobStatePending))
	f.must(err)
	return jobs.Jobs
}

func (f *tvWorkerFixture) wantNext(action string) *rivertype.JobRow {
	f.Helper()
	jobs := f.pending()
	if action == "" {
		if len(jobs) != 0 {
			f.Fatalf("%d jobs wait, want none", len(jobs))
		}
		return nil
	}
	var args workflow.Args
	if len(jobs) == 1 {
		f.must(json.Unmarshal(jobs[0].EncodedArgs, &args))
	}
	if args.Action != action || args.Target != f.row.ID || args.ItemID != 0 {
		f.Fatalf("%d jobs wait with args %+v, want one %s", len(jobs), args, action)
	}
	// Nodes from before the TV actions work only the default queue. Library
	// file work runs in the io queue (IMP-093).
	if jobs[0].Kind != "first_live" || jobs[0].Queue != workQueue(args) || workflow.IsLibraryAction(args.Action) != (jobs[0].Queue == workflow.IOQueue) {
		f.Fatalf("%s waits as kind %q in queue %q", action, jobs[0].Kind, jobs[0].Queue)
	}
	return jobs[0]
}

func (f *tvWorkerFixture) wantLibraryUntouched() {
	f.Helper()
	// The library holds only its root marker.
	if entries, err := os.ReadDir(f.library); err != nil || len(entries) != 1 {
		f.Errorf("library entries = %v, %v", entries, err)
	}
}

func TestTVDownloadToJournaledImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		f.run(workflow.TVSubmitAction)
		if row := f.want(download.PhaseDownloading, "add_acknowledged"); !row.AddIntent || row.ClientID != "NZB-tv" {
			t.Fatalf("unexpected acknowledged download %+v", row)
		}
		f.wantNext(workflow.TVObserveAction)
		f.run(workflow.TVObserveAction)
		f.want(download.PhaseDownloading, "queue_observed")

		// The payload is finished and planned, but not in the library.
		f.finish(tvImportFile)
		f.run(workflow.TVObserveAction)
		row := f.want(download.PhaseImporting, "history_settled")
		if row.LibraryPath == "" || row.LibraryPath != "shows/tvdb-101/Season 1/"+tvImportName || downloadrow.DownloadTerminal(row.Phase) {
			t.Fatalf("unexpected journal %+v", row)
		}
		f.wantLibraryUntouched()
		f.wantNext(workflow.TVImportAction)

		// Once journaled, a stray job neither asks the client nor moves the row.
		before := len(f.requests)
		f.run(workflow.TVObserveAction)
		f.run(workflow.TVSubmitAction)
		if after := f.want(download.PhaseImporting, "history_settled"); after.Version != row.Version || len(f.requests) != before {
			t.Errorf("a journaled download was reconciled again: version %d to %d", row.Version, after.Version)
		}
		if f.count("addfile") != 1 || f.count("nzb") != 1 {
			t.Errorf("requests = %v, want one fetch and one add", f.requests)
		}
		events := f.app.store.Catalog.Event.Query().Where(event.TopicEQ("activity")).AllX(t.Context())
		if int64(len(events)) != row.Version-1 {
			t.Errorf("published %d events for %d changes", len(events), row.Version-1)
		}
	})
}

func TestTVSettingsDriftPreventsAdd(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	f.category = nzbfast.MovieCategory
	for range 2 {
		f.run(workflow.TVSubmitAction)
		if row := f.want(download.PhaseSubmitting, "downloader_settings_unverified"); row.AddIntent {
			t.Fatal("drifted settings consumed the add intent")
		}
		f.wantNext(workflow.TVSubmitAction)
	}
	if f.count("addfile") != 0 || f.count("nzb") != 0 {
		t.Fatalf("drifted settings allowed requests %v", f.requests)
	}
	f.category = nzbfast.TVCategory
	f.run(workflow.TVSubmitAction)
	f.want(download.PhaseDownloading, "add_acknowledged")
	if f.count("addfile") != 1 {
		t.Fatalf("requests = %v, want one add", f.requests)
	}
}

func TestTVLostAddResponseIsObserved(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		f.loseReply = true
		f.run(workflow.TVSubmitAction)
		row := f.want(download.PhaseSubmissionUnknown, "add_response_unknown")
		if !row.AddIntent || row.ClientID != "" || row.PhaseEnteredAt == nil {
			t.Fatalf("unexpected row after a lost response %+v", row)
		}
		f.wantNext(workflow.TVObserveAction)
		now := row.PhaseEnteredAt.Add(time.Hour)
		check := downloads.HealthCheck{Store: f.app.store, Now: func() time.Time { return now }}
		runCheck := func() []*ent.HealthIssue {
			service, err := health.NewService(f.app.store, []health.Check{check}, health.Options{NodeID: "local"})
			f.must(err)
			f.must(service.RunCheck(f.Context(), check.ID()))
			issues, err := service.ListActive(f.Context())
			f.must(err)
			return slices.DeleteFunc(issues, func(issue *ent.HealthIssue) bool { return issue.CheckID != check.ID() })
		}
		if issues := runCheck(); len(issues) != 0 {
			t.Fatalf("before the alert threshold: %+v", issues)
		}
		now = now.Add(time.Second)
		opened := runCheck()
		if len(opened) != 1 || opened[0].Code != downloads.CodeUnresolved {
			t.Fatalf("after the alert threshold: %+v", opened)
		}
		if issues := runCheck(); len(issues) != 1 || issues[0].ID != opened[0].ID {
			t.Fatalf("the same condition opened a different issue: %+v", issues)
		}
		// Even a repeated submit job may only observe.
		f.run(workflow.TVSubmitAction)
		if row := f.want(download.PhaseDownloading, "queue_observed"); row.ClientID != "NZB-tv" {
			t.Fatalf("the marker did not recover the client ID: %+v", row)
		}
		if f.count("addfile") != 1 || f.count("nzb") != 1 {
			t.Fatalf("requests = %v, want one fetch and one add", f.requests)
		}
		if issues := runCheck(); len(issues) != 0 {
			t.Fatalf("after reconciliation: %+v", issues)
		}
	})
}

// A worker can stop between the intent commit and the recorded result.
func TestTVInterruptedSubmitNeverAddsAgain(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	work := f.start(workflow.TVSubmitAction)
	claimed, err := work.tvAttempt().ClaimIntent(t.Context(), f.row)
	f.must(err)
	if _, err := work.tvAttempt().ClaimIntent(t.Context(), claimed); !errors.Is(err, store.ErrTVAddIntentUsed) {
		t.Fatalf("second claim: %v", err)
	}
	f.must(f.work(work)) // the add never arrived
	f.want(download.PhaseSubmissionUnknown, "marker_absent")
	f.state = tvQueued // the add arrived late
	f.run(workflow.TVObserveAction)
	f.want(download.PhaseDownloading, "queue_observed")
	if f.count("addfile") != 0 || f.count("nzb") != 0 {
		t.Fatalf("requests = %v, want observation only", f.requests)
	}
}

func TestTVMarkerFoundBeforeAdd(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	f.state = tvQueued
	f.run(workflow.TVSubmitAction)
	if row := f.want(download.PhaseDownloading, "queue_observed"); !row.AddIntent {
		t.Error("an existing marker left the add intent unused")
	}
	if f.count("addfile") != 0 || f.count("nzb") != 0 {
		t.Fatalf("requests = %v, want observation only", f.requests)
	}
}

func TestRestoredTVDownloadHasNoEffects(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		roots := &countingRoots{mediaRoots: f.app.files}
		f.app.files = roots
		f.finish(tvImportFile)
		for _, phase := range []string{"submitting", "submission_unknown", "downloading", "import_blocked"} {
			_, err := f.app.store.State.DB.ExecContext(t.Context(),
				fmt.Sprintf("UPDATE downloads SET nzb_url = '', phase = '%s', add_intent = %t", phase, phase != "submitting"))
			f.must(err)
			before := f.app.store.Catalog.Download.GetX(t.Context(), f.row.ID)
			for _, action := range []string{workflow.TVSubmitAction, workflow.TVObserveAction, workflow.TVImportAction} {
				err := f.work(f.start(action))
				var cancelled *river.JobCancelError
				if !errors.Is(err, store.ErrTVDownloadRestored) || !errors.As(err, &cancelled) {
					t.Fatalf("%s of a restored %s row: %v", action, phase, err)
				}
			}
			if after := f.want(before.Phase, before.Detail); after.Version != before.Version || after.AddIntent != before.AddIntent {
				t.Errorf("a restored %s row changed: %+v", phase, after)
			}
		}
		if len(f.requests) != 0 || roots.calls != 0 {
			t.Errorf("a restored row caused requests %v and %d file reads", f.requests, roots.calls)
		}
		f.wantNext("")
		f.wantLibraryUntouched()
		wantTVNotifications(t, f.app, f.row.NzbURL)
	})
}

func TestTVFetchPolicy(t *testing.T) {
	t.Run("grab limit", func(t *testing.T) {
		f := newTVWorkerFixture(t, store.DatabaseConfig{})
		row, err := managed.ReadIndexer(t.Context(), f.app.store.Catalog, f.indexerID)
		f.must(err)
		_, err = f.app.managed.ReserveIndexerRequest(t.Context(), row, "grab")
		f.must(err)
		f.run(workflow.TVSubmitAction)
		if row := f.want(download.PhaseSubmitting, "nzb_fetch_unavailable"); row.AddIntent {
			t.Error("a denied fetch consumed the add intent")
		}
		f.wantNext(workflow.TVSubmitAction)
		if f.count("nzb") != 0 || f.count("addfile") != 0 {
			t.Errorf("a spent grab limit allowed requests %v", f.requests)
		}
		wantTVNotifications(t, f.app, f.row.NzbURL)
	})
	for name, prepare := range map[string]func(*tvWorkerFixture){
		"rejected credentials": func(f *tvWorkerFixture) { f.nzbStatus = http.StatusUnauthorized },
		"deleted indexer": func(f *tvWorkerFixture) {
			f.must(f.app.store.Catalog.Indexer.DeleteOneID(f.indexerID).Exec(f.Context()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTVWorkerFixture(t, store.DatabaseConfig{})
			prepare(f)
			f.run(workflow.TVSubmitAction)
			if row := f.want(download.PhaseFailed, "nzb_fetch_unavailable"); row.AddIntent || !downloadrow.DownloadTerminal(row.Phase) {
				t.Errorf("unexpected failed row %+v", row)
			}
			f.wantNext("")
			if f.count("addfile") != 0 {
				t.Error("a failed fetch reached the client")
			}
			f.run(workflow.TVSubmitAction)
			failed := wantTVNotifications(t, f.app, f.row.NzbURL, contract.DownloadFailed)[contract.DownloadFailed]
			if failed.Source.Severity != "error" || failed.Data.Reason != "nzb_fetch_unavailable" {
				t.Fatalf("incorrect failure notification: %+v", failed.Data)
			}
		})
	}
}

// Another writer can finish the download while the NZB is being fetched.
func TestTVStaleRowIsNotAdded(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	f.onFetch = func() {
		err := f.app.store.Transact(context.Background(), func(tx *store.Tx) error {
			_, _, err := tvcatalog.RecordTVObservation(context.Background(), tx, f.row.ID, f.row.Version,
				store.TVObservation{Phase: download.PhaseFailed, Detail: "user_failed"})
			return err
		})
		if err != nil {
			f.Error(err)
		}
	}
	work := f.start(workflow.TVSubmitAction)
	if err := f.work(work); !errors.Is(err, store.ErrTVDownloadStale) {
		t.Fatalf("submit with a stale row: %v", err)
	}
	f.must(f.work(work)) // River's retry
	f.want(download.PhaseFailed, "user_failed")
	if f.count("addfile") != 0 {
		t.Error("a stale row was added")
	}
	f.wantNext("")
	wantTVNotifications(t, f.app, f.row.NzbURL)
}

func TestTVHeldDuplicate(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	// The client holds the add as a duplicate of another application's job.
	work := f.start(workflow.TVSubmitAction)
	f.onFetch = func() { f.state = tvHeld }
	f.must(f.work(work))
	f.want(download.PhaseDuplicateHeld, "duplicate_acknowledged")
	f.run(workflow.TVObserveAction)
	if row := f.want(download.PhaseDuplicateHeld, "external_or_unresolved_original"); row.HeldClientID != "NZB-held" || row.ClientID != "" {
		t.Errorf("held ID was recorded as the download's own work: %+v", row)
	}
	f.wantNext(workflow.TVObserveAction)
}

func TestTVFinishedPayloadCanBeBlocked(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	f.run(workflow.TVSubmitAction)
	f.finish("")
	f.run(workflow.TVObserveAction)
	f.want(download.PhaseImportBlocked, "unsafe_or_missing_payload")
	f.wantNext(workflow.TVObserveAction)

	const other = "Harbor.Signal.S01E03.mkv"
	f.finish(other)
	f.run(workflow.TVObserveAction)
	if row := f.want(download.PhaseImportBlocked, "payload_mismatch"); row.RootFolderID != nil {
		t.Error("a mismatched payload was journaled")
	}
	if next := f.wantNext(workflow.TVObserveAction); time.Until(next.ScheduledAt) < tv.PlanRetryDelay-time.Minute {
		t.Errorf("a refused plan hashes the payload again at %s", next.ScheduledAt)
	}

	f.must(os.Remove(filepath.Join(f.storage(), other)))
	f.finish(tvImportFile)
	f.run(workflow.TVObserveAction)
	f.want(download.PhaseImporting, "history_settled")
	f.wantLibraryUntouched()
	blocked := wantTVNotifications(t, f.app, f.row.NzbURL, contract.ManualInteraction)[contract.ManualInteraction]
	if blocked.Source.Severity != "warning" || blocked.Data.Reason != "unsafe_or_missing_payload" ||
		blocked.Data.ReasonCode != "UnmatchedFiles" || blocked.Data.ReasonText != "Unmatched files." ||
		!slices.Equal(blocked.Data.Actions, []string{"fail", "ignore"}) {
		t.Fatalf("incorrect blocked import notification: %+v", blocked.Data)
	}
	if !slices.Contains(f.requests, "history") || f.count("addfile") != 1 {
		t.Errorf("requests = %v", f.requests)
	}
}
