package schedule_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestSpecAndJitter(t *testing.T) {
	at := time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	interval, err := schedule.ParseSpec(schedule.Interval, "15m", "", "")
	if err != nil {
		t.Fatal(err)
	}
	// Next counts from now, so missed slots coalesce into one run (PLT-048).
	if next, ok := interval.Next(at, "k", 0); !ok || !next.Equal(at.Add(15*time.Minute)) {
		t.Fatalf("interval next = %v %v", next, ok)
	}
	// Jitter is deterministic and inside pct% of the period (PLT-050).
	j1 := schedule.Jitter("rss:indexer:1", time.Hour, 20)
	if j1 != schedule.Jitter("rss:indexer:1", time.Hour, 20) || j1 < 0 || j1 >= 12*time.Minute {
		t.Fatalf("jitter = %v", j1)
	}
	if schedule.Jitter("x", time.Hour, 0) != 0 {
		t.Fatal("zero percent jitter must be zero")
	}
	spread := map[time.Duration]bool{}
	for _, key := range []string{"a", "b", "c", "d", "e", "f"} {
		spread[schedule.Jitter(key, time.Hour, 20)] = true
	}
	if len(spread) < 5 {
		t.Fatalf("jitter does not spread keys: %v", spread)
	}
	if next, _ := interval.Next(at, "rss:indexer:1", 20); !next.Equal(at.Add(15*time.Minute + schedule.Jitter("rss:indexer:1", 15*time.Minute, 20))) {
		t.Fatalf("jittered next = %v", next)
	}

	// Cron evaluates in the schedule's zone, falling back to the server
	// zone (PLT-051). 2026-03-08 is the US DST change, so 04:15 local is
	// 08:15 UTC.
	daily, err := schedule.ParseSpec(schedule.Cron, "15 4 * * *", "", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if next, ok := daily.Next(at, "k", 0); !ok || !next.Equal(time.Date(2026, 3, 8, 8, 15, 0, 0, time.UTC)) {
		t.Fatalf("cron next = %v", next.UTC())
	}
	utc, _ := schedule.ParseSpec(schedule.Cron, "15 4 * * *", "UTC", "America/New_York")
	if next, _ := utc.Next(at, "k", 0); !next.Equal(time.Date(2026, 3, 8, 4, 15, 0, 0, time.UTC)) {
		t.Fatalf("explicit zone ignored: %v", next)
	}
	manual, _ := schedule.ParseSpec(schedule.Manual, "", "", "")
	if _, ok := manual.Next(at, "k", 0); ok {
		t.Fatal("a manual schedule is never due")
	}
	for _, bad := range []struct {
		kind schedule.SpecKind
		spec string
		tz   string
	}{{schedule.Interval, "soon", ""}, {schedule.Interval, "-1m", ""}, {schedule.Cron, "61 * * * *", ""},
		{schedule.Cron, "* * * * *", "Mars/Olympus"}, {"weekly", "", ""}} {
		if _, err := schedule.ParseSpec(bad.kind, bad.spec, bad.tz, ""); err == nil {
			t.Errorf("ParseSpec(%q, %q, %q) accepted", bad.kind, bad.spec, bad.tz)
		}
	}
}

type probeArgs struct {
	Target string `json:"target"`
}

func (probeArgs) Kind() string { return "sched_probe" }

type probeWorker struct {
	river.WorkerDefaults[probeArgs]
}

func (probeWorker) Work(context.Context, *river.Job[probeArgs]) error { return nil }

type otherArgs struct{}

func (otherArgs) Kind() string { return "sched_other" }

type otherWorker struct {
	river.WorkerDefaults[otherArgs]
}

func (otherWorker) Work(context.Context, *river.Job[otherArgs]) error { return nil }

func newScheduler(t *testing.T, db *store.Store, id string) *schedule.Scheduler {
	t.Helper()
	workers := river.NewWorkers()
	river.AddWorker(workers, probeWorker{})
	river.AddWorker(workers, otherWorker{})
	if err := db.ConfigureQueue(workers, node.NodeQueue(id)); err != nil {
		t.Fatal(err)
	}
	s := &schedule.Scheduler{Store: db, Node: id, NodeQueue: node.NodeQueue, MaxSleep: 200 * time.Millisecond}
	for _, kind := range []schedule.Kind{
		{Name: "sched_probe", MinInterval: 5 * time.Minute},
		{Name: "sched_other", Priority: schedule.PriorityBackground, RescheduleOnManualRun: true, MaxAttempts: 2},
	} {
		if err := s.RegisterKind(kind); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// due moves a schedule's next run into the past, as after downtime.
func due(t *testing.T, db *store.Store, key string, by time.Duration) {
	t.Helper()
	if _, err := db.State.DB.ExecContext(t.Context(), store.Bind(db.IsPostgres(),
		"UPDATE schedules SET next_run_at_ms = next_run_at_ms - ? WHERE id = ?"), by.Milliseconds(), key); err != nil {
		t.Fatal(err)
	}
}

func nextRun(t *testing.T, db *store.Store, key string) int64 {
	t.Helper()
	row, err := db.Catalog.Schedule.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return row.NextRunAtMs
}

func jobsFor(t *testing.T, db *store.Store, key string) []*rivertype.JobRow {
	t.Helper()
	list, err := db.Queue.JobList(t.Context(), river.NewJobListParams().Kinds("sched_probe", "sched_other").First(1000))
	if err != nil {
		t.Fatal(err)
	}
	var jobs []*rivertype.JobRow
	for _, job := range list.Jobs {
		var meta struct {
			Schedule string `json:"schedule"`
		}
		if json.Unmarshal(job.Metadata, &meta) == nil && meta.Schedule == key {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

func decodeTarget(raw []byte) string {
	var args probeArgs
	_ = json.Unmarshal(raw, &args)
	return args.Target
}

func setState(t *testing.T, db *store.Store, id int64, state rivertype.JobState) {
	t.Helper()
	if _, err := db.State.DB.ExecContext(t.Context(), store.Bind(db.IsPostgres(),
		`UPDATE river_job SET state = ?, finalized_at = CASE WHEN ? THEN created_at ELSE NULL END,
			attempted_at = coalesce(attempted_at, created_at) WHERE id = ?`),
		string(state), state == rivertype.JobStateCompleted, id); err != nil {
		t.Fatal(err)
	}
}

func dispatch(t *testing.T, s *schedule.Scheduler) int {
	t.Helper()
	n, err := s.Dispatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPlatformScheduler covers the scheduler contract on both engines with
// two nodes (PLT-046–054).
func TestPlatformScheduler(t *testing.T) {
	forEngines(t, func(t *testing.T, a, b *store.Store) {
		ctx := t.Context()
		sa := newScheduler(t, a, "node-a")
		sb := newScheduler(t, b, "node-b")
		put := func(def schedule.Def) {
			t.Helper()
			if err := a.Transact(ctx, func(tx *store.Tx) error { return sa.Put(ctx, tx, def) }); err != nil {
				t.Fatal(err)
			}
		}

		// Bounds (PLT-053).
		for _, def := range []schedule.Def{
			{Key: "bad", Kind: "unregistered", SpecKind: schedule.Interval, Spec: "1h"},
			{Key: "bad", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "30s"},
			{Key: "bad", Kind: "sched_probe", SpecKind: schedule.Cron, Spec: "* * * * *"},
			{Key: "bad", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h", JitterPct: 101},
			{Key: "", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h"},
		} {
			if _, err := sa.Validate(def); !errors.Is(err, schedule.ErrInvalid) {
				t.Errorf("Validate(%+v) = %v", def, err)
			}
		}

		// A schedule missed for hours runs once and resumes from now
		// (PLT-048), whichever node claims it.
		put(schedule.Def{Key: "probe:1", Kind: "sched_probe", Args: probeArgs{Target: "one"},
			SpecKind: schedule.Interval, Spec: "1h", OwnerType: "probe", OwnerID: "1"})
		due(t, a, "probe:1", 5*time.Hour)
		if n := dispatch(t, sa) + dispatch(t, sb); n != 1 {
			t.Fatalf("dispatched %d rows", n)
		}
		jobs := jobsFor(t, a, "probe:1")
		if len(jobs) != 1 || jobs[0].Priority != schedule.PriorityNormal || decodeTarget(jobs[0].EncodedArgs) != "one" {
			t.Fatalf("jobs = %+v", jobs)
		}
		if wait := time.Until(time.UnixMilli(nextRun(t, a, "probe:1"))); wait < 50*time.Minute || wait > 61*time.Minute {
			t.Fatalf("next run in %v", wait)
		}
		if n := dispatch(t, sa); n != 0 {
			t.Fatalf("an advanced schedule ran again: %d", n)
		}

		// skip: no new job while the last one is pending or running.
		due(t, a, "probe:1", 2*time.Hour)
		if dispatch(t, sb); len(jobsFor(t, a, "probe:1")) != 1 {
			t.Fatal("skip enqueued over a pending job")
		}
		setState(t, a, jobs[0].ID, rivertype.JobStateRunning)
		due(t, a, "probe:1", 2*time.Hour)
		if dispatch(t, sa); len(jobsFor(t, a, "probe:1")) != 1 {
			t.Fatal("skip enqueued over a running job")
		}
		setState(t, a, jobs[0].ID, rivertype.JobStateCompleted)
		due(t, a, "probe:1", 2*time.Hour)
		if dispatch(t, sa); len(jobsFor(t, a, "probe:1")) != 2 {
			t.Fatal("skip did not enqueue after completion")
		}

		// queue_one admits one pending job behind a running one (PLT-049).
		put(schedule.Def{Key: "probe:2", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h",
			Overlap: schedule.QueueOne, OwnerType: "probe", OwnerID: "2"})
		due(t, a, "probe:2", 2*time.Hour)
		dispatch(t, sa)
		first := jobsFor(t, a, "probe:2")
		if len(first) != 1 {
			t.Fatalf("queue_one jobs = %d", len(first))
		}
		setState(t, a, first[0].ID, rivertype.JobStateRunning)
		due(t, a, "probe:2", 2*time.Hour)
		dispatch(t, sb)
		if len(jobsFor(t, a, "probe:2")) != 2 {
			t.Fatal("queue_one did not queue behind a running job")
		}
		due(t, a, "probe:2", 2*time.Hour)
		dispatch(t, sa)
		if len(jobsFor(t, a, "probe:2")) != 2 {
			t.Fatal("queue_one queued a second pending job")
		}

		// Run-now runs a manual schedule at interactive priority without
		// moving anything; the loop never claims it (PLT-051, PLT-052).
		put(schedule.Def{Key: "probe:manual", Kind: "sched_probe", SpecKind: schedule.Manual})
		if nextRun(t, a, "probe:manual") != 0 || dispatch(t, sa) != 0 {
			t.Fatal("manual schedule became due")
		}
		id, err := sb.RunNow(ctx, "probe:manual")
		if err != nil || id == 0 {
			t.Fatalf("run now = %d, %v", id, err)
		}
		if jobs := jobsFor(t, a, "probe:manual"); len(jobs) != 1 || jobs[0].Priority != schedule.PriorityInteractive {
			t.Fatalf("manual jobs = %+v", jobs)
		}
		// Run-now over a pending background job promotes it instead of
		// queueing a duplicate.
		put(schedule.Def{Key: "other:1", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1h"})
		due(t, a, "other:1", 2*time.Hour)
		dispatch(t, sa)
		before := nextRun(t, a, "other:1")
		if id, err := sa.RunNow(ctx, "other:1"); err != nil || id != 0 {
			t.Fatalf("run now over pending = %d, %v", id, err)
		}
		if jobs := jobsFor(t, a, "other:1"); len(jobs) != 1 || jobs[0].Priority != schedule.PriorityInteractive {
			t.Fatalf("pending job not promoted: %+v", jobs)
		}
		// sched_other reschedules on a manual run; sched_probe does not.
		probeBefore := nextRun(t, a, "probe:1")
		setState(t, a, jobsFor(t, a, "probe:1")[1].ID, rivertype.JobStateCompleted)
		if _, err := sa.RunNow(ctx, "probe:1"); err != nil || nextRun(t, a, "probe:1") != probeBefore {
			t.Fatalf("run now moved a schedule: %v", err)
		}
		setState(t, a, jobsFor(t, a, "other:1")[0].ID, rivertype.JobStateCompleted)
		time.Sleep(5 * time.Millisecond)
		if _, err := sa.RunNow(ctx, "other:1"); err != nil || nextRun(t, a, "other:1") <= before {
			t.Fatalf("run now did not reschedule: %v", err)
		}

		// Per-node schedules go to their node's queue, only that node
		// enqueues them, and they leave with the node (PLT-054).
		put(schedule.Def{Key: "node:b:probe", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h", NodeID: "node-b"})
		due(t, a, "node:b:probe", 2*time.Hour)
		if dispatch(t, sa) != 0 {
			t.Fatal("node A claimed node B's schedule")
		}
		dispatch(t, sb)
		if jobs := jobsFor(t, a, "node:b:probe"); len(jobs) != 1 || jobs[0].Queue != node.NodeQueue("node-b") {
			t.Fatalf("node jobs = %+v", jobs)
		}
		if err := sb.DeleteNodeSchedules(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Catalog.Schedule.Get(ctx, "node:b:probe"); err == nil {
			t.Fatal("node schedule survived a clean stop")
		}
		put(schedule.Def{Key: "node:gone:probe", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h", NodeID: "node-gone"})
		if err := (&node.Registry{DB: a.State.DB, ID: "node-a", Version: "1"}).Register(ctx); err != nil {
			t.Fatal(err)
		}
		put(schedule.Def{Key: "node:a:probe", Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h", NodeID: "node-a"})
		var pruned int
		if err := a.Transact(ctx, func(tx *store.Tx) error {
			pruned, err = schedule.PruneNodeSchedules(ctx, tx, 24*time.Hour)
			return err
		}); err != nil || pruned != 1 {
			t.Fatalf("pruned %d, %v", pruned, err)
		}
		if _, err := a.Catalog.Schedule.Get(ctx, "node:a:probe"); err != nil {
			t.Fatalf("live node schedule pruned: %v", err)
		}

		// System schedules keep a user's override across boots (PLT-046).
		system := schedule.Def{Key: "system:probe", Kind: "sched_probe", SpecKind: schedule.Cron, Spec: "15 4 * * *", TZ: "UTC"}
		if err := sa.EnsureSystem(ctx, system); err != nil {
			t.Fatal(err)
		}
		if err := sb.Override(ctx, "system:probe", schedule.Interval, "6h", "", true); err != nil {
			t.Fatal(err)
		}
		overridden := nextRun(t, a, "system:probe")
		if err := sb.EnsureSystem(ctx, system); err != nil {
			t.Fatal(err)
		}
		row, err := a.Catalog.Schedule.Get(ctx, "system:probe")
		if err != nil || string(row.SpecKind) != "interval" || row.Spec != "6h" || !row.Overridden || !row.System || row.NextRunAtMs != overridden {
			t.Fatalf("override lost: %+v, %v", row, err)
		}

		// Deleting an owner deletes its schedules in the same transaction.
		if err := a.Transact(ctx, func(tx *store.Tx) error { return sa.DeleteOwner(ctx, tx, "probe", "1") }); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Catalog.Schedule.Get(ctx, "probe:1"); err == nil {
			t.Fatal("owner schedule survived")
		}
	})
}

// TestPlatformSchedulerConcurrentNodes checks that concurrent loops on two
// nodes enqueue each due schedule exactly once (PLT-047).
func TestPlatformSchedulerConcurrentNodes(t *testing.T) {
	forEngines(t, func(t *testing.T, a, b *store.Store) {
		ctx := t.Context()
		sa := newScheduler(t, a, "node-a")
		sb := newScheduler(t, b, "node-b")
		sa.Batch, sb.Batch = 7, 7
		const count = 20
		keys := make([]string, count)
		for i := range keys {
			keys[i] = "many:" + string(rune('a'+i))
			if err := a.Transact(ctx, func(tx *store.Tx) error {
				return sa.Put(ctx, tx, schedule.Def{Key: keys[i], Kind: "sched_probe", SpecKind: schedule.Interval, Spec: "1h"})
			}); err != nil {
				t.Fatal(err)
			}
			due(t, a, keys[i], 2*time.Hour)
		}
		var wg sync.WaitGroup
		totals := make([]int, 2)
		for i, s := range []*schedule.Scheduler{sa, sb} {
			wg.Go(func() {
				for {
					n, err := s.Dispatch(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					totals[i] += n
					if n == 0 {
						return
					}
				}
			})
		}
		wg.Wait()
		if totals[0]+totals[1] != count {
			t.Fatalf("advanced %v rows", totals)
		}
		for _, key := range keys {
			if jobs := jobsFor(t, a, key); len(jobs) != 1 {
				t.Fatalf("%s has %d jobs", key, len(jobs))
			}
		}
	})
}

// TestPlatformSchedulerLoop checks that the loop sleeps until the earliest
// next run and wakes early when a schedule changes (PLT-047).
func TestPlatformSchedulerLoop(t *testing.T) {
	forEngines(t, func(t *testing.T, a, b *store.Store) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		sa := newScheduler(t, a, "node-a")
		sb := newScheduler(t, b, "node-b")
		if a.IsPostgres() {
			sb.MaxSleep = time.Hour // only the doorbell or the next run wakes it
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			sb.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
		if a.IsPostgres() {
			deadline := time.Now().Add(10 * time.Second)
			for !b.ListenerSubscribed() && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
		}
		if err := a.Transact(ctx, func(tx *store.Tx) error {
			return sa.Put(ctx, tx, schedule.Def{Key: "loop", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1s"})
		}); err != nil {
			t.Fatal(err)
		}
		for {
			if len(jobsFor(t, a, "loop")) == 1 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("the loop did not enqueue the due schedule")
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
}

func forEngines(t *testing.T, check func(t *testing.T, a, b *store.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		check(t, db, db)
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		var stores [2]*store.Store
		for i := range stores {
			db, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			stores[i] = db
		}
		check(t, stores[0], stores[1])
	})
}

// TestPlatformSchedulerSystemSchedules covers the options the River
// periodic jobs moved onto the scheduler rely on: run on start, the kind's
// insert options and pruning system schedules a build no longer has.
func TestPlatformSchedulerSystemSchedules(t *testing.T) {
	forEngines(t, func(t *testing.T, a, _ *store.Store) {
		ctx := t.Context()
		s := newScheduler(t, a, "node-a")
		ensure := func(def schedule.Def) {
			t.Helper()
			if err := s.EnsureSystem(ctx, def); err != nil {
				t.Fatal(err)
			}
		}
		start := schedule.Def{Key: "sys:start", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1h", RunOnStart: true}
		for boot := range 2 {
			before := time.Now().UnixMilli()
			ensure(start)
			if next := nextRun(t, a, "sys:start"); next > before+5000 {
				t.Fatalf("boot %d: run-on-start schedule next run %d, want about %d", boot, next, before)
			}
			if n := dispatch(t, s); n != 1 {
				t.Fatalf("boot %d: dispatched %d", boot, n)
			}
			if next := nextRun(t, a, "sys:start"); next < before+50*60*1000 {
				t.Fatalf("boot %d: next run %d not an interval out", boot, next)
			}
			jobs := jobsFor(t, a, "sys:start")
			if len(jobs) == 0 || jobs[len(jobs)-1].MaxAttempts != 2 {
				t.Fatalf("boot %d: jobs %+v lack the kind's max attempts", boot, jobs)
			}
			for _, job := range jobs {
				setState(t, a, job.ID, rivertype.JobStateCompleted)
			}
		}

		ensure(schedule.Def{Key: "sys:x:1", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1h"})
		ensure(schedule.Def{Key: "sys:x:2", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1h"})
		if err := a.Transact(ctx, func(tx *store.Tx) error {
			return s.Put(ctx, tx, schedule.Def{Key: "sys:x:user", Kind: "sched_other", SpecKind: schedule.Interval, Spec: "1h"})
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.PruneSystem(ctx, "sys:x:", []string{"sys:x:1"}); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]bool{"sys:x:1": true, "sys:x:2": false, "sys:x:user": true, "sys:start": true} {
			_, err := a.Catalog.Schedule.Get(ctx, key)
			if got := err == nil; got != want {
				t.Errorf("%s kept = %v (%v), want %v", key, got, err, want)
			}
		}
	})
}
