package app

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	clusterChildNode = "BONNYREAD_CLUSTER_TEST_NODE"
	clusterChildDSN  = "BONNYREAD_CLUSTER_TEST_DSN"
	clusterSchedule  = "system:login_throttle.prune"
	clusterLease     = "conformance:cluster"
	clusterRateKey   = "conformance:cluster"
	clusterTitle     = 9001
	clusterRoot      = "conformance-root"
	// The cluster rate key: 5 requests an hour, at least 300 ms apart.
	clusterRateLimit    = 5
	clusterRateInterval = 300 * time.Millisecond
)

// TestPostgresMultiProcessCluster runs two worker nodes as separate OS
// processes against one PostgreSQL schema (E1.4). Each process registers
// itself, becomes ready only after its LISTEN session subscribes, receives
// an ephemeral change another process publishes, and the pair enqueues a
// due schedule exactly once per run (PLT-025, PLT-047, PLT-071, ARC-031).
// The processes also compete for one lease, which only one holds at a time
// with a fencing token that grows on handover (PLT-055–058), and share one
// global rate key, whose spacing, quota and cooldown hold across them
// (PLT-126–131). Library job keys hold across them too: one title key admits
// one attempt, a released key passes to the other process, and a root's I/O
// limit counts slots taken on both (PLT-033, IMP-093, IMP-094).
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
	send := func(i int, command string) {
		t.Helper()
		if _, err := io.WriteString(stdins[i], command+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	next := func(prefix string) string {
		t.Helper()
		for {
			select {
			case line := <-lines:
				if strings.HasPrefix(line, prefix) {
					return line
				}
			case <-ctx.Done():
				t.Fatalf("still waiting for %q", prefix)
			}
		}
	}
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
	if err := observer.store.PublishEphemeral(ctx, "activity", store.DownloadProgressKind, map[string]any{
		"type": store.DownloadProgressKind, "resource": "download", "id": "cluster", "progress": 0.25,
	}); err != nil {
		t.Fatal(err)
	}
	expect("ephemeral cluster-a "+store.DownloadProgressKind, "ephemeral cluster-b "+store.DownloadProgressKind)

	// Each time the schedule falls due, the two schedulers enqueue it once.
	jobs := func() int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND metadata->>'schedule' = $2`,
			identity.LoginThrottleScheduleKind().Name, clusterSchedule).Scan(&n); err != nil {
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
				ORDER BY id DESC LIMIT 1`, identity.LoginThrottleScheduleKind().Name, clusterSchedule).Scan(&state)
			return err == nil && state == "completed"
		})
	}

	// Both processes try to take the same lease at once: one holds it.
	send(0, "lease")
	send(1, "lease")
	results := map[string][]string{}
	for range nodes {
		fields := strings.Fields(next("lease "))
		results[fields[2]] = append(results[fields[2]], fields[1])
	}
	if len(results["held"]) != 1 || len(results["busy"]) != 1 {
		t.Fatalf("lease outcomes = %v", results)
	}
	holder := slices.Index(nodes, results["held"][0])
	other := 1 - holder
	holderName, otherName := nodes[holder], nodes[other]
	firstToken := leaseToken(t, db, ctx)
	// The holder releases; the other process takes over with a newer token,
	// and the former holder can no longer renew.
	send(holder, "release")
	expect("released " + holderName)
	send(other, "lease")
	if line := next("lease " + otherName); !strings.HasSuffix(line, " held") {
		t.Fatalf("takeover = %q", line)
	}
	if token := leaseToken(t, db, ctx); token <= firstToken {
		t.Fatalf("takeover token %d is not above %d", token, firstToken)
	}
	send(holder, "renew")
	expect("renew " + holderName + " false")
	send(other, "renew")
	expect("renew " + otherName + " true")

	// Both processes draw four requests each from a key that allows five:
	// five are granted in total, at least the interval apart.
	send(0, "rate 4")
	send(1, "rate 4")
	var slots []int64
	granted := 0
	for range nodes {
		fields := strings.Fields(next("rate "))
		n, _ := strconv.Atoi(fields[2])
		granted += n
		for _, slot := range fields[3:] {
			ms, _ := strconv.ParseInt(slot, 10, 64)
			slots = append(slots, ms)
		}
	}
	if granted != clusterRateLimit || len(slots) != clusterRateLimit {
		t.Fatalf("granted %d requests with slots %v, want %d", granted, slots, clusterRateLimit)
	}
	slices.Sort(slots)
	for i := 1; i < len(slots); i++ {
		if gap := time.Duration(slots[i]-slots[i-1]) * time.Millisecond; gap < clusterRateInterval {
			t.Fatalf("slots %v are %v apart, want at least %v", slots, gap, clusterRateInterval)
		}
	}
	// A cooldown set by one process is honoured by the other.
	send(0, "cool")
	expect("cool " + nodes[0])
	send(1, "rate 1")
	if line := next("rate " + nodes[1]); line != "rate "+nodes[1]+" cooldown" {
		t.Fatalf("after cooldown = %q", line)
	}

	// Both processes try to take one title key at once: one holds it, and
	// it passes to the other only after the holder releases it.
	send(0, "title 1")
	send(1, "title 1")
	titles := map[string][]string{}
	for range nodes {
		fields := strings.Fields(next("title "))
		titles[fields[2]] = append(titles[fields[2]], fields[1])
	}
	if len(titles["held"]) != 1 || len(titles["busy"]) != 1 {
		t.Fatalf("title key outcomes = %v", titles)
	}
	titleHolder := slices.Index(nodes, titles["held"][0])
	send(1-titleHolder, "title 1")
	expect("title " + nodes[1-titleHolder] + " busy")
	send(titleHolder, "untitle")
	expect("untitled " + nodes[titleHolder])
	send(1-titleHolder, "title 1")
	expect("title " + nodes[1-titleHolder] + " held")

	// Three attempts on two processes share one root with a limit of two.
	send(0, "root 1")
	expect("root " + nodes[0] + " 1 held")
	send(1, "root 1")
	expect("root " + nodes[1] + " 1 held")
	send(0, "root 2")
	expect("root " + nodes[0] + " 2 busy")
}

func leaseToken(t *testing.T, db *sql.DB, ctx context.Context) int64 {
	t.Helper()
	var token int64
	if err := db.QueryRowContext(ctx, `SELECT token FROM leases WHERE id = $1`, clusterLease).Scan(&token); err != nil {
		t.Fatal(err)
	}
	return token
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
	commands := make(chan string)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			commands <- scanner.Text()
		}
		close(commands)
	}()
	leases := &lease.Manager{DB: child.store.State.DB, Node: node, TTL: time.Minute}
	var held lease.Lease
	titles := map[string]jobkey.Slot{}
	limiter := child.managed.RateLimiter()
	if err := limiter.Register(ctx, ratelimit.KeyConfig{Key: clusterRateKey, Scope: ratelimit.Global, Interval: clusterRateInterval,
		Quotas: []ratelimit.Quota{{Name: "hour", Limit: clusterRateLimit, Window: time.Hour}},
		Lanes:  []ratelimit.Lane{{Name: ratelimit.LaneInteractive, Reserve: 0.25}, {Name: "background"}}}); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-events:
			fmt.Println("CLUSTER ephemeral " + node + " " + event.Type)
		case command, ok := <-commands:
			if !ok {
				return
			}
			fmt.Println("CLUSTER " + clusterCommand(t, ctx, node, command, leases, &held, limiter, child, titles))
		}
	}
}

// clusterCommand runs one parent command in a child and returns its report.
func clusterCommand(t *testing.T, ctx context.Context, node, command string, leases *lease.Manager, held *lease.Lease,
	limiter *ratelimit.Limiter, child *App, titles map[string]jobkey.Slot) string {
	fields := strings.Fields(command)
	switch fields[0] {
	case "title", "root":
		// fields[1] numbers this process's job attempt.
		attempt, _ := strconv.Atoi(fields[1])
		key, limit := jobkey.Title(clusterTitle), 1
		if fields[0] == "root" {
			key, limit = jobkey.Root(clusterRoot), libraryroots.RootIOLimit
		}
		slot, ok, err := jobkey.TryAcquire(ctx, child.store.State.DB, key, limit, jobkey.Holder(node, int64(attempt), 1))
		if err != nil {
			t.Fatal(err)
		}
		state := "busy"
		if ok {
			state, titles[fields[0]] = "held", slot
		}
		if fields[0] == "root" {
			return "root " + node + " " + fields[1] + " " + state
		}
		return "title " + node + " " + state
	case "untitle":
		jobkey.Release(ctx, child.store.State.DB, titles["title"])
		return "untitled " + node
	case "lease":
		got, ok, err := leases.Acquire(ctx, clusterLease)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return "lease " + node + " busy"
		}
		*held = got
		return "lease " + node + " held"
	case "release":
		if err := leases.Release(ctx, *held); err != nil {
			t.Fatal(err)
		}
		return "released " + node
	case "renew":
		ok, err := leases.Renew(ctx, *held)
		if err != nil {
			t.Fatal(err)
		}
		return "renew " + node + " " + strconv.FormatBool(ok)
	case "rate":
		n, _ := strconv.Atoi(fields[1])
		var slots []string
		for range n {
			wait, cancel := context.WithTimeout(ctx, 30*time.Second)
			reservation, err := limiter.Acquire(wait, clusterRateKey, ratelimit.LaneInteractive)
			cancel()
			var budget *ratelimit.ErrBudget
			var cooling *ratelimit.ErrCooldown
			switch {
			case errors.As(err, &cooling):
				return "rate " + node + " cooldown"
			case errors.As(err, &budget):
				continue
			case err != nil:
				t.Fatal(err)
			}
			slots = append(slots, strconv.FormatInt(reservation.Slot.UnixMilli(), 10))
		}
		return strings.TrimSpace(fmt.Sprintf("rate %s %d %s", node, len(slots), strings.Join(slots, " ")))
	case "cool":
		if err := limiter.Cooldown(ctx, clusterRateKey, time.Hour, "conformance"); err != nil {
			t.Fatal(err)
		}
		return "cool " + node
	}
	t.Fatalf("unknown command %q", command)
	return ""
}
