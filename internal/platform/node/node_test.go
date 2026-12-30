package node_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

var riverQueueName = regexp.MustCompile(`^(?:[a-z0-9])+(?:[_|\-]?[a-z0-9]+)*$`)

func TestParseRoles(t *testing.T) {
	if roles, err := node.ParseRoles(""); err != nil || !slices.Equal(roles, []string{"api", "worker"}) {
		t.Fatalf("default roles = %v, %v", roles, err)
	}
	if roles, err := node.ParseRoles(" worker , api,worker"); err != nil || !slices.Equal(roles, []string{"api", "worker"}) {
		t.Fatalf("roles = %v, %v", roles, err)
	}
	if _, err := node.ParseRoles("api,leader"); err == nil {
		t.Fatal("unknown role accepted")
	}
}

func TestCapabilityQueues(t *testing.T) {
	queue := node.ToolQueue("default", "fpcalc", "ffprobe", "fpcalc")
	if queue != "tool_ffprobe_fpcalc" || !riverQueueName.MatchString(queue) {
		t.Fatalf("queue = %q", queue)
	}
	if node.ToolQueue("default") != "default" {
		t.Fatal("a job without tools left the base queue")
	}
	if tools, ok := node.QueueTools(queue); !ok || !slices.Equal(tools, []string{"ffprobe", "fpcalc"}) {
		t.Fatalf("tools = %v, %v", tools, ok)
	}
	if _, ok := node.QueueTools("default"); ok {
		t.Fatal("default is not a capability queue")
	}
	advertised := map[string]string{"ffprobe": "7.1", "fpcalc": "1.5.1"}
	eligible := node.EligibleQueues(advertised, []string{"tool_ffprobe", queue, "tool_alass", "default", "tool_ffprobe"})
	if !slices.Equal(eligible, []string{"tool_ffprobe", "tool_ffprobe_fpcalc"}) {
		t.Fatalf("eligible = %v", eligible)
	}
	for _, id := range []string{"host-a", "Host.Example:7979", "node_7", strings.Repeat("x", 80), "---"} {
		name := node.NodeQueue(id)
		if len(name) > 64 || !riverQueueName.MatchString(name) {
			t.Fatalf("node queue for %q = %q", id, name)
		}
	}
	if node.NodeQueue("a.b") == node.NodeQueue("a-b") {
		t.Fatal("distinct node IDs share a queue")
	}
	if err := node.CheckRouting("a", advertised, []string{"ffprobe"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := node.CheckRouting("a", advertised, []string{"alass"}, ""); !errors.Is(err, node.ErrRouting) {
		t.Fatalf("missing tool: %v", err)
	}
	if err := node.CheckRouting("a", advertised, nil, "b"); !errors.Is(err, node.ErrRouting) {
		t.Fatalf("other node's job: %v", err)
	}
}

func TestDetectTools(t *testing.T) {
	lookPath, output := node.LookPath, node.Output
	t.Cleanup(func() { node.LookPath, node.Output = lookPath, output })
	node.LookPath = func(name string) (string, error) {
		if name == "ffprobe" || name == "fpcalc" || name == "alass" {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	node.Output = func(_ context.Context, path string, _ ...string) ([]byte, error) {
		switch path {
		case "/bin/ffprobe":
			return []byte("ffprobe version 7.1.1-1ubuntu1 Copyright (c) 2007-2025\nbuilt with gcc"), nil
		case "/bin/fpcalc":
			return []byte("fpcalc version 1.5.1 (FFmpeg Lavc61.19.100)\n"), nil
		}
		return nil, errors.New("exit status 2")
	}
	tools := node.DetectTools(t.Context())
	want := map[string]string{"ffprobe": "7.1.1-1ubuntu1", "fpcalc": "1.5.1", "alass": "unknown"}
	if len(tools) != len(want) {
		t.Fatalf("tools = %v", tools)
	}
	for name, version := range want {
		if tools[name] != version {
			t.Fatalf("tools = %v", tools)
		}
	}
}

func TestPlatformNodeRegistry(t *testing.T) {
	forEngines(t, func(t *testing.T, a, b *store.Store) {
		ctx := t.Context()
		first := &node.Registry{DB: a.State.DB, ID: "node-a", Hostname: "a", Version: "0.2.0", SchemaVersion: "1",
			Roles: []string{"api", "worker"}, Tools: map[string]string{"ffprobe": "7.1"}}
		second := &node.Registry{DB: b.State.DB, ID: "node-b", Hostname: "b", Version: "0.2.0", Roles: []string{"api"}}
		for _, r := range []*node.Registry{first, second} {
			if err := r.Register(ctx); err != nil {
				t.Fatal(err)
			}
		}
		live, err := node.Live(ctx, b.State.DB)
		if err != nil || len(live) != 2 || live[0].ID != "node-a" || !live[0].HasRole("worker") ||
			live[0].Tools["ffprobe"] != "7.1" || live[1].HasRole("worker") || live[0].HeartbeatAtMS == 0 {
			t.Fatalf("live = %+v, %v", live, err)
		}
		if issues, err := (node.MixedVersionsCheck{DB: a.State.DB}).Run(ctx); err != nil || len(issues) != 0 {
			t.Fatalf("one version: %+v, %v", issues, err)
		}
		second.Version = "0.3.0"
		if err := second.Register(ctx); err != nil {
			t.Fatal(err)
		}
		issues, err := (node.MixedVersionsCheck{DB: a.State.DB}).Run(ctx)
		if err != nil || len(issues) != 1 || issues[0].Code != "platform.mixed_versions" {
			t.Fatalf("mixed versions: %+v, %v", issues, err)
		}
		// A node whose heartbeat is older than 30 s on the database clock
		// is not live; a heartbeat brings it back.
		age(t, a, "node-b", 31*time.Second)
		if live, err := node.Live(ctx, a.State.DB); err != nil || len(live) != 1 {
			t.Fatalf("after expiry: %+v, %v", live, err)
		}
		if issues, err := (node.MixedVersionsCheck{DB: a.State.DB}).Run(ctx); err != nil || len(issues) != 0 {
			t.Fatalf("stale node counted: %+v, %v", issues, err)
		}
		if err := second.Heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		if live, err := node.Live(ctx, a.State.DB); err != nil || len(live) != 2 {
			t.Fatalf("after heartbeat: %+v, %v", live, err)
		}
		// A clean stop leaves the row but the node is not live.
		if err := second.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if live, err := node.Live(ctx, a.State.DB); err != nil || len(live) != 1 {
			t.Fatalf("after stop: %+v, %v", live, err)
		}
		// Rows idle for a day are pruned.
		age(t, a, "node-b", 25*time.Hour)
		if n, err := node.PruneStale(ctx, a.State.DB, 24*time.Hour); err != nil || n != 1 {
			t.Fatalf("pruned %d, %v", n, err)
		}
		// A heartbeat after pruning re-registers.
		if err := second.Heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		if live, err := node.Live(ctx, a.State.DB); err != nil || len(live) != 2 {
			t.Fatalf("after re-register: %+v, %v", live, err)
		}
	})
}

type probeArgs struct{ N int }

func (probeArgs) Kind() string { return "node_probe" }

type probeWorker struct {
	river.WorkerDefaults[probeArgs]
	node string
	ran  chan string
}

func (w *probeWorker) Work(context.Context, *river.Job[probeArgs]) error {
	w.ran <- w.node
	return nil
}

// TestPlatformCapabilityRouting checks that River hands a capability job
// only to the node that serves its queue, and that a job waiting without an
// eligible live worker raises platform.tool_missing (PLT-034, ARC-054–056).
func TestPlatformCapabilityRouting(t *testing.T) {
	forEngines(t, func(t *testing.T, a, b *store.Store) {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		queue := node.ToolQueue("default", "ffprobe")
		ran := make(chan string, 4)
		start := func(db *store.Store, id string, tools map[string]string) {
			t.Helper()
			workers := river.NewWorkers()
			river.AddWorker(workers, &probeWorker{node: id, ran: ran})
			if err := db.ConfigureQueue(workers, append(node.EligibleQueues(tools, []string{queue}), node.NodeQueue(id))...); err != nil {
				t.Fatal(err)
			}
			if err := (&node.Registry{DB: db.State.DB, ID: id, Version: "1", Roles: []string{"worker"}, Tools: tools}).Register(ctx); err != nil {
				t.Fatal(err)
			}
		}
		start(a, "node-a", map[string]string{})
		check := node.ToolMissingCheck{DB: a.State.DB}
		if _, err := a.Queue.Insert(ctx, probeArgs{N: 2}, &river.InsertOpts{Queue: queue, ScheduledAt: time.Now().Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
			t.Fatalf("job waiting less than five minutes: %+v, %v", issues, err)
		}
		// The job waits more than five minutes before any node serves it.
		if _, err := a.Queue.Insert(ctx, probeArgs{N: 1}, &river.InsertOpts{Queue: queue, ScheduledAt: time.Now().Add(-6 * time.Minute)}); err != nil {
			t.Fatal(err)
		}
		waiting, err := node.WaitingCapabilityJobs(ctx, a.State.DB)
		if err != nil || len(waiting) != 1 || waiting[0].Queue != queue || waiting[0].Age < 5*time.Minute {
			t.Fatalf("waiting = %+v, %v", waiting, err)
		}
		issues, err := check.Run(ctx)
		if err != nil || len(issues) != 1 || issues[0].Code != "platform.tool_missing" || issues[0].Subject != "ffprobe" {
			t.Fatalf("tool missing = %+v, %v", issues, err)
		}
		if a.IsPostgres() {
			// Node A runs and cannot claim the job; node B advertises ffprobe.
			if err := a.Queue.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Queue.Stop(context.Background()) }()
			time.Sleep(1500 * time.Millisecond)
			select {
			case got := <-ran:
				t.Fatalf("%s ran a job it cannot serve", got)
			default:
			}
			start(b, "node-b", map[string]string{"ffprobe": "7.1"})
			if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
				t.Fatalf("served queue still reported: %+v, %v", issues, err)
			}
			if err := b.Queue.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = b.Queue.Stop(context.Background()) }()
		} else {
			// SQLite runs one process; a restart with the tool serves it.
			if err := (&node.Registry{DB: a.State.DB, ID: "node-a", Version: "1", Roles: []string{"worker"},
				Tools: map[string]string{"ffprobe": "7.1"}}).Register(ctx); err != nil {
				t.Fatal(err)
			}
			start(a, "node-a", map[string]string{"ffprobe": "7.1"})
			if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
				t.Fatalf("served queue still reported: %+v, %v", issues, err)
			}
			if err := a.Queue.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Queue.Stop(context.Background()) }()
		}
		select {
		case got := <-ran:
			if a.IsPostgres() && got != "node-b" {
				t.Fatalf("job ran on %s", got)
			}
		case <-ctx.Done():
			t.Fatal("eligible node did not run the job")
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			job, err := a.Queue.JobList(ctx, river.NewJobListParams().Queues(queue).States(rivertype.JobStateCompleted))
			if err == nil && len(job.Jobs) == 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("job not completed: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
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

func age(t *testing.T, db *store.Store, id string, by time.Duration) {
	t.Helper()
	if _, err := db.State.DB.ExecContext(t.Context(), store.Bind(db.IsPostgres(),
		"UPDATE nodes SET heartbeat_at_ms = heartbeat_at_ms - ? WHERE id = ?"), by.Milliseconds(), id); err != nil {
		t.Fatal(err)
	}
}
