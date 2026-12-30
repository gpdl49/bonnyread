package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func TestWorkerTimeoutByAction(t *testing.T) {
	long := []string{workflow.TVSubmitAction, workflow.TVObserveAction, workflow.TVImportAction}
	for _, fixture := range storedWorkflowJobs {
		var args workflow.Args
		if err := json.Unmarshal([]byte(fixture.encoded), &args); err != nil {
			t.Fatal(err)
		}
		action := args.Action
		var want time.Duration // the client's default
		if slices.Contains(long, action) {
			want = 30 * time.Minute
		}
		// Extraction and processing-hold jobs copy or extract whole payloads.
		if slices.Contains([]string{downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction}, action) {
			want = downloads.ExtractTimeout
		}
		if got := (&worker{}).Timeout(&river.Job[workflow.Args]{Args: workflow.Args{Action: action}}); got != want {
			t.Errorf("%s timeout = %s, want %s", action, got, want)
		}
	}
}

// deadlineRoots reports the time left for each file operation.
type deadlineRoots struct {
	mediaRoots
	left chan string
}

func (roots deadlineRoots) record(ctx context.Context, operation string) {
	deadline, ok := ctx.Deadline()
	left := time.Until(deadline)
	if ok && left > 29*time.Minute && left <= 30*time.Minute {
		roots.left <- operation
		return
	}
	roots.left <- fmt.Sprintf("%s with deadline %t, %s left", operation, ok, left)
}

func (roots deadlineRoots) Inspect(ctx context.Context, path string) (placement.Fingerprint, error) {
	roots.record(ctx, "hash")
	return roots.mediaRoots.Inspect(ctx, path)
}

func (roots deadlineRoots) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	roots.record(ctx, "copy")
	return roots.mediaRoots.Commit(ctx, effect)
}

// River runs these jobs, so the deadlines are the ones that production sees.
func TestTVFileWorkGetsLongDeadline(t *testing.T) {
	for _, action := range []string{workflow.TVSubmitAction, workflow.TVObserveAction} {
		t.Run(action, func(t *testing.T) {
			f := newTVWorkerFixture(t, store.DatabaseConfig{})
			roots := deadlineRoots{mediaRoots: f.app.files, left: make(chan string, 8)}
			f.app.files = roots
			adds := 0
			if action == workflow.TVObserveAction {
				f.run(workflow.TVSubmitAction) // queues the observation
				adds = 1
			} else {
				// The client already finished this marker before the submission.
				f.must(f.app.store.Transact(t.Context(), func(tx *store.Tx) error {
					_, err := f.app.enqueue(t.Context(), tx, workflow.Args{Action: action, Target: f.row.ID, Owner: "fixture-owner"}, 0)
					return err
				}))
			}
			f.finish(tvImportFile)
			f.wantNext(action)
			f.must(f.app.store.Queue.Queues().Add(workQueue(workflow.Args{Action: action}), river.QueueConfig{MaxWorkers: 1}))
			// The import that copies the file runs in the io queue (IMP-093).
			f.must(f.app.store.Queue.Queues().Add(workflow.IOQueue, river.QueueConfig{MaxWorkers: 1}))
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			for _, want := range []string{"hash", "copy"} {
				select {
				case got := <-roots.left:
					if got != want {
						t.Errorf("file work = %s, want %s with a 30-minute deadline", got, want)
					}
				case <-ctx.Done():
					t.Fatalf("no %s ran", want)
				}
			}
			waitUntil(t, ctx, func() bool {
				return f.app.store.Catalog.Download.GetX(ctx, f.row.ID).Phase == download.PhaseImported
			})
			if got := f.count("addfile"); got != adds {
				t.Errorf("%d adds, want %d", got, adds)
			}
		})
	}
}

// The long timeout must not let a submission sleep until a distant indexer slot.
func TestTVSubmitReschedulesDistantIndexerSlot(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	source := f.app.store.Catalog.Indexer.GetX(t.Context(), f.indexerID)
	limits := source.Limits
	limits.MinIntervalSeconds = 300
	source = source.Update().SetLimits(limits).SaveX(t.Context())
	first, err := f.app.managed.ReserveIndexerRequest(t.Context(), source, "grab")
	f.must(err)
	slot := first.Add(5 * time.Minute)
	work := f.start(workflow.TVSubmitAction)
	ctx, cancel := context.WithTimeout(f.workCtx, workflow.TVFileTimeout) // as River sets it
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- work.run(ctx) }()
	select {
	case err := <-done:
		f.must(err)
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("the submission waited for the indexer slot")
	}
	if row := f.want(download.PhaseSubmitting, "nzb_fetch_unavailable"); row.AddIntent || f.count("nzb") != 0 {
		t.Errorf("intent %t and requests %v before the slot", row.AddIntent, f.requests)
	}
	if next := f.wantNext(workflow.TVSubmitAction); next.ScheduledAt.Before(slot.Add(-5 * time.Second)) {
		t.Errorf("retry at %s, want the slot at %s", next.ScheduledAt, slot)
	}
}

// A running TV file job is left alone until its own timeout passes. Every
// other job keeps the 45-second rescue.
func TestRescueHonorsTVFileTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{store: db}
	workers := river.NewWorkers()
	river.AddWorker(workers, &worker{app: app})
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	type running struct {
		action  string
		age     time.Duration
		rescued bool
	}
	jobs := map[int64]running{}
	for _, job := range []running{
		{workflow.TVSubmitAction, 5 * time.Minute, false},
		{workflow.TVObserveAction, 5 * time.Minute, false},
		{workflow.TVImportAction, 5 * time.Minute, false},
		{workflow.TVSubmitAction, 31 * time.Minute, true},
		{workflow.TVObserveAction, 31 * time.Minute, true},
		{workflow.TVImportAction, 31 * time.Minute, true},
		{workflow.TVSearchAction, time.Minute, true},
		{"search", time.Minute, true},
		{"submit", time.Minute, true},
		{"observe", time.Minute, true},
		{"import", time.Minute, true},
		{"import", 35 * time.Second, false},
	} {
		inserted, err := db.Queue.Insert(ctx, workflow.Args{Action: job.action, Target: job.age.String()}, &river.InsertOpts{Queue: workflow.TVQueue})
		if err != nil {
			t.Fatal(err)
		}
		_, err = riversqlite.New(db.State.DB).GetExecutor().JobUpdateFull(ctx, &riverdriver.JobUpdateFullParams{
			ID: inserted.Job.ID, StateDoUpdate: true, State: rivertype.JobStateRunning, AttemptDoUpdate: true, Attempt: 1,
			AttemptedAtDoUpdate: true, AttemptedAt: new(time.Now().Add(-job.age)),
		})
		if err != nil {
			t.Fatal(err)
		}
		jobs[inserted.Job.ID] = job
	}
	// This client does not work the TV queue, so only the rescuer acts.
	if err := db.Queue.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Queue.StopAndCancel(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	// One statement rescues a whole batch, so the first rescue settles all jobs.
	rescued := func(job *rivertype.JobRow) bool {
		return len(job.Errors) == 1 && strings.Contains(job.Errors[0].Error, "rescued")
	}
	var rows []*rivertype.JobRow
	waitUntil(t, ctx, func() bool {
		list, err := db.Queue.JobList(ctx, river.NewJobListParams().First(100))
		if err != nil {
			t.Fatal(err)
		}
		rows = list.Jobs
		return slices.ContainsFunc(rows, rescued)
	})
	if len(rows) != len(jobs) {
		t.Fatalf("%d jobs, want %d", len(rows), len(jobs))
	}
	for _, row := range rows {
		job := jobs[row.ID]
		if rescued(row) != job.rescued || (row.State == rivertype.JobStateRunning) == job.rescued {
			t.Errorf("%s running for %s: state %s, rescued %t, want %t", job.action, job.age, row.State, rescued(row), job.rescued)
		}
	}
}

// The registered jobs check warns 30 seconds after a job's own timeout.
func TestAbandonedJobHonorsActionTimeout(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		h := openIdentityApp(t, func(config *Config) { config.Database = database })
		db, ctx := h.core.store, t.Context()
		inserted, err := db.Queue.Insert(ctx, workflow.Args{Action: "import", Target: "abandoned-check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			action    string
			age       time.Duration
			abandoned bool
		}{
			{workflow.TVSubmitAction, 20 * time.Minute, false},
			{workflow.TVObserveAction, 20 * time.Minute, false},
			{workflow.TVImportAction, 20 * time.Minute, false},
			{workflow.TVImportAction, workflow.TVFileTimeout + 10*time.Second, false}, // within the margin
			{workflow.TVSubmitAction, workflow.TVFileTimeout + time.Minute, true},
			{workflow.TVObserveAction, workflow.TVFileTimeout + time.Minute, true},
			{workflow.TVImportAction, workflow.TVFileTimeout + time.Minute, true},
			{workflow.TVSearchAction, 40 * time.Second, false},
			{workflow.TVSearchAction, 90 * time.Second, true},
			{"import", 40 * time.Second, false},
			{"import", 90 * time.Second, true},
			{"search", 90 * time.Second, true},
		} {
			args := fmt.Sprintf(`{"action":%q,"movieId":0,"target":"abandoned-check","owner":""}`, test.action)
			_, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
				"UPDATE river_job SET state = 'running', attempt = 1, args = ?, attempted_at = ? WHERE id = ?"),
				args, time.Now().Add(-test.age).UTC().Format("2006-01-02T15:04:05.000Z"), inserted.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.core.observability.health.RunCheck(ctx, "jobs"); err != nil {
				t.Fatal(err)
			}
			issues, err := h.core.observability.health.ListActive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			abandoned := false
			for _, issue := range issues {
				abandoned = abandoned || issue.Code == health.CodeJobAbandoned
			}
			if abandoned != test.abandoned {
				t.Errorf("%s running for %s: abandoned %t, want %t", test.action, test.age, abandoned, test.abandoned)
			}
		}
	})
}
