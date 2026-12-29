package health

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func codes(issues []Issue) []string {
	out := make([]string, len(issues))
	for i, issue := range issues {
		out[i] = issue.Code + "@" + issue.Subject
	}
	return out
}

func run(t *testing.T, check Check) []Issue {
	t.Helper()
	issues, err := check.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func skipIfRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
}

func TestStateCheck(t *testing.T) {
	dir := t.TempDir()
	if got := codes(run(t, StateCheck{Dir: dir, MinFreeBytes: 1})); !slices.Equal(got, []string{CodeWriterLockLost + "@state"}) {
		t.Fatalf("unlocked state directory: %v", got)
	}
	lock, err := storage.LockStateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if got := run(t, StateCheck{Dir: dir, MinFreeBytes: 1}); len(got) != 0 {
		t.Fatalf("healthy state directory: %v", codes(got))
	}
	if got := codes(run(t, StateCheck{Dir: dir, MinFreeBytes: math.MaxUint64})); !slices.Equal(got, []string{CodeTempSpace + "@state"}) {
		t.Fatalf("low space: %v", got)
	}
	// A replaced lock file (unlinked while held) means a second writer could lock it.
	if err := os.Remove(filepath.Join(dir, ".writer.lock")); err != nil {
		t.Fatal(err)
	}
	if got := codes(run(t, StateCheck{Dir: dir, MinFreeBytes: 1})); !slices.Equal(got, []string{CodeWriterLockLost + "@state"}) {
		t.Fatalf("replaced lock: %v", got)
	}

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	held := t.TempDir()
	heldLock, err := storage.LockStateDir(held)
	if err != nil {
		t.Fatal(err)
	}
	defer heldLock.Close()
	if got := codes(run(t, StateCheck{Dir: held, MinFreeBytes: 1, DB: db})); !slices.Equal(got, []string{CodeSQLiteUnavailable + "@sqlite"}) {
		t.Fatalf("closed database: %v", got)
	}

	skipIfRoot(t)
	if err := os.Chmod(held, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(held, 0o700)
	if got := codes(run(t, StateCheck{Dir: held, MinFreeBytes: 1})); !slices.Contains(got, CodeStateUnwritable+"@state") {
		t.Fatalf("read-only state directory: %v", got)
	}
}

func TestRootsCheck(t *testing.T) {
	base := t.TempDir()
	download := filepath.Join(base, "download")
	library := filepath.Join(base, "library")
	adoption := filepath.Join(base, "adoption")
	for _, dir := range []string{download, library, adoption} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := []Root{
		{Name: "download", Path: download, Writable: true},
		{Name: "library", Path: library, Writable: true},
		{Name: "adoption:" + adoption, Path: adoption},
	}
	if got := run(t, RootsCheck{Roots: roots, MinFreeBytes: 1}); len(got) != 0 {
		t.Fatalf("healthy roots: %v", codes(got))
	}
	got := run(t, RootsCheck{Roots: roots, MinFreeBytes: math.MaxUint64})
	if !slices.Equal(codes(got), []string{CodeRootSpace + "@download", CodeRootSpace + "@library"}) {
		t.Fatalf("low space applies to writable roots only: %v", codes(got))
	}
	if got[0].Args["minimumBytes"] != uint64(math.MaxUint64) || got[0].Args["path"] != download {
		t.Fatalf("args %v", got[0].Args)
	}

	missing := []Root{{Name: "library", Path: filepath.Join(base, "gone"), Writable: true}, {Name: "download", Path: file, Writable: true}}
	got = run(t, RootsCheck{Roots: missing, MinFreeBytes: 1})
	if !slices.Equal(codes(got), []string{CodeRootMissing + "@library", CodeRootMissing + "@download"}) ||
		got[0].Args["reason"] != "not_found" || got[1].Args["reason"] != "not_directory" {
		t.Fatalf("missing roots: %v %v", codes(got), got)
	}

	skipIfRoot(t)
	for _, dir := range []string{library, adoption} {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)
	}
	got = run(t, RootsCheck{Roots: roots, MinFreeBytes: 1})
	if !slices.Equal(codes(got), []string{CodeRootAccess + "@library"}) || got[0].Args["access"] != "read_write" {
		t.Fatalf("read-only writable root (adoption root may be read-only): %v", got)
	}
	if err := os.Chmod(adoption, 0o000); err != nil {
		t.Fatal(err)
	}
	got = run(t, RootsCheck{Roots: roots[2:], MinFreeBytes: 1})
	if !slices.Equal(codes(got), []string{CodeRootAccess + "@adoption:" + adoption}) || got[0].Args["access"] != "read_only" {
		t.Fatalf("unreadable adoption root: %v", got)
	}
}

// fakeNZBFast answers the version and settings requests the real client sends.
func fakeNZBFast(t *testing.T, status int, version string) *nzbfast.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "fake-key" && r.Header.Get("X-Api-Key") != "fake-key" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("mode") {
		case "version":
			_ = json.NewEncoder(w).Encode(map[string]string{"nzbfast": version})
		case "get_config":
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]any{"nzbfast": map[string]any{"auto_rename": true}}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	client, err := nzbfast.New(server.URL, "fake-key")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestDownloadClientCheck(t *testing.T) {
	check := func(client *nzbfast.Client) DownloadClientCheck {
		return DownloadClientCheck{Name: "nzbfast", Probe: client.CheckVersion,
			Settings: func(ctx context.Context) error { return client.Verify(ctx, t.TempDir()) }}
	}
	if got := codes(run(t, check(fakeNZBFast(t, http.StatusServiceUnavailable, "")))); !slices.Equal(got, []string{CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("unavailable: %v", got)
	}
	if got := codes(run(t, check(fakeNZBFast(t, http.StatusOK, "0.0.1")))); !slices.Equal(got, []string{CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("unqualified version: %v", got)
	}
	got := run(t, check(fakeNZBFast(t, http.StatusOK, nzbfast.Version)))
	if !slices.Equal(codes(got), []string{CodeClientSettings + "@nzbfast"}) {
		t.Fatalf("settings drift: %v", codes(got))
	}
	if len(got[0].Args) != 1 || got[0].Args["client"] != "nzbfast" {
		t.Fatalf("args must not carry error text: %v", got[0].Args)
	}
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	client, err := nzbfast.New(stopped.URL, "fake-key")
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(run(t, check(client))); !slices.Equal(got, []string{CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("refused connection: %v", got)
	}
	slow := DownloadClientCheck{Name: "nzbfast", Probe: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > downloadClientBudget {
			t.Errorf("probe has no bounded deadline")
		}
		return context.DeadlineExceeded
	}}
	if got := codes(run(t, slow)); !slices.Equal(got, []string{CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("slow client: %v", got)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := slow.Run(cancelled); err == nil {
		t.Fatal("cancelled run recorded an issue instead of returning the cancellation")
	}
	ok := DownloadClientCheck{Name: "nzbfast", Probe: func(context.Context) error { return nil }, Settings: func(context.Context) error { return nil }}
	if got := run(t, ok); len(got) != 0 {
		t.Fatalf("healthy client: %v", codes(got))
	}
}

func TestJobsCheck(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	workers := river.NewWorkers()
	river.AddWorker(workers, river.WorkFunc(func(context.Context, *river.Job[RunArgs]) error { return nil }))
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	check := JobsCheck{DB: db.State.DB, Now: func() time.Time { return now }}
	if got := run(t, check); len(got) != 0 {
		t.Fatalf("empty queue: %v", codes(got))
	}
	for i := range defaultBacklogThreshold + 4 {
		if _, err := db.Queue.Insert(ctx, RunArgs{CheckID: string(rune('a' + i))}, &river.InsertOpts{ScheduledAt: now.Add(-time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.State.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	format := func(at time.Time) string { return at.UTC().Format(riverTime) }
	// Jobs inserted with a past ScheduledAt stay scheduled until River's
	// scheduler promotes them; the queue is not running here.
	exec(`UPDATE river_job SET state = 'available'`)
	// Column defaults write "YYYY-MM-DD HH:MM:SS"; both layouts must compare.
	exec(`UPDATE river_job SET state = 'running', attempt = 1, attempted_at = ? WHERE id = 1`, now.Add(-2*time.Minute).Format("2006-01-02 15:04:05"))
	exec(`UPDATE river_job SET state = 'running', attempt = 1, attempted_at = ? WHERE id = 2`, format(now.Add(-10*time.Second)))
	exec(`UPDATE river_job SET state = 'discarded', attempt = 1, finalized_at = ? WHERE id = 3`, format(now.Add(-time.Hour)))
	exec(`UPDATE river_job SET state = 'discarded', attempt = 1, finalized_at = ? WHERE id = 4`, format(now.Add(-48*time.Hour)))
	got := run(t, check)
	if !slices.Equal(codes(got), []string{CodeJobBacklog + "@queue", CodeJobAbandoned + "@queue", CodeJobFailed + "@queue"}) {
		t.Fatalf("issues %v", codes(got))
	}
	if got[0].Args["available"] != defaultBacklogThreshold || got[1].Args["jobs"] != 1 || got[2].Args["discarded"] != 1 {
		t.Fatalf("args %v %v %v", got[0].Args, got[1].Args, got[2].Args)
	}
	if seconds := got[1].Args["oldestRunningSeconds"].(int64); seconds < 119 || seconds > 121 {
		t.Fatalf("oldest running %d s", seconds)
	}

	// A single available job older than five minutes is also a backlog.
	exec(`UPDATE river_job SET state = 'completed', finalized_at = ? WHERE state = 'available' AND id > 6`, format(now))
	exec(`UPDATE river_job SET scheduled_at = ? WHERE id = 5`, format(now.Add(-6*time.Minute)))
	got = run(t, check)
	if len(got) == 0 || got[0].Code != CodeJobBacklog || got[0].Args["oldestAvailableSeconds"].(int64) < 359 {
		t.Fatalf("old backlog: %v", got)
	}
}

func TestBackupCheck(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	check := BackupCheck{Dir: dir, MaxAge: 8 * 24 * time.Hour, Now: func() time.Time { return now }}
	got := run(t, check)
	if !slices.Equal(codes(got), []string{CodeBackupStale + "@backup"}) || got[0].Args["found"] != false {
		t.Fatalf("no backups: %v", got)
	}
	write := func(name string, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("bonnyread-0.2.0-20261201T000000Z.tar.zst", 10*24*time.Hour)
	write("pre-20261214082653-20261214T000000Z.db", time.Hour) // pre-migration snapshots do not count
	got = run(t, check)
	if !slices.Equal(codes(got), []string{CodeBackupStale + "@backup"}) || got[0].Args["ageSeconds"] != int64(10*24*3600) {
		t.Fatalf("stale backup: %v", got)
	}
	write("bonnyread-0.2.0-20261213T000000Z.tar.zst", 24*time.Hour)
	if got := run(t, check); len(got) != 0 {
		t.Fatalf("fresh backup: %v", codes(got))
	}
	if got := codes(run(t, BackupCheck{Dir: filepath.Join(dir, "missing"), MaxAge: time.Hour})); !slices.Equal(got, []string{CodeBackupStale + "@backup"}) {
		t.Fatalf("missing directory: %v", got)
	}
	skipIfRoot(t)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if got := codes(run(t, check)); !slices.Equal(got, []string{CodeBackupUnavailable + "@backup"}) {
		t.Fatalf("unreadable directory: %v", got)
	}
}

func TestRootsCheckListsCatalogRootsAtRunTime(t *testing.T) {
	base := t.TempDir()
	static := Root{Name: "download", Path: base, Writable: true}
	listed := []Root{{Name: "root_folder:gone", Path: filepath.Join(base, "gone"), Writable: true}}
	check := RootsCheck{Roots: []Root{static}, MinFreeBytes: 1, List: func(context.Context) ([]Root, error) { return listed, nil }}
	if got := run(t, check); !slices.Equal(codes(got), []string{CodeRootMissing + "@root_folder:gone"}) {
		t.Fatalf("listed roots: %v", codes(got))
	}
	listed = nil
	if got := run(t, check); len(got) != 0 {
		t.Fatalf("a root removed from the catalog still reports: %v", codes(got))
	}
	failing := RootsCheck{List: func(context.Context) ([]Root, error) { return nil, errors.New("catalog down") }}
	if _, err := failing.Run(t.Context()); err == nil {
		t.Fatal("a catalog error must fail the run")
	}
}
