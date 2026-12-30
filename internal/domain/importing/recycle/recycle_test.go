package recycle

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dirs(t *testing.T) (root, bin string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, bin = filepath.Join(base, "library"), filepath.Join(base, "recycle")
	for _, dir := range []string{filepath.Join(root, "Movie (2024)"), bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, bin
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestRetireKeepsRelativePathAndSuffixesCollisions(t *testing.T) {
	root, bin := dirs(t)
	rel := filepath.Join("Movie (2024)", "Movie (2024).mkv")
	now := time.Date(2026, 12, 26, 10, 30, 0, 0, time.UTC)
	var entries []Entry
	for i, content := range []string{"first", "second", "third"} {
		write(t, filepath.Join(root, rel), content)
		entry, err := Retire(root, "root-a", rel, bin, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("retire %d left the original: %v", i, err)
		}
		if read(t, entry.BinPath) != content || entry.RelPath != rel || entry.RootID != "root-a" || entry.Size != int64(len(content)) || entry.ContentKey == "" {
			t.Fatalf("entry %d = %+v", i, entry)
		}
		entries = append(entries, entry)
	}
	want := []string{
		filepath.Join(bin, "root-a", "Movie (2024)", "Movie (2024).mkv"),
		filepath.Join(bin, "root-a", "Movie (2024)", "Movie (2024).20261226T103000Z.mkv"),
		filepath.Join(bin, "root-a", "Movie (2024)", "Movie (2024).20261226T103000Z-2.mkv"),
	}
	for i, entry := range entries {
		if entry.BinPath != want[i] {
			t.Errorf("bin path %d = %s, want %s", i, entry.BinPath, want[i])
		}
	}

	// Restore puts the file back and refuses to overwrite.
	if err := Restore(root, entries[2]); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(root, rel)) != "third" {
		t.Fatal("restore did not return the file")
	}
	if err := Restore(root, entries[1]); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore over an existing file = %v", err)
	}

	// Purge deletes the file and empty directories, but keeps the root's
	// directory in the bin.
	for _, entry := range entries[:2] {
		if err := Purge(bin, entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := Purge(bin, entries[0]); err != nil {
		t.Fatalf("purging a purged entry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "root-a", "Movie (2024)")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("empty bin directory remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "root-a")); err != nil {
		t.Fatalf("the root's bin directory was removed: %v", err)
	}
}

func TestRetireRefusesUnsafePaths(t *testing.T) {
	root, bin := dirs(t)
	write(t, filepath.Join(root, "file.mkv"), "x")
	for name, call := range map[string]func() error{
		"escape": func() error { _, err := Retire(root, "r", "../file.mkv", bin, time.Now()); return err },
		"absolute": func() error {
			_, err := Retire(root, "r", filepath.Join(root, "file.mkv"), bin, time.Now())
			return err
		},
		"bin in root": func() error {
			_, err := Retire(root, "r", "file.mkv", filepath.Join(root, "bin"), time.Now())
			return err
		},
		"root id":        func() error { _, err := Retire(root, "../r", "file.mkv", bin, time.Now()); return err },
		"directory":      func() error { _, err := Retire(root, "r", "Movie (2024)", bin, time.Now()); return err },
		"purge outside":  func() error { return Purge(bin, Entry{RootID: "r", BinPath: filepath.Join(root, "file.mkv")}) },
		"purge root dir": func() error { return Purge(bin, Entry{RootID: "r", BinPath: filepath.Join(bin, "r")}) },
	} {
		if call() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if read(t, filepath.Join(root, "file.mkv")) != "x" {
		t.Fatal("a refused call touched the file")
	}
}

func TestRetireDoesNotFollowLinkedDirectories(t *testing.T) {
	root, bin := dirs(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(outside, "file.mkv"), "outside")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Retire(root, "r", filepath.Join("linked", "file.mkv"), bin, time.Now()); err == nil {
		t.Fatal("retired a file through a linked directory")
	}
	if read(t, filepath.Join(outside, "file.mkv")) != "outside" {
		t.Fatal("the linked file was moved")
	}
}

func TestRetireCopiesAcrossFilesystems(t *testing.T) {
	parent := os.Getenv("BONNYREAD_TEST_CROSS_DEVICE_DIR")
	if parent == "" {
		parent = "/dev/shm"
	}
	bin, err := os.MkdirTemp(parent, "bonnyread-recycle-")
	if err != nil {
		t.Skipf("cross-device directory unavailable: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(bin) })
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		t.Fatal(err)
	}
	root, _ := dirs(t)
	rel := filepath.Join("Movie (2024)", "Movie (2024).mkv")
	write(t, filepath.Join(root, rel), "payload")
	mtime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(root, rel), mtime, mtime); err != nil {
		t.Fatal(err)
	}
	entry, err := Retire(root, "r", rel, bin, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(entry.BinPath)
	if err != nil || read(t, entry.BinPath) != "payload" || !info.ModTime().Equal(mtime) || !strings.HasPrefix(entry.BinPath, bin) {
		t.Fatalf("copied entry %+v: %v", entry, err)
	}
	if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("original remains after a cross-filesystem retire: %v", err)
	}
}

// Plan picks a free bin name, and MoveTo finishes or redoes a move that
// stopped halfway (06-import.md IMP-044 Clean).
func TestPlanAndMoveToReplay(t *testing.T) {
	root, bin := dirs(t)
	rel := filepath.Join("Movie (2024)", "Movie (2024).mkv")
	retired := filepath.Join("Movie (2024)", ".Movie (2024).mkv.br-op.retired")
	write(t, filepath.Join(root, retired), "old")
	target, err := Plan(bin, "root-1", rel, "op")
	if err != nil || target != filepath.Join(bin, "root-1", rel) {
		t.Fatalf("plan = %q, %v", target, err)
	}
	// A taken name gets the op id.
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, target, "someone else's")
	target, err = Plan(bin, "root-1", rel, "op")
	if err != nil || target != filepath.Join(bin, "root-1", "Movie (2024)", "Movie (2024).br-op.mkv") {
		t.Fatalf("plan with a taken name = %q, %v", target, err)
	}
	// A foreign target is never replaced, even when it looks like a partial copy.
	write(t, target, "o")
	if err := MoveTo(root, retired, bin, target); !errors.Is(err, ErrConflict) || read(t, target) != "o" {
		t.Fatalf("foreign target was not preserved: %v", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := MoveTo(root, retired, bin, target); err != nil {
			t.Fatal(err)
		}
	}
	if read(t, target) != "old" {
		t.Fatalf("moved content = %q", read(t, target))
	}
	if _, err := os.Stat(filepath.Join(root, retired)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("retired file after MoveTo: %v", err)
	}
	if err := MoveTo(root, filepath.Join("Movie (2024)", "gone"), bin, filepath.Join(bin, "root-1", "gone")); err == nil {
		t.Fatal("MoveTo of a file in neither place succeeded")
	}
	if _, err := Plan(bin, "../x", rel, "op"); err == nil {
		t.Fatal("Plan accepted an unsafe root id")
	}
}
