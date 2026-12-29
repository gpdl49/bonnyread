package placement

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
)

// forceMethod makes Commit try only method.
func forceMethod(t *testing.T, method Method) {
	t.Helper()
	skipMethod = func(other Method) bool { return other != method }
	t.Cleanup(func() { skipMethod = nil })
}

// forceFallback makes Commit skip the given methods.
func forceFallback(t *testing.T, methods ...Method) {
	t.Helper()
	skipMethod = func(other Method) bool { return slices.Contains(methods, other) }
	t.Cleanup(func() { skipMethod = nil })
}

type transferFixture struct {
	downloads, library, source, payload string
	roots                               *Roots
	effect                              Effect
}

func newTransferFixture(t *testing.T, mode Mode) transferFixture {
	t.Helper()
	base := canonicalTempDir(t)
	f := transferFixture{downloads: filepath.Join(base, "downloads"), library: filepath.Join(base, "library")}
	dir := filepath.Join("bonnyread-movies", marker, "release")
	createDirectory(t, filepath.Join(f.downloads, dir))
	createDirectory(t, f.library)
	marked, err := OpenLibrary(f.library)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := CreateMarker(marked, id); err != nil {
		t.Fatal(err)
	}
	marked.Close()
	f.source = filepath.Join(dir, "source.mkv")
	f.payload = filepath.Join(f.downloads, f.source)
	writeFile(t, f.payload, "fixture payload")
	if f.roots, err = OpenDownloads(f.downloads); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.roots.Close() })
	fingerprint, err := f.roots.Inspect(t.Context(), f.source)
	if err != nil {
		t.Fatal(err)
	}
	f.effect = Effect{ID: marker, AttemptID: uuid.New(), Source: f.source, Destination: filepath.Join("Movie (2024)", "Movie (2024).mkv"),
		RootPath: f.library, RootMarker: id, Fingerprint: fingerprint, Mode: mode}
	return f
}

func (f transferFixture) placed(t *testing.T) os.FileInfo {
	t.Helper()
	path := filepath.Join(f.library, f.effect.Destination)
	if got, err := os.ReadFile(path); err != nil || string(got) != "fixture payload" {
		t.Fatalf("placed %q, %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestReleaseRenamesAndCleansSource(t *testing.T) {
	f := newTransferFixture(t, ModeRelease)
	transfer, err := f.roots.Commit(t.Context(), f.effect)
	if err != nil || transfer.Method != MethodRename || transfer.SourceKey == "" && os.PathSeparator == '/' {
		t.Fatalf("commit = %+v, %v", transfer, err)
	}
	source, err := os.Stat(f.payload)
	if err != nil || !os.SameFile(source, f.placed(t)) {
		t.Fatalf("a same-filesystem move keeps both names until Clean: %v", err)
	}
	// Replay before Clean reports the same method.
	f.effect.AttemptID = uuid.New()
	if replayed, err := f.roots.Commit(t.Context(), f.effect); err != nil || replayed != transfer {
		t.Fatalf("replay = %+v, %v; want %+v", replayed, err, transfer)
	}

	wrong := f.effect
	wrong.Fingerprint.Size++
	if err := f.roots.ReleaseSource(wrong); !errors.Is(err, ErrConflict) {
		t.Fatalf("release with a wrong journal = %v", err)
	}
	if _, err := os.Stat(f.payload); err != nil {
		t.Fatalf("a wrong journal removed the source: %v", err)
	}
	for range 2 {
		if err := f.roots.ReleaseSource(f.effect); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.downloads, "bonnyread-movies", marker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty source directories remain: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.downloads, "bonnyread-movies")); err != nil {
		t.Fatalf("the category directory was removed: %v", err)
	}
	f.placed(t)
}

func TestReleaseKeepsNonEmptySourceDirectory(t *testing.T) {
	f := newTransferFixture(t, ModeRelease)
	writeFile(t, filepath.Join(filepath.Dir(f.payload), "release.nfo"), "kept")
	if _, err := f.roots.Commit(t.Context(), f.effect); err != nil {
		t.Fatal(err)
	}
	if err := f.roots.ReleaseSource(f.effect); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.payload); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.payload), "release.nfo")); err != nil {
		t.Fatalf("another file was removed: %v", err)
	}
}

func TestReleaseFallsBackToVerifiedCopy(t *testing.T) {
	forceFallback(t, MethodRename, MethodReflink)
	f := newTransferFixture(t, ModeRelease)
	copies := 0
	f.effect.BeforeCopy = func(*os.Root) error { copies++; return nil }
	transfer, err := f.roots.Commit(t.Context(), f.effect)
	if err != nil || transfer.Method != MethodCopy || copies != 1 {
		t.Fatalf("commit = %+v, %v, copies %d", transfer, err, copies)
	}
	source, err := os.Stat(f.payload)
	if err != nil || os.SameFile(source, f.placed(t)) {
		t.Fatalf("copy shares the source inode: %v", err)
	}
	if err := f.roots.ReleaseSource(f.effect); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.payload); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source remains after Clean: %v", err)
	}
}

// IMP-050: a placement that mutates never shares the source inode.
func TestMutatingPlacementNeverLinks(t *testing.T) {
	for _, mode := range []Mode{ModeRetain, ModeRelease} {
		forceFallback(t, MethodReflink)
		f := newTransferFixture(t, mode)
		f.effect.Mutates = true
		transfer, err := f.roots.Commit(t.Context(), f.effect)
		if err != nil || transfer.Method != MethodCopy {
			t.Fatalf("mode %d: commit = %+v, %v", mode, transfer, err)
		}
		source, err := os.Stat(f.payload)
		if err != nil || os.SameFile(source, f.placed(t)) {
			t.Fatalf("mode %d: placement shares the source inode: %v", mode, err)
		}
	}
}

func TestRetainPrefersReflink(t *testing.T) {
	f := newTransferFixture(t, ModeRetain)
	transfer, err := f.roots.Commit(t.Context(), f.effect)
	if err != nil {
		t.Fatal(err)
	}
	if transfer.Method != MethodReflink {
		if transfer.Method != MethodHardlink {
			t.Fatalf("method = %q, want reflink or its hardlink fallback", transfer.Method)
		}
		t.Skip("the test filesystem cannot reflink")
	}
	source, err := os.Stat(f.payload)
	if err != nil || os.SameFile(source, f.placed(t)) {
		t.Fatalf("a reflink must be a separate file: %v", err)
	}
	writeFile(t, f.payload, "changed source!")
	f.placed(t)
}

func TestExplicitMethodsOverrideMode(t *testing.T) {
	f := newTransferFixture(t, ModeRelease)
	f.effect.Methods = []Method{MethodHardlink, MethodCopy}
	f.effect.Mutates = true
	transfer, err := f.roots.Commit(t.Context(), f.effect)
	if err != nil || transfer.Method != MethodCopy {
		t.Fatalf("commit = %+v, %v", transfer, err)
	}
}

// TestCopyFallbackIsCounted checks that a copy made because links were
// impossible is visible in a metric (IMP-091).
func TestCopyFallbackIsCounted(t *testing.T) {
	fallbacks := seriestest.Value("bonnyread_import_copy_fallback_total", map[string]string{})
	copies := seriestest.Value("bonnyread_import_transfers_total", map[string]string{"method": string(MethodCopy)})
	f := newTransferFixture(t, ModeRetain)
	forceFallback(t, MethodReflink, MethodHardlink, MethodRename)
	transfer, err := f.roots.Commit(t.Context(), f.effect)
	if err != nil || transfer.Method != MethodCopy {
		t.Fatalf("commit = %+v, %v", transfer, err)
	}
	if seriestest.Value("bonnyread_import_copy_fallback_total", map[string]string{}) != fallbacks+1 ||
		seriestest.Value("bonnyread_import_transfers_total", map[string]string{"method": string(MethodCopy)}) != copies+1 {
		t.Fatal("the copy fallback was not counted")
	}
	// A plan that only allows copying is not a fallback.
	g := newTransferFixture(t, ModeRetain)
	g.effect.Methods = []Method{MethodCopy}
	if _, err := g.roots.Commit(t.Context(), g.effect); err != nil {
		t.Fatal(err)
	}
	if seriestest.Value("bonnyread_import_copy_fallback_total", map[string]string{}) != fallbacks+1 {
		t.Fatal("a requested copy counted as a fallback")
	}
}
