package backup

import (
	"path/filepath"
	"testing"
	"time"
)

func TestResolveManualDestination(t *testing.T) {
	when := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	got, err := ResolveManualDestination(dir, "0.2.0", when)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, ArchiveFilename("0.2.0", when))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	file := filepath.Join(t.TempDir(), "manual.tar.zst")
	got, err = ResolveManualDestination(file, "0.2.0", when)
	if err != nil || got != file {
		t.Fatalf("file destination: got %q err %v", got, err)
	}
	if _, err := ResolveManualDestination("/tmp/not-a-backup", "0.2.0", when); err == nil {
		t.Fatal("expected error for unknown extension")
	}
}

func TestIsLegacyRawDestination(t *testing.T) {
	if !IsLegacyRawDestination("/data/snap.sqlite3") {
		t.Fatal("sqlite3 should be legacy")
	}
	if !IsLegacyRawDestination("/data/backups/pre-migrate.db") {
		t.Fatal(".db should be legacy raw")
	}
	if IsLegacyRawDestination("/data/backups/archive.tar.zst") {
		t.Fatal("tar.zst is not legacy raw")
	}
}
