package placement

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"

func TestReplayAfterInterruptedAndCompletedCopy(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	downloads := filepath.Join(base, "downloads")
	library := filepath.Join(base, "library")
	sourceDir := filepath.Join("bonnyread-movies", marker)
	targetDir := "Lantern Harbor (2024)"
	createDirectory(t, filepath.Join(downloads, sourceDir))
	createDirectory(t, filepath.Join(library, targetDir))
	source := filepath.Join(sourceDir, "source.mp4")
	destination := filepath.Join(targetDir, "Lantern Harbor (2024).mp4")
	writeFile(t, filepath.Join(downloads, source), "fixture movie")
	roots, err := Open(downloads, library)
	if err != nil {
		t.Fatal(err)
	}
	declared, err := roots.DownloadDir(filepath.Join(downloads, sourceDir), "bonnyread-movies", marker)
	if err != nil || declared != sourceDir {
		t.Fatalf("validate completed download: %q, %v", declared, err)
	}
	fingerprint, err := roots.Inspect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	roots.Close()

	stage := filepath.Join(library, targetDir, ".bonnyread-import-"+marker+".part")
	writeFile(t, stage, "partial")
	effect := Effect{ID: marker, Source: source, Destination: destination, Fingerprint: fingerprint}
	run := func() {
		t.Helper()
		reopened, err := Open(downloads, library)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if err := reopened.Commit(ctx, effect); err != nil {
			t.Fatal(err)
		}
	}
	run()
	path := filepath.Join(library, destination)
	placed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	run()
	replayed, err := os.Stat(path)
	if err != nil || !os.SameFile(placed, replayed) {
		t.Fatalf("replay changed library inode: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "fixture movie" {
		t.Fatalf("wrong library content: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(downloads, source)); err != nil {
		t.Fatalf("source missing after placement: %v", err)
	}
	if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage remains after replay: %v", err)
	}

	writeFile(t, path, "unrelated movie")
	roots, err = Open(downloads, library)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	if err := roots.Commit(ctx, effect); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping destination result = %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "unrelated movie" {
		t.Fatalf("conflicting library file was modified: %q, %v", got, err)
	}
}

func TestScanAndPathBoundaries(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	downloads, library := filepath.Join(base, "downloads"), filepath.Join(base, "library")
	createDirectory(t, downloads)
	createDirectory(t, library)
	path := filepath.Join(library, "existing.mp4")
	sidecar := filepath.Join(library, "existing.nfo")
	writeFile(t, path, "original")
	writeFile(t, sidecar, "sidecar untouched")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../library/existing.mp4", filepath.Join(downloads, "alias.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("existing.mp4", filepath.Join(library, "alias.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../downloads", filepath.Join(library, "alias-dir")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(base, library); err == nil {
		t.Fatal("nested roots accepted")
	}
	roots, err := Open(downloads, library)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	for _, path := range []string{"../library/existing.mp4", "alias.mp4"} {
		if _, err := roots.Inspect(ctx, path); err == nil {
			t.Errorf("untrusted source accepted: %s", path)
		}
	}
	if _, err := roots.DownloadDir(library, "bonnyread-movies", marker); err == nil {
		t.Fatal("library directory accepted as NZBFast storage")
	}
	result, err := roots.LibraryFiles(func(path string) bool { return strings.HasSuffix(path, ".mp4") })
	if err != nil || len(result) != 1 || result["existing.mp4"] != 8 {
		t.Fatalf("unexpected scan result: %v, %v", result, err)
	}
	after, err := os.Stat(path)
	if err != nil || !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, after) {
		t.Fatalf("scan changed the library file: %v", err)
	}
	if got, err := os.ReadFile(sidecar); err != nil || string(got) != "sidecar untouched" {
		t.Fatalf("scan changed the sidecar: %q, %v", got, err)
	}
}

func createDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
