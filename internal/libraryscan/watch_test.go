package libraryscan

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestContainer(t *testing.T) {
	for rel, want := range map[string]string{
		"A (2020)/A (2020).mkv": "A (2020)", "A (2020)/Subs/x.srt": "A (2020)", "loose.mkv": ".", "A (2020)": "A (2020)",
	} {
		if got := Container(rel); got != want {
			t.Errorf("Container(%q) = %q, want %q", rel, got, want)
		}
	}
}

type schedules struct {
	mu    sync.Mutex
	calls [][]string
	ch    chan struct{}
}

func newSchedules() *schedules { return &schedules{ch: make(chan struct{}, 64)} }

func (s *schedules) add(_ context.Context, folders []string) {
	s.mu.Lock()
	s.calls = append(s.calls, folders)
	s.mu.Unlock()
	s.ch <- struct{}{}
}

func (s *schedules) wait(t *testing.T, timeout time.Duration) []string {
	t.Helper()
	select {
	case <-s.ch:
	case <-time.After(timeout):
		t.Fatal("no scan was scheduled")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

func (s *schedules) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func runWatcher(t *testing.T, w *Watcher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	// fsnotify registers watches before Run's loop starts; give it a moment.
	time.Sleep(100 * time.Millisecond)
}

func TestWatcherDebouncesBurstIntoOneTargetedScan(t *testing.T) {
	dir := tree(t, map[string]string{"A (2020)/A (2020).mkv": "a", "B (2021)/B (2021).mkv": "b"})
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	calls := newSchedules()
	runWatcher(t, &Watcher{Root: root, Debounce: 300 * time.Millisecond, MaxDelay: 5 * time.Second, Schedule: calls.add})

	for i := range 5 {
		name := filepath.Join(root, "A (2020)", "part"+string(rune('0'+i))+".srt")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := os.Remove(filepath.Join(root, "B (2021)/B (2021).mkv")); err != nil {
		t.Fatal(err)
	}
	got := calls.wait(t, 5*time.Second)
	if !slices.Equal(got, []string{"A (2020)", "B (2021)"}) {
		t.Fatalf("scheduled %q", got)
	}
	time.Sleep(600 * time.Millisecond)
	if calls.count() != 1 {
		t.Fatalf("burst scheduled %d scans, want 1", calls.count())
	}

	// A folder created after start is watched too.
	if err := os.MkdirAll(filepath.Join(root, "C (2022)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := calls.wait(t, 5*time.Second); !slices.Equal(got, []string{"C (2022)"}) {
		t.Fatalf("new folder scheduled %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(root, "C (2022)/C (2022).mkv"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := calls.wait(t, 5*time.Second); !slices.Equal(got, []string{"C (2022)"}) {
		t.Fatalf("file in new folder scheduled %q", got)
	}
}

func TestWatcherMaxDelayAndSuppression(t *testing.T) {
	dir := tree(t, map[string]string{"A (2020)/A (2020).mkv": "a"})
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	suppressor := &Suppressor{For: time.Minute, Now: func() time.Time { return clock }}
	suppressor.Touch("r", "Imported (2024)")
	if !suppressor.Suppressed("r", "Imported (2024)/Imported (2024).mkv") || suppressor.Suppressed("r", "A (2020)/x") || suppressor.Suppressed("other", "Imported (2024)") {
		t.Fatal("suppression scope")
	}
	calls := newSchedules()
	runWatcher(t, &Watcher{Root: root, Debounce: 400 * time.Millisecond, MaxDelay: 900 * time.Millisecond, Schedule: calls.add,
		Suppressed: func(rel string) bool { return suppressor.Suppressed("r", rel) }})

	// Events the executor caused are ignored.
	if err := os.MkdirAll(filepath.Join(root, "Imported (2024)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Imported (2024)/Imported (2024).mkv"), []byte("i"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A steady stream still flushes after MaxDelay.
	start := time.Now()
	stop := time.After(2 * time.Second)
	flushed := make(chan []string, 1)
	go func() { flushed <- calls.wait(t, 3*time.Second) }()
	for i := 0; ; i++ {
		select {
		case got := <-flushed:
			if elapsed := time.Since(start); elapsed > 1800*time.Millisecond {
				t.Fatalf("max delay exceeded: %s", elapsed)
			}
			if !slices.Equal(got, []string{"A (2020)"}) {
				t.Fatalf("scheduled %q", got)
			}
			return
		case <-stop:
			t.Fatal("steady stream never flushed")
		case <-time.After(100 * time.Millisecond):
			if err := os.WriteFile(filepath.Join(root, "A (2020)/touch.txt"), []byte{byte(i)}, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// leaseDB opens two handles on one SQLite file, as two nodes would share
// one database, with the leases table from the library_scan migration.
func leaseDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "lease.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()
	if _, err := a.Exec("CREATE TABLE `leases` (`id` text NOT NULL, `holder_node` text NOT NULL DEFAULT (''), `token` integer NOT NULL DEFAULT (0), `acquired_at_ms` integer NOT NULL DEFAULT (0), `renewed_at_ms` integer NOT NULL DEFAULT (0), `expires_at_ms` integer NOT NULL DEFAULT (0), `wanted_until_ms` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`))"); err != nil {
		t.Fatal(err)
	}
	return a, b
}

// Two supervisors on one database: only one watches a root, and when it
// releases the lease the other takes over and re-arms the watch.
func TestSupervisorLeaseHandover(t *testing.T) {
	dbA, dbB := leaseDB(t)
	dir := tree(t, map[string]string{"A (2020)/A (2020).mkv": "a"})
	rootPath, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const ttl = 3 * time.Second
	type acquired struct {
		node  string
		token int64
	}
	acquisitions := make(chan acquired, 8)
	scheduled := make(chan acquired, 8)
	supervisor := func(db *sql.DB, node string) *Supervisor {
		return &Supervisor{
			Leases: &Leases{DB: db, Node: node, TTL: ttl}, Follow: 50 * time.Millisecond,
			Debounce: 100 * time.Millisecond,
			Acquired: func(ctx context.Context, _ WatchRoot, lease Lease) {
				select {
				case acquisitions <- acquired{node, lease.Token}:
				case <-ctx.Done():
				}
			},
			Schedule: func(ctx context.Context, _ WatchRoot, lease Lease, _ []string) {
				select {
				case scheduled <- acquired{node, lease.Token}:
				case <-ctx.Done():
				}
			},
		}
	}
	expectAcquisition := func(want acquired) {
		t.Helper()
		select {
		case got := <-acquisitions:
			if got != want {
				t.Fatalf("acquired %+v, want %+v", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for acquisition %+v: %v", want, ctx.Err())
		}
	}
	expectSchedule := func(want acquired) {
		t.Helper()
		// Acquired runs before fsnotify registers its watches. Retry the
		// change until the watcher reports it, within the test deadline.
		retry := time.NewTicker(250 * time.Millisecond)
		defer retry.Stop()
		path := filepath.Join(rootPath, "A (2020)/A (2020).en.srt")
		for {
			if err := os.WriteFile(path, []byte("s"), 0o644); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-scheduled:
				if got != want {
					t.Fatalf("event handled by %+v, want %+v", got, want)
				}
				return
			case other := <-acquisitions:
				t.Fatalf("unexpected acquisition while waiting for an event: %+v", other)
			case <-retry.C:
			case <-ctx.Done():
				t.Fatalf("waiting for event from %+v: %v", want, ctx.Err())
			}
		}
	}

	roots := []WatchRoot{{ID: "r1", Path: rootPath}}
	a, b := supervisor(dbA, "a"), supervisor(dbB, "b")
	first, next := acquired{"a", 1}, acquired{"b", 2}
	a.Sync(ctx, roots)
	defer a.Stop()
	expectAcquisition(first)
	b.Sync(ctx, roots)
	defer b.Stop()

	// Keep the same owner and token across several renewals, past the
	// original expiry on the database clock.
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	var last int64
	for renewals := 0; renewals < 4; {
		var holder acquired
		var renewed int64
		err := dbA.QueryRowContext(ctx, "SELECT holder_node, token, renewed_at_ms FROM leases WHERE id = ?", LeaseName("r1")).
			Scan(&holder.node, &holder.token, &renewed)
		if err != nil {
			t.Fatal(err)
		}
		if holder != first {
			t.Fatalf("holder changed during renewal: %+v, want %+v", holder, first)
		}
		if renewed != last {
			if last != 0 {
				renewals++
			}
			last = renewed
		}
		select {
		case other := <-acquisitions:
			t.Fatalf("second holder while held: %+v", other)
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("waiting for renewal: %v", ctx.Err())
		}
	}
	expectSchedule(first)

	a.Stop()
	expectAcquisition(next)
	// A retry may have queued an extra callback before the old watcher stopped.
	for len(scheduled) > 0 {
		if got := <-scheduled; got != first {
			t.Fatalf("unexpected event before the handover change: %+v", got)
		}
	}
	expectSchedule(next)
}

// A holder that cannot renew stops its work within 2/3 of the TTL even if
// it never learns that another node took over (PLT-057).
func TestLeaseHolderStopsWithoutRenewal(t *testing.T) {
	dbA, _ := leaseDB(t)
	leases := &Leases{DB: dbA, Node: "a", TTL: 300 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan time.Duration, 1)
	go leases.Hold(ctx, "watch:r1", time.Hour, func(work context.Context, lease Lease) {
		// Simulate a database outage for renewals.
		if _, err := dbA.Exec("UPDATE leases SET holder_node = 'gone'"); err != nil {
			t.Error(err)
		}
		start := time.Now()
		<-work.Done()
		stopped <- time.Since(start)
	})
	select {
	case elapsed := <-stopped:
		if elapsed > 300*time.Millisecond {
			t.Fatalf("work stopped after %s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("work never stopped")
	}
}

// An import's own writes (folder creation, the dot-named staging file, the
// published file and the staging cleanup) queue no scan, while an operator's
// later change in the same folder still does (IMP-082).
func TestWatcherIgnoresImportWrites(t *testing.T) {
	dir := tree(t, map[string]string{"A (2020)/A (2020).mkv": "a"})
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	suppressor := &Suppressor{For: time.Minute}
	const file = "Imported (2024)/Sub/Imported (2024).mkv"
	suppressor.TouchWrite("r", file)
	for rel, want := range map[string]bool{
		file: true, "Imported (2024)": true, "Imported (2024)/Sub": true,
		"Imported (2024)/other.srt": false, "Imported (2024)/Sub/other.srt": false, "A (2020)": false, ".": false,
	} {
		if got := suppressor.Suppressed("r", rel); got != want {
			t.Errorf("Suppressed(%q) = %t, want %t", rel, got, want)
		}
	}
	if suppressor.Suppressed("other", file) {
		t.Fatal("suppression leaked to another root")
	}

	calls := newSchedules()
	runWatcher(t, &Watcher{Root: root, Debounce: 200 * time.Millisecond, MaxDelay: time.Second, Schedule: calls.add,
		Suppressed: func(rel string) bool { return suppressor.Suppressed("r", rel) }})
	folder := filepath.Join(root, "Imported (2024)", "Sub")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // let the watcher add the new folders
	stage := filepath.Join(folder, ".bonnyread-import-x.part")
	if err := os.WriteFile(stage, []byte("i"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(stage, filepath.Join(root, filepath.FromSlash(file))); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if n := calls.count(); n != 0 {
		t.Fatalf("import writes scheduled %d scans", n)
	}
	if err := os.WriteFile(filepath.Join(folder, "Imported (2024).en.srt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := calls.wait(t, 5*time.Second); !slices.Equal(got, []string{"Imported (2024)"}) {
		t.Fatalf("operator change scheduled %q", got)
	}
}

// Suppressions expire after the window.
func TestSuppressorWindowExpires(t *testing.T) {
	clock := time.Unix(1000, 0)
	suppressor := &Suppressor{For: 30 * time.Second, Now: func() time.Time { return clock }}
	suppressor.TouchWrite("r", "M (2024)/M (2024).mkv")
	if !suppressor.Suppressed("r", "M (2024)") || !suppressor.Suppressed("r", "M (2024)/M (2024).mkv") {
		t.Fatal("not suppressed inside the window")
	}
	clock = clock.Add(31 * time.Second)
	if suppressor.Suppressed("r", "M (2024)") || suppressor.Suppressed("r", "M (2024)/M (2024).mkv") {
		t.Fatal("suppressed after the window")
	}
}
