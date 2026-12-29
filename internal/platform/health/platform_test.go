package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestSameFilesystem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystems are not compared on Windows")
	}
	dir := t.TempDir()
	if !SameFilesystem(dir, t.TempDir()) {
		t.Fatal("two temporary directories differ")
	}
	if SameFilesystem(dir, ".") || SameFilesystem(dir, filepath.Join(dir, "missing")) {
		t.Fatal("relative or missing path reported as the same filesystem")
	}
}

func TestColocationCheck(t *testing.T) {
	roots := []Root{
		{Name: "root_folder:near", Path: "/near", Writable: true},
		{Name: "root_folder:far", Path: "/far", Writable: true},
		{Name: "root_folder:adopted", Path: "/far"},
		{Name: "root_folder:gone", Path: "/gone", Writable: true},
	}
	check := ColocationCheck{
		List:     func(context.Context) ([]Root, error) { return roots, nil },
		Download: "/downloads",
		Same: func(_, right string) (bool, error) {
			if right == "/gone" {
				return false, os.ErrNotExist
			}
			return right == "/near", nil
		},
	}
	got := run(t, check)
	if !slices.Equal(codes(got), []string{CodeColocation + "@root_folder:far:download"}) {
		t.Fatalf("issues %v", codes(got))
	}
	if args := got[0].Args; args["root"] != "root_folder:far" || args["rootPath"] != "/far" || args["path"] != "/downloads" || args["kind"] != "download" {
		t.Fatalf("args %v", args)
	}
	check.Staging = "/staging"
	if got := codes(run(t, check)); !slices.Equal(got, []string{
		CodeColocation + "@root_folder:far:download", CodeColocation + "@root_folder:far:staging"}) {
		t.Fatalf("with staging: %v", got)
	}
	check.List = func(context.Context) ([]Root, error) { return nil, errors.New("catalog") }
	if _, err := check.Run(t.Context()); err == nil {
		t.Fatal("list error was dropped")
	}
}

func TestClockSkewCheck(t *testing.T) {
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name string
		db   time.Duration // database clock relative to the request's midpoint
		want int64
	}{
		{"within threshold", 2 * time.Second, 0},
		{"node behind", 3 * time.Second, -3000},
		{"node ahead", -3 * time.Second, 3000},
	} {
		// A 10-second round trip must not count as skew.
		times := []time.Time{start, start.Add(10 * time.Second)}
		check := ClockSkewCheck{
			Now: func() time.Time { value := times[0]; times = times[1:]; return value },
			DatabaseNow: func(context.Context) (time.Time, error) {
				return start.Add(5*time.Second + test.db), nil
			},
		}
		got := run(t, check)
		if test.want == 0 {
			if len(got) != 0 {
				t.Fatalf("%s: %v", test.name, codes(got))
			}
			continue
		}
		if len(got) != 1 || got[0].Code != CodeClockSkew || got[0].Args["skewMilliseconds"] != test.want {
			t.Fatalf("%s: %+v", test.name, got)
		}
	}
}

func TestListenerCheck(t *testing.T) {
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	now, subscribed := start, false
	check := ListenerCheck{Since: start, Now: func() time.Time { return now }, Subscribed: func() bool { return subscribed }}
	if got := run(t, check); len(got) != 0 {
		t.Fatalf("during startup: %v", codes(got))
	}
	now = start.Add(ListenerGrace)
	if got := run(t, check); len(got) != 1 || got[0].Code != CodeListenerDown || got[0].Severity != SeverityError {
		t.Fatalf("not subscribed: %+v", got)
	}
	subscribed = true
	if got := run(t, check); len(got) != 0 {
		t.Fatalf("subscribed: %v", codes(got))
	}
}

func TestExternalBackupAndIntegrityChecks(t *testing.T) {
	acknowledged := false
	backups := ExternalBackupCheck{Acknowledged: func(context.Context) (bool, error) { return acknowledged, nil }}
	if got := codes(run(t, backups)); !slices.Equal(got, []string{CodeNoExternalBackup + "@backup"}) {
		t.Fatalf("unacknowledged: %v", got)
	}
	acknowledged = true
	if got := run(t, backups); len(got) != 0 {
		t.Fatalf("acknowledged: %v", codes(got))
	}
	if got := run(t, IntegrityCheck{}); len(got) != 0 {
		t.Fatalf("intact: %v", codes(got))
	}
	if got := codes(run(t, IntegrityCheck{Failed: true})); !slices.Equal(got, []string{CodeSQLiteIntegrity + "@sqlite"}) {
		t.Fatalf("failed: %v", got)
	}
}

func openPostgresStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestPostgresClockAndListener(t *testing.T) {
	db := openPostgresStore(t)
	// The test server shares this machine's clock.
	if got := run(t, ClockSkewCheck{DB: db.State.DB}); len(got) != 0 {
		t.Fatalf("local server: %+v", got)
	}
	ahead := func() time.Time { return time.Now().Add(time.Minute) }
	if got := codes(run(t, ClockSkewCheck{DB: db.State.DB, Now: ahead})); !slices.Equal(got, []string{CodeClockSkew + "@clock"}) {
		t.Fatalf("skewed node: %v", got)
	}

	if db.ListenerSubscribed() {
		t.Fatal("subscribed before listening")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	woken, done := make(chan struct{}, 8), make(chan struct{})
	go func() {
		defer close(done)
		db.ListenWatchers(ctx, func(string) { woken <- struct{}{} })
	}()
	select {
	case <-woken:
	case <-time.After(10 * time.Second):
		t.Fatal("listener did not subscribe")
	}
	if !db.ListenerSubscribed() {
		t.Fatal("not subscribed after the first wake")
	}
	cancel()
	<-done
	if db.ListenerSubscribed() {
		t.Fatal("still subscribed after stopping")
	}
}

type scheduledBackupArgs struct {
	Action string `json:"action"`
}

func (scheduledBackupArgs) Kind() string { return "backup_archive" }

type scheduledBackupWorker struct {
	river.WorkerDefaults[scheduledBackupArgs]
}

func (scheduledBackupWorker) Work(context.Context, *river.Job[scheduledBackupArgs]) error { return nil }

func TestScheduledBackupCheck(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *store.Store{"sqlite": openStore, "postgres": openPostgresStore} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := open(t)
			workers := river.NewWorkers()
			river.AddWorker(workers, &scheduledBackupWorker{})
			if err := db.ConfigureQueue(workers); err != nil {
				t.Fatal(err)
			}
			check := ScheduledBackupCheck{DB: db.State.DB, Kind: "backup_archive"}
			insert := func(action string) int64 {
				result, err := db.Queue.Insert(ctx, scheduledBackupArgs{Action: action}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return result.Job.ID
			}
			// finish puts a job in state, with one recorded error when failed.
			finish := func(id int64, state string, failed bool) {
				set := "state = ?"
				switch state {
				case "completed", "discarded", "cancelled":
					set += ", finalized_at = CURRENT_TIMESTAMP"
				}
				if failed {
					if db.IsPostgres() {
						set += `, errors = ARRAY['{"error":"fixture"}'::jsonb]`
					} else {
						set += `, errors = jsonb('[{"error":"fixture"}]')`
					}
				}
				query := store.Bind(db.IsPostgres(), "UPDATE river_job SET "+set+" WHERE id = ?")
				if _, err := db.State.DB.ExecContext(ctx, query, state, id); err != nil {
					t.Fatal(err)
				}
			}
			want := func(step, state string) {
				got := run(t, check)
				if state == "" {
					if len(got) != 0 {
						t.Fatalf("%s: %+v", step, got)
					}
					return
				}
				if len(got) != 1 || got[0].Code != CodeBackupFailed || got[0].Args["state"] != state {
					t.Fatalf("%s: %+v", step, got)
				}
			}
			want("no jobs", "")
			first := insert("scheduled")
			want("not yet run", "")
			finish(first, "discarded", true)
			want("discarded", "discarded")
			finish(insert("manual"), "completed", false)
			want("a manual backup does not count", "discarded")
			second := insert("scheduled")
			want("a queued job has no outcome", "discarded")
			finish(second, "completed", false)
			want("completed", "")
			third := insert("scheduled")
			finish(third, "retryable", true)
			want("waiting to retry", "retryable")
			finish(third, "completed", true)
			want("retry succeeded", "")
		})
	}
}
