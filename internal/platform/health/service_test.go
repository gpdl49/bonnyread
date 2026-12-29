package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

type fakeCheck struct {
	id       string
	scope    Scope
	triggers []string
	issues   []Issue
	err      error
}

func (c *fakeCheck) ID() string                           { return c.id }
func (c *fakeCheck) Scope() Scope                         { return c.scope }
func (c *fakeCheck) Triggers() []string                   { return c.triggers }
func (c *fakeCheck) Interval() time.Duration              { return time.Hour }
func (c *fakeCheck) Run(context.Context) ([]Issue, error) { return c.issues, c.err }

// newService opens a store with a configured but stopped queue.
func newService(t *testing.T, checks ...Check) (*store.Store, *Service) {
	t.Helper()
	db := openStore(t)
	service, err := NewService(db, checks, Options{NodeID: "node-a", Scrub: func(s string) string {
		return strings.ReplaceAll(s, "hunter2-secret", "[REDACTED]")
	}})
	if err != nil {
		t.Fatal(err)
	}
	workers := river.NewWorkers()
	service.RegisterWorkers(workers)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	return db, service
}

func publish(t *testing.T, db *store.Store, topic, kind string) {
	t.Helper()
	if err := db.Transact(t.Context(), func(tx *store.Tx) error {
		return tx.Publish(t.Context(), topic, kind, map[string]any{"type": kind})
	}); err != nil {
		t.Fatal(err)
	}
}

func pendingRuns(t *testing.T, db *store.Store) []*rivertype.JobRow {
	t.Helper()
	jobs, err := db.Queue.JobList(t.Context(), river.NewJobListParams().Kinds(RunKind).States(
		rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStatePending,
	))
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Jobs
}

func TestTriggerEventsEnqueueDebouncedRuns(t *testing.T) {
	ctx := t.Context()
	jobs := &fakeCheck{id: "jobs", triggers: []string{"job"}}
	roots := &fakeCheck{id: "roots", triggers: []string{"resource.changed"}}
	idle := &fakeCheck{id: "state"}
	db, service := newService(t, jobs, roots, idle)
	publish(t, db, "jobs", "job") // before the watcher starts: ignored
	if err := service.startCursor(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.PollEvents(ctx); err != nil {
		t.Fatal(err)
	}
	if runs := pendingRuns(t, db); len(runs) != 0 {
		t.Fatalf("event before start enqueued %d runs", len(runs))
	}

	before := time.Now()
	publish(t, db, "jobs", "job")
	publish(t, db, "jobs", "job")
	publish(t, db, "naming", "scheme.created")
	if err := service.PollEvents(ctx); err != nil {
		t.Fatal(err)
	}
	publish(t, db, "jobs", "job")
	if err := service.PollEvents(ctx); err != nil {
		t.Fatal(err)
	}
	runs := pendingRuns(t, db)
	if len(runs) != 1 {
		t.Fatalf("runs %d, want one deduplicated jobs run", len(runs))
	}
	if !strings.Contains(string(runs[0].EncodedArgs), `"checkId":"jobs"`) || runs[0].State != rivertype.JobStateScheduled ||
		runs[0].ScheduledAt.Before(before.Add(TriggerDelay-time.Second)) || runs[0].ScheduledAt.After(time.Now().Add(TriggerDelay+time.Second)) {
		t.Fatalf("run %s state %s at %v", runs[0].EncodedArgs, runs[0].State, runs[0].ScheduledAt)
	}

	publish(t, db, "items", "resource.changed")
	if err := service.PollEvents(ctx); err != nil {
		t.Fatal(err)
	}
	if runs := pendingRuns(t, db); len(runs) != 2 {
		t.Fatalf("runs %d after resource.changed, want 2", len(runs))
	}
}

func TestRunCheckRecordsFailuresAndScrubsArgs(t *testing.T) {
	ctx := t.Context()
	check := &fakeCheck{id: "download_client", issues: []Issue{{
		Code: CodeClientUnreachable, Severity: SeverityError, Subject: "nzbfast",
		Args: map[string]any{"detail": "key hunter2-secret", "nested": map[string]any{"list": []any{"hunter2-secret"}}},
	}}}
	db, service := newService(t, check)
	if err := service.RunCheck(ctx, "download_client"); err != nil {
		t.Fatal(err)
	}
	row, err := db.Catalog.HealthIssue.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Args), "hunter2") || !strings.Contains(string(row.Args), "[REDACTED]") || row.NodeID != "" {
		t.Fatalf("stored row %+v args %s", row, row.Args)
	}

	check.issues, check.err = nil, errors.New("probe exploded with hunter2-secret")
	if err := service.RunCheck(ctx, "download_client"); err != nil {
		t.Fatal(err)
	}
	active, err := db.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).All(ctx)
	if err != nil || len(active) != 1 || active[0].Code != CheckFailedCode || active[0].Subject != "download_client" ||
		strings.Contains(string(active[0].Args), "exploded") {
		t.Fatalf("active after failure %+v (%v)", active, err)
	}
	if err := service.RunCheck(ctx, "missing"); err == nil {
		t.Fatal("unknown check ran")
	}
}

func TestListActiveOrdersBySeverity(t *testing.T) {
	ctx := t.Context()
	db, service := newService(t, &fakeCheck{id: "x"})
	now := time.Now().UTC()
	apply(t, db, "a", "", []Issue{{Code: "c.info", Severity: SeverityInfo, Subject: "s"}}, now)
	apply(t, db, "b", "", []Issue{{Code: "c.warn", Severity: SeverityWarning, Subject: "s"}}, now.Add(time.Second))
	apply(t, db, "c", "", []Issue{{Code: "c.err", Severity: SeverityError, Subject: "s"}}, now.Add(2*time.Second))
	apply(t, db, "d", "", []Issue{{Code: "c.gone", Severity: SeverityError, Subject: "s"}}, now)
	apply(t, db, "d", "", nil, now)
	rows, err := service.ListActive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, row := range rows {
		codes = append(codes, row.Code)
	}
	if strings.Join(codes, ",") != "c.err,c.warn,c.info" {
		t.Fatalf("order %v", codes)
	}
}

func TestNewServiceRejectsBadRegistrations(t *testing.T) {
	db := openStore(t)
	if _, err := NewService(db, nil, Options{}); err == nil {
		t.Fatal("missing node ID accepted")
	}
	if _, err := NewService(db, []Check{&fakeCheck{id: "a"}, &fakeCheck{id: "a"}}, Options{NodeID: "n"}); err == nil {
		t.Fatal("duplicate check accepted")
	}
}

// TestWorkersRunChecksThroughRiver runs a triggered job to completion on
// the real queue and checks the node-scoped result.
func TestWorkersRunChecksThroughRiver(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	check := &fakeCheck{id: "state", scope: ScopeNode, issues: []Issue{{Code: CodeTempSpace, Severity: SeverityError, Subject: "state"}}}
	db, service := newService(t, check)
	if _, err := db.Queue.Insert(ctx, RunArgs{CheckID: "state"}, &river.InsertOpts{UniqueOpts: runUnique()}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Queue.StopAndCancel(context.Background()) }()
	for {
		row, err := db.Catalog.HealthIssue.Query().First(ctx)
		if err == nil {
			if row.NodeID != "node-a" || row.Code != CodeTempSpace {
				t.Fatalf("row %+v", row)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("health job did not run")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := len(service.Schedules()); got != 1 {
		t.Fatalf("periodic jobs %d, want check only", got)
	}
}
