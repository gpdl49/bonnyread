package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/nzbfast"
)

func TestStateDirCheckMissingLock(t *testing.T) {
	dir := t.TempDir()
	issues, err := stateDirCheck{deps: Deps{StateDir: dir}}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 || issues[0].Code != "platform.writer_unlocked" {
		t.Fatalf("issues = %+v", issues)
	}
}

func TestDownloadClientUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, err := nzbfast.New(server.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	issues, err := downloadClientCheck{deps: Deps{Downloader: client}}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Code != "platform.download_client_unreachable" {
		t.Fatalf("issues = %+v", issues)
	}
}

func TestBackupAgeStale(t *testing.T) {
	state := t.TempDir()
	backupDir := filepath.Join(state, "backups")
	if err := os.MkdirAll(backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(backupDir, "bonnyread-0.2.0-20260101T000000Z.tar.zst")
	if err := os.WriteFile(stale, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	issues, err := backupAgeCheck{deps: Deps{StateDir: state, BackupsDir: backupDir, BackupExists: true}}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Code != "platform.backup_stale" {
		t.Fatalf("issues = %+v", issues)
	}
}

func TestLibraryRootMissing(t *testing.T) {
	issues, err := libraryRootsCheck{deps: Deps{
		DownloadDir: filepath.Join(t.TempDir(), "missing-download"),
	}}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 {
		t.Fatal("expected missing root issue")
	}
	if issues[0].Code != "platform.root_unavailable" {
		t.Fatalf("issues = %+v", issues)
	}
}