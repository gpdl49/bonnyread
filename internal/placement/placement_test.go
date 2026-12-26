package placement

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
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
	effect := Effect{AttemptID: uuid.New(), ID: marker, Source: source, Destination: destination, Fingerprint: fingerprint}
	run := func() {
		t.Helper()
		reopened, err := Open(downloads, library)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if _, err := reopened.Commit(ctx, effect); err != nil {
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
	if got, err := os.ReadFile(stage); err != nil || string(got) != "partial" {
		t.Fatalf("legacy stage changed: %q, %v", got, err)
	}

	writeFile(t, path, "unrelated movie")
	roots, err = Open(downloads, library)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	if _, err := roots.Commit(ctx, effect); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping destination result = %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "unrelated movie" {
		t.Fatalf("conflicting library file was modified: %q, %v", got, err)
	}
}

func TestScanAndPathBoundaries(t *testing.T) {
	ctx := context.Background()
	base := canonicalTempDir(t)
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

func TestCommitRejectsLibraryAliases(t *testing.T) {
	for _, test := range []struct {
		name, existing, destination string
		link                        bool
	}{
		{name: "case", existing: "Movie/FILM.MKV", destination: "Movie/film.mkv"},
		{name: "normalization", existing: "Movie/Cafe\u0301.mkv", destination: "Movie/Café.mkv"},
		{name: "ancestor spelling", existing: "MOVIE/previous.mkv", destination: "Movie/film.mkv"},
		{name: "symlink ancestor", existing: "Movie", destination: "Movie/film.mkv", link: true},
		{name: "symlink leaf", existing: "Movie/film.mkv", destination: "Movie/film.mkv", link: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			base := canonicalTempDir(t)
			downloads, library := filepath.Join(base, "downloads"), filepath.Join(base, "library")
			createDirectory(t, downloads)
			writeFile(t, filepath.Join(downloads, "source.mkv"), "movie")
			existing := filepath.Join(library, test.existing)
			createDirectory(t, filepath.Dir(existing))
			if test.link {
				if err := os.Symlink(downloads, existing); err != nil {
					t.Fatal(err)
				}
			} else {
				// Matching bytes are insufficient to replay a different spelling.
				writeFile(t, existing, "movie")
			}
			before, err := os.Lstat(existing)
			if err != nil {
				t.Fatal(err)
			}
			roots, err := Open(downloads, library)
			if err != nil {
				t.Fatal(err)
			}
			defer roots.Close()
			fingerprint, err := roots.Inspect(ctx, "source.mkv")
			if err != nil {
				t.Fatal(err)
			}
			effect := Effect{AttemptID: uuid.New(), ID: marker, Source: "source.mkv", Destination: filepath.FromSlash(test.destination), Fingerprint: fingerprint}
			if _, err := roots.Commit(ctx, effect); !errors.Is(err, ErrConflict) {
				t.Fatalf("commit with existing %q: %v", test.existing, err)
			}
			after, err := os.Lstat(existing)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("existing entry changed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(downloads, "film.mkv")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("publication outside library: %v", err)
			}
		})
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

func TestAttemptStageOwnership(t *testing.T) {
	for _, method := range []Method{MethodCopy, MethodHardlink, MethodReflink} {
		t.Run(string(method), func(t *testing.T) {
			forceMethod(t, method)
			base := canonicalTempDir(t)
			downloads, library := filepath.Join(base, "downloads"), filepath.Join(base, "library")
			createDirectory(t, downloads)
			createDirectory(t, library)
			writeFile(t, filepath.Join(downloads, "source.mp4"), "expected bytes")
			roots, err := Open(downloads, library)
			if err != nil {
				t.Fatal(err)
			}
			defer roots.Close()
			ctx := t.Context()
			want, err := roots.Inspect(ctx, "source.mp4")
			if err != nil {
				t.Fatal(err)
			}
			effect := Effect{ID: marker, Source: "source.mp4", Destination: "movie.mp4", Fingerprint: want}
			if _, err := roots.Commit(ctx, effect); err == nil {
				t.Fatal("accepted a missing attempt identity")
			}
			stage := func(id uuid.UUID) string {
				return filepath.Join(library, ".bonnyread-import-"+marker+"."+id.String()+".part")
			}
			effect.AttemptID = uuid.New()
			other := stage(effect.AttemptID)
			writeFile(t, other, "other attempt")
			if _, err := roots.Commit(ctx, effect); method == MethodReflink && err != nil && strings.Contains(err.Error(), "no transfer method") {
				t.Skip("the test filesystem cannot reflink")
			} else if !errors.Is(err, os.ErrExist) {
				t.Fatalf("occupied stage: %v", err)
			}
			effect.AttemptID = uuid.New()
			effect.Fingerprint.Size++
			if _, err := roots.Commit(ctx, effect); err == nil {
				t.Fatal("accepted a fingerprint mismatch")
			}
			for _, path := range []string{stage(effect.AttemptID), filepath.Join(library, effect.Destination)} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected file after fingerprint mismatch: %s (%v)", path, err)
				}
			}
			effect.Fingerprint = want
			effect.AttemptID = uuid.New()
			transfer, err := roots.Commit(ctx, effect)
			if method == MethodReflink && err != nil && strings.Contains(err.Error(), "no transfer method") {
				t.Skip("the test filesystem cannot reflink")
			}
			if err != nil || transfer.Method != method {
				t.Fatalf("commit = %+v, %v", transfer, err)
			}
			if got, err := os.ReadFile(filepath.Join(library, effect.Destination)); err != nil || string(got) != "expected bytes" {
				t.Fatalf("published content = %q (%v)", got, err)
			}
			if _, err := os.Stat(stage(effect.AttemptID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("published attempt stage remains: %v", err)
			}
			if got, err := os.ReadFile(other); err != nil || string(got) != "other attempt" {
				t.Fatalf("other attempt content = %q (%v)", got, err)
			}
		})
	}
}

// canonicalTempDir resolves the test directory's symlinks and, on Windows,
// its 8.3 short-name spelling, as library roots must be canonical.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRenameNoReplace(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"a/file.mkv", "a/taken.mkv"} {
		if err := root.MkdirAll("a", 0755); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RenameNoReplace(root, "a/file.mkv", "a/taken.mkv"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("rename over an existing file: %v", err)
	}
	if data, _ := root.ReadFile("a/taken.mkv"); string(data) != "a/taken.mkv" {
		t.Fatal("the destination was replaced")
	}
	if err := RenameNoReplace(root, "a/file.mkv", "b/c/moved.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("a/file.mkv"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("source still present: %v", err)
	}
	if data, _ := root.ReadFile("b/c/moved.mkv"); string(data) != "a/file.mkv" {
		t.Fatal("the file did not move")
	}
	if err := RenameNoReplace(root, "b/c/moved.mkv", "../escape.mkv"); err == nil {
		t.Fatal("a rename left the root")
	}
	RemoveEmptyParents(root, "a/taken.mkv", ".")
	if _, err := root.Stat("a"); err != nil {
		t.Fatal("a non-empty folder was removed")
	}
	if err := root.Remove("a/taken.mkv"); err != nil {
		t.Fatal(err)
	}
	RemoveEmptyParents(root, "a/taken.mkv", ".")
	if _, err := root.Stat("a"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("an empty folder was kept")
	}
}
