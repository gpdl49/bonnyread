package placement

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
)

func TestWindowsPlacementReadsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.mp4"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	roots, err := OpenDownloads(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()

	got, err := roots.Inspect(t.Context(), "source.mp4")
	want := Fingerprint{Size: 7, SHA256: "f16d05ec6b29248d2c61adb1e9263f78e4f7bace1b955014a2d17872cfe4064d"}
	if err != nil || got != want {
		t.Fatalf("inspect = %+v, %v; want %+v", got, err, want)
	}
	for _, name := range []string{"source.mp4:stream", "source.mp4.", "source.mp4 ", "NUL", "."} {
		if file, err := openRegularFile(roots.downloads, name); err == nil {
			file.Close()
			t.Errorf("accepted invalid filename %q", name)
		}
	}
}

func TestWindowsPlacementDoesNotFollowReparsePoint(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(source, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, filepath.Join(dir, "alias.mp4")); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("creating symlinks requires Windows Developer Mode or SeCreateSymbolicLinkPrivilege")
		}
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Exercise the rooted open itself, as the path could become a reparse
	// point after the caller has checked it with Lstat.
	if file, err := openRegularFile(root, "alias.mp4"); err == nil {
		file.Close()
		t.Fatal("opened reparse point as a regular file")
	}
}

func TestWindowsPlacementWritesFailBeforeMutation(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	roots := &Roots{library: root}
	ctx := t.Context()
	for _, preferHardlink := range []bool{false, true} {
		err := roots.Commit(ctx, Effect{
			AttemptID: uuid.New(), ID: "fixture", Source: "source.mp4",
			Destination: filepath.Join("new-directory", "destination.mp4"), PreferHardlink: preferHardlink,
			BeforeCopy: func(*os.Root) error {
				t.Fatal("reached copy preparation")
				return nil
			},
		})
		if !errors.Is(err, ErrDurablePlacementUnsupported) {
			t.Fatalf("Commit: %v", err)
		}
	}
	if err := CreateMarker(root, uuid.New()); !errors.Is(err, ErrDurablePlacementUnsupported) {
		t.Fatalf("CreateMarker: %v", err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 0 {
		t.Fatalf("library changed: %v, %v", entries, err)
	}
}
