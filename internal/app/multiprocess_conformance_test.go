package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

const (
	clusterChildNode = "BONNYREAD_CLUSTER_TEST_NODE"
	clusterChildDSN  = "BONNYREAD_CLUSTER_TEST_DSN"
	clusterSchedule  = "system:login_throttle.prune"
)

// TestPostgresMultiProcessCluster runs two worker nodes as separate OS
// processes against one PostgreSQL schema (E1.4). Each process registers
// itself, becomes ready only after its LISTEN session subscribes, receives
// an ephemeral change another process publishes, and the pair enqueues a
// due schedule exactly once per run (PLT-025, PLT-047, PLT-071, ARC-031).
func TestPostgresMultiProcessCluster(t *testing.T) {
	if node := os.Getenv(clusterChildNode); node != "" {
		runClusterChild(t, node, os.Getenv(clusterChildDSN))
		return
	}
	dsn := storetest.PostgresDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	// The parent migrates and seeds once, then stays open (not started) as
	// an observer and publisher.
	config := rootFolderTestConfig(t, false)
	config.Database, config.NodeID = store.PostgreSQL(dsn), "cluster-observer"
	observer := openTestApp(t, config)

	nodes := []string{"cluster-a", "cluster-b"}
	lines := make(chan string, 64)
	var stdins []io.WriteCloser
	var children []*exec.Cmd
	for _, node := range nodes {
		command := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		command.Env = append(os.Environ(), clusterChildNode+"="+node, clusterChildDSN+"="+dsn)
		command.Stderr = os.Stderr
		stdout, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		stdins, children = append(stdins, stdin), append(children, command)
		go func() {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				if text := scanner.Text(); strings.HasPrefix(text, "CLUSTER ") {
					lines <- strings.TrimPrefix(text, "CLUSTER ")
				}
			}
		}()
	}
	defer func() {
		for _, stdin := range stdins {
			_ = stdin.Close() // a child stops cleanly when its stdin closes
		}
		for i, command := range children {
			if err := command.Wait(); err != nil {
				t.Errorf("%s exited: %v", nodes[i], err)
			}
		}
	}()
	expect := func(want ...string) {
		t.Helper()
		pending := map[string]bool{}
		for _, line := range want {
			pending[line] = true
		}
		for len(pending) > 0 {
			select {
			case line := <-lines:
				delete(pending, line)
			case <-ctx.Done():
				t.Fatalf("still waiting for %v", pending)
			}
		}
	}
	expect("ready cluster-a", "ready cluster-b")

	// Both processes registered and heartbeat in the shared registry.
	db := observer.store.State.DB
	var registered int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM nodes WHERE id IN ($1, $2)`, nodes[0], nodes[1]).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if registered != 2 {
		t.Fatalf("registered nodes = %d, want 2", registered)
	}

	// A change published by a third process reaches both through NOTIFY,
	// without a change-log row.
	if err := observer.store.PublishEphemeral(ctx, "activity", downloadProgressKind, map[string]any{
		"type": downloadProgressKind, "resource": "download", "id": "cluster", "progress": 0.25,
	}); err != nil {
		t.Fatal(err)
	}
	expect("ephemeral cluster-a "+downloadProgressKind, "ephemeral cluster-b "+downloadProgressKind)

	// Each time the schedule falls due, the two schedulers enqueue it once.
	jobs := func() int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND metadata->>'schedule' = $2`,
			loginThrottlePruneArgs{}.Kind(), clusterSchedule).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := jobs()
	for round := 1; round <= 3; round++ {
		if _, err := db.ExecContext(ctx, `UPDATE schedules SET next_run_at_ms = 1 WHERE id = $1`, clusterSchedule); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `SELECT pg_notify($1, current_schema())`, store.SchedulerChannel); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, ctx, func() bool { return jobs() >= before+round })
		// Leave the other node time to make a duplicate if it would.
		time.Sleep(2 * time.Second)
		if got := jobs(); got != before+round {
			t.Fatalf("round %d: %d scheduled jobs, want %d", round, got-before, round)
		}
		waitUntil(t, ctx, func() bool {
			var state string
			err := db.QueryRowContext(ctx, `SELECT state FROM river_job WHERE kind = $1 AND metadata->>'schedule' = $2
				ORDER BY id DESC LIMIT 1`, loginThrottlePruneArgs{}.Kind(), clusterSchedule).Scan(&state)
			return err == nil && state == "completed"
		})
	}
}

// runClusterChild is one node of TestPostgresMultiProcessCluster. It reports
// on stdout and stops when stdin closes.
func runClusterChild(t *testing.T, node, dsn string) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, false)
	config.Database, config.NodeID = store.PostgreSQL(dsn), node
	child := openTestApp(t, config)
	events, stop := child.SubscribeEphemeral()
	defer stop()
	if err := child.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := child.Stop(shutdown); err != nil {
			t.Error(err)
		}
	}()
	waitUntil(t, ctx, func() bool { return child.Ready(ctx) == nil })
	fmt.Println("CLUSTER ready " + node)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(done)
	}()
	for {
		select {
		case event := <-events:
			fmt.Println("CLUSTER ephemeral " + node + " " + event.Type)
		case <-done:
			return
		}
	}
}
