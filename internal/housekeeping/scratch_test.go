package housekeeping

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScratchCleanupRemovesOnlyStaleImportScratch(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	stale := filepath.Join(dir, ".logical-import-old")
	fresh := filepath.Join(dir, ".logical-import-new")
	other := filepath.Join(dir, "bonnyread.db")
	for _, path := range []string{stale, fresh} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-48 * time.Hour)
	for _, path := range []string{stale, other} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ScratchCleanup(context.Background(), dir, nil, "backup", now)
	if err != nil || result.Deleted != 1 {
		t.Fatalf("result %+v, %v", result, err)
	}
	for path, want := range map[string]bool{stale: false, fresh: true, other: true} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", filepath.Base(path), err == nil, want)
		}
	}
}
