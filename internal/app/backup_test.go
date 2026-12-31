package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func backupApp(t *testing.T) (*App, Config) {
	t.Helper()
	return backupAppWithDatabase(t, store.DatabaseConfig{})
}

func backupAppWithDatabase(t *testing.T, database store.DatabaseConfig) (*App, Config) {
	t.Helper()
	root := t.TempDir()
	password := filepath.Join(root, "password")
	if err := os.WriteFile(password, []byte("local test owner password"), 0600); err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
		BackupDir: filepath.Join(root, "archives"), BackupUploadMaxBytes: 128, Database: database,
		OwnerName: "owner", OwnerPasswordFile: password,
		IndexerOrigin: "http://127.0.0.1:2", IndexerKey: "synthetic-indexer-key",
		NZBFastOrigin: "http://127.0.0.1:3", NZBFastKey: "synthetic-download-key",
	}
	for _, dir := range []string{config.DownloadDir, config.LibraryDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	core, err := Open(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	return core, config
}

func TestBackupImportOversizedUpload(t *testing.T) {
	ctx := context.Background()
	core, config := backupApp(t)
	defer core.Close()
	session, err := core.Login(ctx, config.OwnerName, "local test owner password")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(core, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	for _, length := range []int64{129, -1} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/backups/import", strings.NewReader(strings.Repeat("x", 129)))
		r.ContentLength = length
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Origin", "http://127.0.0.1:7979")
		r.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: session.Token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 413 || !strings.Contains(w.Body.String(), "configured import size limit") {
			t.Fatalf("content length %d: status %d, body %s", length, w.Code, w.Body.String())
		}
	}
	if paths, err := filepath.Glob(filepath.Join(config.StateDir, ".backup-upload-*")); err != nil || len(paths) != 0 {
		t.Fatalf("unexpected upload spool files %v (%v)", paths, err)
	}
}

func TestRiverBackupScheduleAndSanitisedImport(t *testing.T) {
	// Start, export and import run under -race beside other batches in CI; 30 s was too tight.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	core, config := backupApp(t)
	if err := core.Start(ctx); err != nil {
		core.Close()
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = core.Stop(context.Background())
			_ = core.Close()
		}
	}()
	principal := httpapi.WithPrincipal(ctx, access.Principal{UserID: "owner", Grants: []string{"*"}})
	def := backupservice.ScheduleDef(backup.DefaultInterval)
	spec, err := schedule.ParseSpec(def.SpecKind, def.Spec, def.TZ, "")
	if err != nil {
		t.Fatal(err)
	}
	if next, _ := spec.Next(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), def.Key, def.JitterPct); next != time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("expected Monday 00:00 UTC, got %s", next)
	}
	waitBackup(t, ctx, func() bool {
		entries, _ := core.ListBackups(principal)
		return countArchives(entries, backup.KindScheduled) == 1
	})
	id, err := core.backups.Enqueue(ctx, backupservice.Args{Action: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	assertBackupJob(t, principal, core, id, "succeeded")
	entries, err := core.ListBackups(principal)
	if err != nil || countArchives(entries, backup.KindScheduled) != 1 {
		t.Fatalf("restart tick created additional scheduled archives: %v (%v)", entries, err)
	}
	id, err = core.QueueBackup(principal, true, true)
	if err != nil {
		t.Fatal(err)
	}
	assertBackupJob(t, principal, core, id, "succeeded")
	entries, err = core.ListBackups(principal)
	if err != nil || countArchives(entries, backup.KindExport) != 1 {
		t.Fatalf("expected scheduled and logical archives: %v (%v)", entries, err)
	}
	var logical string
	for _, entry := range entries {
		if entry.Kind == backup.KindExport && entry.Sanitised {
			logical = entry.Name
		}
	}
	if logical == "" {
		t.Fatal("missing sanitised archive")
	}
	archivePath := filepath.Join(config.BackupDir, logical)
	payload, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	core.backups.SetUploadLimit(int64(len(payload)))
	session, err := core.Login(ctx, config.OwnerName, "local test owner password")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(core, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	for _, confirm := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/backups/import?confirmSanitised="+strconv.FormatBool(confirm), bytes.NewReader(payload))
		req.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: session.Token})
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Origin", "http://127.0.0.1:7979")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		var job struct{ ID string }
		if response.Code != 202 || json.Unmarshal(response.Body.Bytes(), &job) != nil {
			t.Fatalf("logical upload returned %d, %s", response.Code, response.Body.String())
		}
		id, err := strconv.ParseInt(job.ID, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		state := "cancelled"
		if confirm {
			state = "succeeded"
		}
		assertBackupJob(t, principal, core, id, state)
	}
	if err := core.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := core.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	if !backup.RestorePending(config.StateDir) {
		t.Fatal("logical import did not stage the catalog")
	}
	if err := os.WriteFile(config.OwnerPasswordFile, []byte("replacement local owner password"), 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := restored.Login(ctx, config.OwnerName, "replacement local owner password"); err != nil {
		t.Fatalf("Owner recovery after sanitised import: %v", err)
	}
}

func waitBackup(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}

func assertBackupJob(t *testing.T, ctx context.Context, core *App, id int64, want string) {
	t.Helper()
	waitBackup(t, ctx, func() bool {
		job, err := core.BackupJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		switch job.State {
		case "failed", "cancelled", "succeeded":
			if job.State != want {
				t.Fatalf("job %d = %s (%s), want %s", id, job.State, job.Detail, want)
			}
			return true
		}
		return false
	})
}

func countArchives(entries []backup.Entry, kind backup.Kind) int {
	var count int
	for _, entry := range entries {
		if entry.Kind == kind {
			count++
		}
	}
	return count
}
